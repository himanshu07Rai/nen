package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nen/internal/actions"
	"nen/internal/container"
	"nen/internal/metrics"
)

type fakeBackend struct {
	states map[string]container.State
	order  []string
	logs   map[string][]string
}

func (f *fakeBackend) List() ([]container.State, error) {
	out := make([]container.State, 0, len(f.order))
	for _, id := range f.order {
		if st, ok := f.states[id]; ok {
			out = append(out, st)
		}
	}
	return out, nil
}

func (f *fakeBackend) Get(id string) (container.State, error) {
	st, ok := f.states[id]
	if !ok {
		return container.State{}, container.ErrNotFound
	}
	return st, nil
}

func (f *fakeBackend) Create(spec container.Spec) (container.State, error) {
	st := container.State{ID: spec.ID, Spec: spec, Status: container.StatusCreated}
	f.states[spec.ID] = st
	f.order = append(f.order, spec.ID)
	return st, nil
}

func (f *fakeBackend) Start(id string) (container.State, error) {
	st := f.states[id]
	st.Status = container.StatusRunning
	st.PID = 999
	f.states[id] = st
	return st, nil
}

func (f *fakeBackend) Stop(id string) (container.State, error) {
	st := f.states[id]
	st.Status = container.StatusStopped
	st.PID = 0
	f.states[id] = st
	return st, nil
}

func (f *fakeBackend) Remove(id string) error {
	delete(f.states, id)
	return nil
}

func (f *fakeBackend) History(id string) []metrics.Sample { return nil }

func (f *fakeBackend) TailLogs(id string, n int) ([]string, error) {
	return f.logs[id], nil
}

func newTestServer(t *testing.T) (*httptest.Server, *fakeBackend, *actions.Queue) {
	t.Helper()
	b := &fakeBackend{
		states: map[string]container.State{
			"web-1": {ID: "web-1", Status: container.StatusRunning, Spec: container.Spec{ID: "web-1", Rootfs: "/r", Command: []string{"/bin/sh"}}},
		},
		order: []string{"web-1"},
		logs:  map[string][]string{"web-1": {"hello"}},
	}
	q := actions.NewQueue(t.TempDir())
	h := New(b, nil, q, func(p actions.Proposal) error {
		_, err := b.Stop(p.ContainerID)
		return err
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, b, q
}

func TestHealth(t *testing.T) {
	srv, _, _ := newTestServer(t)
	resp, err := http.Get(srv.URL + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestListAndGet(t *testing.T) {
	srv, _, _ := newTestServer(t)

	var list []container.State
	getJSON(t, srv.URL+"/v1/containers", &list)
	if len(list) != 1 || list[0].ID != "web-1" {
		t.Fatalf("list = %+v", list)
	}

	var one container.State
	getJSON(t, srv.URL+"/v1/containers/web-1", &one)
	if one.ID != "web-1" {
		t.Fatalf("get = %+v", one)
	}
}

func TestGetUnknownIs404(t *testing.T) {
	srv, _, _ := newTestServer(t)
	resp, err := http.Get(srv.URL + "/v1/containers/ghost-9")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestCreateAndStop(t *testing.T) {
	srv, b, _ := newTestServer(t)

	body := `{"id":"api-1","rootfs":"/r","command":["/bin/sh"],"mem_max":67108864}`
	resp, err := http.Post(srv.URL+"/v1/containers", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	if _, ok := b.states["api-1"]; !ok {
		t.Fatal("container not created")
	}

	resp, err = http.Post(srv.URL+"/v1/containers/web-1/stop", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if b.states["web-1"].Status != container.StatusStopped {
		t.Fatalf("stop did not apply: %+v", b.states["web-1"])
	}
}

func TestApproveRunsExecutor(t *testing.T) {
	srv, b, q := newTestServer(t)
	p, err := q.Add(actions.Proposal{Op: actions.OpStop, ContainerID: "web-1", Reason: "test"}, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/v1/actions/"+p.ID+"/approve", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("approve status = %d", resp.StatusCode)
	}
	if b.states["web-1"].Status != container.StatusStopped {
		t.Fatalf("executor did not run: %+v", b.states["web-1"])
	}
}

func TestAskWithoutAssistantIs503(t *testing.T) {
	srv, _, _ := newTestServer(t)
	resp, err := http.Post(srv.URL+"/v1/ask", "application/json", strings.NewReader(`{"question":"why?"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%s status = %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
}
