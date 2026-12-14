# nen

A lightweight Linux container runtime in Go with an AI infrastructure assistant.

## What it actually does

- Runs a Linux container from scratch: `clone` with UTS/PID/mount/IPC/net namespaces,
  cgroup v2 limits (`memory.max`, `cpu.max`, `pids.max`), overlayfs root with
  `pivot_root`, `/proc` mounted, loopback raised.
- Samples `cpu.stat`, `memory.current/max/events`, `pids.current` and `net/dev` once per
  second into a bounded history.
- Detects anomalies with deterministic rules: `cpu_saturation`, `mem_pressure`, `oom_kill`,
  `crash_loop`, `pid_spike`.
- Explains exit codes (137/139/143/127/...) and answers questions about containers.
- The assistant may propose operations (`start`, `stop`, `restart`, `remove`, `tail_logs`)
  but **never executes them**: they land in an approval queue and need `nen approve <id>`.

## Requirements

Linux only. There is no darwin build and no compatibility shim — `GOOS=darwin go build ./...`
fails with `undefined: runtime.Launch` and friends, by design. You also need root, cgroup v2
unified hierarchy, and overlayfs. `nen doctor` prints a pass/fail list.

## Quick start

    make check                 # fmt, vet, tests, compile (refuses to run off linux)
    make build
    sudo ./scripts/fetch-rootfs.sh
    sudo ./bin/nen daemon &
    ./bin/nen create -id web-1 -rootfs /var/lib/nen/rootfs/alpine -mem 67108864 -- /bin/sh -c 'sleep 600'
    ./bin/nen start web-1
    ./bin/nen ps
    ./bin/nen findings web-1
    ./bin/nen ask -c web-1 "is web-1 healthy?"

Then open `http://127.0.0.1:7070/` for the same data plus approve/reject buttons.

Deploying to a VPS — build, transfer, systemd, upgrade, troubleshooting: **[DEPLOY.md](DEPLOY.md)**.
How the kernel primitives work — namespaces, cgroups, overlayfs, `pivot_root`, netns:
**[KERNEL.md](KERNEL.md)**.
Where every file lives — `/usr/local`, `/var/lib/nen`, `/proc`, `/sys`, `/dev`, `/tmp`:
**[FILESYSTEM.md](FILESYSTEM.md)**.

## Operating model

The daemon owns state under `$NEN_ROOT` and listens on loopback. The CLI is a thin HTTP client.
An approved proposal is the only way an operation requested by the assistant ever runs:

    $ ./bin/nen ask -c web-1 "why is it unhealthy?"
    [llm]
    web-1 is throttled on CPU and near its memory ceiling...
    proposed operations (pending approval):
      restart web-1 - recover from the OOM loop

    $ ./bin/nen actions
    act-6d5ddd62d449  restart  web-1  pending  recover from the OOM loop

    $ ./bin/nen approve act-6d5ddd62d449
    restart web-1 -> done

## Environment

| var | default | meaning |
|---|---|---|
| `NEN_ROOT` | `/var/lib/nen` | state, logs, rootfs, approval queue |
| `NEN_ADDR` | `http://127.0.0.1:7070` | daemon address used by the CLI |
| `NEN_LLM_BASE_URL` | `http://127.0.0.1:1234/v1` | any OpenAI-compatible endpoint |
| `NEN_LLM_MODEL` | `local-model` | model name at that endpoint |
| `NEN_LLM_API_KEY` | empty | bearer token if required |

With no reachable LLM the assistant answers from the rule engine and says so
(`"source":"rules"`). Start the daemon with `-no-llm` to skip the client entirely.

## Design

One binary, two roles: the daemon owns state and the control plane, the CLI is a thin HTTP
client. The only code that touches container primitives is `internal/runtime/linux.go`;
everything else is ordinary Go behind a `container.LaunchFunc` seam, which is what makes the
manager, the rules and the API testable without root.

    cmd/nen            dispatch, daemon, client, embedded UI
    internal/container Spec/State/Store + lifecycle manager
    internal/runtime   namespaces, cgroup v2, overlayfs, pivot_root (linux only)
    internal/metrics   cgroup v2 parsers, ring-buffer sampler, collector loop
    internal/anomaly   deterministic findings
    internal/actions   proposal allowlist + approval queue
    internal/ai        exit-code table, chat client, assistant with rule fallback
    internal/httpapi   control plane routes

## Security model

The API binds to loopback only. The assistant is read-only: proposals are validated against a
fixed op allowlist, a real container id, and require a reason, then parked until a human
approves. There is no image pull, no registry credential, and no container networking beyond
loopback inside a fresh network namespace.
