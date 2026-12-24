# hurdkit/hurd#65 — filed 2026-12-23

https://github.com/hurdkit/hurd/issues/65, filed from the `venatiodecorus` account against
`hurdkit/hurd` (head `cd48233f` at filing time; the three cited files are unchanged since the
tested `8c97f643`). Reproducers: `tests/raw-store-bypass.sh`, `tests/repro-nested-store-copy.sh`
and `tests/issue-repro.sh` on worktree branch `triage-23`; run logs under
`.worktrees/triage-23/results/`. Everything below the line is the issue text as posted.

---

## Summary

When `ext2fs` is started as root on a *regular file* that lives on another ext2fs, it does
not read or write that file through the filesystem holding it. libstore's default open path
asks the backer for the file's storage (`file_get_storage_info`), ext2fs answers with the
file's **raw block runs on its own underlying device**, and the new translator gets a
`remap` store straight onto the disk. The backer is neither flushed nor invalidated nor
told. From then on the same bytes are reached through two incoherent paths:

- anything that goes through the backer (`cat`, `cp`, `dd`, `cmp`, `mmap`, `e2fsck`,
  `debugfs`) is served the backer's cached pages, which do not contain what the nested
  ext2fs wrote;
- the nested ext2fs sees only the disk, which does not contain what was written through the
  backer and not written back yet;
- when the backer does write back, its cached pages overwrite whatever the nested ext2fs
  had put on those blocks.

We hit this while building subhurd root images on a file-backed store: a template built
through a nested ext2fs compared byte-identical to its `dd` copy, the copy came up without
the built content while the original came up fine. The behaviour is not specific to this
tree: it reproduces identically with Debian's ext2fs, and the handler dates from 1995.

## Environment

| | hurdkit image (`hurd.vm.qcow2`) | stock Debian image |
|---|---|---|
| kernel | `GNU-Mach 1.8/Hurd-0.9` (hurdkit, 2 vCPUs) | `GNU-Mach 1.8+git20260224-up-amd64` (rumpdisk, 1 vCPU) |
| `/hurd/ext2fs` | built from this repository at `8c97f643` | Debian `hurd 1:0.9.git20261028-5+b1` |
| e2fsprogs | 1.47.4 | 1.47.4 |

Backers tried: the root ext2fs (`part:2:device:wd0`) on both images, and a separate ext2
disk (`/dev/wd1`, mounted at `/aux`) on the hurdkit image. Results are identical in all
three configurations.

## Reproducer

As root, about a minute, on any ext2fs:

```sh
cd "$(mktemp -d /root/rawstore.XXXXXX)"
dd if=/dev/zero of=img bs=4096 count=4096 status=none && mke2fs -F -q img && sync
md5sum img | cut -c1-12
# -> 994e71484dd1        (the value will differ)
mkdir m && settrans -ca m /hurd/ext2fs --sync "$PWD/img"
echo hello > m/hello && settrans -g m
md5sum img | cut -c1-12
# -> 994e71484dd1        unchanged: the write went to the disk, not to this file's cached pages
dd if=img of=copy bs=1024k status=none && sync && sleep 5
mkdir c && settrans -ca c /hurd/ext2fs "$PWD/copy" && ls c
# -> lost+found          the copy is a faithful copy of the backer's stale view
settrans -g c && sleep 1
settrans -ca c /hurd/ext2fs "$PWD/img" && ls c
# -> hello lost+found    hello *is* on the disk
settrans -g c
```

`--sync` only takes the nested ext2fs's own write-back delay out of the demonstration; with
default options the same state is reached once that translator syncs.

## Same block, two answers

Root-directory block of the image, read through the backer and read straight from the
device (through an independent `storeio` translator, so no ext2fs cache is involved).
Demonstration D2 of the script at the end of this report, aux disk:

```
RESULT D2: inner root-dir block 132 (4096 bytes) lives at byte 137138176 on /dev/wd1
RESULT D2: image UUID via backer: e93fa7754f4e4889ab72dfa65516ca80 | via raw device: e93fa7754f4e4889ab72dfa65516ca80
   backer                 b'\x02\x00\x00\x00\x0c\x00\x01\x00.\x00\x00\x00\x02\x00\x00\x00\x0c\x00\x02\x00..\x00\x00\x0b\x00\x00\x00\xe8\x0f\n\x00lost+found\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00'
   raw device             b'\x02\x00\x00\x00\x0c\x00\x01\x00.\x00\x00\x00\x02\x00\x00\x00\x0c\x00\x02\x00..\x00\x00\x0b\x00\x00\x00\x14\x00\n\x00lost+found\x00\x00\x0c\x00\x00\x00\xd4\x0f\x05\x00hello\x00\x00\x00\x00\x00\x00\x00'
```

The UUID line is there to show the raw block really is this image's.

## Three failure modes

All three from the script at the end of this report, identical on both images.

**1. Stale reads through the backer.** After the nested ext2fs wrote `hello` and exited:

```
RESULT D1: backer md5 before nested write: e513df9a4a54, after: e513df9a4a54
RESULT D1c: fresh ext2fs on the ORIGINAL sees: [hello lost+found ]
```

`e2fsck` and `debugfs` are affected too, since e2fsprogs uses plain file I/O. On a 64 MiB
image that had just been populated with 32 MiB through a nested ext2fs, `e2fsck -fp`
reported the pre-population state — `11/16384 files, 525/16384 blocks` — because that is
what the backer served it.

**2. Copies are stale, or not yet on disk.** The flow that hit us is a template build followed by a copy (second script at the end of this report): create a 64 MiB image, populate it with ~32 MiB through a nested ext2fs, unmount that, `e2fsck -fp`, `dd` the image to a copy, `sync`, `cmp`, then mount the copy and the original with fresh ext2fs instances. Output, on the aux disk:

```
/aux/t23flow/tpl.store: 11/16384 files (0.0% non-contiguous), 525/16384 blocks
RESULT precheck: cmp IDENTICAL
RESULT mount-copy: CONTENT WRONG (0 hashes, ls: lost+found )
RESULT mount-original: CONTENT OK
RESULT D1a: copy mounted before the backer wrote it back: mount FAILED (panic: get_hypermetadata: bad magic number 0xfbaf (should be 0xef53))
```

A copy made through the backer is a copy of the stale view, so it comes up as the old
image. And `sync` does not close the gap for a raw reader: the copy's blocks are not always
on the device when `sync` returns, so mounting it right away can panic as in the last line.
That happened in 4 of a few dozen attempts made immediately after `sync` (magic values
seen: `0`, `0xb541`, `0x5a85`, `0xfbaf` — zeros or fragments), and in none of 8 attempts
preceded by a 3–5 s pause.

**3. The backer's write-back corrupts the nested filesystem.** A page of the image written
through the backer and left dirty, then the nested ext2fs writes the same block to disk,
then the backer writes its page back:

```
RESULT D3: backer now holds a dirty zero page for inner block 132 (no sync)
RESULT D3: nested fs on disk after its own writes: [a b lost+found ]
RESULT D3: nested fs after the backer's write-back: [ls: reading directory 'm': Input/output error ]
RESULT D3: e2fsck -fn (through backer): e2fsck 1.47.4 (6-Mar-2025);Directory inode 2, block #0, offset 0: directory corrupted;Salvage? no;;e2fsck: aborted;;img2: ********** WARNING: Filesystem still has errors **********;;
```

A nested filesystem that was consistent on disk is damaged by the backer's normal
write-back. In a template-build flow this is the `dd if=/dev/zero` creation page landing on
top of what the nested ext2fs wrote afterwards.

## Code path

Line numbers are at `8c97f643`, the commit the first image was built from; these three files are unchanged at `cd48233f`.

1. `ext2fs` opens its store through `diskfs_init_main` → libstore [`store_open`](https://github.com/hurdkit/hurd/blob/8c97f6435dbf2b60c103bed02a89b0903e086a6e/libstore/open.c#L32-L61). That first tries
   [`store_create`](https://github.com/hurdkit/hurd/blob/8c97f6435dbf2b60c103bed02a89b0903e086a6e/libstore/create.c#L34-L52), which sends `file_get_storage_info`; only if that fails does `store_open` fall back to plain file I/O.
2. ext2fs implements that RPC for regular files in [`diskfs_S_file_get_storage_info`](https://github.com/hurdkit/hurd/blob/8c97f6435dbf2b60c103bed02a89b0903e086a6e/ext2fs/storeinfo.c#L27-L131): it enumerates the file's blocks and answers with a
   [`store_remap` of a clone of the filesystem's own store](https://github.com/hurdkit/hurd/blob/8c97f6435dbf2b60c103bed02a89b0903e086a6e/ext2fs/storeinfo.c#L106-L110), restricted to those runs. Callers not in uid 0 get the store marked
   `STORE_INACTIVE` unless `store_is_securely_returnable`; root gets it live.
3. The new ext2fs therefore does all data I/O as `device_read`/`device_write` on the backer's
   device. The backer's file pager is never consulted again, and nothing in step 2 flushes or drops
   the pages it may hold for that file, or records that the file is now being modified underneath it.

e2fsprogs does not use libstore, so it takes the opposite path (plain I/O through the backer) —
which is why the two kinds of tool disagree about the same image.

## Why this matters for subhurds

Booting a subhurd from an image file is exactly this configuration: the subhurd's root
ext2fs modifies the image on the raw disk while the motherhurd's filesystem still holds
whatever it cached for that file. Every motherhurd-side tool then works on stale bytes —
`e2fsck` before a boot, `cp`/`dd` to clone a root, `cmp` to verify one — and any write
through the motherhurd's filesystem (creating the image, appending a key, truncating) is a
pending overwrite of the subhurd's data.

## Workarounds (verified)

- Name the `file` store class so the nested ext2fs does ordinary I/O through the backer:
  `settrans -ca MNT /hurd/ext2fs -T typed file:IMAGE` (`-T file IMAGE` should be equivalent
  by libstore's option parsing; only the first form was tested).
  The backer sees nested writes immediately and `e2fsck` reports the true counts; the
  cost is that the image is cached twice. The build-and-copy flow above passes with only the
  builder on this form (`RESULT mount-copy: CONTENT OK`, `17/16384 files, 8355/16384 blocks`).
- Otherwise: never touch an image through its backer while a raw-path ext2fs may write it,
  and remount the backer before copying or checking the image through it (worked 3/3 with
  the remount confirmed, but it is a discipline, not a guarantee).

## Possible directions

- Make the raw mapping for regular files opt-in, or at least make the opt-out above
  discoverable from `ext2fs --help`.
- If it stays the default, the backer would have to stay coherent when it hands out raw
  blocks: flush and drop its cached pages for the file, and stop serving that file's data
  itself for as long as the raw mapping lives.
- At minimum, print a warning when ext2fs takes the raw path on a regular file.

Reproduced on both images, on the root filesystem and on a separate ext2 disk.

<details>
<summary>Script: the four demonstrations (runs inside the guest as root; <code>BACKER_DEV</code> defaults to the root filesystem's device)</summary>

```sh
#!/bin/sh
# raw-store-bypass.sh — demonstrate why an ext2 image that lives as a regular
# file on another ext2fs "corrupts" when copied or checked through its backer.
#
# Root cause: an ext2fs (or any libstore user) opening a regular file asks the
# backer for file_get_storage_info; ext2fs answers with the file's raw blocks on
# the backer's own device (store_remap over a clone of its store). The nested
# translator therefore reads/writes the disk directly, behind the backer's page
# cache.  Nothing keeps the two views coherent.
#
# Three demonstrations, each checked against the raw device (read through an
# independent storeio translator, so no ext2fs cache is involved):
#   D1  writes made through the nested ext2fs are invisible through the backer;
#       a byte copy made through the backer predates them
#   D2  the backer's view and the raw device disagree on the same block
#   D3  a dirty page cached by the backer is written back over data the nested
#       ext2fs had already put on disk -> the nested filesystem is damaged
#   D4  mitigation: force the nested ext2fs to do file I/O (-T typed file:...)
#
# Runs INSIDE the guest as root.  Knobs (env):
#   IMGDIR=/root/t23b        a directory on the backer filesystem
#   BACKER_DEV=              backer device, read-only use (default: derived
#                            from `fsysopts /`, e.g. part:2:device:wd0)
#   BACKER_ROOT=/            where the backer is mounted (aux disk: /aux)
set -u
IMGDIR="${IMGDIR:-/root/t23b}"
BACKER_ROOT="${BACKER_ROOT:-/}"
if [ -z "${BACKER_DEV:-}" ]; then
  s="$(fsysopts / | tr ' ' '\n' | grep -E '^(part:|device:)' | head -1)"
  case "$s" in
    part:*:device:*) BACKER_DEV="/dev/${s##*:device:}s${s#part:}"; BACKER_DEV="${BACKER_DEV%%:*}" ;;
    device:*)       BACKER_DEV="/dev/${s#device:}" ;;
    *) echo "cannot derive backer device from '$s'; set BACKER_DEV" >&2; exit 2 ;;
  esac
fi
BBS="$(dumpe2fs -h "$BACKER_DEV" 2>/dev/null | awk '/^Block size/{print $3}')"
out() { echo "RESULT $*"; }

# phys_off FILE-NAME FILE-BLOCK-INDEX INNER-BLOCK-SIZE
#   -> byte offset of that file block on BACKER_DEV, per the backer's on-disk inode
phys_off() {
  p="$IMGDIR"; [ "$BACKER_ROOT" != / ] && p="${IMGDIR#"$BACKER_ROOT"}"   # path inside the backer fs
  python3 - "$BACKER_DEV" "$p/$1" "$2" "$3" <<'PY'
import re, subprocess, sys
dev, path, blk, bs = sys.argv[1:5]
txt = subprocess.run(["debugfs", "-R", "stat " + path, dev], capture_output=True, text=True).stdout
runs = [(int(a), int(b or a), int(c))
        for a, b, c in re.findall(r"\((\d+)(?:-(\d+))?\):(\d+)", txt.split("TOTAL")[0])]
for lo, hi, start in runs:
    if lo <= int(blk) <= hi:
        print((start + int(blk) - lo) * int(bs)); break
PY
}
dump() {  # dump TAG PATH BYTE-OFFSET N -> first N bytes, printable
  python3 - "$2" "$3" "$4" "$1" <<'PY'
import os, sys
fd = os.open(sys.argv[1], os.O_RDONLY)
b = os.pread(fd, int(sys.argv[3]), int(sys.argv[2]))
print("   %-22s %s" % (sys.argv[4], repr(b)))
PY
}
uuid_at() {  # PATH BYTE-OFFSET -> 16 bytes as hex
  python3 -c "import os, sys; fd = os.open (sys.argv[1], os.O_RDONLY); print (os.pread (fd, 16, int (sys.argv[2])).hex ())" "$1" "$2"
}
mount() {  # MNT IMG [EXTRA-OPTS...]  -- a fresh ext2fs on IMG (default store lookup)
  mnt=$1 img=$2; shift 2
  mkdir -p "$mnt"; settrans -ca "$mnt" /hurd/ext2fs "$@" "$img"
}
unmount() { settrans -g "$1" 2>/dev/null; }

echo "== env: $(uname -a)"
echo "== backer: $BACKER_DEV (block size $BBS), fs: $(fsysopts "$(dirname "$IMGDIR")" 2>/dev/null || fsysopts /)"
rm -rf "$IMGDIR"; mkdir -p "$IMGDIR"; cd "$IMGDIR" || exit 2

echo; echo "==== D1: nested writes are invisible through the backer"
dd if=/dev/zero of=img bs=1024k count=16 status=none; mke2fs -F -q img; sync
m0="$(md5sum img | cut -c1-12)"
mount m "$PWD/img" --sync || { out "D1: cannot mount nested ext2fs"; exit 2; }
echo hello-from-nested-ext2fs > m/hello; unmount m
out "D1: backer md5 before nested write: $m0, after: $(md5sum img | cut -c1-12)"
dd if=img of=copy status=none                                   # as scripts/sandbox.sh does, minus the sync
if mount c "$PWD/copy" 2>mnt.err; then
  out "D1a: copy mounted with no sync: [$(ls c 2>&1 | tr '\n' ' ')]"; unmount c
else
  out "D1a: copy mounted before the backer wrote it back: mount FAILED ($(grep -o 'panic: .*' mnt.err))"
fi
sync
n=0; until mount c "$PWD/copy" 2>/dev/null; do unmount c; sleep 3; n=$((n+1)); [ $n -ge 5 ] && break; done
out "D1b: copy mounted after sync ($n retries; the backer's write-back occasionally lags): [$(ls c 2>&1 | tr '\n' ' ')]"; unmount c
mount m "$PWD/img"; out "D1c: fresh ext2fs on the ORIGINAL sees: [$(ls m 2>&1 | tr '\n' ' ')]"; unmount m

echo; echo "==== D2: same block, backer view vs raw device"
BS="$(dumpe2fs -h img 2>/dev/null | awk '/^Block size/{print $3}')"
RB="$(debugfs -R 'blocks <2>' img 2>/dev/null | awk '{print $1}')"
python3 -c "import os; os.fsync (os.open ('img', os.O_RDONLY))"   # get img's inode (block map) onto disk
off="$(phys_off img "$RB" "$BS")"
out "D2: inner root-dir block $RB ($BS bytes) lives at byte $off on $BACKER_DEV"
out "D2: image UUID via backer: $(uuid_at img 1128) | via raw device: $(uuid_at "$BACKER_DEV" "$(( $(phys_off img 0 "$BS") + 1128 ))")"
dump backer "$PWD/img" "$((RB * BS))" 64 read
dump "raw device" "$BACKER_DEV" "$off" 64 read

echo; echo "==== D3: backer write-back clobbers nested data already on disk"
dd if=/dev/zero of=img2 bs=1024k count=16 status=none; mke2fs -F -q img2; sync
RB2="$(debugfs -R 'blocks <2>' img2 2>/dev/null | awk '{print $1}')"
dd if=/dev/zero of=img2 bs="$BS" seek="$RB2" count=1 conv=notrunc status=none   # backer caches a zero page; not synced
out "D3: backer now holds a dirty zero page for inner block $RB2 (no sync)"
mount m "$PWD/img2" --sync; touch m/a m/b; unmount m          # nested ext2fs puts a+b on disk
mount m "$PWD/img2"; out "D3: nested fs on disk after its own writes: [$(ls m 2>&1 | tr '\n' ' ')]"; unmount m
sync                                                         # backer writes its zero page back
mount m "$PWD/img2"; out "D3: nested fs after the backer's write-back: [$(ls m 2>&1 | tr '\n' ' ')]"; unmount m
out "D3: e2fsck -fn (through backer): $(e2fsck -fn img2 2>&1 | grep -v '^Pass' | tr '\n' ';' | cut -c1-300)"

echo; echo "==== D4: mitigation — force file I/O for the nested ext2fs"
dd if=/dev/zero of=img3 bs=1024k count=16 status=none; mke2fs -F -q img3; sync
mount f "$PWD/img3" --sync -T "typed" "file:$PWD/img3" || { out "D4: cannot mount with -T typed file:"; exit 2; }
out "D4: nested fsysopts: $(fsysopts f 2>&1 | sed 's/.*--store-type/store-type/')"
m3="$(md5sum img3 | cut -c1-12)"; echo hello-again > f/hello
out "D4: backer md5 before nested write: $m3, after: $(md5sum img3 | cut -c1-12)"
out "D4: backer sees the nested file without any sync: $(debugfs -R 'stat hello' img3 2>&1 | grep -m1 -E 'Inode:|not found')"
unmount f
```

</details>

<details>
<summary>Script: the template build-and-copy flow (runs inside the guest as root)</summary>

```sh
#!/bin/sh
# Reproduce docs/ancillary-issues.md #23 as it was reported: an ext2 file-store
# living on another ext2fs is built through a nested ext2fs (roots/build-root.sh)
# and then copied (scripts/sandbox.sh up: dd + sync + cmp).  The copy is
# byte-identical to the original, yet a new ext2fs mounting the copy lacks the
# built content while mounting the original works.
#
# The apparent paradox is resolved by raw-store-bypass.sh: the builder
# ext2fs wrote the store's raw disk blocks behind the backer's page cache, so
# what `cmp`/`dd` see through the backer is the pre-build image -- and the
# copy is a faithful copy of *that*.
#
# The step order mirrors roots/build-root.sh + scripts/sandbox.sh up:
#   dd+mke2fs -> populate through a nested ext2fs -> detach, e2fsck
#   -> copy -> (sync) -> cmp -> mount copy -> mount original
#
# Knobs (env): DIR=/root/t23  SIZE_MB=64  FILL_MB=32  COPY=dd|cp|cat
#              SYNC=1|0  SLEEP=0  PRECHECK=cmp|none  STOREOPTS=""  BUILDOPTS=""
#   BUILDOPTS are extra options for the ext2fs that populates the template
#   (e.g. '-T typed file:<store>' to make it write through the backer);
#   STOREOPTS apply to the ext2fs instances mounting original and copy.
# Every RESULT line is self-contained so runs can be pasted as evidence.
set -u
DIR="${DIR:-/root/t23}"
SIZE_MB="${SIZE_MB:-64}"
FILL_MB="${FILL_MB:-32}"
COPY="${COPY:-dd}"
SYNC="${SYNC:-1}"
SLEEP="${SLEEP:-0}"
PRECHECK="${PRECHECK:-cmp}"
STOREOPTS="${STOREOPTS:-}"
BUILDOPTS="${BUILDOPTS:-}"

T="$DIR/tpl.store"      # the original (template) store
C="$DIR/cell.store"     # the copy
out() { echo "RESULT $*"; }

rm -rf "$DIR"; mkdir -p "$DIR"; cd "$DIR" || exit 2
echo "== env: $(uname -a)"
echo "== ext2fs: $(ls -la /hurd/ext2fs) | backer: $(fsysopts / 2>&1)"
echo "== params: DIR=$DIR SIZE_MB=$SIZE_MB FILL_MB=$FILL_MB COPY=$COPY SYNC=$SYNC SLEEP=$SLEEP PRECHECK=$PRECHECK STOREOPTS='$STOREOPTS' BUILDOPTS='$BUILDOPTS'"

echo "== 1. build the original store through a nested ext2fs"
dd if=/dev/zero of="$T" bs=1024k count="$SIZE_MB" status=none || exit 2
mke2fs -F -q "$T" || exit 2
mkdir m1; settrans -ca -F m1.pid m1 /hurd/ext2fs $BUILDOPTS "$T" || { out "build: settrans m1 failed"; exit 2; }
mkdir m1/d
n=$((FILL_MB / 8)); [ "$n" -lt 1 ] && n=1
i=0; while [ $i -lt $n ]; do head -c 8000000 /dev/urandom > "m1/d/f$i"; i=$((i+1)); done
echo hello-from-template > m1/d/hello
( cd m1/d && md5sum f* hello ) | awk '{print $1}' > orig.md5
sync; settrans -g m1 || { out "build: settrans -g m1 failed"; exit 2; }
e2fsck -fp "$T" 2>&1 | tail -1
md5sum "$T" | awk '{print "original store md5", $1}'

echo "== 2. copy ($COPY)"
case "$COPY" in
  dd)  dd if="$T" of="$C" bs=1024k status=none ;;
  cp)  cp "$T" "$C" ;;
  cat) cat "$T" > "$C" ;;
  *) out "copy: unknown COPY=$COPY"; exit 2 ;;
esac
rc=$?; out "copy: $COPY rc=$rc size=$(stat -c %s "$C" 2>&1)"
[ "$SYNC" = 1 ] && sync
[ "$SLEEP" -gt 0 ] 2>/dev/null && sleep "$SLEEP"

echo "== 3. precheck: is the copy byte-identical when read back?"
if [ "$PRECHECK" = cmp ]; then
  if cmp "$T" "$C"; then out "precheck: cmp IDENTICAL"; else out "precheck: cmp DIFFERS rc=$?"; fi
fi
md5sum "$T" "$C" 2>&1 | awk '{print "md5", $2, $1}'

echo "== 4. mount the COPY with a new ext2fs"
mkdir m2
if settrans -ca -F m2.pid m2 /hurd/ext2fs $STOREOPTS "$C"; then
  sleep 1
  pid=$(cat m2.pid 2>/dev/null)
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then alive=alive; else alive=DEAD; fi
  out "mount-copy: settrans ok, translator $alive"
  ( cd m2/d 2>/dev/null && md5sum f* hello ) 2>/dev/null | awk '{print $1}' > copy.md5
  if cmp -s orig.md5 copy.md5; then out "mount-copy: CONTENT OK"; else out "mount-copy: CONTENT WRONG ($(wc -l < copy.md5) hashes, ls: $(ls m2 2>&1 | tr '\n' ' '))"; fi
else
  out "mount-copy: settrans FAILED rc=$? ($(ls m2 2>&1 | tr '\n' ' '))"
fi

echo "== 5. mount the ORIGINAL with a new ext2fs"
mkdir m3
if settrans -ca -F m3.pid m3 /hurd/ext2fs $STOREOPTS "$T"; then
  sleep 1
  ( cd m3/d 2>/dev/null && md5sum f* hello ) 2>/dev/null | awk '{print $1}' > orig2.md5
  if cmp -s orig.md5 orig2.md5; then out "mount-original: CONTENT OK"; else out "mount-original: CONTENT WRONG"; fi
else
  out "mount-original: settrans FAILED rc=$?"
fi

echo "== 6. re-check the copy on its backer after a translator read it"
cmp "$T" "$C" && out "postcheck: cmp IDENTICAL" || out "postcheck: cmp DIFFERS rc=$?"

echo "== teardown"
settrans -g m2 2>/dev/null; settrans -g m3 2>/dev/null
sync
out "done"
```

</details>
