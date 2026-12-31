# hurdbox — sbx-style agent sandboxes on GNU Hurd subhurds

hurdbox runs coding agents (opencode, pi, crush, ...) in isolated Hurd **subhurds**: one
`hurdbox <agent>` invocation opens the current directory inside a fresh subhurd with the
agent running, LLM credentials proxied on the host, and network policy enforced — the Docker
Sandboxes (sbx) model with a subhurd as the cell. Design, ground-truth survey and phases:
PLAN.md.

- Local fork checkouts are configured by `scripts/env.sh` (override via env vars):
  `HURDKIT=../hurdkit` (VM images, cross toolchain), `HURD=../hurd` (Hurd fork source),
  `SUBHURD=../subhurd-fork` (subhurd toolkit and artifacts), `OVERLAYFS=../overlayfs`
  (translator), `HKPROC=../hkproc-fork` (hardened proc), `CRUSH=../crush-hurd`
  (native Hurd Crush port), `PODMAN=../podman` and `GVISOR=../gvisor` (Podman and
  gVisor Hurd forks used by `HURDBOX_CELL=podman`, with `HURDBOX_HURD_GO=../hurdkit-go`
  and `HURDBOX_HURD_CC` for their Hurd cross-builds). Never edit these sibling repos from here.
- Images: `make -C ../hurdkit packages` for the stock image; `make -C ../hurdkit hurd-vm-image`
  for the virtio image (hurdkit kernel, 9pfs, SMP) — subhurd and directory-mapping work wants
  the latter.
- Before touching the VM, load a hurdkit skill by ID:
  - `@CROSS_TESTING` to boot the VM, copy a binary in and run it
  - `@CROSSCOMPILING` to build on the host with the cross toolchain
  - `@BOOT` only when the image pipeline itself must change
  - `@DRIVER_DEBUGGING` when the guest is wedged with SSH dead (serial-log and QEMU-monitor
    forensics)
- Boot throwaway VMs with this repo's `scripts/vm.sh` (`make vm-up`, `make vm-run CMD='...'`,
  `make vm-down`). It boots an overlay of a hurdkit image (stock image → `MODE=rumpdisk`)
  with scratch under `/tmp/opencode/hurdbox`. Always `make vm-down` when done. Multiple VMs
  can run at once via instances:
  - Select an instance with `VM_NAME=<name>` (alias `NAME=`; letters/digits/`.`/`_`/`-` only).
    Default is `hurdbox`: SSH port 3350, state flat under `$SCRATCH`. A named instance keeps
    its state under `$SCRATCH/<name>/` and derives a deterministic SSH port in 3800-4199 from
    the name (`cksum` hash), so separate shells/agents agree without coordination. Set
    `SSH_PORT=<n>` explicitly to override; then pass the same `SSH_PORT=` on every later
    command for that instance.
  - Every subcommand acts only on the selected instance: `up`, `down`, `status`, `run`, `ssh`,
    `put`, `get`, `putdir`. `scripts/vm.sh list` (or `make vm-list`) shows all instances.
    `down` removes only that instance's overlay/pid (serial log kept); always down every
    instance you booted when done.
  - The default port and named range are deliberately disjoint from node-hurd's (3344,
    3400-3799): both repos can drive VMs side by side. Same rule for host services: if
    node-hurd's 9p server is on 10.0.2.2:1564, run ours on a different port.
  - Boot-time settings are per-instance env at `up` time, recorded in the instance's
    `vm.meta`: `BASE_IMG=` (default `hurd.packages.qcow2`; `hurd.vm.qcow2` auto-selects
    `MODE=virtio`, anything else `rumpdisk`), `MODE=`, `RAM_MB=` (default 4096), `CPU_NUM=`
    (default 1; the SMP `hurd.vm.qcow2` image takes 2), `QEMU_EXTRA=`. Changing them later
    does not reconfigure a running instance — down/up it.
  - Examples:
    ```
    VM_NAME=sbx CPU_NUM=2 BASE_IMG=$HURDKIT/img/hurd.vm.qcow2 ./scripts/vm.sh up
    VM_NAME=sbx ./scripts/vm.sh run 'uname -a'
    make vm-list
    VM_NAME=sbx ./scripts/vm.sh down
    ```
- Subhurd sandboxes now build on the hurdkit-org subhurd stack — three sibling
  repos (all built on this machine, all read-only-for-us, same patch discipline
  as hurdkit): `../subhurd-fork` (the toolkit: overlayfs-backed subhurd roots,
  lifecycle, eth-mux networking, masking, subhurd-top inspection; run
  `PATH=$HOME/opt/x86_64-gnu/bin:$PATH make HURDKIT_DIR=$PWD/../hurdkit HURD=$PWD/../hurd` there),
  `../overlayfs` (the translator; `make overlayfs.static`), `../hkproc-fork`
  (hardened proc; `PATH=$HOME/opt/x86_64-gnu/bin:$PATH make CC=$HOME/opt/x86_64-gnu/bin/x86_64-gnu-gcc`).
  `~/src/{overlayfs,hurdkit-4,hkproc}` are symlinks into `~/dev/irc/` for the
  subhurd smoke test's hardcoded paths (`hurdkit-4` to the hurdkit fork, `hkproc`
  to `hkproc-fork`). The old hand-rolled cell machinery
  (`roots/`, `scripts/bootcell.py`, the template/dd/aux-cycle flow) is retired
  — see PLAN.md's architecture table.
- Subhurd cell deployment is handled by the Go binary (`bin/hurdbox`), which builds
  `boot` in scratch from `$HURD` with the subhurd fork's patches only. Set
  `BOOT=/absolute/path/to/boot` to deploy an already built replacement.
- Subhurd ground truth is upstream Hurd, not hurdkit (hurdkit has no subhurd code yet):
  the `boot` program, the `release/servers.boot` boot script, and `doc/hurd.texi`
  ("Server Bootstrap" / "Recursive Bootstrap") in hurdkit's pinned `3p/hurd` checkout
  (read-only; never edit `../hurdkit/3p`). Unprivileged subhurds only (Hurd 0.9+) — a
  privileged subhurd can see and kill every task on the system, so sandboxes never boot
  privileged. Subhurd roots must be separate stores: two ext2fs translators on one store
  corrupt it.
- `../node-hurd` (the Node.js port) is the source of this repo's `scripts/vm.sh` and of node
  binaries for agent runtimes. Its scratch/ports are disjoint from ours; consult its PLAN.md
  appendix for Hurd guest quirks that bite agents (no `/proc/self`, no inotify, ~16-20 ms
  timers, `ulimit -n 1024`). Guest crashes print to the serial console and the task is
  killed: the crash channel is `$SCRATCH/<instance>/vm-serial.log` — `grep 'killing task'`.
  Crash+fork storms can wedge the whole guest (SSH banner-exchange timeouts); the fix is
  reboot, not patience.
- Guest root is root with a published weak password ("hurdkit"): it is not a trust boundary.
  Isolation comes from the subhurd boundary plus host-side proxying — never rely on the
  motherhurd for secrecy.
- hurdkit org repos (`github.com/hurdkit/*`): changes are developed in a separate local fork
  and handed over as patches. Never push from here, and never edit `../hurdkit`'s `3p/`
  checkouts.
- Hurd's ABI constants (errno, signals, `PROT_*`, `MAP_*`, `RLIMIT_*`) have different numeric
  values than Linux's. Use header names, never numbers (`../node-hurd/PLAN.md` Appendix A).
