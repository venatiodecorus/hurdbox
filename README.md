# hurdbox

Sandbox coding agents on GNU Hurd.

`hurdbox <agent>` starts a fresh, unprivileged Hurd **subhurd** cell for a project
directory, maps that directory into the cell at the same absolute path, runs the
agent inside it, and tears the cell and its dedicated VM down when the agent exits.
LLM provider credentials and network policy stay on the host.

The goal is the Docker Sandboxes (`sbx`) model, using a Hurd subhurd as the cell.
An experimental second backend (`HURDBOX_CELL=podman`) runs the agent in a Linux
container under gVisor inside a dedicated Hurd VM.

> Early prototype. The end-to-end flow is verified with [Pi](https://pi.dev) on the
> Hurd Node.js port and [Crush](https://github.com/venatiodecorus/crush-hurd) on its
> native Hurd port in subhurd cells, and with their Linux builds in Podman cells;
> Linux-native `opencode` does not yet run on Hurd. APIs and environment variables
> may change.

## How it works

- **Cell:** an unprivileged subhurd whose root is an overlayfs over the live
  motherhurd tree. Writes go to a per-cell upper directory in a throwaway VM.
- **Workspace:** the host 9p server exports the current directory; 9pfs mounts it
  inside the cell. Host edits and agent edits are visible on the same path.
- **Credentials:** `proxy/credproxy.py` runs on the host. The cell only receives
  dummy provider keys and a proxy URL; the proxy injects real keys for allowed
  hosts, strips client-supplied auth headers, redacts secrets from responses, and
  writes an audit log.
- **Network:** the sandbox VM uses restricted QEMU user networking (`restrict=on`,
  IPv6 disabled), exposing only per-cell loopback relays for 9p and the proxy.
- **Podman backend (experimental):** `HURDBOX_CELL=podman` boots a dedicated
  `hurd.vm.qcow2` VM, deploys Podman and the gVisor `runsc`/machtrap stage into it,
  preloads a minimal Linux agent image, mounts the host workspace through 9pfs at
  the same absolute path, and starts a long-lived `--init --network=host`
  container. Container traffic shares the VM's hostinet, so host egress is still
  limited to the per-cell 9p and credential-proxy QEMU forwards.
- **Lifecycle:** `hurdbox sandbox` manages cells; `hurdbox <agent>` adds agent
  definition loading, provider environment, runtime staging, and teardown on exit.

Design notes and phase history are in [PLAN.md](PLAN.md); the development
environment and sibling-repo contracts are in [AGENTS.md](AGENTS.md).

## Requirements

Hurdbox is glue around a small stack of sibling checkouts, expected next to this
repository by default. The paths are defined in `scripts/env.sh` and can each be
overridden by exporting the matching environment variable:

| Sibling | Env var | Used for |
|---|---|---|
| `../hurdkit` | `HURDKIT` | Hurdkit fork: VM images, cross toolchain, keys, `hurd_vm.sh`, and the 9p host server |
| `../hurd` | `HURD` | Hurd fork source: boot/server fixes (also synced into `../hurdkit/3p/hurd` when rebuilding) |
| `../subhurd-fork` | `SUBHURD` | Subhurd fork: lifecycle, overlay roots, networking, inspection tools, and bootstrap/ext2fs/startup artifacts |
| `../overlayfs` | `OVERLAYFS` | `overlayfs.static` translator used for cell root overlays |
| `../hkproc-fork` | `HKPROC` | hkproc fork: hardened proc (optional at runtime; used by the upstream subhurd smoke test) |
| `../node-hurd` | — | Node.js binaries for the Pi agent runtime (subhurd cells) |
| `../crush-hurd` | `CRUSH` | Native Hurd Crush binary (`build/crush-hurd`) for the Crush agent (subhurd cells) |
| `../podman` | `PODMAN` | Podman Hurd fork (`hurdbox-cell` branch) built/deployed for Podman cells |
| `../gvisor` | `GVISOR` | gVisor Hurd fork (`hurdbox-cell` branch): `runsc`/machtrap stage for Podman cells |
| `../hurdkit-go` | `HURDBOX_HURD_GO` | Hurd Go toolchain used to build the Podman/gVisor artifacts |
| host cross gcc | `HURDBOX_HURD_CC` | x86_64-gnu cross gcc (default `~/opt/x86_64-gnu/bin/x86_64-gnu-gcc`) |

If your checkouts are elsewhere, set the paths explicitly, for example:

```sh
export HURDKIT=/path/to/hurdkit
export HURD=/path/to/hurd
export SUBHURD=/path/to/subhurd-fork
export OVERLAYFS=/path/to/overlayfs
export HKPROC=/path/to/hkproc-fork
export CRUSH=/path/to/crush-hurd
```

These local checkouts are temporary: once the distribution image carries the
subhurd/overlayfs/proc stack directly, they will no longer be required.

Host tools: Linux with KVM, QEMU, OpenSSH (`ssh`/`scp`), OpenBSD `nc`, `python3`,
`make`, `git`, `patch`, `tar`, and standard coreutils. Podman cells additionally
need the `../podman`, `../gvisor`, and `../hurdkit-go` checkouts, the Hurd cross
gcc, and Docker on the host to build the preloaded agent image. See [AGENTS.md](AGENTS.md)
and the sibling repositories for building the VM image and stack artifacts.

State defaults to `/tmp/opencode/hurdbox` (override with `SCRATCH`).

## Quick start

```sh
# Put the CLI on PATH (or call ./bin/hurdbox directly)
export PATH="$PWD/bin:$PATH"

# Run your selected harness in the current directory. The first run in a new
# workspace prompts for a network security posture (allow-all, default
# allowlist, or deny-all).
hurdbox pi        # Pi on the Hurd Node.js port
hurdbox crush     # Crush on the native Hurd port
hurdbox agents    # list available harness definitions

# Inspect or change this workspace's posture later:
hurdbox policy preset
hurdbox policy preset allow-all
hurdbox policy preset default-allowlist
hurdbox policy preset deny-all
hurdbox policy list

# Add host-specific rules and credentials (stored in ~/.config/hurdbox)
hurdbox policy allow api.anthropic.com
hurdbox secret set api.anthropic.com   # key is read from stdin; file is chmod 0600
```

The agent sees `$HURDBOX_PROXY_URL`, dummy provider keys, and `OPENAI_BASE_URL` /
`ANTHROPIC_BASE_URL` pointing at the proxy. The workspace is mounted at the same
path as on the host, and the cell, VM, proxy, relay processes, and listeners are
removed when the agent exits.

### Manual sandbox lifecycle

```sh
hurdbox sandbox up mysandbox /path/to/project /workspace
hurdbox sandbox status mysandbox
hurdbox sandbox run mysandbox 'uname -a'
hurdbox sandbox enter mysandbox
hurdbox sandbox down mysandbox
hurdbox sandbox list
```

`up` defaults to the current directory mounted at `/workspace`. A VM is dedicated
to each cell, so `sandbox down` can safely collect and verify cell residue. The
selected backend is recorded in the cell directory, so later `status`/`run`/
`enter`/`down` commands operate on the same backend without repeating the env.

### Podman backend (experimental)

```sh
HURDBOX_CELL=podman hurdbox sandbox up mycell /path/to/project /path/to/project
hurdbox sandbox status mycell      # backend read from the cell state
hurdbox sandbox run mycell 'uname -a'
hurdbox sandbox enter mycell
hurdbox sandbox down mycell

# Linux-agent runs in a Podman cell:
HURDBOX_CELL=podman hurdbox pi
HURDBOX_CELL=podman hurdbox crush

# Larger images or staged agents: attach a per-cell 2 GB ext2 aux disk.
HURDBOX_CELL=podman HURDBOX_PODMAN_AUX_DISK_GB=2 hurdbox sandbox up mycell /path/to/project
```

A Podman cell uses the same host credential proxy, workspace 9p export, restricted
QEMU relays, and cleanup model as a subhurd cell. `scripts/deploy-podman.sh` builds
or stages the committed fork artifacts (Podman via `../podman/hack/hurd-build.sh`,
gVisor via `../gvisor/sync-go-export-hurd.sh` with `HURDBOX_GVISOR_REF=hurdbox-cell`)
and installs them in the fresh VM; artifacts are cached under
`HURDBOX_PODMAN_CACHE` (default `/tmp/opencode/hurdbox-podman-cache`). The agent
image is preloaded with `podman load` (no registry pull is needed during cell
use) and the container runs `--init --network=host` with the workspace mounted at
the same absolute path and `/opt/hurdbox/agents` read-only. `/tmp` is an explicit
tmpfs so agent state (including Crush SQLite WAL) stays off 9pfs.

Build or update the minimal Linux agent image (`node:22-alpine` plus `bash`,
`curl`, and `gcompat`) on the host:

```sh
make agent-image          # image/agent/Dockerfile -> $HURDBOX_PODMAN_CACHE/agent-image.tar
```

`deploy-podman.sh` will invoke `scripts/build-agent-image.sh` if the cached tar is
missing and Docker is available. The minified image fits the 3 GB `hurd.vm.qcow2`
root with the current tests (about 400 MB free after staging Linux Crush), and
`vfs` storage lives under `/opt/hurdbox/podman-storage` (rootful, experimental).
Podman deployment and `sandbox up` check free space on `/opt/hurdbox` after the
image load and staged-agent hook: below `HURDBOX_PODMAN_MIN_FREE_MB` (default 256)
the cell fails with a clear preflight error, and below `HURDBOX_PODMAN_WARN_FREE_MB`
(default 512) it warns. Failed container starts reset Podman storage, and `sandbox
down` resets it after removing the cell container so untracked `vfs/dir/<id>`
clones do not linger in the disposable VM.

For larger images or staged agents, set `HURDBOX_PODMAN_AUX_DISK_GB=<GB>`:
`scripts/vm.sh` attaches a per-instance ext2 aux disk (`/dev/wd1`) and
`sandbox-podman.sh` mounts it at `/opt/hurdbox`, so the temporary image tar,
graphroot, and `/opt/hurdbox/agents` all live on the aux disk rather than the
3 GB VM root. The aux qcow2 is scoped to the cell's VM instance and removed on
down. On a throwaway VM (for example after a manual experiment fills the root),
recover with `/usr/local/bin/podman system reset -f`; never run that against a
shared base image.

#### Podman cell feature contract

Hurdbox's v1 Podman cell contract is **one rootful container per disposable
Hurd VM with `vfs` storage**. Multi-container pods and per-container resource
or network isolation are not part of this contract. Unsupported options fail
early with clear errors instead of being silently ignored.

| Feature | Hurd Podman cell status |
| --- | --- |
| Privilege | Rootful only; rootless mode is rejected (`run podman as root`) |
| Storage | `vfs` only (copy under graphroot; no overlay/btrfs; no persistence across cell VMs) |
| Image loading | Preloaded Linux agent image via `podman load` |
| Networking | `--network=host` or `--network=none` only; no bridge/pasta/network namespaces |
| Port publishing | `-p` / `-P` (`--publish-all`) rejected at spec validation |
| cgroups / resource limits | Cgroups disabled; CPU/memory/pids/blkio/cgroup-conf/cgroup-parent flags rejected; VM is the resource boundary via `CPU_NUM`, `RAM_MB`, and `HURDBOX_PODMAN_AUX_DISK_GB` |
| Seccomp | Unconfined; no libseccomp; VM + gVisor machtrap is the boundary; only `seccomp=unconfined` accepted |
| Checkpoint / restore | Unsupported; fail fast with a clear Hurd error |
| Multi-container pods / kube | Single-container cell contract; pods are not relied on for isolation or resources |
| Supervision | `podman stats` uses runsc sentry accounting; `podman top` returns unsupported; `podman exec`/attach use `conmon-hurd`/runsc |

Decision (issue #2): resource limits, port publishing, checkpoint/restore,
rootless/non-vfs storage, and full supervision parity are **out of scope for
v1**; deferred work is tracked in `venatiodecorus/podman` issues #5, #7, #4,
#6, and #3 respectively. The VM boundary (QEMU `restrict=on`, per-cell throwaway
VM, `CPU_NUM`/`RAM_MB`/aux disk) is the isolation and resource boundary.

### Available agents

```sh
hurdbox agents
```

Agent definitions live in `agents.d/<agent>.sh` (overridable with
`HURDBOX_AGENTS_DIR`). A definition sets `AGENT_CMD`, `AGENT_ENV`, `AGENT_MASKS`,
and optionally `AGENT_PRELUDE` and an `agent_stage` function. Available
harnesses:

- `pi`: for subhurd cells stages the Hurd Node.js tarball from `../node-hurd/dist`
  (or `HURDBOX_NODE_HURD_TARBALL`) and the installed Pi bundle from
  `~/.pi/agent/install/releases/<version>/node_modules` (or
  `HURDBOX_PI_MODULES`); for Podman cells uses the image's Node and stages only
  the Pi modules. Routes OpenAI/Anthropic through the proxy.
- `crush`: for subhurd cells stages the native Hurd static Crush binary from
  `../crush-hurd/build/crush-hurd` (or `HURDBOX_CRUSH_BIN` / `$CRUSH`); for Podman
  cells stages the Linux Crush binary from `/usr/bin/crush` (or
  `HURDBOX_CRUSH_LINUX_BIN`). Both write a transient global `crush.json` routing
  OpenAI and Anthropic through the proxy. Crush config/data/cache live under
  `/tmp/hurdbox-crush`, so the workspace stays clean.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `HURDBOX_CONFIG` | `~/.config/hurdbox` | Host policy/secrets directory |
| `HURDBOX_PROXY_CONFIG` | unset (`~/.config/hurdbox` for agents) | Opt a cell into a specific proxy config directory |
| `HURDBOX_PROXY_POLICY` | workspace preset | Per-cell preset override: `allow-all`, `default-allowlist`, or `deny-all` |
| `HURDBOX_PROXY_POLICY_FILE` | unset | Per-cell policy file replacing `policy` (base preset still applies) |
| `HURDBOX_PROXY_UPSTREAM_SCHEME` | `https` | Use `http` only with local fixtures |
| `HURDBOX_MASK_FILE` | unset | Extra host file of paths to mask during cell boot |
| `HURDBOX_AGENTS_DIR` | repo `agents.d/` | Alternate agent definitions directory |
| `HURDBOX_CELL` | `subhurd` | Cell backend for `sandbox up` and agents: `subhurd` or `podman`; persisted in the cell dir |
| `HURDKIT` | `../hurdkit` | Hurdkit fork checkout (images, toolchain, keys) |
| `HURD` | `../hurd` | Hurd fork source (boot build and sibling rebuilds) |
| `SUBHURD` | `../subhurd-fork` | Subhurd fork checkout (tools and prebuilt cell artifacts) |
| `OVERLAYFS` | `../overlayfs` | overlayfs checkout (`overlayfs.static`) |
| `HKPROC` | `../hkproc-fork` | hkproc fork checkout (optional runtime; smoke test) |
| `CRUSH` | `../crush-hurd` | Crush Hurd-port checkout (binary at `build/crush-hurd`) |
| `PODMAN` | `../podman` | Podman Hurd fork checkout for the Podman backend |
| `GVISOR` | `../gvisor` | gVisor Hurd fork checkout for the Podman backend |
| `HURDBOX_HURD_GO` | `../hurdkit-go` | Hurd Go toolchain for Podman/gVisor builds |
| `HURDBOX_HURD_CC` | `~/opt/x86_64-gnu/bin/x86_64-gnu-gcc` | Hurd cross gcc |
| `HURDBOX_PODMAN_CACHE` | `/tmp/opencode/hurdbox-podman-cache` | Cached Podman/gVisor/agent-image artifacts |
| `HURDBOX_PODMAN_ARTIFACT_DIR` | cache `artifacts/` | Override directory with `podman`, `conmon-hurd`, `catatonit` |
| `HURDBOX_PODMAN_STAGE_TGZ` | cache `gvisor-stage.tgz` | Override gVisor stage tarball |
| `HURDBOX_PODMAN_IMAGE_TAR` | cache `agent-image.tar` | Override preloaded Linux agent image tar |
| `HURDBOX_PODMAN_AUX_DISK_GB` | unset | Optional ext2 aux disk size for Podman cells (mounted at `/opt/hurdbox`) |
| `HURDBOX_PODMAN_MIN_FREE_MB` | `256` | Podman preflight fails below this free MB on `/opt/hurdbox` |
| `HURDBOX_PODMAN_WARN_FREE_MB` | `512` | Podman preflight warns below this free MB on `/opt/hurdbox` |
| `HURDBOX_GVISOR_REF` | `hurdbox-cell` | gVisor branch/ref staged by `deploy-podman.sh` |
| `HURDBOX_CRUSH_LINUX_BIN` | `/usr/bin/crush` | Linux Crush binary staged into Podman cells |
| `SCRATCH` | `/tmp/opencode/hurdbox` | Throwaway VM/staging state |

Policy directory files (`policy`, `secrets`) and per-cell policy files must resolve
outside the shared workspace, so a sandbox cannot change its own policy. Secrets
are refused unless the file mode is `0600`.

### Network security postures

A new workspace (a folder not yet used with hurdbox) prompts for one of three
network postures and saves the choice under the host config directory:

| Choice | Preset value | Behavior |
|---|---|---|
| Allow all | `allow-all` | Every outbound destination is allowed through the proxy. |
| Default allowlist | `default-allowlist` | Default deny, with common AI provider endpoints allowed. This mirrors Docker Sandbox's `default-ai-services` bundle. |
| Deny all | `deny-all` | Every destination is denied unless explicitly allowed by a rule. |

Pressing Enter at the prompt selects `default-allowlist`. The choice is per
canonical workspace path, stored outside the workspace so a sandbox cannot
change it. `hurdbox policy preset [PRESET]` selects or shows it, and
`hurdbox policy list` shows the workspace preset plus the rules in
`$HURDBOX_PROXY_CONFIG/policy`. Non-interactive runs on a new workspace should
set `HURDBOX_PROXY_POLICY` explicitly or run `hurdbox policy preset PRESET`
first.

The `default-allowlist` preset allows these hosts (patterns match the domain and
subdomains):

```text
**.chatgpt.com
**.oaistatic.com
**.oaiusercontent.com
**.openai.com
api.anthropic.com
api.perplexity.ai
cdn.openaimerge.com
chatgpt.com
gemini.google.com
generativelanguage.googleapis.com
models.dev
nanoclaw.dev
platform.claude.com
play.googleapis.com
statsig.anthropic.com
```

The config policy file supports `allow HOST`, `deny HOST`, and `bundle NAME`
lines; deny rules win over allows. Named bundles are `default-ai-services`,
`package-managers` (PyPI, npm, Go, crates.io), and `code-hosts` (GitHub and raw
GitHub content), so package/code access can be enabled without widening the
default AI posture. `HURDBOX_PROXY_POLICY` overrides the preset for one cell,
and `HURDBOX_PROXY_POLICY_FILE` replaces the config policy file for one cell.

## Security model and limitations

- The subhurd boundary and host-side proxy are the isolation boundary. Guest root
  uses a published password and **is not a trust boundary**; never copy real
  provider keys or other secrets into a guest.
- The proxy buffers complete responses so it can scrub secrets; token-at-a-time
  streaming is not supported yet.
- Host files inside the workspace currently appear owned by `nobody:nogroup`
  because of the 9p UID/GID mapping; reads and writes still work.
- One throwaway VM is allocated per cell. VM lifecycle and cleanup are bounded and
  verified, including dead/unresponsive VM paths.
- Podman cells are experimental: the container runs rootful with `vfs` storage
  (no cgroups/checkpoint/port publishing), the container shares the Hurd VM's
  network (QEMU `restrict=on` still bounds host egress), and Podman Hurd drops the
  inherited OCI seccomp profile (there is no libseccomp on Hurd; gVisor machtrap is
  the sandbox boundary). Keep real provider keys on the host as with subhurd.
- Known issues and triage notes are tracked in
  [docs/ancillary-issues.md](docs/ancillary-issues.md).

## Testing

```sh
make help                 # list targets
make test-proxy           # host proxy fixture suite (TAP output)
make test-sandbox-egress  # fresh sandbox egress, policy, proxy, cleanup
make test-agent           # fixture agent launch wiring, same-path workspace, teardown
make test-agents          # real pi and crush runs: response, workspace edit, outside-file isolation
make test-sandbox-podman-cli # Podman CLI lifecycle (status/list/run/enter/down, TTY)
make test-sandbox-crash   # cleanup after a dead sandbox VM
make test-sandbox-wedge   # keepalive timeout and cleanup after a frozen VM

# Podman backend matrix (builds/stages artifacts on first use; needs Docker image):
make test-podman          # egress + CLI + fixture agent + Pi/Crush + crash + wedge
make test-podman-agents   # just the real Pi and Crush runs in Podman cells
make test-podman-capacity # preflight thresholds, failed-start/down cleanup, large-image aux disk
```

The existing `HURDBOX_CELL=podman make test-sandbox-egress` (and likewise
`test-agent`, `test-agents`, `test-sandbox-crash`, `test-sandbox-wedge`) runs a
single test against the Podman backend; `make test-podman` runs the full matrix.
Podman cells boot a fresh VM (~40 s) and preload the image tar; allow generous
timeouts.

Integration tests boot throwaway VMs under `SCRATCH`; inspect leftovers with
`make vm-list`. Run evidence is written under `results/` and is intentionally not
committed.

The upstream subhurd smoke test (run from `$SUBHURD`) still resolves
`~/src/hurdkit-4`, `~/src/overlayfs`, and `~/src/hkproc`. For local runs, point
those symlinks at the fork checkouts:

```sh
# from the hurdbox checkout
source scripts/env.sh
mkdir -p "$HOME/src"
ln -sfn "$HURDKIT" "$HOME/src/hurdkit-4"
ln -sfn "$OVERLAYFS" "$HOME/src/overlayfs"
ln -sfn "$HKPROC" "$HOME/src/hkproc"
HURDKIT_DIR="$HURDKIT" make -C "$SUBHURD" smoke SMOKE_OPTS='--no-deb'
```

## Repository layout

| Path | Contents |
|---|---|
| `bin/hurdbox` | CLI entry point |
| `scripts/sandbox.sh` | Cell backend dispatch, subhurd lifecycle, relays, cleanup |
| `scripts/sandbox-podman.sh` | Podman cell lifecycle, workspace mount, container/VM cleanup |
| `scripts/vm.sh` | Throwaway VM wrapper around hurdkit's `hurd_vm.sh` |
| `scripts/agent.sh`, `agents.d/` | Agent launcher and per-agent definitions (Hurd and Linux staging) |
| `scripts/deploy-subhurd.sh` | Builds/deploys the subhurd payload into a VM |
| `scripts/deploy-podman.sh`, `scripts/build-agent-image.sh`, `image/agent/` | Build/stage Podman/gVisor artifacts and preload the Linux agent image |
| `proxy/credproxy.py` | Host credential-injection and egress-policy proxy |
| `tests/` | Fixture and integration tests |
| `docs/` | Triage notes and filed issue writeups |
| `roots/`, `scripts/bootcell.py` | Retired early cell machinery, kept for history |

Changes needed by the sibling stack have been merged into the sibling forks
(`../hurd`, `../hurdkit`, `../subhurd-fork`, and `../hkproc-fork`).
