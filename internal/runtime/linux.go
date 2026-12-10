//go:build linux

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"unsafe"

	"nen/internal/container"
)

// childSpec is the handoff written to <dir>/child.json before the re-exec.
type childSpec struct {
	Rootfs     string   `json:"rootfs"`
	UpperDir   string   `json:"upper_dir"`
	WorkDir    string   `json:"work_dir"`
	MergedDir  string   `json:"merged_dir"`
	Command    []string `json:"command"`
	Env        []string `json:"env"`
	Hostname   string   `json:"hostname"`
	CgroupPath string   `json:"cgroup_path"`
	ResolvConf string   `json:"resolv_conf"`
}

// SetupCgroup creates /sys/fs/cgroup/nen/<id> and applies limits.
// Must be called before Launch so the child can join an already-limited cgroup.
func SetupCgroup(spec container.Spec) error {
	if err := os.MkdirAll(CgroupRoot, 0o755); err != nil {
		return fmt.Errorf("cgroup root: %w", err)
	}
	// Enable controllers for children. Ignored if the parent already has them.
	_ = os.WriteFile(filepath.Join(CgroupRoot, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0o644)

	path := CgroupPath(spec.ID)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("cgroup dir: %w", err)
	}
	if spec.MemMax > 0 {
		if err := os.WriteFile(filepath.Join(path, "memory.max"), []byte(strconv.FormatInt(spec.MemMax, 10)), 0o644); err != nil {
			return fmt.Errorf("memory.max: %w", err)
		}
	}
	if spec.CPUMax != "" {
		if err := os.WriteFile(filepath.Join(path, "cpu.max"), []byte(spec.CPUMax), 0o644); err != nil {
			return fmt.Errorf("cpu.max: %w", err)
		}
	}
	if spec.PidsMax > 0 {
		if err := os.WriteFile(filepath.Join(path, "pids.max"), []byte(strconv.FormatInt(spec.PidsMax, 10)), 0o644); err != nil {
			return fmt.Errorf("pids.max: %w", err)
		}
	}
	return nil
}

// RemoveCgroup deletes the container's cgroup after the process is gone.
func RemoveCgroup(id string) error {
	return os.Remove(CgroupPath(id))
}

// Launch forks a child with fresh namespaces. The child is pid 1 in the new
// pid namespace; it sets up mounts and execs the workload.
//
// Launch creates the cgroup itself: the manager is platform-neutral and cannot
// call SetupCgroup, and a child that fails to join its cgroup cannot be limited.
func Launch(spec container.Spec, dir string) (*os.Process, error) {
	if err := SetupCgroup(spec); err != nil {
		return nil, fmt.Errorf("cgroup: %w", err)
	}

	cs := childSpec{
		Rootfs:     spec.Rootfs,
		UpperDir:   filepath.Join(dir, "upper"),
		WorkDir:    filepath.Join(dir, "work"),
		MergedDir:  filepath.Join(dir, "merged"),
		Command:    spec.Command,
		Env:        spec.EnvOrDefault(),
		Hostname:   spec.HostnameOrID(),
		CgroupPath: CgroupPath(spec.ID),
		ResolvConf: "/etc/resolv.conf",
	}
	if err := os.MkdirAll(cs.MergedDir, 0o755); err != nil {
		return nil, err
	}

	b, err := json.Marshal(cs)
	if err != nil {
		return nil, err
	}
	specPath := filepath.Join(dir, "child.json")
	if err := os.WriteFile(specPath, b, 0o600); err != nil {
		return nil, err
	}

	logf, err := os.OpenFile(filepath.Join(dir, "logs", "container.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer logf.Close() // the child holds its own dup of this fd

	cmd := exec.Command(SelfPath, ChildArg)
	cmd.Env = append(os.Environ(), ChildEnv+"="+specPath)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID | syscall.CLONE_NEWNS |
			syscall.CLONE_NEWIPC | syscall.CLONE_NEWNET,
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("clone: %w", err)
	}
	return cmd.Process, nil
}

// RunChild is the entrypoint of the re-exec'd process. It runs with fresh UTS,
// PID, mount, IPC and network namespaces, and must end in syscall.Exec.
//
// Order is load-bearing:
//  1. join the cgroup while /sys is still reachable
//  2. set hostname
//  3. stop mount propagation out of this namespace
//  4. overlay the rootfs, bind resolv.conf
//  5. pivot_root away from the host
//  6. mount /proc, raise loopback
//  7. exec the workload
func RunChild(specPath string) error {
	b, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("read child spec: %w", err)
	}
	var cs childSpec
	if err := json.Unmarshal(b, &cs); err != nil {
		return fmt.Errorf("decode child spec: %w", err)
	}
	if len(cs.Command) == 0 {
		return fmt.Errorf("child spec has no command")
	}

	// 1. cgroup membership: writing our own pid makes every descendant inherit it.
	if cs.CgroupPath != "" {
		if err := os.WriteFile(filepath.Join(cs.CgroupPath, "cgroup.procs"), []byte("0"), 0o644); err != nil {
			return fmt.Errorf("join cgroup: %w", err)
		}
	}

	// 2. hostname inside the new UTS namespace.
	if err := syscall.Sethostname([]byte(cs.Hostname)); err != nil {
		return fmt.Errorf("sethostname: %w", err)
	}

	// 3. our mounts must not leak to the host.
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}

	// 4. overlay: read-only lower (shared rootfs) + per-container writable upper.
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", cs.Rootfs, cs.UpperDir, cs.WorkDir)
	if err := syscall.Mount("overlay", cs.MergedDir, "overlay", 0, opts); err != nil {
		// Fallback: read-only bind. The container still runs, but writes fail.
		if err2 := syscall.Mount(cs.Rootfs, cs.MergedDir, "", syscall.MS_BIND|syscall.MS_REC, ""); err2 != nil {
			return fmt.Errorf("mount rootfs (overlay: %v, bind: %w)", err, err2)
		}
		fmt.Fprintf(os.Stderr, "nen: warning: overlay unavailable (%v), rootfs is read-only\n", err)
	}

	if cs.ResolvConf != "" {
		dst := filepath.Join(cs.MergedDir, "etc", "resolv.conf")
		if _, err := os.Stat(dst); err == nil {
			if err := syscall.Mount(cs.ResolvConf, dst, "", syscall.MS_BIND, ""); err != nil {
				fmt.Fprintf(os.Stderr, "nen: warning: resolv.conf not mounted: %v\n", err)
			}
		}
	}

	// 5. pivot_root. put_old must be inside new_root, hence .oldroot under merged.
	oldroot := filepath.Join(cs.MergedDir, ".oldroot")
	if err := os.MkdirAll(oldroot, 0o700); err != nil {
		return err
	}
	if err := syscall.PivotRoot(cs.MergedDir, oldroot); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	if err := syscall.Unmount("/.oldroot", syscall.MNT_DETACH); err != nil {
		fmt.Fprintf(os.Stderr, "nen: warning: could not detach old root: %v\n", err)
	}
	_ = os.Remove("/.oldroot")

	// 6. /proc and loopback. Without /proc, every tool inside is blind.
	if err := os.MkdirAll("/proc", 0o755); err != nil {
		return err
	}
	if err := syscall.Mount("proc", "/proc", "proc", 0, ""); err != nil {
		return fmt.Errorf("mount proc: %w", err)
	}
	if err := setLoopbackUp(); err != nil {
		fmt.Fprintf(os.Stderr, "nen: warning: loopback not raised: %v\n", err)
	}

	// 7. never returns on success.
	return syscall.Exec(cs.Command[0], cs.Command, cs.Env)
}

// setLoopbackUp brings `lo` up inside the container's network namespace.
// A fresh netns has lo DOWN, so without this nothing binds to 127.0.0.1.
func setLoopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	var ifr [40]byte // sizeof(struct ifreq) on linux
	copy(ifr[:], "lo")

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&ifr[0]))); errno != 0 {
		return errno
	}
	// ifr_flags sits at offset 16 on both amd64 and arm64.
	flags := *(*uint16)(unsafe.Pointer(&ifr[16]))
	*(*uint16)(unsafe.Pointer(&ifr[16])) = flags | syscall.IFF_UP

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifr[0]))); errno != 0 {
		return errno
	}
	return nil
}

// Doctor checks the host prerequisites. Every FAIL line is a hard blocker.
func Doctor() []string {
	var out []string

	if os.Geteuid() != 0 {
		out = append(out, "FAIL: not running as root")
	} else {
		out = append(out, "OK: running as root")
	}

	var st syscall.Statfs_t
	if err := syscall.Statfs("/sys/fs/cgroup", &st); err != nil {
		out = append(out, "FAIL: cannot stat /sys/fs/cgroup: "+err.Error())
	} else if st.Type != 0x63677270 { // CGROUP2_SUPER_MAGIC
		out = append(out, fmt.Sprintf("FAIL: /sys/fs/cgroup is not cgroup2 (magic %x)", st.Type))
	} else {
		out = append(out, "OK: cgroup v2 unified hierarchy")
	}

	if _, err := os.Stat("/proc/self/ns/pid"); err != nil {
		out = append(out, "FAIL: pid namespaces unavailable")
	} else {
		out = append(out, "OK: namespaces available")
	}

	root := os.Getenv("NEN_ROOT")
	if root == "" {
		root = DefaultRoot
	}
	rootfs := filepath.Join(root, "rootfs", "alpine")
	if _, err := os.Stat(filepath.Join(rootfs, "bin", "sh")); err == nil {
		out = append(out, "OK: rootfs present at "+rootfs)
	} else {
		out = append(out, "WARN: no rootfs at "+rootfs+" (run scripts/fetch-rootfs.sh)")
	}
	return out
}
