package container

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"nen/internal/metrics"
)

func fakeLaunch(argv ...string) LaunchFunc {
	return func(spec Spec, dir string) (*os.Process, error) {
		cmd := exec.Command(argv[0], argv[1:]...)
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return cmd.Process, nil
	}
}

func newTestManager(t *testing.T, launch LaunchFunc) *Manager {
	t.Helper()
	root := t.TempDir()
	rootfs := fakeRootfs(t)
	t.Setenv("NEN_TEST_ROOTFS", rootfs)
	return NewManager(NewStore(root), launch, metrics.NewSampler(10))
}

func waitStatus(t *testing.T, m *Manager, id string, want Status, d time.Duration) State {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		st, err := m.Get(id)
		if err == nil && st.Status == want {
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
	st, _ := m.Get(id)
	t.Fatalf("status = %q, want %q (state=%+v)", st.Status, want, st)
	return st
}

func TestManagerStartStop(t *testing.T) {
	m := newTestManager(t, fakeLaunch("/bin/sleep", "30"))
	spec := Spec{ID: "sleeper", Rootfs: os.Getenv("NEN_TEST_ROOTFS"), Command: []string{"/bin/sh"}}

	if _, err := m.Create(spec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	st, err := m.Start("sleeper")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if st.Status != StatusRunning || st.PID == 0 {
		t.Fatalf("after start: %+v", st)
	}

	if _, err := m.Stop("sleeper", 2*time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st = waitStatus(t, m, "sleeper", StatusStopped, 3*time.Second)
	if st.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for SIGTERM, got %d", st.ExitCode)
	}
}

func TestManagerCrashRecorded(t *testing.T) {
	m := newTestManager(t, fakeLaunch("/bin/sh", "-c", "exit 3"))
	spec := Spec{ID: "crasher", Rootfs: os.Getenv("NEN_TEST_ROOTFS"), Command: []string{"/bin/sh"}}
	if _, err := m.Create(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start("crasher"); err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, "crasher", StatusFailed, 3*time.Second)
	if st.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", st.ExitCode)
	}
}

func TestManagerDuplicateCreate(t *testing.T) {
	m := newTestManager(t, fakeLaunch("/bin/sleep", "30"))
	spec := Spec{ID: "dup-1", Rootfs: os.Getenv("NEN_TEST_ROOTFS"), Command: []string{"/bin/sh"}}
	if _, err := m.Create(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(spec); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want already-exists error, got %v", err)
	}
}

func TestManagerTailLogs(t *testing.T) {
	m := newTestManager(t, fakeLaunch("/bin/sleep", "30"))
	spec := Spec{ID: "logger", Rootfs: os.Getenv("NEN_TEST_ROOTFS"), Command: []string{"/bin/sh"}}
	if _, err := m.Create(spec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.Store.LogPath("logger"), []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := m.TailLogs("logger", 2)
	if err != nil {
		t.Fatalf("TailLogs: %v", err)
	}
	if len(lines) != 2 || lines[0] != "b" || lines[1] != "c" {
		t.Fatalf("got %q", lines)
	}
}
