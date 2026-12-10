package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"nen/internal/actions"
	"nen/internal/anomaly"
	"nen/internal/container"
	"nen/internal/metrics"
)

// Backend is the read-only view of the world the assistant is allowed to have.
type Backend interface {
	Get(id string) (container.State, error)
	List() ([]container.State, error)
	History(id string) []metrics.Sample
	TailLogs(id string, n int) ([]string, error)
}

// Answer is the single response shape for both the LLM and the rule path.
type Answer struct {
	ContainerID     string             `json:"container_id,omitempty"`
	Summary         string             `json:"summary"`
	LikelyCause     string             `json:"likely_cause,omitempty"`
	Evidence        []string           `json:"evidence,omitempty"`
	Recommendations []string           `json:"recommendations,omitempty"`
	Proposals       []actions.Proposal `json:"proposals,omitempty"`
	Source          string             `json:"source"` // "llm" or "rules"
}

// Assistant answers questions. Client may be nil: the rule path still works.
type Assistant struct {
	Client  *Client
	Backend Backend
	Queue   *actions.Queue
}

const systemPrompt = `You are nen's infrastructure assistant. You answer questions about Linux containers
running on this host using ONLY the context provided. Never invent metrics.

Reply with a single JSON object, no prose outside it, matching:
{
  "summary": "one paragraph, plain language, name the container",
  "likely_cause": "the single most probable root cause",
  "evidence": ["short factual lines quoting the provided numbers or log lines"],
  "recommendations": ["concrete next steps, most important first"],
  "proposals": [{"op": "start|stop|restart|remove|tail_logs", "container_id": "...", "reason": "..."}]
}

Rules for proposals: only use the listed ops, only for containers named in the context, always
give a reason. Propose nothing if the evidence is inconclusive. The human approves proposals;
you never execute them. If the question is not about these containers, say so in summary and
return empty arrays.`

// Ask gathers context, asks the model, and falls back to rules on any failure.
func (a *Assistant) Ask(ctx context.Context, question, containerID string) (Answer, error) {
	st, findings, logs, err := a.context(containerID)
	if err != nil {
		return Answer{}, err
	}

	if a.Client != nil {
		user := buildUserPrompt(question, st, findings, a.Backend.History(containerID), logs)
		raw, cerr := a.Client.Complete(ctx, systemPrompt, user)
		if cerr == nil {
			if ans, perr := a.parse(raw, containerID); perr == nil {
				ans.Source = "llm"
				a.vetProposals(&ans)
				return ans, nil
			}
		}
	}
	return a.rulesAnswer(question, st, findings, logs), nil
}

func (a *Assistant) context(id string) (container.State, []anomaly.Finding, []string, error) {
	if id == "" {
		return container.State{}, nil, nil, nil
	}
	st, err := a.Backend.Get(id)
	if err != nil {
		return container.State{}, nil, nil, fmt.Errorf("unknown container %q: %w", id, err)
	}
	h := a.Backend.History(id)
	findings := anomaly.Evaluate(anomaly.Input{
		ContainerID: id,
		History:     h,
		Restarts:    st.Restarts,
		ExitCode:    st.ExitCode,
	})
	logs, _ := a.Backend.TailLogs(id, 40)
	return st, findings, logs, nil
}

func (a *Assistant) parse(raw, containerID string) (Answer, error) {
	js, ok := ExtractJSON(raw)
	if !ok {
		return Answer{}, fmt.Errorf("no JSON object in model output")
	}
	var ans Answer
	if err := json.Unmarshal([]byte(js), &ans); err != nil {
		return Answer{}, err
	}
	if strings.TrimSpace(ans.Summary) == "" {
		return Answer{}, fmt.Errorf("empty summary")
	}
	ans.ContainerID = containerID
	return ans, nil
}

// vetProposals re-validates everything the model asked for. Invalid entries are
// dropped and the reason is kept in Evidence so the user sees what was blocked.
func (a *Assistant) vetProposals(ans *Answer) {
	if len(ans.Proposals) == 0 {
		return
	}
	exists := func(id string) bool {
		_, err := a.Backend.Get(id)
		return err == nil
	}
	kept := make([]actions.Proposal, 0, len(ans.Proposals))
	for _, p := range ans.Proposals {
		rec, err := a.Queue.Add(p, exists)
		if err != nil {
			ans.Evidence = append(ans.Evidence, "rejected proposal: "+err.Error())
			continue
		}
		kept = append(kept, rec.Proposal)
	}
	ans.Proposals = kept
}

var remediation = map[string]string{
	"mem_pressure":   "raise mem_max or find the leak; the container is within 10% of its ceiling",
	"oom_kill":       "lower the working set or raise mem_max; look for an unbounded cache",
	"cpu_saturation": "the workload is CPU-bound: raise cpu_max or reduce concurrency",
	"crash_loop":     "fix the startup failure first; read the last 50 log lines before restarting",
	"pid_spike":      "look for a fork loop and bound it with pids_max",
}

func (a *Assistant) rulesAnswer(question string, st container.State, findings []anomaly.Finding, logs []string) Answer {
	ans := Answer{Source: "rules", ContainerID: st.ID}

	if st.ID == "" {
		list, _ := a.Backend.List()
		ids := make([]string, 0, len(list))
		for _, s := range list {
			ids = append(ids, fmt.Sprintf("%s(%s)", s.ID, s.Status))
		}
		sort.Strings(ids)
		ans.Summary = fmt.Sprintf("No LLM configured, so this is the rule engine. %d container(s): %s. Name one to get a diagnosis.",
			len(list), strings.Join(ids, ", "))
		ans.Recommendations = []string{"ask about a specific container, or start a local OpenAI-compatible endpoint and restart the daemon"}
		return ans
	}

	ans.Summary = fmt.Sprintf("%s is %s (exit code %d, %d restart(s), memory limit %d bytes).",
		st.ID, st.Status, st.ExitCode, st.Restarts, st.Spec.MemMax)

	if code, ok := ExplainExit(st.ExitCode); ok && st.Status == container.StatusFailed {
		ans.LikelyCause = code.Meaning
		ans.Evidence = append(ans.Evidence, fmt.Sprintf("exit %d = %s: %s", st.ExitCode, code.Name, code.Cause))
	}
	if len(logs) > 0 {
		ans.Evidence = append(ans.Evidence, "last log line: "+logs[len(logs)-1])
	}

	worst := worstFinding(findings)
	if worst != nil {
		ans.LikelyCause = worst.Message
		ans.Evidence = append(ans.Evidence, fmt.Sprintf("%s (%s): %s", worst.Rule, worst.Severity, worst.Message))
	}
	for _, f := range findings {
		if rec, ok := remediation[f.Rule]; ok {
			ans.Recommendations = append(ans.Recommendations, rec)
		}
	}
	if len(ans.Recommendations) == 0 {
		ans.Recommendations = []string{"no anomaly rule fired; if the problem persists, inspect the log tail and container spec"}
	}
	return ans
}

func worstFinding(fs []anomaly.Finding) *anomaly.Finding {
	if len(fs) == 0 {
		return nil
	}
	rank := map[anomaly.Severity]int{anomaly.Low: 1, anomaly.Medium: 2, anomaly.High: 3}
	best := &fs[0]
	for i := range fs {
		if rank[fs[i].Severity] > rank[best.Severity] {
			best = &fs[i]
		}
	}
	return best
}

func buildUserPrompt(question string, st container.State, findings []anomaly.Finding, hist []metrics.Sample, logs []string) string {
	var b strings.Builder
	b.WriteString("Question: " + question + "\n\n")

	if st.ID == "" {
		b.WriteString("No container specified. Context: availability only.\n")
		return b.String()
	}

	fmt.Fprintf(&b, "Container: %s\nstatus: %s\nexit_code: %d\nrestarts: %d\ncpu_max: %q\nmem_max: %d bytes\npids_max: %d\ncommand: %v\n\n",
		st.ID, st.Status, st.ExitCode, st.Restarts, st.Spec.CPUMax, st.Spec.MemMax, st.Spec.PidsMax, st.Spec.Command)

	if code, ok := ExplainExit(st.ExitCode); ok && st.ExitCode != 0 {
		fmt.Fprintf(&b, "Exit code meaning: %s - %s (%s)\n\n", code.Name, code.Meaning, code.Cause)
	}

	b.WriteString("Metrics summary (" + fmt.Sprint(len(hist)) + " samples):\n")
	b.WriteString(summarize(hist))
	b.WriteString("\nFindings from the rule engine (already computed, trust these numbers):\n")
	if len(findings) == 0 {
		b.WriteString("- none\n")
	}
	for _, f := range findings {
		fmt.Fprintf(&b, "- %s [%s] %s evidence=%v\n", f.Rule, f.Severity, f.Message, f.Evidence)
	}

	b.WriteString("\nLast log lines:\n")
	if len(logs) == 0 {
		b.WriteString("- (empty)\n")
	}
	for _, l := range logs {
		b.WriteString(l + "\n")
	}
	return b.String()
}

func summarize(h []metrics.Sample) string {
	if len(h) == 0 {
		return "- no samples yet\n"
	}
	var cpuSum, cpuMax, memMax float64
	for _, s := range h {
		cpuSum += s.CPUUtil
		if s.CPUUtil > cpuMax {
			cpuMax = s.CPUUtil
		}
		if float64(s.MemCurrent) > memMax {
			memMax = float64(s.MemCurrent)
		}
	}
	last := h[len(h)-1]
	return fmt.Sprintf("- cpu: avg %.2f cores, peak %.2f cores\n- memory: now %d bytes, peak %d bytes, limit %d\n- pids now %d, net rx %d tx %d (cumulative)\n",
		cpuSum/float64(len(h)), cpuMax, last.MemCurrent, uint64(memMax), last.MemMax, last.PIDs, last.NetRxBytes, last.NetTxBytes)
}
