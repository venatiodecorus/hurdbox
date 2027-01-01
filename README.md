# hurdbox

Sandbox coding agents on GNU Hurd.

`hurdbox` is a Go CLI, daemon, and Bubble Tea TUI for running coding agents in
isolated Hurd **subhurd** cells. A fresh cell gets a dedicated throwaway Hurd VM,
the project directory mounted at the same absolute path, restricted networking,
and host-side LLM credential injection. The cell and VM are removed on teardown.
An experimental second backend runs a Linux agent container under gVisor inside
a dedicated Hurd VM (`HURDBOX_CELL=podman`).

The end-to-end flow is verified with Pi and Crush on both backends. Linux-native
`opencode` does not yet run on Hurd. APIs and environment variables may change.

## How it works

- **Go host daemon:** one daemon per `$SCRATCH` is auto-started by the CLI/TUI.
  It owns cells, QEMU VMs, 9p/proxy/relay services, agent runs, health probes,
  events, logs, and config/secrets. Clients use HTTP/JSON + SSE over a same-user
  Unix socket; interactive exec/attach uses a framed stream upgrade.
- **Cell boundary:** an unprivileged subhurd with an overlayfs root, or one
  rootful Linux container under gVisor in a dedicated VM. Each VM is disposable.
- **Workspace:** the host 9p server exports the selected directory. 9pfs mounts
  it in the cell at the chosen path, and agent runs use the same path as the host.
- **Credentials:** a per-cell Go proxy runs on the host. Cells receive dummy
  provider keys and `HURDBOX_PROXY_URL`; the proxy injects real keys only for
  allowlisted hosts, strips client auth headers, redacts secrets from responses,
  and writes an audit log.
- **Network:** QEMU user networking uses `restrict=on` and IPv6 disabled, with
  guestfwd relays only for the workspace 9p server and credential proxy.
- **Lifecycle:** `sandbox up/down/run/enter/status/list` and daemon-owned agent
  runs share one backend interface. Multiple cells, clients, and exec sessions
  are supported. Agent runs continue after CLI/TUI detach and can be reattached.
- **Restart:** a restarted daemon adopts live VMs/cells/services. Active streams
  are interrupted; cells and their logs/state remain inspectable.
- **TUI:** bare `hurdbox` in a TTY opens cells, create-cell/resource forms,
  agents and reattachable runs, live logs/events, policy/secrets editing, and
  recent workspaces. Cell creation stages the selected agent (Pi by default).
  Enter on a ready cell launches that cell's agent or reattaches to its active
  run; `s` opens a raw shell. Interactive sessions suspend the TUI, hand over the
  terminal, and restore it afterward.

Design and implementation status: [docs/host-core-spec.md](docs/host-core-spec.md).
New issues found during this work: [docs/host-core-issues.md](docs/host-core-issues.md).

## Requirements

Hurdbox uses sibling checkouts, expected next to this repository by default.
Paths can be overridden by environment variables; `HURDBOX_ROOT` selects the
checkout root when the binary is moved outside it.

| Sibling | Env var | Used for |
|---|---|---|
| `../hurdkit` | `HURDKIT` | VM images, keys, `hurd_vm.sh`, cross toolchain, and the 9p host server |
| `../hurd` | `HURD` | Hurd fork source for the subhurd boot build |
| `../subhurd-fork` | `SUBHURD` | Subhurd lifecycle tools and cell artifacts |
| `../overlayfs` | `OVERLAYFS` | `overlayfs.static` for cell roots |
| `../hkproc-fork` | `HKPROC` | Optional hardened proc used by the upstream smoke test |
| `../node-hurd` | — | Hurd Node.js tarball for Pi on subhurd cells |
| `../crush-hurd` | `CRUSH` | Native Hurd Crush binary (`build/crush-hurd`) |
| `../podman` | `PODMAN` | Podman Hurd fork (`hurdbox-cell`) for Podman cells |
| `../gvisor` | `GVISOR` | gVisor Hurd fork (`hurdbox-cell`) for Podman cells |
| `../hurdkit-go` | `HURDBOX_HURD_GO` | Hurd Go toolchain for Podman/gVisor builds |
| host cross gcc | `HURDBOX_HURD_CC` | x86_64-gnu cross gcc (default `~/opt/x86_64-gnu/bin/x86_64-gnu-gcc`) |

Host tools: Linux with KVM, QEMU, OpenSSH (`ssh`/`scp`), Go 1.27.5 or newer,
Python 3 (for hurdkit's 9p server), `make`, `git`, `patch`, `tar`, and standard
coreutils. Podman cells additionally need Docker on the host to build the agent
image if the cached tar is absent. State defaults to `/tmp/opencode/hurdbox`
(override with `SCRATCH`).

## Quick start

```sh
make build
export PATH="$PWD/bin:$PATH"

hurdbox                 # open the TUI (TTY only)
hurdbox pi              # Pi on the Hurd Node.js port
hurdbox crush           # native Hurd Crush
hurdbox agents          # list TOML agent manifests

# Per-workspace network posture (first use otherwise prompts interactively):
hurdbox config policy preset default-allowlist
hurdbox config policy preset allow-all
hurdbox config policy preset deny-all
hurdbox config policy list

# Host-specific rules and credentials (stored in ~/.config/hurdbox):
hurdbox config policy allow api.anthropic.com
hurdbox config secret set api.anthropic.com   # value read from stdin; file is 0600

hurdbox daemon status
hurdbox daemon stop       # refuses if cells exist; --force leaves cells for adoption
```

The agent gets dummy provider keys and OpenAI/Anthropic base URLs through
`HURDBOX_PROXY_URL`. Workspace edits land on the host. Noninteractive runs use
pipes; interactive sessions use a PTY. Agent completion includes bounded cell
teardown before the CLI exits.

### Manual sandbox lifecycle

```sh
hurdbox sandbox up mysandbox /path/to/project /workspace
hurdbox sandbox status mysandbox
hurdbox sandbox run mysandbox 'uname -a'
hurdbox sandbox enter mysandbox
hurdbox sandbox list --json
hurdbox sandbox down mysandbox
```

`up` defaults to the current directory mounted at `/workspace`. Useful flags:
`--backend subhurd|podman`, `--agent NAME` (stage an agent for Enter/`agent run
--cell`), `--policy PRESET`, `--policy-file PATH`,
`--cpu N`, `--ram MB`, `--aux-disk-gb N`, `--mask-file PATH`, and `--json`.
Backend and policy are persisted in the cell metadata, so later commands do not
need the environment repeated.

### Podman backend (experimental)

```sh
HURDBOX_CELL=podman hurdbox sandbox up mycell /path/to/project /path/to/project
hurdbox sandbox run mycell 'uname -a'
hurdbox sandbox enter mycell
hurdbox sandbox down mycell

HURDBOX_CELL=podman hurdbox pi
HURDBOX_CELL=podman hurdbox crush

# Larger images or staged agents: attach a per-cell 2 GB ext2 aux disk.
HURDBOX_CELL=podman HURDBOX_PODMAN_AUX_DISK_GB=2 \
  hurdbox sandbox up mycell /path/to/project
```

Podman deployment uses the sibling forks and caches artifacts under
`HURDBOX_PODMAN_CACHE` (default `/tmp/opencode/hurdbox-podman-cache`). The agent
image is preloaded with `podman load`; no registry pull is needed during cell
use. A prepared qcow2 of the Podman stack and loaded image is cached under
`cache/prepared` and reused by fresh cell VMs unless an aux disk is requested.
Unreferenced prepared images older than 24 hours are pruned during cache use.
Subhurd cells share their built `boot` and payload cache across scratch dirs via
`HURDBOX_SUBHURD_CACHE` (default `/tmp/opencode/hurdbox-subhurd-cache`). While cells exist, one pre-booted spare VM per
resource/backend configuration is kept and handed to the next cell (saving the
~6s `hurd_vm.sh` boot); it is stopped when the last cell goes down or the daemon
exits. Set `HURDBOX_NO_WARM_VM=1` to disable the spare pool. The container is long-lived with `--init --network=host`, workspace mounted
at the same absolute path, read-only `/opt/hurdbox/agents`, and explicit tmpfs
`/tmp` (except when the workspace itself is `/tmp`). `vfs` storage is reset after
failed starts and on down. `HURDBOX_PODMAN_MIN_FREE_MB` (default 256) and
`HURDBOX_PODMAN_WARN_FREE_MB` (default 512) enforce/warn about free space;
`HURDBOX_PODMAN_IMAGE_TAR` overrides the preloaded image.

#### Podman cell feature contract

One rootful container per disposable Hurd VM with `vfs` storage. Unsupported
features fail early instead of being silently ignored.

| Feature | Status |
|---|---|
| Privilege | Rootful only; rootless rejected |
| Storage | `vfs` only; no persistence across cell VMs |
| Image loading | Preloaded Linux agent image via `podman load` |
| Networking | `--network=host` or `--network=none`; no bridge/pasta/network namespaces |
| Port publishing | Rejected |
| cgroups / resource limits | Disabled; use VM `CPU_NUM`, `RAM_MB`, and aux disk |
| Seccomp | Unconfined; VM + gVisor machtrap is the boundary |
| Checkpoint / restore | Unsupported |
| Pods / multi-container | Not part of the cell isolation contract |
| Supervision | `podman stats` via runsc; `top` unsupported; `exec`/attach via conmon-hurd/runsc |

The VM boundary (QEMU `restrict=on`, disposable VM, CPU/RAM/aux controls) is the
isolation and resource boundary.

## Configuration

Default config directory: `~/.config/hurdbox` (override with `HURDBOX_CONFIG`;
`HURDBOX_PROXY_CONFIG` is accepted as an alias). It is daemon-owned and must be
outside the shared workspace.

- `config.toml`: defaults, policy, workspace presets, and recent workspaces.
- `secrets.toml`: host-to-secret map, always mode `0600`; values are never
  returned by the daemon API or displayed by the TUI.
- `agents/`: optional user TOML manifests. Repository `agents.d/*.toml` and
  `HURDBOX_AGENTS_DIR` provide additional/override manifests.

Example `config.toml`:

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
allow = ["api.example.com"]
deny = []
bundles = ["package-managers"]

[workspaces."/absolute/path/to/project"]
preset = "default-allowlist"

[ui]
recent_workspaces = ["/absolute/path/to/project"]
```

Presets are `allow-all`, `default-allowlist`, and `deny-all`. Named bundles are
`default-ai-services`, `package-managers`, and `code-hosts`; deny rules win over
allows. Per-cell line-based policy files support `allow HOST`, `deny HOST`,
`bundle NAME`, and `default allow|deny`, and must be outside the workspace.
Common environment overrides include `SCRATCH`, `HURDBOX_CONFIG`,
`HURDBOX_CELL`, `HURDBOX_PROXY_POLICY`, `HURDBOX_PROXY_POLICY_FILE`,
`HURDBOX_PROXY_UPSTREAM_SCHEME`, `CPU_NUM`, `RAM_MB`, `BASE_IMG`,
`HURDBOX_MASK_FILE`, `HURDBOX_AGENTS_DIR`, `HURDBOX_PODMAN_*`, and sibling repo
paths. CLI flags take precedence over request environment overrides, which take
precedence over config defaults. A request's environment is a snapshot and does
not leak into later invocations.

The default allowlist includes common AI endpoints (OpenAI, Anthropic, ChatGPT,
Gemini, Perplexity, models.dev, and related CDN/telemetry domains). The full list
and agent manifest schema are in [docs/host-core-spec.md](docs/host-core-spec.md).

## Security model and limitations

- The subhurd/VM boundary and host-side proxy are the isolation boundary. Guest
  root uses a published password and is not a trust boundary; never put real
  provider keys in a guest.
- Config/secrets are host-only, socket access is restricted to the same uid, and
  secret values never appear in API responses or the TUI.
- The proxy buffers complete responses to scrub secrets; token-at-a-time
  streaming is not supported yet.
- Workspace files can appear owned by `nobody:nogroup` due to 9p UID mapping;
  reads and writes still work.
- Podman cells are experimental and share the VM's network. QEMU `restrict=on`
  still bounds host egress; gVisor machtrap is the container sandbox boundary.
- Newly discovered runtime issues and their upstream tracking are in
  [docs/host-core-issues.md](docs/host-core-issues.md). Older Hurd stack issues
  are in [docs/ancillary-issues.md](docs/ancillary-issues.md).

## Testing

```sh
make help
make test-core                 # Go unit and in-process daemon tests
make test-core-cli             # real binary auto-start/restart/config/secrets
make test-go-subhurd           # up/run/enter/restart/down
make test-go-podman            # same-path workspace, tmpfs, TTY, cleanup
make test-go-egress            # subhurd restricted egress and proxy policy
make test-go-podman-egress     # Podman restricted egress
make test-go-crash             # subhurd dead-VM cleanup
make test-go-podman-crash      # Podman dead-VM cleanup
make test-go-wedge             # subhurd frozen-VM keepalive/cleanup
make test-go-podman-wedge      # Podman frozen-VM keepalive/cleanup
make test-go-capacity          # preflight, failed-start/reset, aux disk
make test-go-agent             # fixture manifest/proxy/detach/reattach (subhurd)
make test-go-podman-agent      # fixture agent on Podman
make test-go-cell-agent        # launch/relaunch agent in existing subhurd cell
make test-go-podman-cell-agent # launch/relaunch agent in existing Podman cell
make test-go-agent-pi          # real Pi on subhurd
make test-go-agent-crush       # real Crush on subhurd
make test-go-podman-agent-pi   # real Pi on Podman
make test-go-podman-agent-crush # real Crush on Podman
make test-go-tui               # real Bubble Tea PTY smoke test
make test-go-tui-create        # linked-worktree create/down regression
make test-go-matrix            # full matrix on both backends
```

Integration tests boot throwaway VMs under isolated scratch directories and use
deterministic local providers. Allow generous timeouts (VM boot plus artifact
staging). Evidence is written under `results/` and is not committed.

The upstream subhurd smoke test still uses `$SUBHURD` and the `~/src` symlinks
documented in [AGENTS.md](AGENTS.md).

## Repository layout

| Path | Contents |
|---|---|
| `cmd/hurdbox/` | Go CLI entry point and hidden daemon/proxy/relay/VM helpers |
| `internal/daemon/` | HTTP/SSE API, exec/attach, runs, health/log endpoints |
| `internal/lifecycle/` | Cell manager, VM boot, subhurd and Podman backends, staging |
| `internal/config/` | TOML config, policy, secrets, hot reload |
| `internal/proxy/` | Go credential/egress proxy |
| `internal/client/` | Unix-socket client, streams, SSE, terminal attachment |
| `internal/tui/` | Bubble Tea model and views |
| `agents.d/` | TOML agent manifests and staging scripts |
| `tests/` | Fixture providers and integration gates |
| `docs/` | Design, implementation progress, and issue tracking |
| `scripts/vm.sh` | Developer-only debug VM wrapper |

`bin/hurdbox` is generated by `make build` and intentionally not committed.
