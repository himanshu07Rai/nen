// Package httpapi exposes the control plane on 127.0.0.1 only.
package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"nen/internal/actions"
	"nen/internal/ai"
	"nen/internal/anomaly"
	"nen/internal/container"
	"nen/internal/metrics"
)

// Backend is what the API needs from the container manager.
type Backend interface {
	List() ([]container.State, error)
	Get(string) (container.State, error)
	Create(container.Spec) (container.State, error)
	Start(string) (container.State, error)
	Stop(string) (container.State, error)
	Remove(string) error
	History(string) []metrics.Sample
	TailLogs(string, int) ([]string, error)
}

type server struct {
	b    Backend
	asst *ai.Assistant
	q    *actions.Queue
	exec func(actions.Proposal) error
}

// New builds the router. asst may be nil (ask returns 503); exec runs an
// approved proposal.
func New(b Backend, asst *ai.Assistant, q *actions.Queue, exec func(actions.Proposal) error) http.Handler {
	s := &server{b: b, asst: asst, q: q, exec: exec}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("GET /v1/containers", s.list)
	mux.HandleFunc("POST /v1/containers", s.create)
	mux.HandleFunc("GET /v1/containers/{id}", s.get)
	mux.HandleFunc("DELETE /v1/containers/{id}", s.remove)
	mux.HandleFunc("POST /v1/containers/{id}/start", s.start)
	mux.HandleFunc("POST /v1/containers/{id}/stop", s.stop)
	mux.HandleFunc("GET /v1/containers/{id}/metrics", s.metricsFor)
	mux.HandleFunc("GET /v1/containers/{id}/logs", s.logsFor)
	mux.HandleFunc("GET /v1/containers/{id}/findings", s.findingsFor)
	mux.HandleFunc("GET /v1/findings", s.allFindings)
	mux.HandleFunc("POST /v1/ask", s.ask)
	mux.HandleFunc("GET /v1/actions", s.listActions)
	mux.HandleFunc("POST /v1/actions/{id}/approve", s.approve)
	mux.HandleFunc("POST /v1/actions/{id}/reject", s.reject)
	return logRequests(mux)
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	list, err := s.b.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []container.State{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) create(w http.ResponseWriter, r *http.Request) {
	var spec container.Spec
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	st, err := s.b.Create(spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, st)
}

func (s *server) get(w http.ResponseWriter, r *http.Request) {
	st, err := s.b.Get(r.PathValue("id"))
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) start(w http.ResponseWriter, r *http.Request) {
	st, err := s.b.Start(r.PathValue("id"))
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) stop(w http.ResponseWriter, r *http.Request) {
	st, err := s.b.Stop(r.PathValue("id"))
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) remove(w http.ResponseWriter, r *http.Request) {
	if err := s.b.Remove(r.PathValue("id")); err != nil {
		s.writeBackendErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) metricsFor(w http.ResponseWriter, r *http.Request) {
	h := s.b.History(r.PathValue("id"))
	if h == nil {
		h = []metrics.Sample{}
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *server) logsFor(w http.ResponseWriter, r *http.Request) {
	lines, err := s.b.TailLogs(r.PathValue("id"), 200)
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"container_id": r.PathValue("id"), "lines": lines})
}

func (s *server) findingsFor(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st, err := s.b.Get(id)
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	fs := anomaly.Evaluate(anomaly.Input{
		ContainerID: id,
		History:     s.b.History(id),
		Restarts:    st.Restarts,
		ExitCode:    st.ExitCode,
	})
	if fs == nil {
		fs = []anomaly.Finding{}
	}
	writeJSON(w, http.StatusOK, fs)
}

func (s *server) allFindings(w http.ResponseWriter, r *http.Request) {
	list, err := s.b.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := []anomaly.Finding{}
	for _, st := range list {
		out = append(out, anomaly.Evaluate(anomaly.Input{
			ContainerID: st.ID,
			History:     s.b.History(st.ID),
			Restarts:    st.Restarts,
			ExitCode:    st.ExitCode,
		})...)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) ask(w http.ResponseWriter, r *http.Request) {
	if s.asst == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("assistant not configured"))
		return
	}
	var req struct {
		Question    string `json:"question"`
		ContainerID string `json:"container_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Question == "" {
		writeErr(w, http.StatusBadRequest, errors.New("question is required"))
		return
	}
	ans, err := s.asst.Ask(r.Context(), req.Question, req.ContainerID)
	if err != nil {
		s.writeBackendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ans)
}

func (s *server) listActions(w http.ResponseWriter, r *http.Request) {
	list, err := s.q.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if list == nil {
		list = []actions.Pending{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) approve(w http.ResponseWriter, r *http.Request) {
	rec, err := s.q.Approve(r.PathValue("id"), s.exec)
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) reject(w http.ResponseWriter, r *http.Request) {
	rec, err := s.q.Reject(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) writeBackendErr(w http.ResponseWriter, err error) {
	if errors.Is(err, container.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeErr(w, http.StatusBadRequest, err)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Printf("%s %s\n", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}
