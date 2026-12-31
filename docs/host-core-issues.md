# Host-core implementation issues

New issues discovered during the Go host-core implementation. Older sibling issues
are tracked in `ancillary-issues.md`; this file is for Phase F findings. Each open
entry has a corresponding issue in the owning fork repository.

| Status | Area | Finding | Evidence / impact | Tracking |
|---|---|---|---|---|
| Open, worked around in hurdbox | `node-hurd` / interactive agents | Hurd Node can complete Pi output and then abort in `node::ResetStdio()` when attached to a PTY (`exit 255`, assertion at `../src/node.cc:680`). Noninteractive agent runs now use pipes, but PTY-backed interactive sessions need the runtime fix. | Real Pi fake-provider gate on 2026-12-31: `PI_RESPONSE_OK` followed by the ResetStdio assertion and native stack. | [venatiodecorus/node-hurd#3](https://github.com/venatiodecorus/node-hurd/issues/3) |

## Fixed during implementation (no open tracking issue)

- Cell ID and creation timestamp were initially lost by value-copying in state
  creation; covered by lifecycle unit tests and real cell metadata assertions.
- Subhurd splice SSH `ProxyCommand` initially omitted the leading `ssh`; the
  real subhurd gate now exercises it.
- Daemon client startup and runtime locks were separated to avoid self-deadlock.
- Failed-up rollback deleted the logs referenced by its error. Logs are now
  preserved under `$SCRATCH/failures/` before cleanup.
- Agent staging scripts derived the wrong sibling root in worktrees; they now
  honor `HURDBOX_ROOT` and report missing runtime inputs explicitly.
- Noninteractive agent runs use pipes instead of a PTY (Hurd Node stdio
  compatibility) and latch early client EOF until the late-created stdin pipe
  exists, preventing startup hangs after slow VM boots.
- The cell-list down-arrow panic was caused by `clampSelections` using a value
  receiver, so the clamped selection was discarded before View indexed the
  slice. It now uses a pointer receiver and has a model regression test.
- TUI-created cells can now stage an agent (Pi by default); Enter launches that
  agent or reattaches to its active run, while `s` opens the explicit raw shell.
  Existing-cell runs are tracked, restricted to one active run, and preserve
  the cell after agent exit. CLI `sandbox up --agent` and `agent run --cell`
  expose the same behavior. Stage hooks inherit the resolved sibling root via
  `HURDBOX_ROOT`, so linked-worktree TUI creation can stage Pi/Crush.
- Worktree TUI creation initially resolved sibling checkouts under
  `.worktrees/` and failed to find hurdkit's 9p server. Repository discovery now
  follows the linked worktree's `.git` pointer for siblings while keeping
  manifests/assets in the current worktree; a real TUI create/down PTY gate
  reproduces the original failure without `HURDBOX_ROOT`.
- Form submission mutated a value copy, leaving the create screen open after
  the request. Submission now closes the form immediately, exposes a busy state,
  and is covered by a stub-API test asserting exactly one config save and Up.
- Concurrent independent daemons could choose the same 9p or QEMU SSH port
  before either listener bound. Startup now retries with a fresh allocation,
  including QEMU's `Could not set up host forwarding rule` error form.
- Per-invocation `HURDBOX_AGENTS_DIR` values are forwarded in run/list requests,
  so custom manifests work even when the daemon started with different env.
- Per-invocation resource/proxy/Podman overrides are now carried in cell create
  requests. A non-nil request environment is a snapshot: absent keys are unset
  for that invocation rather than inherited from the daemon's previous caller.
- Attach completion now selects on both output changes and run completion, so
  attached clients receive exit frames promptly after the final output.
- Output history is capped at 8 MiB per run with a replay-gap marker, and only
  ended runs are evicted from the 100-entry run history.
- Podman image references are read from the installer's dedicated ref file,
  not parsed from combined warning output; fresh-cell SSH mount now has three
  bounded attempts plus `showtrans` verification after a dropped first login.
- `make build` writes a temporary binary and atomically renames it, avoiding
  `Text file busy` failures when rebuilding while a daemon is running. Temp
  names are unique per invocation so parallel matrix builds cannot race.
- The client checks the daemon's build version after upgrades and gives a clear
  restart instruction instead of silently reusing old code.
- Agent attach replay/subscriber delivery could duplicate or drop output,
  stdin writes could block run completion under the run lock, and `Wait` could
  close pipes before their final output drained. Ordered in-memory history,
  unlocked writes, and drain-before-reap fix these paths, with unit regressions.
- Frozen process teardown now sends `SIGCONT` after `SIGTERM`, matching QEMU's
  required behavior and the legacy VM wrapper.
