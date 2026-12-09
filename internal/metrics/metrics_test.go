package metrics

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const cpuStat = `usage_usec 1234567
user_usec 1000000
system_usec 234567
nr_periods 0
nr_throttled 0
throttled_usec 0
`

const memEvents = `low 0
high 0
max 3
oom 1
oom_kill 2
`

const netDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:    1000      10    0    0    0     0          0         0     1000      10    0    0    0     0       0          0
  eth0:    5000      40    0    0    0     0          0         0     7000      50    0    0    0     0       0          0
`

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestReaderRead(t *testing.T) {
	dir := writeFixture(t, map[string]string{
		"cpu.stat":       cpuStat,
		"memory.current": "1048576\n",
		"memory.max":     "536870912\n",
		"memory.events":  memEvents,
		"pids.current":   "3\n",
	})
	netPath := filepath.Join(writeFixture(t, map[string]string{"net.dev": netDev}), "net.dev")

	got, err := Reader{CgroupPath: dir, NetDevPath: netPath}.Read(time.Unix(0, 0))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.CPUUsageUsec != 1234567 {
		t.Errorf("CPUUsageUsec = %d, want 1234567", got.CPUUsageUsec)
	}
	if got.MemCurrent != 1048576 {
		t.Errorf("MemCurrent = %d, want 1048576", got.MemCurrent)
	}
	if got.MemMax != 536870912 {
		t.Errorf("MemMax = %d, want 536870912", got.MemMax)
	}
	if got.OOMKills != 2 {
		t.Errorf("OOMKills = %d, want 2", got.OOMKills)
	}
	if got.PIDs != 3 {
		t.Errorf("PIDs = %d, want 3", got.PIDs)
	}
	// loopback must be excluded: only eth0 counts
	if got.NetRxBytes != 5000 || got.NetTxBytes != 7000 {
		t.Errorf("net = (%d,%d), want (5000,7000)", got.NetRxBytes, got.NetTxBytes)
	}
}

func TestReaderUnboundedMemory(t *testing.T) {
	dir := writeFixture(t, map[string]string{
		"cpu.stat":   cpuStat,
		"memory.max": "max\n",
	})
	got, err := Reader{CgroupPath: dir}.Read(time.Unix(0, 0))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.MemMax != 0 {
		t.Errorf("MemMax = %d, want 0 for unlimited", got.MemMax)
	}
}

func TestReaderMissingCPUStat(t *testing.T) {
	_, err := Reader{CgroupPath: t.TempDir()}.Read(time.Unix(0, 0))
	if err == nil {
		t.Fatal("expected error when cpu.stat is absent")
	}
}
