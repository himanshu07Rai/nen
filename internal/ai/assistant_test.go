package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"nen/internal/actions"
	"nen/internal/container"
	"nen/internal/metrics"
)

type fakeBackend struct {
	states  map[string]container.State
	history map[string][]metrics.Sample
	logs    map[string][]string
}

func (f *fakeBackend) Get(id string) (container.State, error) {
	st, ok := f.states[id]
	if !ok {
		return container.State{}, container.ErrNotFound
	}
	return st, nil
}

func (f *fakeBackend) List() ([]container.State, error) {
	var out []container.State
	for _, st := range f.states {
		out = append(out, st)
	}
	return out, nil
}

func (f *fakeBackend) History(id string) []metrics.Sample { return f.history[id] }

func (f *fakeBackend) TailLogs(id string, n int) ([]string, error) { return f.logs[id], nil }

func oomBackend() *fakeBackend {
	h := make([]metrics.Sample, 5)
	for i := range h {
		h[i] = metrics.Sample{At: time.Unix(int64(1000+i), 0), MemCurrent: 99 << 20, MemMax: 100 << 20, OOMKills: 1}
	}
	return &fakeBackend{
		states: map[string]container.State{
			"web-1": {
				ID: "web-1", Status: container.StatusFailed, ExitCode: 137, Restarts: 4,
				Spec: container.Spec{ID: "web-1", MemMax: 100 << 20},
			},
		},
		history: map[string][]metrics.Sample{"web-1": h},
		logs:    map[string][]string{"web-1": {"start", "FATAL: killed"}},
	}
}

func TestAskOfflineUsesRules(t *testing.T) {
	b := oomBackend()
	a := &Assistant{Backend: b, Queue: actions.NewQueue(t.TempDir())} // Client nil => offline

	ans, err := a.Ask(context.Background(), "why did web-1 die?", "web-1")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if ans.Source != "rules" {
		t.Fatalf("source = %q, want rules", ans.Source)
	}
	if ans.LikelyCause == "" || len(ans.Evidence) == 0 || len(ans.Recommendations) == 0 {
		t.Fatalf("thin offline answer: %+v", ans)
	}
	if len(ans.Proposals) != 0 {
		t.Fatal("offline mode must not propose operations")
	}
}

func TestAskUnknownContainer(t *testing.T) {
	a := &Assistant{Backend: oomBackend(), Queue: actions.NewQueue(t.TempDir())}
	if _, err := a.Ask(context.Background(), "why?", "ghost-9"); err == nil {
		t.Fatal("want error for unknown container")
	}
}

func TestAskLLMProposalsAreVetted(t *testing.T) {
	answerJSON, _ := json.Marshal(Answer{
		Summary:     "OOM loop",
		LikelyCause: "memory limit too low",
		Evidence:    []string{"exit 137", "memory 99%"},
		Proposals: []actions.Proposal{
			{Op: actions.OpRestart, ContainerID: "web-1", Reason: "recover after OOM"},
			{Op: "nuke", ContainerID: "web-1", Reason: "evil"},
			{Op: actions.OpStop, ContainerID: "ghost-9", Reason: "evil2"},
			{Op: actions.OpStop, ContainerID: "web-1"}, // no reason
		},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":` + string(mustJSONString(string(answerJSON))) + `}}]}`))
	}))
	defer srv.Close()

	q := actions.NewQueue(t.TempDir())
	a := &Assistant{Backend: oomBackend(), Queue: q, Client: NewClient(srv.URL+"/v1", "m", "")}

	ans, err := a.Ask(context.Background(), "why did web-1 die?", "web-1")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if ans.Source != "llm" {
		t.Fatalf("source = %q", ans.Source)
	}
	if len(ans.Proposals) != 1 || ans.Proposals[0].Op != actions.OpRestart {
		t.Fatalf("proposals = %+v", ans.Proposals)
	}
	pending, err := q.List()
	if err != nil || len(pending) != 1 {
		t.Fatalf("queued = %+v, %v", pending, err)
	}
	if !slices.Contains(ans.Evidence, `rejected proposal: op "nuke" is not allowed`) {
		t.Fatalf("evidence should record the rejected op, got %v", ans.Evidence)
	}
}

func TestAskFallsBackWhenLLMIsDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()

	a := &Assistant{Backend: oomBackend(), Queue: actions.NewQueue(t.TempDir()), Client: NewClient(srv.URL+"/v1", "m", "")}
	ans, err := a.Ask(context.Background(), "why did web-1 die?", "web-1")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if ans.Source != "rules" {
		t.Fatalf("source = %q, want rules fallback", ans.Source)
	}
}

func mustJSONString(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}
