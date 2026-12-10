package container

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"nen/internal/metrics"
)

// LaunchFunc starts the container process and returns it. The real
// implementation is runtime.Launch (Linux only); tests inject exec.Command.
type LaunchFunc func(spec Spec, dir string) (*os.Process, error)

// Manager owns lifecycle transitions. All mutations go through it.
type Manager struct {
	Store   Store
	Launch  LaunchFunc
	Sampler *metrics.Sampler

	mu    sync.Mutex
	procs map[string]*os.Process
}

func NewManager(st Store, launch LaunchFunc, smp *metrics.Sampler) *Manager {
	return &Manager{Store: st, Launch: launch, Sampler: smp, procs: map[string]*os.Process{}}
}

var ErrNotFound = errors.New("container not found")

func (m *Manager) Create(spec Spec) (State, error) {
	if err := spec.Validate(); err != nil {
		return State{}, err
	}
	if _, err := m.Store.Load(spec.ID); err == nil {
		return State{}, fmt.Errorf("container %q already exists", spec.ID)
	}
	if err := m.Store.Prepare(spec.ID); err != nil {
		return State{}, err
	}
	st := State{ID: spec.ID, Spec: spec, Status: StatusCreated, CreatedAt: time.Now().UTC()}
	if err := m.Store.Save(st); err != nil {
		return State{}, err
	}
	return st, nil
}

func (m *Manager) Start(id string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	st, err := m.Store.Load(id)
	if err != nil {
		return State{}, wrapNotFound(id, err)
	}
	if st.Status == StatusRunning {
		return st, fmt.Errorf("container %q is already running", id)
	}
	proc, err := m.Launch(st.Spec, m.Store.Dir(id))
	if err != nil {
		st.Status = StatusFailed
		st.LastError = err.Error()
		_ = m.Store.Save(st)
		return st, fmt.Errorf("launch %s: %w", id, err)
	}
	// A restart only counts when a previous run actually finished.
	if !st.StartedAt.IsZero() && (st.Status == StatusFailed || st.Status == StatusStopped) {
		st.Restarts++
	}
	st.PID = proc.Pid
	st.Status = StatusRunning
	st.ExitCode = 0
	st.LastError = ""
	st.StartedAt = time.Now().UTC()
	m.procs[id] = proc
	if err := m.Store.Save(st); err != nil {
		return st, err
	}
	go m.wait(id, proc)
	return st, nil
}

// wait reaps the process and records the outcome. It is the only place that
// turns a running container into stopped/failed.
func (m *Manager) wait(id string, proc *os.Process) {
	// os.Process.Wait returns the state; it is not stored on the process.
	ps, err := proc.Wait()

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.procs, id)

	st, lerr := m.Store.Load(id)
	if lerr != nil {
		return
	}
	code := -1
	if ps != nil {
		code = ps.ExitCode()
		if code < 0 {
			if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				code = 128 + int(ws.Signal())
			}
		}
	}
	st.ExitCode = code
	st.StoppedAt = time.Now().UTC()
	st.PID = 0
	switch {
	case code == 0, code == 130, code == 143:
		st.Status = StatusStopped // clean exit or an operator-initiated stop
	default:
		st.Status = StatusFailed
		if ps == nil && err != nil {
			st.LastError = err.Error()
		}
	}
	_ = m.Store.Save(st)
}

func (m *Manager) Stop(id string, grace time.Duration) (State, error) {
	m.mu.Lock()
	proc, ok := m.procs[id]
	m.mu.Unlock()
	if !ok {
		st, err := m.Get(id)
		if err != nil {
			return State{}, err
		}
		if st.Status != StatusRunning {
			return st, nil
		}
		return st, fmt.Errorf("container %q is running but not owned by this daemon", id)
	}

	_ = proc.Signal(syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if st, err := m.Get(id); err == nil && st.Status != StatusRunning {
			return st, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = proc.Kill()
	for i := 0; i < 40; i++ {
		if st, err := m.Get(id); err == nil && st.Status != StatusRunning {
			return st, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return State{}, fmt.Errorf("container %q did not stop", id)
}

func (m *Manager) Remove(id string) error {
	st, err := m.Get(id)
	if err != nil {
		return err
	}
	if st.Status == StatusRunning {
		if _, err := m.Stop(id, 5*time.Second); err != nil {
			return err
		}
	}
	if m.Sampler != nil {
		m.Sampler.Forget(id)
	}
	return m.Store.Delete(id)
}

func (m *Manager) Get(id string) (State, error) {
	st, err := m.Store.Load(id)
	if err != nil {
		return State{}, wrapNotFound(id, err)
	}
	return st, nil
}

func (m *Manager) List() ([]State, error) { return m.Store.List() }

func (m *Manager) History(id string) []metrics.Sample {
	if m.Sampler == nil {
		return nil
	}
	return m.Sampler.History(id)
}

// TailLogs returns the last n lines of the container log.
func (m *Manager) TailLogs(id string, n int) ([]string, error) {
	b, err := os.ReadFile(m.Store.LogPath(id))
	if err != nil {
		return nil, err
	}
	lines := splitLines(string(b))
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

// Reconcile fixes state after a daemon restart: any container marked running
// whose PID is gone is recorded as failed with an unknown exit code.
func (m *Manager) Reconcile() error {
	list, err := m.Store.List()
	if err != nil {
		return err
	}
	for _, st := range list {
		if st.Status != StatusRunning || st.PID == 0 {
			continue
		}
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", st.PID)); err == nil {
			continue
		}
		st.Status = StatusFailed
		st.LastError = "process disappeared while daemon was down"
		st.ExitCode = -1
		st.PID = 0
		st.StoppedAt = time.Now().UTC()
		if err := m.Store.Save(st); err != nil {
			return err
		}
	}
	return nil
}

func wrapNotFound(id string, err error) error {
	if os.IsNotExist(err) {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return err
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
