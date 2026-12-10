package actions

import (
	"strings"
	"testing"
)

func known(id string) bool { return id == "web-1" }

func TestAddRejectsUnknownOp(t *testing.T) {
	q := NewQueue(t.TempDir())
	_, err := q.Add(Proposal{Op: "drop_database", ContainerID: "web-1"}, known)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("want not-allowed error, got %v", err)
	}
}

func TestAddRejectsUnknownContainer(t *testing.T) {
	q := NewQueue(t.TempDir())
	_, err := q.Add(Proposal{Op: OpStop, ContainerID: "ghost-9"}, known)
	if err == nil || !strings.Contains(err.Error(), "unknown container") {
		t.Fatalf("want unknown-container error, got %v", err)
	}
}

func TestAddRequiresReason(t *testing.T) {
	q := NewQueue(t.TempDir())
	_, err := q.Add(Proposal{Op: OpStop, ContainerID: "web-1"}, known)
	if err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("want reason-required error, got %v", err)
	}
}

func TestAddAndList(t *testing.T) {
	q := NewQueue(t.TempDir())
	p, err := q.Add(Proposal{Op: OpStop, ContainerID: "web-1", Reason: "oom loop"}, known)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if p.Status != StatusPending || p.ID == "" {
		t.Fatalf("bad pending record: %+v", p)
	}
	list, err := q.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
}

func TestApproveExecutesOnce(t *testing.T) {
	q := NewQueue(t.TempDir())
	p, err := q.Add(Proposal{Op: OpRestart, ContainerID: "web-1", Reason: "stuck"}, known)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	done, err := q.Approve(p.ID, func(Proposal) error { calls++; return nil })
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if calls != 1 || done.Status != StatusDone {
		t.Fatalf("calls=%d status=%s", calls, done.Status)
	}
	if _, err := q.Approve(p.ID, func(Proposal) error { calls++; return nil }); err == nil {
		t.Fatal("second approve must fail")
	}
	if calls != 1 {
		t.Fatalf("executed %d times, want 1", calls)
	}
}

func TestApproveRecordsExecutionFailure(t *testing.T) {
	q := NewQueue(t.TempDir())
	p, _ := q.Add(Proposal{Op: OpStop, ContainerID: "web-1", Reason: "x"}, known)
	done, err := q.Approve(p.ID, func(Proposal) error { return errBoom })
	if err == nil {
		t.Fatal("expected execution error")
	}
	if done.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", done.Status)
	}
}

func TestReject(t *testing.T) {
	q := NewQueue(t.TempDir())
	p, _ := q.Add(Proposal{Op: OpStop, ContainerID: "web-1", Reason: "x"}, known)
	done, err := q.Reject(p.ID)
	if err != nil || done.Status != StatusRejected {
		t.Fatalf("Reject: %+v %v", done, err)
	}
	if _, err := q.Approve(p.ID, func(Proposal) error { return nil }); err == nil {
		t.Fatal("rejected action must not be approvable")
	}
}

var errBoom = &boomError{}

type boomError struct{}

func (*boomError) Error() string { return "boom" }
