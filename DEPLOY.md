# Deploying nen

A runbook for getting `nen` onto a Linux VPS and keeping it there.

Placeholders used throughout:

    VPS=root@your-vps          # host you can ssh into
    ARCH=amd64                 # amd64 for x86_64 VPS, arm64 for aarch64/Ampere/Oracle A1

---

## 0. Prerequisites

On the VPS:

    systemd-detect-virt                  # kvm  (openvz/lxc = shared kernel, nen cannot work)
    stat -fc %T /sys/fs/cgroup           # cgroup2fs
    grep -c overlay /proc/filesystems    # 1
    uname -m                             # x86_64 -> ARCH=amd64
    sudo -v && echo "sudo ok"

Stop if `systemd-detect-virt` says `openvz` or `lxc`: those are containers themselves and nested
namespaces/overlayfs are usually blocked.

On the Mac: Go 1.27.1 (`go version`). That is the only reason to build locally — the VPS does
not need Go at all, because the binary is static.

---

## 1. Build the Linux binary (on the Mac)

`make build` is gated to Linux on purpose, so cross-compile by hand:

    cd /Users/macbook/Desktop/code/nen
    GOOS=linux GOARCH=amd64 go build -trimpath -o bin/nen-linux-amd64 ./cmd/nen
    GOOS=linux GOARCH=arm64 go build -trimpath -o bin/nen-linux-arm64 ./cmd/nen
    file bin/nen-linux-amd64
    # ELF 64-bit LSB executable, x86-64, ... statically linked

Confirm nothing Linux-only leaked into a portable package while you are here:

    GOOS=linux go vet ./...
    go test ./internal/...
    GOOS=darwin go build ./... 2>&1 | grep -o 'undefined: runtime\.[A-Za-z]*' | sort -u
    # undefined: runtime.Doctor / Launch / RemoveCgroup / RunChild   ← expected, darwin is unsupported

---

## 2. Package it

    COPYFILE_DISABLE=1 tar --no-xattrs -czf /tmp/nen-dist.tgz \
      bin/nen-linux-amd64 bin/nen-linux-arm64 scripts README.md
    shasum -a 256 /tmp/nen-dist.tgz

`COPYFILE_DISABLE=1` and `--no-xattrs` matter: without them macOS `bsdtar` writes
`LIBARCHIVE.xattr.com.apple.provenance` headers that GNU tar on the VPS reports as
"Ignoring unknown extended header keyword" (harmless, but noisy).

---

## 3. Transfer

### Route A — tarball over scp (no Go on the VPS; recommended)

    scp /tmp/nen-dist.tgz $VPS:/tmp/
    ssh $VPS 'sha256sum /tmp/nen-dist.tgz'      # must equal the Mac's shasum

### Route B — git push, clone on the VPS (needs Go 1.27 on the VPS)

    # Mac
    git push origin main
    # VPS
    git clone https://github.com/himanshu07Rai/nen.git /opt/nen-src
    cd /opt/nen-src && make check && make build     # make check refuses off Linux by design

If the VPS has no Go, use Route A. `apt install golang-go` gives an older toolchain than
1.27; the official tarball from go.dev/dl into `/usr/local` is the supported route.

---

## 4. Install on the VPS

    cd /tmp && tar -xzf nen-dist.tgz
    install -m 0755 bin/nen-linux-amd64 /usr/local/bin/nen      # or -arm64
    ldd /usr/local/bin/nen                                      # "not a dynamic executable"
    nen ps
    # nen: cannot reach daemon at http://127.0.0.1:7070: ... connection refused
    # ^ success: the binary runs, there is no daemon yet

Root filesystem (once per host):

    mkdir -p /opt/nen && cp -r scripts /opt/nen/
    /opt/nen/scripts/fetch-rootfs.sh
    # fetching https://dl-cdn.alpinelinux.org/alpine/v3.20/releases/x86_64/alpine-minirootfs-3.20.10-x86_64.tar.gz
    # rootfs ready: /var/lib/nen/rootfs/alpine

Host check — must be four OK lines:

    sudo nen doctor
    # OK: running as root
    # OK: cgroup v2 unified hierarchy
    # OK: namespaces available
    # OK: rootfs present at /var/lib/nen/rootfs/alpine

---

## 5. Run it under systemd

Copy this as one block; `EOF` must stay at column 0 or the heredoc will not terminate.

```bash
sudo tee /etc/systemd/system/nen.service >/dev/null <<'EOF'
[Unit]
Description=nen container runtime
After=network.target

[Service]
ExecStart=/usr/local/bin/nen daemon
Restart=on-failure
RestartSec=2
# containers move themselves into /sys/fs/cgroup/nen/<id>; never signal them from systemd
KillMode=process
StandardOutput=journal
StandardError=journal
# optional: any OpenAI-compatible endpoint. Unset = rules-only assistant.
#Environment=NEN_LLM_BASE_URL=https://api.deepseek.com/v1
#Environment=NEN_LLM_MODEL=deepseek-chat
#Environment=NEN_LLM_API_KEY=***

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable --now nen
systemctl status nen --no-pager | head -5
journalctl -u nen -n 5 --no-pager
```

Expected last line:

    ... nen: listening on http://127.0.0.1:7070 (root=/var/lib/nen llm=false)

For a throwaway smoke test, `nohup nen daemon -no-llm >/var/log/nen.log 2>&1 &` is fine; it has
no restart policy, no boot start and no log rotation, so do not leave it that way.

---

## 6. Verify the deployment

    nen ps                                  # no containers
    nen create -id web-1 -rootfs /var/lib/nen/rootfs/alpine -mem 67108864 \
      -- /bin/sh -c 'echo up; sleep 600'
    nen start web-1
    # web-1 is running (pid 4821)
    sleep 3 && nen ps && nen logs web-1
    # web-1  running  4821  0  0
    # up

Proof that it is really containerised, not just a process:

    cat /sys/fs/cgroup/nen/web-1/memory.max      # 67108864
    cat /sys/fs/cgroup/nen/web-1/cgroup.procs    # 4821
    readlink /proc/4821/ns/pid /proc/1/ns/pid    # two different pid:[...] inodes
    curl -s localhost:7070/v1/containers/web-1/metrics | tail -c 300

And that the rules fire — an allocator against a 32 MiB ceiling:

    nen create -id oom-1 -rootfs /var/lib/nen/rootfs/alpine -mem 33554432 \
      -- /bin/sh -c "awk 'BEGIN{s=\"x\"; while(1) s = s s}'"
    nen start oom-1 && sleep 10
    nen ps                                       # failed, exit 137
    nen findings oom-1                           # [high] oom_kill ...
    nen ask -c oom-1 "why did oom-1 die?"

---

## 7. Day 2 operations

    systemctl restart nen            # daemon only; containers keep running (KillMode=process)
    journalctl -u nen -f             # live daemon log

    nen ps
    nen logs web-1 -n 50
    nen findings
    nen ask -c web-1 "is web-1 healthy?"
    nen actions                      # pending proposals
    nen approve <id>                 # the only way an AI-proposed operation runs
    nen reject <id>

State lives in `/var/lib/nen`:

    containers/<id>/state.json       lifecycle record
    containers/<id>/logs/container.log
    actions/*.json                   approval queue
    rootfs/alpine                    shared read-only lower layer

Wipe everything (stop the daemon first, no containers running):

    systemctl stop nen && rm -rf /var/lib/nen

The API listens on 127.0.0.1 only and has no authentication. Reach it from your laptop with a
tunnel — never bind `-addr 0.0.0.0`:

    ssh -L 7070:127.0.0.1:7070 $VPS      # then http://127.0.0.1:7070/

---

## 8. Upgrading

    # Mac
    GOOS=linux GOARCH=amd64 go build -trimpath -o bin/nen-linux-amd64 ./cmd/nen
    scp bin/nen-linux-amd64 $VPS:/tmp/nen-new
    # VPS
    install -m 0755 /tmp/nen-new /usr/local/bin/nen
    systemctl restart nen

Metrics history is in memory, so a restart empties it: `nen findings` starts from scratch and
any container that crashed before the restart loses its evidence. Recreate the container if you
need the finding again.

---

## 9. Troubleshooting

Every entry below is a failure that actually happened during this deployment, not a guess.

| Symptom | Cause | Fix |
|---|---|---|
| `tar: Ignoring unknown extended header keyword 'LIBARCHIVE.xattr.com.apple.provenance'` | macOS bsdtar writes Apple xattrs | cosmetic; rebuild the tarball with `COPYFILE_DISABLE=1 tar --no-xattrs` |
| `curl: (22) ... 404` during `fetch-rootfs.sh`, URL contains `/alpine/v3/releases` | old script truncated `3.20` to `3` | fixed; re-copy `scripts/fetch-rootfs.sh` (directory is `v3.20`) |
| `WARN: no rootfs at rootfs/alpine` (relative path) | `Doctor` ignored the default root | fixed; workaround `sudo NEN_ROOT=/var/lib/nen nen doctor` |
| `nen findings` says `no findings` for a container that exited 137 | collector stopped sampling at exit, so `memory.events` was never read | fixed (samples for 15 s after exit); after upgrading, recreate the container — history is in-memory |
| `connection refused` from every CLI command | daemon not running | `systemctl start nen`, check `journalctl -u nen -n 20` |
| `nen create` fails: `rootfs ... has no bin/sh` | wrong rootfs path | `ls /var/lib/nen/rootfs/alpine/bin/sh` |
| `start` returns an error, `nen ps` shows `failed` | child died before exec | `tail -20 /var/lib/nen/containers/<id>/logs/container.log`, then `dmesg \| tail` |
| `FAIL: /sys/fs/cgroup is not cgroup2` | hybrid or v1 hierarchy | boot with `systemd.unified_cgroup_hierarchy=1` |
| `join cgroup: ... no such file` | cgroup dir missing / controllers not delegated | check `cat /sys/fs/cgroup/nen/cgroup.subtree_control`, rerun `nen doctor` |
| container has no network | by design: fresh netns with only `lo` | expected; see README "what it will not do" |
| `pid:[…]: command not found` | pasted command output back into the shell | harmless |
