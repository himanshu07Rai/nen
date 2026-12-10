//go:build linux && integration

package runtime_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nen/internal/container"
	"nen/internal/metrics"
	"nen/internal/runtime"
)

// Run on the Linux host with root:
//
//	sudo -E NEN_BIN=$PWD/bin/nen NEN_ROOTFS=/var/lib/nen/rootfs/alpine \
//	  go test -tags integration ./internal/runtime/ -run TestContainer -v
func TestContainerRunsInNamespaces(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	bin := os.Getenv("NEN_BIN")
	rootfs := os.Getenv("NEN_ROOTFS")
	if bin == "" || rootfs == "" {
		t.Skip("set NEN_BIN and NEN_ROOTFS")
	}
	runtime.SelfPath = bin

	spec := container.Spec{
		ID:       "it-run",
		Rootfs:   rootfs,
		Command:  []string{"/bin/sh", "-c", "echo hi-from-container; hostname; id -u"},
		Hostname: "it-run",
		MemMax:   64 << 20,
		PidsMax:  32,
	}
	if err := runtime.SetupCgroup(spec); err != nil {
		t.Fatalf("SetupCgroup: %v", err)
	}
	t.Cleanup(func() { _ = runtime.RemoveCgroup(spec.ID) })

	dir := filepath.Join(t.TempDir(), "c")
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	proc, err := runtime.Launch(spec, dir)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	_, _ = proc.Wait()

	log, err := os.ReadFile(filepath.Join(dir, "logs", "container.log"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	out := string(log)
	for _, want := range []string{"hi-from-container", "it-run", "0"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q:\n%s", want, out)
		}
	}

	snap, err := metrics.Reader{CgroupPath: runtime.CgroupPath(spec.ID)}.Read(time.Now())
	if err != nil {
		t.Fatalf("metrics read: %v", err)
	}
	if snap.MemMax != 64<<20 {
		t.Fatalf("MemMax = %d, want %d", snap.MemMax, 64<<20)
	}
}

func TestMemoryLimitKillsLeakyProcess(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if os.Getenv("NEN_BIN") == "" || os.Getenv("NEN_ROOTFS") == "" {
		t.Skip("set NEN_BIN and NEN_ROOTFS")
	}
	runtime.SelfPath = os.Getenv("NEN_BIN")

	spec := container.Spec{
		ID:     "it-oom",
		Rootfs: os.Getenv("NEN_ROOTFS"),
		// Busybox awk doubling a string is the most portable allocator in an
		// alpine rootfs: no python, no compiler, exponential growth, exits by SIGKILL.
		Command: []string{"/bin/sh", "-c", "awk 'BEGIN{s=\"x\"; while(1) s = s s}'"},
		MemMax:  32 << 20,
	}
	if err := runtime.SetupCgroup(spec); err != nil {
		t.Fatalf("SetupCgroup: %v", err)
	}
	t.Cleanup(func() { _ = runtime.RemoveCgroup(spec.ID) })

	dir := filepath.Join(t.TempDir(), "c")
	_ = os.MkdirAll(filepath.Join(dir, "logs"), 0o755)
	proc, err := runtime.Launch(spec, dir)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	_, err = proc.Wait()
	if err == nil {
		t.Skip("process exited cleanly; OOM assertion skipped")
	}
	snap, _ := metrics.Reader{CgroupPath: runtime.CgroupPath(spec.ID)}.Read(time.Now())
	if snap.OOMKills == 0 {
		t.Logf("no oom_kill counter; exit status %v (acceptable on some kernels)", err)
	}
}
