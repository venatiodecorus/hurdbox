# Hurdbox Go host core, daemon, and TUI spec (Phase F)

Status: implemented on branch `host-core-go`. The Go binary replaces the Bash
CLI/lifecycle scripts and Python `credproxy.py`/`policy.sh`; those legacy files
and test harnesses are removed. Host-side Linux only.

## Implementation progress (2026-12-31)

**Completed — foundations slice 1:**

- Go module/package layout (`cmd/hurdbox`, `internal/{api,atomicfile,client,
  config,daemon,events,proxy,state}`). `make build` produces `bin/hurdbox`;
  `bin/hurdbox` remains the legacy CLI until the backend gates are rewritten.
- TOML config loading/validation/normalization, workspace presets, policy
  bundles/overrides/matching, revision-checked updates, and a separate 0600
  `secrets.toml` store. Legacy prototype config files are ignored.
- Go credential-proxy library: CONNECT tunnels, absolute/origin-form routing,
  auth stripping/injection, text-response secret redaction, and audit logs.
  Unit tests cover these paths, including a raw CONNECT tunnel.
- Versioned cell metadata with atomic persistence, state loading, name
  validation, legacy Bash-cell reporting without adoption, dynamic port
  reservations, and a replayable event ring with gap notification.
- Per-scratch daemon with runtime/startup locks, same-user `SO_PEERCRED` socket
  checks, detached client auto-start, clean/forced stop, status/cells/config/
  secrets/events API, and SSE replay. Cell `POST`/`DELETE` deliberately return
  `501 not_implemented` until a backend exists.
- CLI skeleton: `daemon status|stop|logs`, `config show|policy|secret`,
  `sandbox list|status`, hidden `_daemon`/`_relay`, and an explicit TUI
  placeholder. Bare TTY invocation reaches the same placeholder.
- Tests: `go test ./...` and `make test-core-cli` pass. The latter exercises a
  real binary, detached auto-start, config/secret edits, secret file mode,
  clean stop, and a second auto-start with persisted config.

**Still open in milestone 1:** fake VM/guest driver abstractions for lifecycle unit
tests and full daemon crash cleanup of active streams. No legacy Bash cell is
adopted.

**Verified after the initial slice:**

- Exec/attach framing, PTY and non-PTY streaming, client disconnect handling,
  detached process references, and a hot-reloading standalone `_proxy`.
- Real subhurd gate (`tests/test-go-subhurd.sh`): up, remote exit 37,
  stdout/stderr separation, host workspace write-back, PTY enter, forced daemon
  restart adopting the same VM/proxy/9p PIDs, and clean down. Passed.
- Real Podman gate (`tests/test-go-podman.sh`): same-path workspace containing
  spaces, tmpfs `/tmp`, immediate write-back, PTY enter, and clean down. Passed.
- Fixture agent gate (`tests/test-go-agent.sh`): TOML manifest staging,
  prelude/env/masks, proxy credential injection/redaction, exit 37, and killing
  the CLI then reattaching to the still-running agent before automatic cell
  teardown. Passed.
- TUI model tests and real PTY smoke test (`tests/test-go-tui.sh`): cells,
  agents, runs, policy/secrets/preferences views, create forms, SSE wiring, and
  clean tab/quit behavior. Passed.
- Health probes and per-cell log list/read/follow APIs are implemented. **Phase F
  is complete:** final post-cutover verification passed for both backends —
  restricted egress, cell up/run/enter/status/down, daemon restart adoption,
  crash, wedge (39 s), real Pi and Crush, fixture detach/reattach, Podman
  capacity, fast unit/race/vet checks, real-binary auto-start/restart, and the
  Bubble Tea PTY smoke test. The CLI is now `bin/hurdbox`; legacy lifecycle,
  proxy, config, and old integration harness files are removed.

Post-completion regression: linked-worktree TUI creation initially resolved
hurdkit under `.worktrees/`. Sibling discovery now follows the worktree `.git`
pointer while keeping assets in the current worktree; `test-go-tui-create`
exercises the original no-`HURDBOX_ROOT` TUI create/down flow. Form submission
also mutated a value copy and left the create screen open; submission now closes
the form immediately and shows a busy state, with a stub-API regression test.

Follow-up TUI behavior: fixed a down-arrow panic caused by a value-receiver
selection clamp. TUI-created cells stage an agent (Pi by default, configurable in
the create form); Enter on a ready cell launches that cell's agent or attaches to
its active run, while `s` opens a raw shell. Existing-cell runs do not tear down
the cell, enforce one active run, and can be relaunched; `test-go-cell-agent`
covers the daemon/VM path on both backends.

Additional fixes and regressions covered after those gates:

- Noninteractive agent stdin EOF is latched until pipe creation, PTY is used only
  for interactive runs, and cell teardown completes before run attach streams
  report exit. Real subhurd Pi and Crush pass the provider/edit/isolation gate.
- Independent daemon port-bind races now retry with newly allocated ports for
  both 9p and QEMU SSH instead of failing a concurrent cell startup.
- Attach replay uses ordered in-memory history (no duplicate live/replayed
  chunks), stdin writes no longer hold the run lock, and pipe sessions drain
  output before reaping the process. Unit tests cover early EOF, output drain,
  and duplicate-free history.
- Hurd Node PTY teardown abort is documented and filed as
  [node-hurd#3](https://github.com/venatiodecorus/node-hurd/issues/3); see
  `docs/host-core-issues.md`.

Fixed during bring-up: missing cell ID and zero creation timestamp from value
copying, an SSH ProxyCommand missing the leading `ssh`, a startup lock shared
with the daemon, and a 20-second detach-test timeout that was shorter than a
fresh VM boot. These fixes are covered by the unit or real-VM gates above.

## 1. Scope and resolved decisions

- **One Go binary** (`bin/hurdbox`) provides CLI, daemon, credential proxy/policy,
  relay helper, and a Bubble Tea TUI. Go owns lifecycle and state; the only
  external helper processes are `../hurdkit/scripts/hurd_vm.sh` (QEMU boot),
  sibling build scripts (`../podman/hack/hurd-build.sh`,
  `../gvisor/sync-go-export-hurd.sh`), `docker` for the agent image, host
  `ssh`/`scp`, `git`/`make`/`tar` for subhurd payload staging, and
  `../hurdkit/toolchain/9p-server.py`. OpenBSD `nc` and Python credproxy are
  removed; relays are a hidden self subcommand.
- **Daemon:** per-`$SCRATCH` daemon auto-started by CLI/TUI; `hurdbox daemon
  [status|stop [--force]|logs]` manages it; foreground `hurdbox daemon`
  (`_daemon` internal detached mode). It owns everything: cells, VMs,
  9p/proxy/relays, agent runs, health probes, events, logs, config/policy/secret
  mutations. Stays running until explicitly stopped.
- **Both backends first-class from the start:** subhurd and Podman share one
  cell/VM/service core with a backend interface.
- **Concurrency:** multiple cells/VMs, multiple clients, and multiple concurrent
  `run`/`enter` sessions per cell; agent runs have one interactive attach owner
  (others may view logs/output), and multiple agent runs may coexist.
- **Client disconnect:** daemon owns agent runs (they continue, log output, and
  can be reattached; the ephemeral cell is torn down when the agent exits).
  `run`/`enter` sessions close with the client; the cell stays up.
- **Daemon restart/crash:** live cells, VMs, 9p/proxy services are adopted and
  reconciled; active run/enter/agent streams are interrupted. An ephemeral
  agent cell from an interrupted run stays listed for inspection/down.
- **Config:** TOML `config.toml` + separate 0600 `secrets.toml`; no migration
  of prototype files (old files are ignored). Policy/secrets live under
  `$HURDBOX_CONFIG` (default `~/.config/hurdbox`), owned/mutated via daemon.
- **State:** versioned JSON schema under `$SCRATCH`, dynamically allocated host
  ports, daemon-generated VM instance names. Old Bash-layout cells are not
  adopted; report them as legacy/needs cleanup.
- **TUI:** all v1 capabilities: cell list/status/down, create/up form
  (workspace/recent picker, mountpoint, backend, policy, resources), enter
  (suspend TUI + hand over PTY), launch agents + stream output, logs/events
  viewer, policy/secrets editor, recent workspaces. Bare `hurdbox` in a TTY
  opens the TUI; non-TTY prints help.
- **Testing:** fake VM/guest/proxy driver for fast unit tests; all existing
  integration gates rewritten as black-box tests against the new binary/daemon
  (subhurd + Podman, including capacity), plus new concurrency/restart/
  disconnect/streaming tests.
- **Dependencies:** Bubble Tea/Lipgloss/Bubbles, a TOML library, PTY/term
  helper; stdlib for HTTP/JSON/SSE/process/Unix sockets; no gRPC/cobra.
- **Paths/install:** binary built in the checkout (`bin/hurdbox`); sibling repos
  resolved relative to repo root, overridable by env/flags; an installed or
  moved binary requires `HURDBOX_ROOT` or explicit sibling env vars. Images/keys
  still come from `HURDKIT`.
- **Env vars:** user-facing defaults kept: `SCRATCH`, `HURDBOX_CONFIG`
  (`HURDBOX_PROXY_CONFIG` accepted as alias), `HURDBOX_PROXY_POLICY`,
  `HURDBOX_PROXY_POLICY_FILE`, `HURDBOX_PROXY_UPSTREAM_SCHEME`,
  `HURDBOX_CELL`, `CPU_NUM`, `RAM_MB`, `BASE_IMG`, `HURDBOX_MASK_FILE`,
  `HURDBOX_PODMAN_*`, `HURDBOX_AGENTS_DIR`, sibling repo paths, and agent path
  overrides. Dropped: `VM_NAME`, `HURDBOX_PRE_CELL_HOOK`, `HURDBOX_STAGE_DIR`.
  CLI flags > per-request/env overrides > `config.toml` defaults.
- **CLI:** break freely, but keep familiar groups: bare `hurdbox`/`hurdbox tui`;
  `hurdbox sandbox up|down|run|enter|status|list`;
  `hurdbox agent run|list|runs|attach` (+ direct `hurdbox <agent>` shortcut);
  `hurdbox config show|policy|secret`; `hurdbox daemon`. Query commands
  support `--json`. Policy prompts interactively on a TTY; non-interactive new
  workspaces require `--policy`/env preset; prompt default is
  `default-allowlist`.

## 2. Process model and filesystem layout

```
$SCRATCH/                                  (default /tmp/opencode/hurdbox)
  daemon.sock  daemon.pid  daemon.lock  daemon.log
  state/
    cells/<cell-id>/
      meta.json                            versioned cell/VM/service state
      logs/{vm,9p,proxy,boot,deploy,agent,container}.log
    vms/<vm-instance>/                     hurd_vm.sh files (vm.pid, vm.port,
                                           vm.meta, vm.snapshot.qcow2,
                                           vm.aux.qcow2, vm-monitor.sock,
                                           vm-serial.log)
    relays/<cell-id>/{9p,proxy}            generated guestfwd runner shims
```

- Daemon identity is the resolved `$SCRATCH` path. Client env that affects daemon
  configuration (`HURDBOX_CONFIG`, sibling paths, agents dir) is captured at
  daemon start; if a client resolves a different config dir/agents dir for the
  same running daemon, it errors and tells the user to stop/restart the daemon.
  Tests isolate by setting a fresh `SCRATCH` (and config/agents paths).
- Directory/file modes: SCRATCH state dirs `0700`; socket `0600` in a `0700`
  directory; every connection verified via `SO_PEERCRED` (uid == daemon euid);
  config dir `0700`; `secrets.toml` `0600` (refuse otherwise).
- **Auto-start:** client probes `GET /v1/status`; if absent/stale acquires
  `daemon.lock`, removes stale socket/pid, spawns itself detached (`setsid`,
  stdio to `daemon.log`), waits for socket + status. Version/API mismatch with
  a live daemon returns a clear error (`hurdbox daemon stop`), never silently
  kills a daemon with cells.
- **Daemon stop:** `daemon stop` refuses if cells or active sessions/runs exist;
  `--force` stops the daemon, leaving cells/VMs/services alive for the next
  daemon to adopt and interrupting active streams.
- **Supervision:** detached services (per-cell proxy child, 9p server,
  QEMU launched by `hurd_vm.sh`) log to files, record pid + `/proc/<pid>/stat`
  start time, and survive daemon crash. On startup, adopt/verify live pids,
  ports, listeners and VM state; adopt ready cells; restart missing per-cell
  proxy on its recorded port if needed; mark unrecoverable cells `degraded`
  with `last_error`; reconcile stale `starting`/`stopping` operations; remove
  only state whose verified processes/VM are gone. Never adopt old Bash
  `overlay-sandboxes/` cells; detect and report them as legacy.
- **VM/guest helpers:** `hurd_vm.sh` is invoked with explicit env
  (`NAME`, `SSH_PORT`, `SSH_HOST`, `BASE_IMG`, `RAM_MB`, `CPU_NUM`, `MODE`,
  `TMPIMG`, `PIDFILE`, `SERIAL_LOG`, `MONITOR`, `DAEMONIZE=1`, `WAIT_SSH`,
  `AUX_IMG`, `AUX_DISK_SIZE_GB`, `AUX_REUSE=0`, `HOSTFWDS=`, `QEMU_EXTRA` with
  `restrict=on`, `ipv6=off`, and `guestfwd` entries). SSH/SCP remain host
  binaries with the existing key/options/keepalive settings; subhurd code
  sessions use SSH `ProxyCommand` through the VM forward, Podman sessions use
  the VM SSH port. Relay shims exec `hurdbox _relay 127.0.0.1 <port>`
  (TCP bidirectionally until close); generated paths must contain no
  whitespace/unsafe QEMU characters.

## 3. State model

`meta.json` (`schema = 1`) fields:

- identity: `id`, `name` (`kind` = `manual` | `agent`; manual names validated and
  reserved prefix `agent-`; ephemeral IDs `agent-<manifest>-<rand>`),
  `created_at`, `backend`, `workspace` (canonical absolute), `mountpoint`.
- policy snapshot: effective preset, optional override policy-file path, config
  revision at creation, upstream scheme; secrets never stored here.
- lifecycle: `state` (`starting|ready|degraded|stopping|failed`), `health`
  (`unknown|healthy|unhealthy`), `last_error`, `warnings`.
- resources: `cpu_num`, `ram_mb`, `aux_disk_gb`, `base_img`, masks.
- services: VM (`instance`, `pid`, `start_time`, `ssh_port`, `base_img`,
  `mode`, `owns_vm`), 9p (`pid`, `start_time`, `host_port`), proxy (`pid`,
  `start_time`, `host_port`), relays dir, backend runtime (subhurd
  `splice_port`; container id/image ref for Podman), session/run counters.
- All writes atomic (`tmp` + fsync + rename); daemon serializes cell state
  changes with global lifecycle lock + per-cell operation mutex. Ports are
  allocated from configured ranges (defaults SSH 3800–4199, 9p 5700–6099)
  via bind-probe + reservation in daemon state; proxy binds `127.0.0.1:0` or an
  allocated port and records it; collisions fail cleanly before VM boot.
- Cell up/down API calls are synchronous for CLI/TUI UX, but the daemon continues
  an in-flight operation if the requesting client disconnects. Events report
  progress; all callers can reconnect and query state.

## 4. Configuration, policy, secrets, proxy

`$HURDBOX_CONFIG/config.toml` (new format; prototype files ignored):

```toml
version = 1

[defaults]
backend = "subhurd"
mountpoint = "/workspace"
cpu_num = 2
ram_mb = 4096
aux_disk_gb = 0
health_interval_ms = 5000
proxy_upstream_scheme = "https"
podman_min_free_mb = 256
podman_warn_free_mb = 512

[policy]
allow = ["api.example.com", "*.internal"]
deny = []
bundles = ["package-managers"]          # opt-in named bundles
# default = "deny"                      # optional override of preset default

[workspaces."/abs/canonical/workspace"]
preset = "deny-all"                     # allow-all|default-allowlist|deny-all

[ui]
recent_workspaces = ["/abs/canonical/workspace"]
```

- Policy evaluation preserves existing rules: named bundles
  (`default-ai-services`, `package-managers`, `code-hosts`), presets
  (`allow-all`, `default-allowlist`, `deny-all`), deny > allow > preset default,
  wildcard/domain suffix matching. TUI/CLI edit presets per workspace, global
  allow/deny, bundles, optional default override. Workspace paths are canonical
  (symlinks resolved) and config paths must stay outside the shared workspace
  (same validation as today). Per-cell overrides accept the existing line-based
  policy file syntax (`allow|deny|bundle|default`) via `--policy-file` /
  `HURDBOX_PROXY_POLICY_FILE`, outside the workspace.
- `$HURDBOX_CONFIG/secrets.toml` (0600, `version = 1`, `[secrets]` host ->
  value). Daemon is the only writer (atomic); API lists hosts only, set/delete
  take values but never return/log them; proxy redacts values from responses;
  audit log records request verdicts/status/cred=yes|no only.
- **Go credential proxy** is a hidden detached child per cell
  (`hurdbox _proxy --listen 127.0.0.1:<port> ... --log <cell>/logs/proxy.log`),
  so cells survive daemon restart and the port in QEMU guestfwd stays valid.
  Preserve current behavior: CONNECT tunnels, absolute-form and origin-form
  `/HOST/rest` routing, strip client auth headers, inject
  `Authorization: Bearer <secret>` for secret-bearing hosts, buffer and scrub
  responses, audit lines. Hot-reload config/secrets atomically on revision/mtime
  change so policy/secret edits apply to running cells. Cells always have the
  proxy enabled (manual `sandbox` cells too); dummy keys and `*_BASE_URL` /
  `HURDBOX_PROXY_URL=http://10.0.2.2:<port>` are exported in the cell.
- CLI `hurdbox config show` and `config policy ...`, `config secret ...`
  route through the daemon API; `--json` supported. First-run workspace policy
  prompt has choices 1/2/3 (default 2); non-interactive without preset/flag
  errors with guidance.

## 5. Daemon API (HTTP/JSON + SSE over Unix socket)

Base `http://unix:$SCRATCH/daemon.sock`, prefix `/v1`. JSON errors
`{"error":{"code","message"}}`, failures use non-2xx status. Status includes
binary/API version, daemon pid, config dir/revision, cell counts.

- `GET /v1/status`
- `GET /v1/events` — SSE event stream; monotonically increasing event IDs, SSE
  `id:` and `Last-Event-ID`/`since` replay from a bounded ring (default 4096);
  when the requested point is older than the ring send `resync` then live
  events. Event types include `cell.created`, `cell.state`, `cell.health`,
  `cell.service`, `cell.session.started|ended`, `run.started|output|exited|
  interrupted`, `config.changed`, `daemon.warning`.
- Cells:
  - `GET /v1/cells` (summary list; `GET /v1/cells/{id}` detail with services,
    ports, health, policy, warnings; `--json` CLI mirrors this)
  - `POST /v1/cells` (create + up; body: name/workspace/mountpoint/backend/
    policy/preset/policy_file/resources/masks; blocks until ready or failed;
    continues if client disconnects)
  - `DELETE /v1/cells/{id}` (down; blocks until cleanup complete or failure;
    continues if client disconnects)
  - `POST /v1/cells/{id}/exec` — start a session. JSON body: argv/shell command,
    tty bool, workdir, extra env. Returns HTTP 101 upgraded bidirectional
    stream (see below) with a control frame carrying session ID. Concurrent
    sessions allowed; client disconnect kills that exec session, cell remains.
    `enter` is exec with tty and interactive shell.
  - `GET /v1/cells/{id}/logs?stream=<name>[&follow=1]` — static text or SSE line
    tail; `GET /v1/cells/{id}/logs` lists stream names.
- Agents/runs:
  - `GET /v1/agents` — manifest list/validation status.
  - `POST /v1/runs` — body: agent, args, workspace/mountpoint/backend/policy/
    resources. Creates a visible ephemeral `kind=agent` cell, boots it, starts
    the agent command in a daemon-owned PTY logged to `logs/agent.log` and
    broadcast to subscribers; returns 202 immediately with run ID/cell ID.
    Runs survive client disconnect; when the agent exits, record exit status,
    emit event, and tear down the cell. Teardown failure keeps the cell
    `degraded`.
  - `GET /v1/runs`, `GET /v1/runs/{id}`, `POST /v1/runs/{id}/attach` — attach a
    client to the PTY stream (raw input + resize; one interactive owner at a
    time, taking over on owner disconnect); additional clients can tail output
    via logs. Ended runs kept in bounded in-memory history with exit status.
    Interrupted runs after daemon restart mark the run `interrupted` and leave
    the ephemeral cell `degraded` for inspection/down.
- Config/secrets:
  - `GET /v1/config` (non-secret config + revision), `PUT /v1/config` (validate,
    atomic write, bump revision, `revision` conflict -> 409; applies live).
  - `GET /v1/secrets` (hosts only), `PUT /v1/secrets/{host}` (value in body),
    `DELETE /v1/secrets/{host}`.
- Daemon: `POST /v1/daemon/stop` (`force` bool); logs available as file/CLI.

**Session stream framing** (after HTTP 101): 1-byte type + 4-byte big-endian
length + payload, multiplexing over one upgraded connection. Client frames:
`I` stdin bytes, `R` resize JSON `{cols,rows}`, `C` close stdin, `S` signal JSON
(for non-PTY). Server frames: `O` output/PTY bytes, `E` stderr bytes (non-TTY),
`X` exit JSON `{exit_code}` then close, `J` JSON control/status. Pre-upgrade
errors use normal JSON HTTP errors. CLI propagates exit codes and raw terminal
bytes; TUI uses the same client package for PTY handover.

## 6. Cell lifecycle and backends

Shared up pipeline: validate inputs/config paths; allocate ID/ports/dirs and
write `starting`; start 9p server; start proxy child; write relay shims;
boot VM via `hurd_vm.sh`; backend setup; mark `ready`; emit events/probe. On
failure run bounded rollback cleanup; delete state on complete cleanup, keep
cell `failed` with logs on incomplete cleanup. Down pipeline: stop ops/lock;
backend guest deletion/verification; stop services with pid+starttime
TERM→wait→KILL; `vm.sh`-equivalent QEMU stop/verify state files/aux removal;
remove relays; delete state if clean else keep with error. Preserve crash/wedge
semantics: SSH keepalives (10s × 3) bound wedged sessions ~30s; down probes
VM (~12s), discards unresponsive VM state, verifies no pids/listeners/VM files.

- **Subhurd backend:** default `BASE_IMG=$HURDKIT/img/hurd.vm.qcow2`, virtio,
  CPU 2/RAM 4096 defaults; Go staging of subhurd payload (git archive `$HURD`,
  `make boot`, `make -C $SUBHURD install`, copy overlayfs/ext2fs/startup/pfinet,
  upload via SSH, verify `/var/lib/subhurds`); optional mask upload; pre-cell
  agent stage hook; async `subhurd-net-setup --apply` polling; `subhurd-add`
  with overlayfs read-only retry (fresh overlay via delete_cell); get splice
  port; mount workspace 9pfs in cell via SSH; `status` via `subhurd-status`.
  `run`/`enter` SSH through splice ProxyCommand with proxy URL env.
- **Podman backend:** VM with Podman Hurd/gVisor stage and preloaded Linux
  agent image (Go orchestrates caches under `HURDBOX_PODMAN_CACHE`, invoking
  `../podman/hack/hurd-build.sh`, `../gvisor/sync-go-export-hurd.sh`, and
  `docker build/save` as needed; image ref loaded via `podman load`); optional
  aux disk mounted at `/opt/hurdbox`; pre-cell agent stage hook; mount
  workspace via 9pfs at mountpoint in VM; free-space preflight/warn
  (`HURDBOX_PODMAN_MIN_FREE_MB`/`WARN_FREE_MB`); container
  `podman run -d --name cell --label io.hurdbox.cell=<id> --init
  --network=host --workdir <mountpoint> -v <mount>:<mount>:rw
  -v /opt/hurdbox/agents:/opt/hurdbox/agents:ro [--tmpfs /tmp unless mount=/tmp]
  <image> /bin/sleep 2147483647`; wait running; apply masks via `podman exec`;
  run/enter via SSH + `podman exec -i [-t] -w <mountpoint> -e HURDBOX_PROXY_URL
  cell ...`; down removes container, verifies none remain, resets storage and
  verifies no orphan vfs clones; failed starts reset storage; preserve the v1
  feature contract (single rootful vfs container, host/none network only, no
  cgroups/ports/checkpoint).
- **Agent manifests:** `agents.d/*.toml` (repo; `$HURDBOX_CONFIG/agents/*.toml`
  and `HURDBOX_AGENTS_DIR` override/add) with fields: `name`, `description`,
  `cmd`/backend-specific commands (subhurd/podman), `env`, `masks`, `prelude`
  shell script executed inside the cell before the agent command (for proxy URL
  config files), and optional host-side `stage` script path. Built-in pi/crush
  ship as manifests plus stage scripts. Stage script runs after VM boot/deploy
  and before cell boot/container start (preserving overlayfs live-tree caution),
  receiving env (`HURDBOX_CELL_ID`, `HURDBOX_BACKEND`, `HURDBOX_WORKSPACE`,
  `HURDBOX_MOUNTPOINT`, `HURDBOX_STAGE_DIR`, `HURDBOX_BIN`) and a
  `HURDBOX_VM_HELPER` executable supporting `put LOCAL REMOTE`,
  `run CMD...`, `get REMOTE LOCAL` (and `putdir` if needed) scoped to the
  cell VM. No Bash sourcing; hook failure aborts up.

## 7. CLI and TUI

- CLI command groups as in §1; bare `hurdbox` in TTY runs TUI, else help.
  `hurdbox <manifest-name>` is a shortcut for `hurdbox agent run <name>`.
  `sandbox up` accepts positional `NAME [DIR [MOUNTPOINT]]` plus flags
  `--backend`, `--policy`, `--policy-file`, `--cpu`, `--ram`, `--aux-disk-gb`,
  `--mask-file`, `--json`; defaults come from env/config. Query commands emit
  JSON with `--json`. `run`/`enter` use the stream protocol; `enter` requires a
  TTY. Destructive failures are non-zero with clear stderr; agent runs return
  the agent exit status. CLI/TUI auto-start the daemon and wait for readiness.
- TUI views (`hurdbox tui`): Cells (list with backend/workspace/state/health;
  detail services/logs/actions up/down/enter/agent/logs), Create cell form
  (workspace picker/recent, mountpoint, backend, policy preset, resources:
  CPU/RAM/aux disk/Podman thresholds), Agents (list/run), Runs (active/recent
  with output/logs, attach), Logs/events viewer (per-cell log streams + SSE
  activity), Policy/secrets editor (allow/deny/bundles/workspace presets;
  secret set/delete with masked hidden input, list hosts only), Preferences
  (defaults, recent workspaces). Live state/events via SSE with reconnect and
  resync. Interactive enter/agent attach suspends the TUI and hands the terminal
  to the daemon PTY stream, restoring the TUI on exit/detach; detached agent
  runs remain visible/reattachable. All UI actions are daemon API calls handled
  concurrently, never synchronous shell-outs.

## 8. Testing and definition of done

- Unit tests with fake VM/guest/process drivers and in-process daemon/client:
  TOML config validation, policy/secrets permissions and behavior, Go proxy
  behavior (ported from `test-credproxy.sh`, including TLS fixtures), state
  atomicity/locking/port allocator, reconcile/adoption, event ring/SSE resume,
  stream framing, manifests/hooks, CLI mapping, TUI model update/render tests.
- Integration gates (real VMs, rewritten black-box against daemon/CLI):
  existing subhurd and Podman matrices — egress/policy/proxy/cleanup, agent
  launch wiring/same-path workspace/masks/exit status, real Pi/Crush fake
  provider requests/isolation, crash, wedge, Podman CLI lifecycle (TTY enter,
  immediate write-back, tmpfs `/tmp`), capacity preflight/aux disk/failed-start
  and down vfs cleanup. Plus new tests: concurrent cells/ports, daemon restart
  adoption (VM/services/proxy/9p/cells), client disconnect agent continue +
  reattach + exit teardown, daemon crash session interruption, events replay/
  gap, config/secret live reload and outside-workspace rejection, legacy cell
  reporting.
- Definition of done: Go binary handles CLI + TUI + daemon for both backends
  with existing security/cleanup invariants (restricted QEMU net, host-only
  secrets/proxy redaction, no residue after down, bounded wedge/crash paths,
  Podman feature contract); old Bash/Python lifecycle/proxy/config code
  removed; docs (README, PLAN, AGENTS), Makefile (`build`, `test`, integration
  targets), and all gates updated and green.

## 9. Implementation order

1. Foundations: Go module/package layout, TOML config + policy/secrets + Go
   proxy with tests, state schema + locks/ports + event ring, HTTP/SSE/stream
   API + client package + fake driver, daemon auto-start/lock/stop/reconcile,
   CLI skeleton + bare TUI shell.
2. Subhurd backend: VM/service supervision, subhurd deploy/add/gc/status,
   up/down/run/enter/status/list; rewrite subhurd integration gates.
3. Podman backend: deploy/staging/image cache, aux disk/preflight, container
   lifecycle/cleanup; rewrite Podman gates.
4. Agent manifests + runs: TOML loader, hooks/prelude, pi/crush staging, PTY
   sessions/reattach; rewrite agent gates.
5. TUI: views, SSE updates, suspend/PTY handover, policy/secret/config editor,
   model tests.
6. Cleanup: remove obsolete scripts/Python, update docs/Makefile, run full
   unit + integration matrix and failure-path gates.
