# Where files live — the Linux directories nen touches

A deployment teaches you the filesystem faster than any book, because every path is a decision
with consequences. This is the map of everything `nen` reads or writes, plus the conventions
behind those paths and the ones that surprise people.

---

## 1. The convention in one paragraph

Linux follows the FHS (Filesystem Hierarchy Standard). Two axes decide where a file goes:
**static vs variable** (does it change while the system runs?) and **shareable vs host-specific**
(could it be mounted read-only from a network?). That is why binaries live in `/usr`, mutable
state in `/var`, configuration in `/etc`, and scratch in `/tmp` and `/run`. Distros bend the
rules occasionally, but when you cannot decide where something belongs, the answer is almost
always `/var/lib/<thing>`.

---

## 2. Every path nen uses

| Path | What it is | Who writes it | In nen |
|---|---|---|---|
| `/usr/local/bin/nen` | locally installed executables | you, `install -m 0755` | the binary (~11 MB, static) |
| `/opt/nen/scripts` | add-on package tree | you | `fetch-rootfs.sh`, `demo.sh` |
| `/etc/systemd/system/nen.service` | unit file | you via `tee` | the daemon definition |
| `/var/lib/nen` | persistent program state | the daemon (root) | the whole data model |
| `/var/log/nen.log` | log file | `nohup … >` or systemd | only when not using journald |
| `/tmp` | scratch, cleared at boot | you | `nen-dist.tgz`, `alpine.tgz` |
| `/home/github` | your user's home | you | `~/.ssh/authorized_keys` for login |
| `/root` | root's home | root's shell | not the filesystem root — see §6 |
| `/proc/<pid>/ns/*` | namespace handles | kernel | `Doctor`, your isolation checks |
| `/proc/<pid>/net/dev` | per-netns interface counters | kernel | `metrics.Reader` |
| `/proc/self/exe` | the running binary | kernel | `SelfPath`, the re-exec target |
| `/sys/fs/cgroup/nen/<id>` | cgroup v2 subtree | the daemon | limits + live counters |
| `/etc/resolv.conf` | host DNS config | host | bind-mounted into the container |
| `/dev` (in the container) | device nodes | `mknod` in `RunChild` | currently empty — see §4 |

Note what is *not* here: no `/usr/lib` (static binary, no shared objects), no `/etc/nen` (all
configuration is flags and `NEN_*` env vars), no database, no socket file.

---

## 3. `/var/lib/nen` in detail

    /var/lib/nen/
    ├── rootfs/
    │   └── alpine/                    7.7 MB extracted, 87 files, ~3.3 MB as a tarball
    │       ├── bin/  etc/  lib/  usr/ …
    │       └── dev/                   empty in the image; nodes must be created
    ├── containers/
    │   └── web-1/
    │       ├── state.json             the lifecycle record, written atomically
    │       ├── state.json.tmp         never survives a write, by construction
    │       ├── child.json             handoff to the container init (0600)
    │       ├── logs/container.log     the child's stdout+stderr, appended by the kernel
    │       ├── upper/                 everything the container writes
    │       ├── work/                  overlayfs scratch, must share upper's filesystem
    │       └── merged/                the mount point; only populated while the overlay lives
    └── actions/
        └── act-6d5ddd62d449.json      one file per proposal, status transitions in place

Sizes and lifetimes differ per subdirectory in ways worth knowing:

| Directory | Grows with | Survives reboot | Deleted by |
|---|---|---|---|
| `rootfs/alpine` | never after the first fetch | yes | `rm -rf` (re-fetch with the script) |
| `containers/<id>/upper` | whatever the container writes | yes | `nen rm <id>` |
| `containers/<id>/logs` | stdout volume | yes | `nen rm <id>` |
| `containers/<id>/state.json` | a few hundred bytes | yes | `nen rm <id>` |
| `actions/*.json` | one per proposal, forever | yes | manual, nothing rotates them |
| `/sys/fs/cgroup/nen/<id>` | counters only | **no** (kernel state) | `nen rm`, or reboot |

Two consequences: the approval queue is the one unbounded file collection in the tree (add
`find /var/lib/nen/actions -mtime +30 -delete` to a cron if it matters), and `merged/` looks
empty or missing when no container is running — it is a mount point, not storage.

---

## 4. Inside the container, the tree is not this tree

After `pivot_root` the container sees only its overlay: `lower` (the alpine image) plus `upper`
(its own writes). So `/var/lib/nen`, `/home/github`, `/usr/local/bin/nen` do not exist inside.
What it gets instead:

| Path inside | State | Why |
|---|---|---|
| `/bin`, `/usr`, `/lib` | from the image | busybox, static, ~7.7 MB total |
| `/proc` | fresh mount | scoped to the container's pid namespace |
| `/dev` | empty unless created | the image ships an empty `dev/`; no `/dev/null` yet |
| `/dev/shm` | missing unless mounted | breaks postgres, chromium, anything using shared memory |
| `/sys` | absent | we mount neither sysfs nor cgroupfs |
| `/etc/resolv.conf` | bind-mounted, only if the file exists | alpine ships none, so the mount is skipped today |
| `/etc/hosts`, `/etc/hostname` | from the image | not rewritten by nen |

This is the difference between "the image's files" and "a machine's files": most images assume the
runtime provides `/dev`, `/dev/shm`, `/etc/hosts` and `/etc/resolv.conf`. Docker mknods and binds
them; nen currently does not, which is exactly why generic images fail where alpine `sh` works.

---

## 5. Virtual filesystems: the ones that are not on disk

| Path | Real? | Notes |
|---|---|---|
| `/proc` | no | kernel-synthesised per read, filtered by the reader's namespaces. `du` reports 0 |
| `/sys` | no | device and driver model; `/sys/fs/cgroup` is the cgroup2 mount (magic `0x63677270`) |
| `/dev` | mostly no | devtmpfs on the host; container nodes are `mknod`'d character devices (1:3 null, 1:8 random, 1:9 urandom, 5:0 tty) |
| `/run` | tmpfs | since-boot state: pid files, sockets. `/var/run` is a symlink to it |
| `/dev/shm` | tmpfs | POSIX shared memory; default half of RAM on the host |

Practical rule: never `du -sh` these and conclude anything. `/sys/fs/cgroup/nen` showing 0 bytes
while a container has a 64 MiB limit is correct — limits are kernel objects, not files.

---

## 6. Permissions, and the two traps

    /tmp                 1777   sticky: only the owner may delete their own file
    /var/lib/nen         0755   root-owned; the daemon is the only writer
    .../state.json       0644   inside a root-owned directory
    .../child.json       0600   holds the container's env and command
    /usr/local/bin/nen   0755

**Trap 1 — a root daemon writing into a user-owned directory.** If you set `-root
/home/deploy/nen`, a non-root user can swap `state.json` for a symlink to `/etc/shadow`, and the
root daemon will follow it while saving. That is why `/var/lib/nen` must stay root-owned even when
you administer the box as a normal user.

**Trap 2 — predictable filenames in `/tmp`.** `/tmp` is world-writable, so `> /tmp/nen.tar` as
root is a symlink-attack target. The scripts use `mktemp` for exactly this reason; keep it that
way when you add new ones.

Also worth knowing: `/bin`, `/sbin`, `/lib` are symlinks into `/usr` on usr-merged distros
(Ubuntu 24.04), so `/bin/sh` and `/usr/bin/sh` are the same inode. Alpine does not merge them,
which is why a hardcoded `/bin/sh` works in both but `/usr/bin/sh` may not exist in some images.

---

## 7. Naming confusions that cause real mistakes

| Looks similar | Difference |
|---|---|
| `/` vs `/root` | `/` is the filesystem root; `/root` is root's **home directory** (`su -` lands there) |
| `/tmp` vs `/var/tmp` | `/tmp` is cleared at boot (often tmpfs); `/var/tmp` survives reboots and is cleaned rarely |
| `/opt` vs `/usr/local` | `/opt/<package>` = self-contained add-ons; `/usr/local/{bin,lib,…}` = locally built files merged into the standard layout. Convention, not enforcement |
| `/run` vs `/var/run` | same thing; `/var/run` is a symlink to `/run` since systemd |
| `/dev/shm` vs `/tmp` | `/dev/shm` is memory-only and size-limited; `/tmp` is disk-backed and unbounded by default |
| `/usr/lib` vs `/lib` | same on usr-merged systems |
| `du` of `/proc` = 0 | it is not storage; do not "clean" it |

---

## 8. What is safe to delete, and what is not

| Delete freely | With care | Never |
|---|---|---|
| `/tmp/nen-dist.tgz`, `/tmp/alpine.tgz` | `/var/lib/nen/containers/<id>` — only via `nen rm`, or the cgroup is orphaned | `/proc`, `/sys`, `/dev` |
| old tarballs in `/tmp` | `/var/lib/nen/actions/*.json` — history of approvals | `/etc/systemd/system/nen.service` while the unit is enabled |
| | `/var/lib/nen/rootfs/alpine` — re-fetch with the script | `/var/lib/nen` while containers run |

Removing a container's directory by hand leaves its cgroup behind until reboot, and a
`state.json` deleted underneath a running daemon makes the daemon's next `Save` recreate it from
memory — use `nen rm`.

---

## 9. Commands worth memorising for this project

    df -h /var                          # is the root filesystem where the state lives?
    du -sh /var/lib/nen                 # total state
    du -sh /var/lib/nen/containers/*    # per-container, upper grows fastest
    du -sh /var/lib/nen/rootfs/alpine   # 7.7M — one shared copy, no matter how many containers
    find /var/lib/nen/containers -name state.json | wc -l   # how many containers exist
    ls /sys/fs/cgroup/nen               # what the kernel thinks exists
    findmnt -T /var/lib/nen             # which filesystem backs the state dir
    lsof +D /var/lib/nen 2>/dev/null    # who has files open there

And the two that answer "why is the disk full" fastest:

    du -xh / --max-depth=1 | sort -h | tail -10
    journalctl --disk-usage

---

Summary in one line: `/usr` is the program, `/etc` is its configuration, `/var/lib/nen` is its
memory, `/proc` and `/sys` are the kernel's own filesystem, `/tmp` is scratch that may vanish,
and `/dev` is a set of doors the runtime is supposed to build for you — which is the one nen
currently leaves shut.
