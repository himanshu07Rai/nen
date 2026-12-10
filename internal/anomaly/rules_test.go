package anomaly

import (
	"testing"
	"time"

	"nen/internal/metrics"
)

func hist(n int, f func(i int) metrics.Sample) []metrics.Sample {
	out := make([]metrics.Sample, n)
	for i := range out {
		out[i] = f(i)
		out[i].At = time.Unix(int64(1000+i), 0)
	}
	return out
}

func find(fs []Finding, rule string) *Finding {
	for i := range fs {
		if fs[i].Rule == rule {
			return &fs[i]
		}
	}
	return nil
}

func TestCPUSaturation(t *testing.T) {
	h := hist(10, func(i int) metrics.Sample { return metrics.Sample{CPUUtil: 0.97} })
	fs := Evaluate(Input{ContainerID: "c1", History: h})
	f := find(fs, "cpu_saturation")
	if f == nil || f.Severity != Medium {
		t.Fatalf("want medium cpu_saturation, got %+v", fs)
	}

	// A single spike is not saturation.
	h = hist(10, func(i int) metrics.Sample { return metrics.Sample{CPUUtil: 0.2} })
	h[9].CPUUtil = 0.99
	if find(Evaluate(Input{ContainerID: "c1", History: h}), "cpu_saturation") != nil {
		t.Fatal("single spike must not trigger cpu_saturation")
	}
}

func TestMemoryPressure(t *testing.T) {
	h := hist(5, func(i int) metrics.Sample {
		return metrics.Sample{MemCurrent: 95 << 20, MemMax: 100 << 20}
	})
	f := find(Evaluate(Input{ContainerID: "c1", History: h}), "mem_pressure")
	if f == nil {
		t.Fatal("want mem_pressure")
	}
	if f.Severity != High {
		t.Fatalf("95%% should be high, got %q", f.Severity)
	}
	if f.Evidence["ratio"] < 0.94 {
		t.Fatalf("evidence ratio = %v", f.Evidence["ratio"])
	}
}

func TestMemoryPressureIgnoredWhenUnlimited(t *testing.T) {
	h := hist(5, func(i int) metrics.Sample {
		return metrics.Sample{MemCurrent: 95 << 20, MemMax: 0}
	})
	if find(Evaluate(Input{ContainerID: "c1", History: h}), "mem_pressure") != nil {
		t.Fatal("unlimited memory must not report pressure")
	}
}

func TestOOMKill(t *testing.T) {
	h := hist(5, func(i int) metrics.Sample { return metrics.Sample{OOMKills: 0} })
	h[4].OOMKills = 1
	if find(Evaluate(Input{ContainerID: "c1", History: h}), "oom_kill") == nil {
		t.Fatal("want oom_kill when the counter increased")
	}
}

func TestOOMSuspectedFromExitCode(t *testing.T) {
	h := hist(3, func(i int) metrics.Sample {
		return metrics.Sample{MemCurrent: 99 << 20, MemMax: 100 << 20}
	})
	fs := Evaluate(Input{ContainerID: "c1", History: h, ExitCode: 137})
	f := find(fs, "oom_kill")
	if f == nil || f.Severity != High {
		t.Fatalf("exit 137 + memory pressure must be high oom_kill, got %+v", fs)
	}
}

func TestCrashLoop(t *testing.T) {
	if find(Evaluate(Input{ContainerID: "c1", Restarts: 3}), "crash_loop") == nil {
		t.Fatal("want crash_loop at 3 restarts")
	}
	if find(Evaluate(Input{ContainerID: "c1", Restarts: 2}), "crash_loop") != nil {
		t.Fatal("2 restarts is not a crash loop")
	}
}

func TestPIDSpike(t *testing.T) {
	h := hist(10, func(i int) metrics.Sample { return metrics.Sample{PIDs: 4} })
	h[9].PIDs = 40
	f := find(Evaluate(Input{ContainerID: "c1", History: h}), "pid_spike")
	if f == nil || f.Severity != Low {
		t.Fatalf("want low pid_spike, got %+v", f)
	}
}

func TestHealthyContainerHasNoFindings(t *testing.T) {
	h := hist(10, func(i int) metrics.Sample {
		return metrics.Sample{CPUUtil: 0.15, MemCurrent: 20 << 20, MemMax: 100 << 20, PIDs: 3}
	})
	if fs := Evaluate(Input{ContainerID: "c1", History: h}); len(fs) != 0 {
		t.Fatalf("healthy container produced %+v", fs)
	}
}

func TestFindingsAreDeterministicallyOrdered(t *testing.T) {
	h := hist(10, func(i int) metrics.Sample {
		return metrics.Sample{CPUUtil: 0.99, MemCurrent: 99 << 20, MemMax: 100 << 20, PIDs: 50}
	})
	fs := Evaluate(Input{ContainerID: "c1", History: h, Restarts: 5})
	for i := 1; i < len(fs); i++ {
		if fs[i-1].Rule >= fs[i].Rule {
			t.Fatalf("findings not sorted: %v then %v", fs[i-1].Rule, fs[i].Rule)
		}
	}
}
