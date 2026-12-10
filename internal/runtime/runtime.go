// Package runtime is the only place that touches Linux container primitives.
// There is deliberately no darwin build: nen is a Linux program and the callers
// (cmd/nen) assume this package's API exists. `GOOS=darwin go build ./...`
// fails on purpose — see the end of M8.
package runtime

import "path/filepath"

// ChildArg is argv[1] for the re-exec'd container init process.
const ChildArg = "__child"

// ChildEnv names the env var that points the child at its spec file.
const ChildEnv = "NEN_CHILD_SPEC"

// CgroupRoot is where per-container cgroups live.
const CgroupRoot = "/sys/fs/cgroup/nen"

// DefaultRoot is the state directory used when NEN_ROOT is unset. The daemon
// flag and Doctor's rootfs check both derive from it, so they cannot disagree.
const DefaultRoot = "/var/lib/nen"

// SelfPath is the executable the container init is spawned from. The
// integration test points this at the built binary, because /proc/self/exe
// inside a test binary is the test binary, not nen.
var SelfPath = "/proc/self/exe"

// CgroupPath returns the cgroup v2 directory for a container.
func CgroupPath(id string) string { return filepath.Join(CgroupRoot, id) }
