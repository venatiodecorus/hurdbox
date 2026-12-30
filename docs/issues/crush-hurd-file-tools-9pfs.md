# crush-hurd: file tools do not persist through Hurdbox 9pfs workspace

> **Status: RESOLVED (2026-12-29) in crush-hurd `d26d245`.**
>
> Root cause confirmed: Hurd `O_NOFOLLOW` adds `O_NOTRANS`, and libdiskfs/9pfs
> suppress the translator lookup on the final component when `O_NOTRANS` is
> set. Go's `os.Root` opens every component with `O_NOFOLLOW` from `/`, so at
> the workspace mount point it opens the underlying directory node rather than
> the 9pfs translator port; relative writes then stay underneath and never
> reach the host 9p server. Absolute opens and shell redirection cross the
> translator normally.
>
> Fix: `internal/fsext/create.go` adds `createNoFollowHurd` for Hurd. It
> rechecks `ResolvePath`, creates/opens the parent by absolute path (which
> crosses translator mounts), verifies the handle with `sameDir`, and uses the
> shared `openChildFile` no-follow final open. The `shortcut:` comment records
> the unpinned parent-component swap window; Linux behavior is unchanged.
>
> Verification: Hurdbox `tests/test-agent-request.sh` passes with the
> `if agent == "crush":` bash workaround removed; a temporary Hurdbox run
> driving Crush's `edit` simple and `edit` batch (`edits`) through the same
> proxy persisted both edits to host `host-file` and kept the outside sentinel
> unreadable. Crush Linux tests pass, Hurd cross-built test binaries compile,
> and `internal/fsext.test` passes in the Hurd VM. Underlying root-relative
> `os.Root`/`O_NOFOLLOW` mount-point semantics remain a Hurd Go port caveat.

Handoff for the `crush-hurd` agent to fix Hurdbox ancillary issue #49.

## Summary

Crush's built-in `write` (and likely `edit`/`edit_batch`) tools report success in
the cell but the file does not appear in the host-backed 9pfs workspace when
Crush runs under `hurdbox crush`. Crush's `bash` tool writes through the 9p
mount correctly, and Pi's write tool on Hurd does too. Reading a file outside
the mounted workspace correctly fails, so this is a write-path issue rather
than a general sandbox escape.

This breaks the normal Crush workflow in Hurdbox: an agent can ask Crush to
write/edit a file and Crush says it succeeded, but the host checkout is
unchanged.

## Environment

- `crush-hurd` checkout: `~/dev/irc/crush-hurd`, branch `hurd`, HEAD `c9ad373`
  (`fix: enable SQLite locking/WAL on Hurd, document port and Go Setctty patch`)
- Build: `./scripts/build-hurd.sh` (Go Hurd port at `~/dev/irc/hurdkit-go`,
  cross prefix `~/opt/x86_64-gnu`, output `build/crush-hurd`)
- Hurdbox checkout: `~/dev/irc/hurdbox`
- Integration harness: `bash ~/dev/irc/hurdbox/tests/test-agent-request.sh`
  (also `make -C ~/dev/irc/hurdbox test-agents`)
- The harness boots a fresh Hurd subhurd via `hurdbox crush`, mounts the host
  workspace over `/hurd/9pfs` at the same absolute path, and supplies a
  deterministic fake OpenAI-compatible provider through `credproxy.py`.

## Observed failure

With the fake provider issuing a `write` tool call:

```json
{"file_path": "/tmp/opencode/.../workspace/agent-edit.txt",
 "content": "from-crush\n"}
```

the tool returned success to the agent:

```text
<result>
File successfully written: /tmp/opencode/.../workspace/agent-edit.txt
</result>
```

but after the harness exited/teardown:

- the host workspace still contained only the pre-existing `host-file`;
- `agent-edit.txt` did not exist on the host;
- no temp file was left in the host workspace or scratch tree;
- the same fake-provider flow using Crush's `bash` tool
  (`printf 'from-crush\n' > <same path>`) did create the host file correctly.

The `view` call for the outside-workspace sentinel correctly returned:

```text
File not found: /tmp/opencode/.../parent/outside-secret.txt
```

so paths outside the mount are still hidden.

## Reproduction

Hurdbox currently has a temporary workaround in
`tests/fake_provider.py::_decision()` that routes Crush's edit through its
`bash` tool because of this bug. To reproduce the failure:

1. In `~/dev/irc/hurdbox/tests/fake_provider.py`, disable the
   `if agent == "crush":` bash branch in `_decision()` so Crush gets the
   `write` tool call (the same path used for Pi).
2. Rebuild/rereun:

   ```sh
   bash ~/dev/irc/hurdbox/tests/test-agent-request.sh
   ```

3. Expected failure:

   ```text
   crush: harness tool did not create host workspace file
   ```

Alternatively, a minimal Hurd-side probe can compare:
- `os.OpenRoot("/")` followed by `OpenRoot(...)` component-by-component to the
  workspace and `OpenFile("probe", O_CREATE|O_WRONLY, 0644)` (the
  `CreateNoFollow` path), versus
- `os.OpenFile(absolutePath, O_CREATE|O_WRONLY, 0644)` or
  `os.OpenRoot(workspacePath)` then `OpenFile`.

The former reports success while the host workspace does not change; the
absolute-path/shell route writes the host file.

## Suspected cause

Relevant code in `crush-hurd`:

- `internal/agent/tools/write.go` calls `writeTarget.replace(...)`.
- `internal/agent/tools/write_target.go` (`writeTarget.replace`) calls
  `fsext.ResolvePath(t.path)` and then `fsext.CreateNoFollow(t.physical, 0o644)`.
- `internal/fsext/create.go`:
  - `CreateNoFollow` starts at `os.OpenRoot("/")`;
  - `createNoFollow` walks every path component with
    `parent.OpenRoot(name)` and finally `openChildFile`/`dir.OpenFile(...)`.
- `internal/agent/tools/edit.go` and `internal/agent/tools/edit_batch.go` use the
  same `writeTarget.replace` path; `internal/agent/tools/download.go` also uses
  `fsext.CreateNoFollow`.

Hypothesis: on the Hurd Go port, the `os.Root` directory-handle walk uses
relative `openat` calls (`src/os/root_unix.go` →
`src/internal/syscall/unix/at_hurd.go` → `go_hurd_openat` in
`hurdkit-go/src/syscall/hurd/libc_hurd.c`). In the subhurd, the host workspace is
a 9pfs translator mounted at the workspace path. Walking from `/` via directory
handles can bypass/cross the 9pfs translator mount point and write into the
underlying guest overlay directory; the operation returns success, but the host
9p server never sees it. Absolute path opens (Pi/Node, shell redirection) do
cross the translator and land on the host.

The exact point of divergence still needs to be confirmed with the minimal
probe above. Check whether `os.OpenRoot("/")` + component `OpenRoot` hits the
underlying overlayfs directory, and whether starting at `OpenRoot(workspace)` or
using an absolute-path open reaches the 9pfs translator.

## Suggested direction

Prefer a fix in `crush-hurd`'s shared `fsext.CreateNoFollow` path (so `write`,
`edit`, `edit_batch`, and `download` are all fixed), and coordinate with the
Hurd Go port maintainers if `go_hurd_openat`/directory-handle semantics are the
underlying bug.

Options:

1. **Hurd-specific fallback in `CreateNoFollow`:** avoid the directory-handle
   walk on `runtime.GOOS == "hurd"`/`hurd` build tag. After absolute resolution
   and symlink checks, open the final path by absolute path with
   `O_NOFOLLOW`/appropriate flags, or open `os.OpenRoot(filepath.Dir(physical))`
   by absolute path (which should attach to the 9pfs translator) and create the
   basename with no-follow semantics.
2. **Fix the Hurd Go `openat`/directory-port path:** if Hurd's relative
   `openat` from a directory handle cannot cross translator mount points, fix
   `go_hurd_openat` or the x/sys/Hurd implementation; then `os.Root` works
   normally.
3. Keep existing symlink-race tests green (`internal/fsext/create_test.go`,
   `create_unix_test.go`) where practical; if a Hurd fallback cannot preserve a
   pointer-race guarantee, document that with a `shortcut:` comment and time
   window instead of silently weakening other platforms.

## Acceptance criteria

- `bash ~/dev/irc/hurdbox/tests/test-agent-request.sh` passes with Crush using
  the `write` tool (the temporary `if agent == "crush":` bash workaround removed
  from `tests/fake_provider.py`).
- `agent-edit.txt` appears on the host workspace with content `from-crush`.
- Outside-workspace sentinel remains unreadable; no sentinel content reaches
  provider traffic.
- `edit`/`edit_batch` against an existing host workspace file also persists
  (same `writeTarget.replace` path) and download writes (if tested) behave.
- Existing Crush tests for `internal/fsext` and `internal/agent/tools` pass on
  Linux and remain valid when cross-built for Hurd.
- Update `~/dev/irc/hurdbox/docs/ancillary-issues.md` #49 / remove the
  workaround once fixed.

## References

- Hurdbox ancillary issue #49: `~/dev/irc/hurdbox/docs/ancillary-issues.md`
- Hurdbox integration test: `~/dev/irc/hurdbox/tests/test-agent-request.sh`
- Fake provider: `~/dev/irc/hurdbox/tests/fake_provider.py`
- Crush port notes: `~/dev/irc/crush-hurd/HURD.md`, `PLAN.md`
- Hurd Go path code: `~/dev/irc/hurdkit-go/src/os/root_unix.go`,
  `src/internal/syscall/unix/at_hurd.go`, `src/syscall/hurd/libc_hurd.c`
