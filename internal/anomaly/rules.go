// Package anomaly turns metric history into explainable findings.
// No LLM: every finding is a rule you can defend in a code review.
package anomaly

import (
	"fmt"
	"sort"

	"nen/internal/metrics"
)

type Severity string

const (
	Low    Severity = "low"
	Medium Severity = "medium"
	High   Severity = "high"
)

// Finding is one detected problem, with the numbers that triggered it.
type Finding struct {
	Rule        string             `json:"rule"`
	Severity    Severity           `json:"severity"`
	ContainerID string             `json:"container_id"`
	Message     string             `json:"message"`
	Evidence    map[string]float64 `json:"evidence,omitempty"`
}

// Input is everything a rule may look at.
type Input struct {
	ContainerID string
	History     []metrics.Sample
	Restarts    int // restarts within the observation window
	ExitCode    int // last exit code, 0 when running
}

const (
	cpuSaturationThreshold = 0.90
	cpuSaturationWindow    = 5
	memPressureMedium      = 0.90
	memPressureHigh        = 0.95
	crashLoopRestarts      = 3
	pidSpikeFloor          = 10
	pidSpikeFactor         = 2.0
)

// Evaluate runs every rule and returns findings sorted by rule name.
func Evaluate(in Input) []Finding {
	var out []Finding
	add := func(f Finding) {
		f.ContainerID = in.ContainerID
		out = append(out, f)
	}

	last, ok := lastSample(in.History)
	if ok {
		if f, ok := checkCPUSaturation(in.History); ok {
			add(f)
		}
		if f, ok := checkMemoryPressure(last); ok {
			add(f)
		}
		if f, ok := checkOOM(in.History, in.ExitCode); ok {
			add(f)
		}
		if f, ok := checkPIDSpike(in.History); ok {
			add(f)
		}
	}
	if in.Restarts >= crashLoopRestarts {
		add(Finding{
			Rule:     "crash_loop",
			Severity: High,
			Message:  fmt.Sprintf("container restarted %d times; treat the last exit as a repeat failure, not a one-off", in.Restarts),
			Evidence: map[string]float64{"restarts": float64(in.Restarts)},
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Rule < out[j].Rule })
	return out
}

func lastSample(h []metrics.Sample) (metrics.Sample, bool) {
	if len(h) == 0 {
		return metrics.Sample{}, false
	}
	return h[len(h)-1], true
}

func checkCPUSaturation(h []metrics.Sample) (Finding, bool) {
	if len(h) < cpuSaturationWindow {
		return Finding{}, false
	}
	window := h[len(h)-cpuSaturationWindow:]
	var sum float64
	for _, s := range window {
		if s.CPUUtil < cpuSaturationThreshold {
			return Finding{}, false
		}
		sum += s.CPUUtil
	}
	avg := sum / float64(len(window))
	return Finding{
		Rule:     "cpu_saturation",
		Severity: Medium,
		Message: fmt.Sprintf("CPU pinned at %.0f%% of one core for the last %d samples; the container is throttling or the workload is single-threaded",
			avg*100, len(window)),
		Evidence: map[string]float64{"avg_cpu_util": avg, "samples": float64(len(window))},
	}, true
}

func checkMemoryPressure(s metrics.Sample) (Finding, bool) {
	if s.MemMax == 0 || s.MemCurrent == 0 {
		return Finding{}, false
	}
	ratio := float64(s.MemCurrent) / float64(s.MemMax)
	if ratio < memPressureMedium {
		return Finding{}, false
	}
	sev := Medium
	if ratio >= memPressureHigh {
		sev = High
	}
	return Finding{
		Rule:     "mem_pressure",
		Severity: sev,
		Message: fmt.Sprintf("memory at %.1f%% of the limit (%d of %d bytes); the next allocation burst is an OOM kill",
			ratio*100, s.MemCurrent, s.MemMax),
		Evidence: map[string]float64{"ratio": ratio, "current": float64(s.MemCurrent), "limit": float64(s.MemMax)},
	}, true
}

func checkOOM(h []metrics.Sample, exitCode int) (Finding, bool) {
	first, last := h[0], h[len(h)-1]
	if last.OOMKills > first.OOMKills {
		return Finding{
			Rule:     "oom_kill",
			Severity: High,
			Message: fmt.Sprintf("the kernel OOM killer fired %d time(s) inside this cgroup; the memory limit is too low or the process leaks",
				last.OOMKills-first.OOMKills),
			Evidence: map[string]float64{"oom_kills": float64(last.OOMKills - first.OOMKills)},
		}, true
	}
	// 137 = 128 + SIGKILL, the standard OOM signature when the counter is unavailable.
	if exitCode == 137 && last.MemMax > 0 && float64(last.MemCurrent)/float64(last.MemMax) >= memPressureMedium {
		return Finding{
			Rule:     "oom_kill",
			Severity: High,
			Message:  "container exited 137 (SIGKILL) while memory was near its limit; this is almost certainly an OOM kill",
			Evidence: map[string]float64{"exit_code": 137, "mem_ratio": float64(last.MemCurrent) / float64(last.MemMax)},
		}, true
	}
	return Finding{}, false
}

func checkPIDSpike(h []metrics.Sample) (Finding, bool) {
	if len(h) < 3 {
		return Finding{}, false
	}
	last := h[len(h)-1]
	if last.PIDs < pidSpikeFloor {
		return Finding{}, false
	}
	prev := h[:len(h)-1]
	var sum uint64
	for _, s := range prev {
		sum += s.PIDs
	}
	avg := float64(sum) / float64(len(prev))
	if avg == 0 || float64(last.PIDs) < pidSpikeFactor*avg {
		return Finding{}, false
	}
	return Finding{
		Rule:     "pid_spike",
		Severity: Low,
		Message: fmt.Sprintf("process count jumped to %d from an average of %.1f; look for a fork loop or an unintended supervisor",
			last.PIDs, avg),
		Evidence: map[string]float64{"pids_now": float64(last.PIDs), "pids_avg": avg},
	}, true
}
