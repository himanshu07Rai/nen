# How nen works — the kernel and networking concepts

A primer on every Linux mechanism this project touches, in the order the kernel cares about
them, with the file that exercises each one. Written for interview prep: each section states
the primitive, what nen does with it, and the trap that bites first.

Contents

1. [Namespaces](#1-namespaces)
2. [clone, unshare, re-exec](#2-clone-unshare-re-exec)
3. [Root filesystem: bind, overlay, pivot_root](#3-root-filesystem-bind-overlay-pivot_root)
4. [cgroups v2: limits and accounting](#4-cgroups-v2-limits-and-accounting)
5. [/proc and the metrics path](#5-proc-and-the-metrics-path)
6. [Networking: what a netns gives you](#6-networking-what-a-netns-gives-you)
7. [Processes, signals, exit codes](#7-processes-signals-exit-codes)
8. [The isolation boundary: what is *not* isolated](#8-the-isolation-boundary-what-is-not-isolated)
9. [Concept → code map](#9-concept--code-map)

---

## 1. Namespaces

A namespace is a kernel wrapper around one global resource table. Each process belongs to exactly
one instance of each namespace type, and processes in different instances cannot see each other's
view. Isolation here is *visibility*, not access control: everything still runs on the same
kernel.

nen uses five (`internal/runtime/linux.go`, `Launch` → `Cloneflags`):

| flag | what it partitions | why nen needs it |
|---|---|---|
| `CLONE_NEWUTS` | hostname / domainname | `hostname` reports `web-1` without renaming the VPS |
| `CLONE_NEWPID` | the pid table | work is pid 1; the daemon still sees a normal host pid |
| `CLONE_NEWNS` | mount table | overlay and `proc` are private to this container |
| `CLONE_NEWIPC` | SysV IPC, POSIX mqueues | shm/sem/msg do not collide between containers |
| `CLONE_NEWNET` | interfaces, routes, ARP, iptables, sockets | empty stack, no access to the host network |

Two we deliberately do not use:

- `CLONE_NEWUSER` — uid/gid mapping. Without it, uid 0 inside is uid 0 outside; no capability
  *elevation* is possible because it is already maximal, and none is dropped either. This single
  decision defines the security model (section 8).
- `CLONE_NEWCGROUP` — the process's view of `/proc/self/cgroup` and the cgroup paths.

There are also `CLONE_NEWTIME` and `CLONE_NEWCGROUP`; nen uses neither.

Consequence of `NEWPID` worth internalising: pid 1 inside a namespace has different signal
semantics (section 7) and is the reaper — orphaned descendants re-parent to it, and if it does
not `wait()` for them they accumulate as zombies inside the namespace.

## 2. clone, unshare, re-exec

Two ways to enter a namespace:

    unshare(2)   move the *calling* process into a new namespace
    clone(2)     create a *new* process already inside it

nen uses `clone` through `exec.Cmd` + `SysProcAttr{Cloneflags: …}`: it fork+execs a fresh image of
its own binary (`SelfPath = /proc/self/exe`, `argv[1] = "__child"`) which is born inside all five
namespaces. The re-exec is the standard trick for two reasons:

- after `fork` in a Go program the runtime has many threads, and only the calling thread would be
  in the new namespace — that breaks the runtime. Execing a new image sidesteps the question.
- one static binary can be both controller and container init, with the mode chosen by argv; no
  helper binary to ship.

`CLONE_NEWPID` has a subtlety: the *calling* process does not enter the new pid namespace, only
its children do. That is another reason re-exec is convenient — the child is pid 1 from birth, and
the daemon stays a normal host process that can still see and signal it.

## 3. Root filesystem: bind, overlay, pivot_root

The sequence in `RunChild`, and why each step is where it is:

**1. Join the cgroup.** Written first because after `pivot_root` the host path `/sys/fs/cgroup` is
unreachable from inside. Writing `"0"` to `cgroup.procs` means "the process doing the write".

**2. `sethostname`.** Only works because we own the UTS namespace; otherwise it would rename the
VPS.

**3. `mount("", "/", "", MS_REC|MS_PRIVATE, "")`.** New mount namespaces start as a *copy* of the
parent's and inherit propagation (usually `shared`). Without making the root private, mounts done
here would propagate back to the host — the classic "container leaked mounts onto the host" bug.
`MS_REC` applies it to every mount below; `MS_PRIVATE` stops propagation in both directions.

**4. Overlay mount on `<dir>/merged`.** overlayfs stacks:

    lowerdir   the shared, read-only alpine rootfs          (one copy for all containers)
    upperdir   per-container writable layer                 (copy-up on first write)
    workdir    scratch for the kernel's atomic operations   (must be on upperdir's filesystem)
    → merged   the union the container actually sees

Deletes inside the container become whiteout entries in `upper`; writes copy the file up from
`lower` first. That is why `nen rm` (which deletes `upper`) discards everything the container
wrote while the base image is untouched. Fallback when overlay is unavailable (for example nested
in another container): a read-only `MS_BIND|MS_REC` of the rootfs keeps the container runnable.

**5. Bind `resolv.conf`.** A file-level bind mount so DNS config is inherited. Currently
decorative: with no interface but `lo`, there is nothing to route to (section 6).

**6. `pivot_root(merged, merged/.oldroot)`.** `chroot(2)` only moves the process's root pointer —
the old root stays reachable through any open directory fd, and the mount itself does not move.
`pivot_root` requires `new_root` and `put_old` to both be mount points, with `put_old` *inside*
`new_root`, and atomically swaps the root mount and the root directory. That is why `merged` had
to become a mount point in step 4, and why the old root is then unmounted with `MNT_DETACH`
(lazy: kept alive only while something references it) and `rmdir`'d.

**7. `mount proc`.** procfs is a view of the *caller's* pid namespace, so the host's `/proc` would
show host pids. A fresh one is mounted after pivoting. Without it, `ps`, `top` and most of busybox
are blind.

`/dev` is not mounted (the alpine rootfs ships static nodes) and sysfs is not mounted either, so
the container has no `/sys` to poke at devices or kernel knobs.

## 4. cgroups v2: limits and accounting

cgroup v1 had one independent hierarchy per controller; v2 has a single unified tree at
`/sys/fs/cgroup`. nen's subtree is `/sys/fs/cgroup/nen/<id>`, created in `SetupCgroup`:

    /sys/fs/cgroup/nen/cgroup.subtree_control   "+cpu +memory +pids"
    /sys/fs/cgroup/nen/<id>/memory.max           limit in bytes, or the literal "max"
    /sys/fs/cgroup/nen/<id>/cpu.max              "quota period" in microseconds
    /sys/fs/cgroup/nen/<id>/pids.max             fork-bomb ceiling
    /sys/fs/cgroup/nen/<id>/cgroup.procs         pids in the cgroup (thread-group granularity)

Rules that surprise people:

- Controllers are not inherited. A parent must enable them for children through
  `cgroup.subtree_control`, which is why `+cpu +memory +pids` is written once at the top.
- "No internal processes": a cgroup that has child cgroups may not contain processes while its
  controllers are in use. nen satisfies this because the child joins `nen/<id>/`, leaving `nen/`
  empty.
- `cgroup.procs` moves a whole thread group; `cgroup.threads` moves a single thread. Containers use
  procs.
- Limits are written by the parent *before* the child exists, then the child joins itself — one
  writer, one direction.

What `metrics.Reader` reads, and what each number means:

| file | meaning | trap |
|---|---|---|
| `cpu.stat` | cumulative CPU time in µs (`usage_usec`) | cumulative → deltas required; a 500 000 µs delta over 1 s wall = 0.5 core, and multi-threaded work can exceed 1.0 ("cores", never "percent") |
| `memory.current` | bytes charged to the cgroup | includes page cache, so a container can look full while RSS is small; the kernel reclaims cache before it OOMs anything |
| `memory.max` | the limit, or `max` | parse `"max"` as 0 = unlimited, or every ratio rule divides by nothing |
| `memory.events` | counters `low/high/max/oom/oom_kill` | `oom_kill` is the field that explains exit 137 |
| `pids.current` | processes + threads in the cgroup | a fork loop shows up here before it shows anywhere else |

`cpu.max` is a quota over a period: `"50000 100000"` allows 50 ms of CPU per 100 ms, i.e. half a
core. Hitting it means *throttling*, not slower instructions — which is precisely what the
`cpu_saturation` rule reports.

## 5. /proc and the metrics path

`/proc` is synthesised by the kernel per read, filtered by the reader's namespaces. Two
consequences the code relies on:

- The daemon reading `/proc/<pid>/net/dev` gets the *target process's* network namespace counters
  even though the daemon lives in the host netns. That is how network stats are scoped per
  container without `nsenter`.
- Inside the container, `/proc` after the remount lists only that namespace's pids — pid 1 is
  itself, not the VPS init.

`net/dev` format: two header lines containing `|`, then one line per interface with rx and tx byte
counters (fields 1 and 9). The parser skips headers and skips `lo`, because loopback traffic would
double-count everything the container does to itself.

Counters are monotonic since the interface came up, so they must never be differenced across a
container restart. The history keeps raw values and only CPU is delta'd.

## 6. Networking: what a netns gives you

`CLONE_NEWNET` creates an empty stack: a `lo` interface that exists but is **DOWN**, no addresses,
no routes, no ARP entries, no iptables rules. Nothing is shared with the host except the TCP/IP
code itself — this is not a separate network stack, it is a new set of tables.

    # inside the container's netns
    lo: <LOOPBACK>   mtu 65536   state DOWN        # exists, but off
    (no eth0, no default route, no resolver reachability)

`RunChild` raises it with a raw ioctl (`setLoopbackUp`):

    socket(AF_INET, SOCK_DGRAM)
    ioctl(SIOCGIFFLAGS,  ifreq{"lo"})   read flags
    flags |= IFF_UP
    ioctl(SIOCSIFFLAGS, ifreq{"lo"})    write flags back

`struct ifreq` is `char name[16]` followed by a union; `ifr_flags` sits at byte offset **16** on
both amd64 and arm64. That is the project's single `unsafe` block, and the reason it exists: the
standard library has no portable wrapper, and shelling out to `ip` would mean depending on a
binary inside the rootfs.

What this buys: `127.0.0.1` works, so anything binding to loopback functions, and the container
cannot reach the VPS or the internet. What it costs: no egress at all, no port publishing, and
`net/dev` sums to zero forever because `lo` is the only interface and it is excluded. The network
metrics are correct code measuring an empty world.

The pieces you would add for real connectivity:

| piece | what it does |
|---|---|
| veth pair | two virtual interfaces joined like a cable: one end in the host netns, one moved into the container's (`IFLA_NET_NS_PID`, or `ip link set X netns <pid>`). Traffic written to one end appears on the other |
| bridge | a virtual switch (`nen0`) hosting the host ends of all veths, so containers can talk to each other and to the host |
| NAT | `MASQUERADE` on the host uplink rewrites container source addresses outbound; conntrack reverses it on the way back |
| IPAM | address per container (`10.88.<n>.2/16`), gateway `10.88.0.1`, default route inside the netns |
| DNS | a resolv.conf only matters once there is a route — that is when the step-5 bind mount starts doing something |

Without those, `-p/--publish` is meaningless: there is no interface to publish on.

## 7. Processes, signals, exit codes

The workload is pid 1 of its namespace, exec'd directly — no shell wrapper, no init. Two effects:

- **Reaping.** Orphans re-parent to pid 1 and it must `wait()` for them, or they stay as zombies
  inside the namespace.
- **Signal semantics.** The kernel does not apply a signal's default action to a namespace's init
  unless that process installed a handler. `SIGKILL` and `SIGSTOP` are the exceptions.

The second one has a consequence worth testing on your own box:

    nen create -id t1 -rootfs /var/lib/nen/rootfs/alpine -- /bin/sleep 300
    nen start t1
    time nen stop t1        # how long did it take?
    nen ps                  # stopped + 143, or failed + 137?

If `/bin/sleep` (as pid 1) never handles `SIGTERM`, the polite signal is discarded, the 10 s grace
expires, `SIGKILL` lands, and you get exit 137 with status `failed` instead of `stopped`. Fixes,
in order of taste: signal `SIGKILL` deliberately for pid-1 workloads; write to `cgroup.kill` to
terminate everything in the cgroup at once; or ship a 30-line init that forwards signals and
reaps. Which is right depends on whether stop means "terminate now" or "ask, then escalate".

Exit codes are reconstructed, not given. `wait(2)` returns a status word; the shell convention is
`128 + N` for death by signal N. `os.Process.Wait().ExitCode()` returns `-1` for a signal death,
so `Manager.wait` reads `syscall.WaitStatus.Signaled()/Signal()` and computes `128 + N`. That is
what makes 143 (SIGTERM), 137 (SIGKILL/OOM) and 139 (SIGSEGV) real numbers for the rules and the
assistant. The daemon must also `Wait()` every child or it accumulates zombies: that goroutine is
a reaper, not just bookkeeping.

## 8. The isolation boundary: what is *not* isolated

This matters as much as what is:

| resource | isolated? | consequence |
|---|---|---|
| kernel | no | it is not a VM; a kernel bug is a container escape |
| uid / capabilities | no | root inside is root outside: no `CLONE_NEWUSER`, no capability whitelist |
| syscalls | no | no seccomp filter; every syscall the host allows is available |
| devices | partially | `/dev` is whatever the rootfs ships; no devtmpfs, no device cgroup |
| `/sys` | n/a | not mounted at all |
| pid 1 | yes | killing pid 1 terminates the namespace's processes |

Docker's defence-in-depth is user namespaces + capability dropping + seccomp + AppArmor/SELinux;
nen has none of those. The security story is therefore "namespace isolation, not a sandbox", and
what makes that defensible here is the approval boundary: the AI can only *propose* operations and
a human approves them, so the guard is on the automation side rather than the kernel side.

## 9. Concept → code map

    internal/runtime/linux.go
      SetupCgroup      cgroup v2 tree, subtree_control, memory/cpu/pids limits
      Launch           Cloneflags, re-exec, log fd inheritance
      RunChild         cgroup join → hostname → rprivate → overlay → resolv.conf →
                       pivot_root → proc → loopback → exec
      setLoopbackUp    SIOCGIFFLAGS / SIOCSIFFLAGS on lo
      Doctor           euid, Statfs magic 0x63677270 (cgroup2fs), /proc/self/ns/pid, rootfs

    internal/metrics/metrics.go
      Reader.Read      cpu.stat, memory.current/max/events (oom_kill), pids.current,
                       /proc/<pid>/net/dev
      Sampler          cumulative counters → CPU deltas, bounded ring

    internal/container/manager.go
      wait             WaitStatus → 128+signal, terminal status classification
      Reconcile        /proc/<pid> gone → mark failed (pid-table reality after a daemon restart)

One-line summary: namespaces partition *visibility*, cgroups partition *resources*, overlayfs
partitions *the filesystem*, and `pivot_root` removes the old root so the partition is real — four
independent mechanisms that together look like a container.
