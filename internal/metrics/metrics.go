// Package metrics reads cgroup v2 counters and derives per-container samples.
package metrics

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Snapshot is one raw reading of a container's cgroup counters.
type Snapshot struct {
	At           time.Time
	CPUUsageUsec uint64
	MemCurrent   uint64
	MemMax       uint64 // 0 means unbounded (cgroup reports "max")
	OOMKills     uint64
	PIDs         uint64
	NetRxBytes   uint64
	NetTxBytes   uint64
}

// Reader reads a cgroup v2 directory. NetDevPath may be empty to skip networking.
// Both fields are plain paths so tests can point them at testdata.
type Reader struct {
	CgroupPath string // e.g. /sys/fs/cgroup/nen/<id>
	NetDevPath string // e.g. /proc/<pid>/net/dev
}

// Read returns one Snapshot. Only cpu.stat is mandatory.
func (r Reader) Read(now time.Time) (Snapshot, error) {
	s := Snapshot{At: now}

	b, err := os.ReadFile(filepath.Join(r.CgroupPath, "cpu.stat"))
	if err != nil {
		return s, fmt.Errorf("read cpu.stat: %w", err)
	}
	s.CPUUsageUsec = parseCPUUsageUsec(b)

	if b, err := os.ReadFile(filepath.Join(r.CgroupPath, "memory.current")); err == nil {
		s.MemCurrent = parseUint(b)
	}
	if b, err := os.ReadFile(filepath.Join(r.CgroupPath, "memory.max")); err == nil {
		if v := strings.TrimSpace(string(b)); v != "max" {
			s.MemMax = parseUint(b)
		}
	}
	if b, err := os.ReadFile(filepath.Join(r.CgroupPath, "memory.events")); err == nil {
		s.OOMKills = parseKVField(b, "oom_kill")
	}
	if b, err := os.ReadFile(filepath.Join(r.CgroupPath, "pids.current")); err == nil {
		s.PIDs = parseUint(b)
	}
	if r.NetDevPath != "" {
		if b, err := os.ReadFile(r.NetDevPath); err == nil {
			s.NetRxBytes, s.NetTxBytes = parseNetDev(b)
		}
	}
	return s, nil
}

func parseUint(b []byte) uint64 {
	v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v
}

// parseKVField reads the value of a "key value" line, as used by cpu.stat and
// memory.events. Missing keys yield 0.
func parseKVField(data []byte, key string) uint64 {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[0] == key {
			v, _ := strconv.ParseUint(f[1], 10, 64)
			return v
		}
	}
	return 0
}

func parseCPUUsageUsec(data []byte) uint64 { return parseKVField(data, "usage_usec") }

// parseNetDev sums rx/tx over all interfaces except loopback.
func parseNetDev(data []byte) (rx, tx uint64) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "|") {
			continue // two header lines
		}
		name, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
	}
	return rx, tx
}

// Sample is a derived point used by anomaly rules.
type Sample struct {
	At         time.Time
	CPUUtil    float64 // fraction of a single core, e.g. 0.75 == 75%
	MemCurrent uint64
	MemMax     uint64
	OOMKills   uint64
	PIDs       uint64
	NetRxBytes uint64
	NetTxBytes uint64
}

// Sampler keeps a bounded history per container, with CPU% computed from deltas.
type Sampler struct {
	mu   sync.Mutex
	keep int
	hist map[string][]Sample
	last map[string]Snapshot
}

func NewSampler(keep int) *Sampler {
	if keep <= 0 {
		keep = 120
	}
	return &Sampler{keep: keep, hist: map[string][]Sample{}, last: map[string]Snapshot{}}
}

// Observe folds a Snapshot into the history. The first observation for an id
// has CPUUtil 0 because there is no previous counter to diff against.
func (s *Sampler) Observe(id string, snap Snapshot) Sample {
	s.mu.Lock()
	defer s.mu.Unlock()

	smp := Sample{
		At:         snap.At,
		MemCurrent: snap.MemCurrent,
		MemMax:     snap.MemMax,
		OOMKills:   snap.OOMKills,
		PIDs:       snap.PIDs,
		NetRxBytes: snap.NetRxBytes,
		NetTxBytes: snap.NetTxBytes,
	}
	if prev, ok := s.last[id]; ok {
		if dt := snap.At.Sub(prev.At).Microseconds(); dt > 0 {
			smp.CPUUtil = float64(snap.CPUUsageUsec-prev.CPUUsageUsec) / float64(dt)
		}
	}
	s.last[id] = snap

	h := append(s.hist[id], smp)
	if len(h) > s.keep {
		h = h[len(h)-s.keep:]
	}
	s.hist[id] = h
	return smp
}

// History returns a copy of the samples for id, oldest first.
func (s *Sampler) History(id string) []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Sample, len(s.hist[id]))
	copy(out, s.hist[id])
	return out
}

// Forget drops history for a removed container.
func (s *Sampler) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hist, id)
	delete(s.last, id)
}
