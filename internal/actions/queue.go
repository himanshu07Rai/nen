// Package actions is the trust boundary: an LLM (or a human) may only create a
// Proposal from a fixed op allowlist, and nothing runs until a human approves.
package actions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Op string

const (
	OpStart    Op = "start"
	OpStop     Op = "stop"
	OpRestart  Op = "restart"
	OpRemove   Op = "remove"
	OpTailLogs Op = "tail_logs"
)

// allowlist is the complete set of operations the assistant may ever propose.
var allowlist = map[Op]bool{
	OpStart:    true,
	OpStop:     true,
	OpRestart:  true,
	OpRemove:   true,
	OpTailLogs: true,
}

func Allowed(op Op) bool { return allowlist[op] }

// Proposal is a requested infrastructure operation, always attributable to a reason.
type Proposal struct {
	Op          Op     `json:"op"`
	ContainerID string `json:"container_id"`
	Reason      string `json:"reason"`
}

type Status string

const (
	StatusPending  Status = "pending"
	StatusDone     Status = "done"
	StatusFailed   Status = "failed"
	StatusRejected Status = "rejected"
)

type Pending struct {
	ID        string    `json:"id"`
	Proposal  Proposal  `json:"proposal"`
	Status    Status    `json:"status"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	DecidedAt time.Time `json:"decided_at,omitempty"`
}

// Queue persists Pending records as JSON files under dir.
type Queue struct {
	mu  sync.Mutex
	dir string
}

func NewQueue(dir string) *Queue { return &Queue{dir: dir} }

// Add validates a proposal and parks it as pending.
func (q *Queue) Add(p Proposal, exists func(string) bool) (Pending, error) {
	if !Allowed(p.Op) {
		return Pending{}, fmt.Errorf("op %q is not allowed", p.Op)
	}
	if strings.TrimSpace(p.ContainerID) == "" || (exists != nil && !exists(p.ContainerID)) {
		return Pending{}, fmt.Errorf("unknown container %q", p.ContainerID)
	}
	if strings.TrimSpace(p.Reason) == "" {
		return Pending{}, errors.New("reason is required: say why this operation should happen")
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	rec := Pending{ID: newID(), Proposal: p, Status: StatusPending, CreatedAt: time.Now().UTC()}
	if err := q.save(rec); err != nil {
		return Pending{}, err
	}
	return rec, nil
}

// Approve executes a pending proposal exactly once and records the outcome.
func (q *Queue) Approve(id string, exec func(Proposal) error) (Pending, error) {
	q.mu.Lock()
	rec, err := q.load(id)
	if err != nil {
		q.mu.Unlock()
		return Pending{}, err
	}
	if rec.Status != StatusPending {
		q.mu.Unlock()
		return rec, fmt.Errorf("action %s is %s, only pending actions can be approved", id, rec.Status)
	}
	// Mark in-flight under the lock so a concurrent approve cannot double-execute.
	rec.Status = StatusDone
	rec.DecidedAt = time.Now().UTC()
	if err := q.save(rec); err != nil {
		q.mu.Unlock()
		return Pending{}, err
	}
	q.mu.Unlock()

	if err := exec(rec.Proposal); err != nil {
		q.mu.Lock()
		rec.Status = StatusFailed
		rec.Error = err.Error()
		_ = q.save(rec)
		q.mu.Unlock()
		return rec, err
	}
	return rec, nil
}

func (q *Queue) Reject(id string) (Pending, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	rec, err := q.load(id)
	if err != nil {
		return Pending{}, err
	}
	if rec.Status != StatusPending {
		return rec, fmt.Errorf("action %s is %s", id, rec.Status)
	}
	rec.Status = StatusRejected
	rec.DecidedAt = time.Now().UTC()
	if err := q.save(rec); err != nil {
		return Pending{}, err
	}
	return rec, nil
}

func (q *Queue) Get(id string) (Pending, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.load(id)
}

func (q *Queue) List() ([]Pending, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	entries, err := os.ReadDir(q.dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Pending, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(q.dir, e.Name()))
		if err != nil {
			continue
		}
		var rec Pending
		if json.Unmarshal(b, &rec) == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (q *Queue) load(id string) (Pending, error) {
	var rec Pending
	b, err := os.ReadFile(filepath.Join(q.dir, id+".json"))
	if err != nil {
		return rec, fmt.Errorf("action %s: %w", id, err)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func (q *Queue) save(rec Pending) error {
	if err := os.MkdirAll(q.dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(q.dir, rec.ID+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(q.dir, rec.ID+".json"))
}

func newID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("act-%d", time.Now().UnixNano())
	}
	return "act-" + hex.EncodeToString(b[:])
}
