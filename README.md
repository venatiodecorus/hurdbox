# hurdbox

Sandbox coding agents on GNU Hurd.

`hurdbox <agent>` starts a fresh, unprivileged Hurd **subhurd** cell for a project
directory, maps that directory into the cell at the same absolute path, runs the
agent inside it, and tears the cell and its dedicated VM down when the agent exits.
LLM provider credentials and network policy stay on the host.

The goal is the Docker Sandboxes (`sbx`) model, using a Hurd subhurd as the cell.

> Early prototype. The end-to-end flow is verified with [Pi](https://pi.dev) on the
> Hurd Node.js port; Linux-native `opencode` and `crush` binaries do not yet run on
> Hurd. APIs and environment variables may change.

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
| `../node-hurd` | — | Node.js binaries for the Pi agent runtime |

If your checkouts are elsewhere, set the paths explicitly, for example:

```sh
export HURDKIT=/path/to/hurdkit
export HURD=/path/to/hurd
export SUBHURD=/path/to/subhurd-fork
export OVERLAYFS=/path/to/overlayfs
export HKPROC=/path/to/hkproc-fork
```

These local checkouts are temporary: once the distribution image carries the
subhurd/overlayfs/proc stack directly, they will no longer be required.

Host tools: Linux with KVM, QEMU, OpenSSH (`ssh`/`scp`), OpenBSD `nc`, `python3`,
`make`, `git`, `patch`, `tar`, and standard coreutils. See [AGENTS.md](AGENTS.md)
and the sibling repositories for building the VM image and stack artifacts.

State defaults to `/tmp/opencode/hurdbox` (override with `SCRATCH`).

## Quick start

```sh
# Put the CLI on PATH (or call ./bin/hurdbox directly)
export PATH="$PWD/bin:$PATH"

# Configure host-side policy and credentials (stored in ~/.config/hurdbox)
hurdbox policy default deny
hurdbox policy allow api.anthropic.com
hurdbox secret set api.anthropic.com   # key is read from stdin; file is chmod 0600

# Run an agent in the current directory
hurdbox pi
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
to each cell, so `sandbox down` can safely collect and verify cell residue.

### Available agents

```sh
hurdbox agents
```

Agent definitions live in `agents.d/<agent>.sh` (overridable with
`HURDBOX_AGENTS_DIR`). A definition sets `AGENT_CMD`, `AGENT_ENV`, `AGENT_MASKS`,
and optionally `AGENT_PRELUDE` and an `agent_stage` function. The Pi definition
stages the Hurd Node.js tarball from `../node-hurd/dist` (or
`HURDBOX_NODE_HURD_TARBALL`) and the installed Pi bundle from
`~/.pi/agent/install/releases/<version>/node_modules` (or `HURDBOX_PI_MODULES`).

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `HURDBOX_CONFIG` | `~/.config/hurdbox` | Host policy/secrets directory |
| `HURDBOX_PROXY_CONFIG` | unset | Opt a cell into a specific proxy config directory |
| `HURDBOX_PROXY_POLICY` | `deny-all` | Preset: `allow-all`, `balanced`, or `deny-all` |
| `HURDBOX_PROXY_POLICY_FILE` | unset | Per-cell policy file replacing `policy` |
| `HURDBOX_PROXY_UPSTREAM_SCHEME` | `https` | Use `http` only with local fixtures |
| `HURDBOX_MASK_FILE` | unset | Extra host file of paths to mask during cell boot |
| `HURDBOX_AGENTS_DIR` | repo `agents.d/` | Alternate agent definitions directory |
| `HURDKIT` | `../hurdkit` | Hurdkit fork checkout (images, toolchain, keys) |
| `HURD` | `../hurd` | Hurd fork source (boot build and sibling rebuilds) |
| `SUBHURD` | `../subhurd-fork` | Subhurd fork checkout (tools and prebuilt cell artifacts) |
| `OVERLAYFS` | `../overlayfs` | overlayfs checkout (`overlayfs.static`) |
| `HKPROC` | `../hkproc-fork` | hkproc fork checkout (optional runtime; smoke test) |
| `SCRATCH` | `/tmp/opencode/hurdbox` | Throwaway VM/staging state |

Policy directory files (`policy`, `secrets`) and per-cell policy files must resolve
outside the shared workspace, so a sandbox cannot change its own policy. Secrets
are refused unless the file mode is `0600`.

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
- Known issues and triage notes are tracked in
  [docs/ancillary-issues.md](docs/ancillary-issues.md).

## Testing

```sh
make help                 # list targets
make test-proxy           # host proxy fixture suite (TAP output)
make test-sandbox-egress  # fresh sandbox egress, policy, proxy, cleanup
make test-agent           # agent launch, same-path workspace, teardown
make test-sandbox-crash   # cleanup after a dead sandbox VM
make test-sandbox-wedge   # keepalive timeout and cleanup after a frozen VM
```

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
| `scripts/sandbox.sh` | Cell lifecycle, workspace mount, relays, cleanup |
| `scripts/vm.sh` | Throwaway VM wrapper around hurdkit's `hurd_vm.sh` |
| `scripts/agent.sh`, `agents.d/` | Agent launcher and per-agent definitions |
| `scripts/deploy-subhurd.sh` | Builds/deploys the subhurd payload into a VM |
| `proxy/credproxy.py` | Host credential-injection and egress-policy proxy |
| `tests/` | Fixture and integration tests |
| `docs/` | Triage notes and filed issue writeups |
| `roots/`, `scripts/bootcell.py` | Retired early cell machinery, kept for history |

Changes needed by the sibling stack have been merged into the sibling forks
(`../hurd`, `../hurdkit`, `../subhurd-fork`, and `../hkproc-fork`).
