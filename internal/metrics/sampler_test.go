package metrics

import (
	"testing"
	"time"
)

func TestSamplerCPUUtil(t *testing.T) {
	s := NewSampler(10)
	t0 := time.Unix(1000, 0)

	s.Observe("c1", Snapshot{At: t0, CPUUsageUsec: 1_000_000})
	got := s.Observe("c1", Snapshot{At: t0.Add(time.Second), CPUUsageUsec: 1_500_000})

	if got.CPUUtil < 0.499 || got.CPUUtil > 0.501 {
		t.Fatalf("CPUUtil = %v, want ~0.5 (500ms CPU over 1s wall)", got.CPUUtil)
	}
}

func TestSamplerKeepsBounded(t *testing.T) {
	s := NewSampler(3)
	t0 := time.Unix(1000, 0)
	for i := 0; i < 10; i++ {
		s.Observe("c1", Snapshot{At: t0.Add(time.Duration(i) * time.Second), CPUUsageUsec: uint64(i) * 1000})
	}
	if n := len(s.History("c1")); n != 3 {
		t.Fatalf("history length = %d, want 3", n)
	}
}

func TestSamplerForget(t *testing.T) {
	s := NewSampler(3)
	s.Observe("c1", Snapshot{At: time.Unix(1000, 0)})
	s.Forget("c1")
	if n := len(s.History("c1")); n != 0 {
		t.Fatalf("history length = %d, want 0", n)
	}
}
