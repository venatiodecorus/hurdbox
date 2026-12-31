# hurdbox — development plan

Goal: `hurdbox <agent>` (opencode, pi, crush, …) from any project directory boots a fresh,
isolated Hurd subhurd, maps the current directory into it, runs the agent there, and
keeps LLM credentials and network policy on the host — the Docker Sandboxes (sbx) model,
with a subhurd as the sandbox cell.

Status (2026-12-30): the subhurd backend is the default; an experimental Podman
container backend (`HURDBOX_CELL=podman`) implements Phase 2/3 of
`../podman/stuff/hurdbox_plan.md` on the Hurdbox `podman-cell` branch alongside the
`hurdbox-cell` branches in the `../podman` and `../gvisor` forks. Subhurd behavior
is unchanged.

## Architecture (reassessed 2026-12-23 after the subhurd/overlayfs/hkproc repos landed)

hurdbox is a thin **host-side layer** on the hurdkit-org subhurd stack:

| Layer | Owner | State |
|---|---|---|
| VM orchestration (boot/ssh/ports) | hurdbox `scripts/vm.sh` (from node-hurd) | ✓ proven |
| Subhurd lifecycle, overlayfs roots, networking, masking, inspection | `../subhurd` (subhurd-add/gate/net-setup/…, patches 0001-0004) | Named boot and namespace inspection passed; PAM-enabled SSH commands failed |
| Hardened proc (cross-namespace relays fail fast, subhurd-top) | `../hkproc` | ✓ built; optional at runtime, required by smoke |
| overlayfs translator (overlay roots over the live tree) | `../overlayfs` | ✓ built (overlayfs.static) |
| Credential/policy proxy | hurdbox `proxy/credproxy.py` | 15/15 fixture tests and overlay-cell CLI fixture passed; egress restricted; per-cell policy override |
| Workspace mapping (host dir ↔ sandbox, writable) | 9pfs inside the cell | CLI wiring passed for read/write and invalidation; ownership mapping reviewed (ancillary #17) |
| Agent launch + per-agent config | hurdbox `agents.d/`, `scripts/agent.sh`, pre-cell staging hook | ✓ Pi 1.5.0 on node-hurd and native-Hurd Crush + fixture agent test; same-path 9p, masks, dummy keys/proxy, teardown-on-exit |
| CLI (`hurdbox <agent>`, policy, secret) | hurdbox `bin/hurdbox` | policy/secret/sandbox/agents done |
| Podman cell backend (experimental) | hurdbox `scripts/sandbox-podman.sh`, `scripts/deploy-podman.sh`, `scripts/build-agent-image.sh`; `../podman` + `../gvisor` `hurdbox-cell` | ✓ VM deploy, same-path 9pfs, tmpfs `/tmp`, container lifecycle, Linux Pi/Crush, egress/crash/wedge/CLI gates passed |

Key insight from the reassessment: the subhurd repo's overlayfs architecture
(a subhurd's root is an overlay over the **live top-level tree**, writes go to a
per-subhurd upper in a sealed store — no per-cell disk images, no second ext2fs)
eliminates the entire nested-ext2fs storage problem that consumed the
phase-3 sessions (see `results/cell-2026-12-23.md` and `docs/ancillary-issues.md` #23).
Our hand-rolled template/dd/aux-cycle cell machinery is **retired** in its favor.
Likewise `../subhurd`'s `subhurd-net-setup --apply` (the pfinet "orphan swap")
solves the eth-multiplexer starvation we discovered, more safely than our
net-surgery (it never kills the live pfinet).

### What hurdbox uniquely owns

1. **The host-side UX**: one command from the user's project directory that
   boots the VM, deploys/updates the subhurd stack into the guest, creates the
   cell with the right mask + workspace + proxy env, runs the agent, and tears down.
2. **The credential/policy proxy** — locally tested with fixtures; guest
   egress enforcement is a separate gate.
3. **The workspace mapping** — 9pfs mounted inside the cell (the overlay shares
   the *motherhurd's* root read-only-ish; the user's checkout needs a writable
   host-backed mount, which is exactly spike 3's `settrans /workspace /hurd/9pfs
   10.0.2.2:<port>`).
4. **Agent definitions and policy/secrets config** (`~/.config/hurdbox`).
5. **Deployment glue**: staging the built artifacts (subhurd tools + bootstrap
   image, overlayfs.static, patched ext2fs/startup, optionally hkproc proc)
   into the guest each boot. Start with SSH file copy onto the throwaway
   overlay; no persistent cache is required for bring-up.

## Phase history (evidence in results/)

- **Phase 0 — spikes: COMPLETE** (`results/spike1-2026-12-23.md`,
  `results/spike3-2026-12-23.md`): unprivileged subhurd boots from a file store
  into a full system (writes/pipes/fork+exec, own PID namespace); pfinet over a
  boot device map reaches the host through slirp; 9p workspace round-trip works.
  These validated the mechanics the subhurd stack now industrializes.
- **Phase 2 — credproxy: COMPLETE v0.1** (`results/credproxy-2026-12-23.tap`,
  14/14): CONNECT tunnels, absolute-form + origin-form routing, hostname
  allow/deny with presets + hot reload, `Authorization: Bearer` injection with
  client-auth stripping, response scrubbing, audit log, 0600 secret enforcement.
- **Phase 3 (old plan, hand-rolled cells): RETIRED.** Its evidence
  (`results/cell-2026-12-23.md`) documents the nested-ext2fs coherence trap and
  the inter-hurd/mux networking root causes. The manually repaired cell
  passed SSH and 9p; clean automated bring-up did not pass. The lifecycle UX
  lessons (fd hygiene, pkill anchors, e2fsck
  exit codes, hung-ssh diagnosis) carry over as ancillary issues.

## Current phase plan

**Phase A — smoke the subhurd stack in our VM (passed with patched boot).**
Run `../subhurd/tests/smoke.py` against our hurdkit (HURDKIT_DIR via the
`~/src/hurdkit-4` symlink; overlayfs/hkproc paths likewise symlinked). Use
`--no-deb` on this host (`dpkg-deb` is unavailable). This is
the repos' own full-stack gate: overlay boot, identity masking, sshd, nesting,
gate, lifecycle. It boots its own throwaway VM (port 5657, HOSTFWDS 2201:2201) —
mind the aux-disk instance rule (one VM at a time; it uses hurdkit's
`hurd_vm.sh`, not our vm.sh). For Hurdbox's first integration, require a
clean named-cell boot, an SSH command that returns the expected output
and exit status before a host deadline, and verified deletion. Keep the
namespace inspection socket private. Test the stock proc and hkproc
configurations explicitly before choosing a default.
The unpatched boot returned SSH status 254 with either proc variant.
The boot priority fallback fix in the Hurd fork restores command execution
with `pam_limits.so` still required in a stock-proc cell. The full upstream loose-file smoke with hkproc returned
0 (`SMOKE PASS`, 246 seconds) using the relinked patched boot. See
[`results/integration-2026-12-23.md`](results/integration-2026-12-23.md).
Also verify deletion of the upper and slot: `subhurd-del` reported success
with an upper directory still present; `subhurd-gc` recovered it in the
disposable registry.

**Phase B — hurdbox deploy + drive.**
On a fresh virtio VM, `make vm-deploy-subhurd` builds the patched `boot` in
scratch from the pinned Hurd checkout and the upstream subhurd boot recipe.
It stages the remaining prebuilt artifacts via the upstream install
manifest, transfers them over the VM SSH connection, and checks the
bootstrap and inspection tools. It leaves the image's proc binary in place.
Fresh-VM verification ran a named overlay cell with the original required
PAM rules. SSH returned status 37, and deletion plus GC left the registry
empty and its splice closed.

`hurdbox sandbox up NAME [DIR]` owns a dedicated virtio VM. It stages the
patched artifacts, applies the mux configuration, creates a named cell, and
mounts the requested directory at `/workspace`. `sandbox run` and `enter`
reach the allocated splice via the VM's SSH connection. `sandbox down`
checks `subhurd-del` plus `subhurd-gc` in that private registry, stops 9p and
discards the VM. This path takes no aux disk.

For fixture testing, set `HURDBOX_PROXY_CONFIG` to a host-side directory
containing `policy` and a mode-0600 `secrets` file outside the workspace.
`HURDBOX_PROXY_UPSTREAM_SCHEME=http` selects HTTP for a local dummy
provider; HTTPS is the default. The CLI starts a loopback proxy using the
workspace's selected preset (prompted on a new workspace, default
`default-allowlist`) and publishes its address as `HURDBOX_PROXY_URL`
inside `sandbox run`. Use that URL explicitly for provider requests.
`sandbox down` stops the proxy with 9p.

**Phase C — agent launch (v0.1 done for fixture + Pi).**
`hurdbox <agent> [ARGS...]` loads `agents.d/<agent>.sh` (`AGENT_CMD`,
`AGENT_ENV`, `AGENT_MASKS`, optional `AGENT_PRELUDE`/`agent_stage` hook) via
`scripts/agent.sh`. It starts the host credential proxy, exports dummy
provider keys (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`) and origin-form
`OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL` values under `HURDBOX_PROXY_URL`
(overridable per agent), mounts the current host directory at the **same
absolute path** inside the cell through 9p, runs the agent with that
directory as cwd, propagates its exit status, and tears down the cell and
dedicated VM on exit. `sandbox up NAME [DIR [MOUNTPOINT]]` accepts an optional
cell mount point (default `/workspace`), `sandbox enter` exports
`HURDBOX_PROXY_URL`, and `HURDBOX_MASK_FILE` passes extra first-boot masks.

`agents.d/pi.sh` stages the Hurd Node.js runtime from `../node-hurd` and the
host Pi 1.5.0 JS bundle into the throwaway VM before cell boot via
`HURDBOX_PRE_CELL_HOOK`, sets `PI_OFFLINE=1`, `PI_TELEMETRY=0`, a transient
`PI_CODING_AGENT_DIR`, and a `models.json` routing OpenAI and Anthropic
through the proxy. `tests/test-agent-launch.sh` verifies fixture agent env,
prelude config, masks, same-path workspace (including a path with spaces),
dummy provider env, proxy credential injection/redaction, exit status 37 and
clean teardown; it prints `AGENT_LAUNCH_TEST_OK`. A real `hurdbox pi -p` run
against a local fake OpenAI endpoint made a `write` tool edit land on the
host workspace through 9p, and `hurdbox pi --version` printed `1.5.0` with
clean teardown. `opencode` remains Linux-native and is not yet Hurd-compatible.

`agents.d/crush.sh` runs the native Hurd Crush port from
`../crush-hurd` (or `HURDBOX_CRUSH_BIN` / `$CRUSH`): it stages
`build/crush-hurd` into the throwaway VM, writes a transient global
`crush.json` routing OpenAI and Anthropic through `$HURDBOX_PROXY_URL`, and
keeps Crush config/data/cache under `/tmp/hurdbox-crush` so the workspace is
not polluted. `hurdbox crush` starts its TUI in the cell; `hurdbox agents`
lists both `pi` and `crush`.

`tests/test-agent-request.sh` (`make test-agents`) runs both real harnesses
against a deterministic OpenAI-compatible fake provider through the proxy:
each must return a response marker, perform a tool-driven edit visible on the
host workspace, leave a host sentinel outside the selected workspace
unreadable, and tear down cleanly. `tests/test-sandbox-egress.sh` also checks
that an argument-selected workspace cannot see a sibling host sentinel.

**Phase D — hardening/policy.**
The sandbox's dedicated QEMU user network uses restricted mode with IPv6
disabled. Its guest-to-host TCP forwards reach only the assigned workspace
service and optional provider proxy, both on host loopback. The host-to-guest
SSH forward remains available. Sandbox startup supplies its own QEMU network
options instead of inheriting `QEMU_EXTRA` or `HOSTFWDS`; the VM developer
wrapper can still launch unrestricted test VMs. The network setting does not
replace the proxy's destination policy.

`tests/test-sandbox-egress.sh` checks the restricted QEMU command line,
workspace write-back, blocked direct access to a separate live host fixture
(`HTTP=000`, exit 7/28), proxy injection/redaction and `403` denial, and
removal of relay scripts, listeners, VMs and processes. The two guest-to-host
relays are per-cell `nc -N` scripts on fixed loopback ports; this requires
OpenBSD `nc` on the host. The first full run passed and printed
`SANDBOX_EGRESS_TEST_OK`.

Hardening completed in this pass:

- **Per-workspace and per-cell policy:** presets are `allow-all`,
  `default-allowlist` (default deny plus Docker Sandbox's
  `default-ai-services` allowlist), and `deny-all`. The first run in a new
  workspace prompts for a posture and saves it under the host config
  directory; `hurdbox policy preset [PRESET]` selects or reports it.
  `HURDBOX_PROXY_POLICY` overrides the preset for one cell and
  `HURDBOX_PROXY_POLICY_FILE` supplies a per-cell policy file that replaces
  `$HURDBOX_PROXY_CONFIG/policy`; `credproxy --policy-file PATH` implements
  the override. Named allowlist bundles (`default-ai-services`,
  `package-managers`, `code-hosts`) are opt-in via policy-file `bundle` lines
  so package/code access stays separate from the default AI allowlist. Both
  the proxy config and per-cell policy file must resolve outside the shared
  workspace, so a sandbox cannot allow itself. In
  `tests/test-sandbox-egress.sh` the config-dir policy denied `127.0.0.1`
  while the per-cell policy allowed it, the proxied request succeeded with
  audit lines, and a policy file placed inside the workspace was rejected
  before any cell/VM started. `tests/test-credproxy.sh` checks each preset,
  the default allowlist hosts/patterns, bundle opt-in, the workspace prompt,
  and `hurdbox policy preset`.
- **Teardown postconditions:** service shutdown now sends TERM, escalates
  to KILL, waits and verifies the recorded PID/start-time is gone; cleanup
  checks the QEMU PID and VM state files, removes relays and keeps the cell
  state if cleanup is incomplete; `delete_cell` retries `subhurd-gc` and
  verifies cell/upper/work/slot residue. `sandbox down` reports cleanup
  failure instead of assuming success. The egress and agent tests verified
  state, relay, VM, listener and process cleanup.
- **Crash/wedge responsiveness:** cell SSH connections now use
  `ServerAliveInterval=10`, `ServerAliveCountMax=3` and `TCPKeepAlive=yes`,
  so a dead or wedged guest transport fails in roughly 30 s and lets the
  agent cleanup trap run, instead of hanging indefinitely. Up-flow
  operations remain individually deadline-bounded. `sandbox down` probes a
  live VM before attempting in-guest deletion and falls back to discarding
  its dedicated VM when the guest is unresponsive; `vm.sh down` continues a
  stopped QEMU after TERM and escalates to KILL. `tests/test-sandbox-crash.sh`
  killed the QEMU process and verified `sandbox down` cleaned cell, relay,
  VM state and services (`SANDBOX_CRASH_TEST_OK`).
  `tests/test-sandbox-wedge.sh` froze QEMU with SIGSTOP during `sandbox run`:
  the run returned 255 after 39 s on SSH keepalive, `sandbox down` refused
  the unresponsive guest and discarded its VM/state in 11 s, and the test
  printed `SANDBOX_WEDGE_TEST_OK`.
- **Workspace UID mapping review:** host files appear as `nobody:nogroup`
  because 9P2000.L `Tgetattr` passes a NULL name to `p9_uid_to_uid()` and
  9pfs maps that (and all gids) to `nobody`; 9p-server is `.L`-only. Writes
  work because the host server executes as the host user and guest root is
  trusted inside the cell; ownership display is cosmetic for v0.1 and
  recorded in ancillary #17.

**Phase E — upstreaming (done).**
The local changes needed to build the stack have been merged into the sibling
forks and the temporary `patches/` directory has been removed:
- `netfs_lookup_flags()` in libnetfs is in the Hurd fork (`../hurd`), rebuilt
  into the toolchain and overlayfs.
- The subhurd `mkbootstrap.py` absent-prefix guard and `subhurd-proc-list`
  link line are in `../subhurd-fork`.
- The Hurd boot priority fallback is in the Hurd fork.
- The hkproc priority API fix is in `../hkproc-fork`.

**Phase F — TUI and host-core binary (future; trigger: sbx-style TUI).**
Keep the bash/CLI glue until the TUI becomes the next major feature; the host
layer is still a thin set of synchronous commands over QEMU/SSH/9p/credproxy,
and a rewrite now would mostly move that glue around. A TUI changes the
requirements to long-lived state, live log/event streams, safe concurrent
mutation of cells/ports/relays/VMs, structured status/config, and reliable
process reaping — an event loop and supervision that shell scripts handle
poorly. Do not have the TUI shell out to synchronous bash commands: it would
block the UI, leak partial cleanup on errors, and depend on scraping text.

When the TUI is started, transition incrementally:
1. Define the host-core contract: `up`, `down`, `run`, `enter`, `status`,
   `list`, `policy`, `secret`; a machine-readable state-directory schema; and
   event/log locations. Add machine-readable status output to the current CLI
   first if useful.
2. Give a daemon/binary ownership of VM boot, cell allocation, 9p/proxy/relay
   supervision, cleanup, and event emission. The CLI and TUI become clients;
   the TUI connects over a Unix socket and subscribes to events rather than
   running commands per action.
3. Keep clean boundaries while migrating: `credproxy.py` can remain a
   standalone subprocess with its audit log; VM/deploy helpers can stay behind
   the core or move piecemeal.
4. Port commands with the existing `test-proxy`, `test-agent`, `egress`,
   `crash`, and `wedge` suites as the behavioral specification, keeping them
   green throughout.

Language: Go is the default fit for a self-contained host binary (static
build, Unix sockets, process supervision, Bubble Tea TUI); Rust is reasonable
if stronger systems guarantees are wanted. Python/Textual is the fastest TUI
prototype and matches `credproxy.py`, but packaging a single binary and
process supervision are less natural. The binary runs host-side on Linux only,
so Hurd compatibility is not a constraint.


**Phase G — Podman container backend (experimental; done 2026-12-30).**
Implements the Hurdbox Phase 2/3 handoff in `../podman/stuff/hurdbox_plan.md` on the
`podman-cell` branch:
- `scripts/env.sh` exposes `PODMAN`, `GVISOR`, `HURDBOX_HURD_GO`, and
  `HURDBOX_HURD_CC`; `scripts/deploy-podman.sh` builds/stages Podman
  (`hack/hurd-build.sh`), gVisor (`sync-go-export-hurd.sh`), and the preloaded
  agent image (`image/agent/Dockerfile`, `scripts/build-agent-image.sh`) into a
  fresh `hurd.vm.qcow2` VM with `vfs` storage, `insecureAcceptAnything` policy, and
  `podman load` (no registry pull in cells).
- `scripts/sandbox.sh` dispatches on `HURDBOX_CELL` (default `subhurd`), detects a
  cell's persisted `backend` file for later commands, and leaves the subhurd path
  unchanged. `scripts/sandbox-podman.sh` shares the host proxy/policy/9p/relay
  orchestration and implements Podman up/run/enter/status/down/list, same-path
  9pfs workspace bind, explicit `--tmpfs /tmp` for workspaces under `/tmp`,
  `--init --network=host` container, and bounded cleanup of container/VM/relays.
- `agents.d/pi.sh` and `agents.d/crush.sh` preserve Hurd runtimes for subhurd cells
  and stage Linux Pi modules / Linux Crush for Podman cells; `scripts/agent.sh`
  exports `HURDBOX_CELL`. `HURDBOX_CRUSH_LINUX_BIN` overrides the Linux Crush path.
- Capacity handling: `scripts/vm.sh` scopes aux qcow2 images to the VM instance
  and cleans them on down; `scripts/sandbox-podman.sh` supports
  `HURDBOX_PODMAN_AUX_DISK_GB=<GB>` (mounted at `/opt/hurdbox` for the image tar,
  vfs graphroot, and staged agents), checks `/opt/hurdbox` free space after image
  load/staging with `HURDBOX_PODMAN_MIN_FREE_MB`/`HURDBOX_PODMAN_WARN_FREE_MB`
  (defaults 256/512 MB), and resets Podman storage after failed starts and down so
  untracked `vfs/dir/<id>` clones do not accumulate.
- Feature contract (issue #2): the v1 Hurdbox Podman cell is a single-container,
  rootful, `vfs`-only disposable VM. Supported networking is `--network=host`
  or `--network=none`; cgroups/resource limits, port publishing, checkpoint/
  restore, rootless/non-vfs storage, and full stats/top/exec parity are out of
  scope for v1 and documented in the README feature matrix. Unsupported options
  fail early at Hurd spec validation/checkpoint/rootless guards, with tests in
  `pkg/specgen/platform_validate_hurd_test.go` and
  `libpod/container_checkpoint_hurd_test.go`. Deferred follow-ups:
  `venatiodecorus/podman` issues #5 (cgroups/resource limits), #4 (checkpoint/
  restore), #7 (port publishing/network namespaces), #6 (rootless/non-vfs
  storage), and #3 (stats/top/exec supervision parity). VM-level controls are
  `CPU_NUM`, `RAM_MB`, and `HURDBOX_PODMAN_AUX_DISK_GB`.
- Sibling-fork fixes required by the backend: Podman Hurd clears the inherited
  generic runtime-tools seccomp profile (it omitted `preadv2`/`pwritev2` and there
  is no libseccomp on Hurd); gVisor Hurd enables best-effort gofer `Flush` on
  Hurd 9pfs so application closes reach the host, treats 9pfs `fsync`'s post-flush
  `EIO` as success, and accepts `RWF_NOAPPEND` on `pwritev2` (needed by Node 22
  musl / SQLite).
- Gate evidence (all in throwaway Podman cells, with the populated
  `HURDBOX_PODMAN_CACHE`):
  - `HURDBOX_CELL=podman tests/test-sandbox-egress.sh` -> `SANDBOX_EGRESS_TEST_OK`
  - `HURDBOX_CELL=podman tests/test-agent-launch.sh` -> `AGENT_LAUNCH_TEST_OK`
  - `HURDBOX_CELL=podman tests/test-agent-request.sh` -> `AGENT_REQUEST_TEST_OK`
    (Pi and Linux Crush: response markers, host workspace edits, outside isolation)
  - `HURDBOX_CELL=podman tests/test-sandbox-crash.sh` -> `SANDBOX_CRASH_TEST_OK`
  - `HURDBOX_CELL=podman tests/test-sandbox-wedge.sh` -> `SANDBOX_WEDGE_TEST_OK`
    (run failed after 39 s keepalive; down discarded unhealthy VM in 12 s)
  - `tests/test-sandbox-podman-cli.sh` -> `SANDBOX_PODMAN_CLI_TEST_OK` (status,
    list, run write-back, TTY enter, same-path workspace with spaces under `/tmp`,
    persisted backend auto-detection, clean down)
  - `tests/test-sandbox-podman-capacity.sh` -> `SANDBOX_PODMAN_CAPACITY_TEST_OK`
    (preflight fail/warn thresholds, failed-start storage reset, down removal of
    an untracked vfs clone, and a larger-than-minimal image on a 2 GB aux disk)
- Residual limitations: Hurd 9pfs `ftruncate` to nonzero length truncates to zero
  (ancillary #50; keep agent state on tmpfs), Podman cells are rootful/vfs with no
  cgroups/checkpoint/port publishing, Hurd keepalive timers remain no-ops, the
  gVisor base export stays pinned until the Hurd branch is rebased, and the 3 GB
  VM root is tight when staging Crush plus the image (about 400 MB free without
  an aux disk; set `HURDBOX_PODMAN_AUX_DISK_GB` for larger images).

## Definition of done (v0.1)

`hurdbox opencode` in a scratch git repo: a fresh overlay-rooted subhurd comes
up (via the subhurd stack), the repo directory is visible and writable at the
same path inside it through 9p, the agent makes an edit that lands on the host,
the agent cannot read the real provider key (dummy key + credproxy injection),
a request to a non-allowlisted host fails, and teardown leaves nothing behind.

## Repo-to-repo contracts

- hurdkit (`../hurdkit`): read-only for us; the cross toolchain + build trees +
  images + `hurd_vm.sh`; synced against the Hurd fork (`../hurd`).
- `../subhurd-fork`, `../overlayfs`, `../hkproc-fork`: hurdkit-org family,
  same patch discipline (never push from here).
- `../node-hurd`: node binaries for agent runtimes, when agents need node.
- vm conventions: our ports 3350/3800-4199; subhurd cell ports 2200+N via
  HOSTFWDS; smoke uses 5657/2201. One VM instance at a time (shared aux disk).
