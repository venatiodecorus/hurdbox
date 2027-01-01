package lifecycle

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Driver interface {
	Prepare(context.Context, *VM, *state.Cell) error
	Setup(context.Context, *VM, *state.Cell) error
	Teardown(context.Context, *VM, *state.Cell) error
	Status(context.Context, *VM, *state.Cell) (string, error)
	Exec(*VM, state.Cell, api.ExecRequest) (*exec.Cmd, error)
}

type subhurdDriver struct{}

func (subhurdDriver) Prepare(ctx context.Context, vm *VM, cell *state.Cell) error {
	if err := deploySubhurd(ctx, vm, cell); err != nil {
		return err
	}
	if len(cell.Resources.Masks) > 0 {
		path := filepath.Join(vm.scratch, "state", "cells", cell.ID, "masks.txt")
		if err := os.WriteFile(path, []byte(strings.Join(cell.Resources.Masks, "\n")+"\n"), 0o600); err != nil {
			return err
		}
		if err := vm.Put(ctx, path, "/tmp/hurdbox-mask-"+cell.ID); err != nil {
			return err
		}
	}
	return nil
}

func (subhurdDriver) Setup(ctx context.Context, vm *VM, cell *state.Cell) error {
	if _, err := vm.Run(ctx, "nohup sh -c '/var/lib/subhurds/bin/subhurd-net-setup --apply </dev/null; echo NET_RC:$?' </dev/null >/tmp/hurdbox-net.log 2>&1 &"); err != nil {
		return fmt.Errorf("start cell networking: %w", err)
	}
	ready := false
	for range 30 {
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := vm.Run(probeCtx, "grep -qx NET_RC:0 /tmp/hurdbox-net.log")
		cancel()
		if err == nil {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if !ready {
		output, _ := vm.Run(ctx, "cat /tmp/hurdbox-net.log 2>&1 || true")
		return fmt.Errorf("cell network setup failed: %s", strings.TrimSpace(output))
	}
	startupMark(ctx, "net.setup")
	output, err := addSubhurd(ctx, vm, *cell)
	if err != nil {
		if !strings.Contains(output, "overlayfs: mounting read-only:") {
			return fmt.Errorf("cell boot failed: %w", err)
		}
		if deleteErr := deleteSubhurd(ctx, vm, *cell); deleteErr != nil {
			return fmt.Errorf("overlay retry cleanup: %w", deleteErr)
		}
		output, err = addSubhurd(ctx, vm, *cell)
		if err != nil {
			return fmt.Errorf("cell boot retry failed: %w", err)
		}
	}
	_ = os.WriteFile(cellLog(vm.scratch, cell.ID, "boot.log"), []byte(output), 0o600)
	startupMark(ctx, "cell.add")
	portText, err := vm.Run(ctx, "awk '/^port / {print $2}' /var/lib/subhurds/"+cell.ID+"/config")
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid subhurd splice port %q", strings.TrimSpace(portText))
	}
	cell.Runtime.SplicePort = port
	startupMark(ctx, "cell.config")
	mount := shellQuote(cell.Mountpoint)
	remote := "set -e\n" +
		"mkdir -p -- " + mount + " || { echo \"sandbox: mkdir mount point failed\" >&2; exit 1; }\n" +
		"settrans -ca " + mount + " /hurd/9pfs 10.0.2.2:" + strconv.Itoa(cell.NineP.HostPort) + " </dev/null >/tmp/hurdbox-9p.log 2>&1 || { cat /tmp/hurdbox-9p.log >&2; exit 1; }\n" +
		"ls -a -- " + mount + " >/dev/null || { echo \"sandbox: listing workspace failed\" >&2; exit 1; }"
	for attempt := 0; attempt < 3; attempt++ {
		mountCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		output, err = runCellSSH(mountCtx, vm, *cell, remote)
		cancel()
		if err == nil {
			startupMark(ctx, "cell.mount")
			return nil
		}
		// The rare fresh-cell login failure can happen before the script runs,
		// or after settrans succeeded. Verify rather than blindly re-mounting.
		mountedCtx, mountedCancel := context.WithTimeout(ctx, 10*time.Second)
		_, mountedErr := runCellSSH(mountedCtx, vm, *cell, "showtrans "+mount+" >/dev/null 2>&1")
		mountedCancel()
		if mountedErr == nil {
			startupMark(ctx, "cell.mount")
			return nil
		}
		if attempt < 2 {
			time.Sleep(time.Second)
		}
	}
	detail, _ := vm.Run(ctx, "cat /tmp/hurdbox-9p.log 2>&1 || true; ls -ld "+mount+" 2>&1 || true")
	return fmt.Errorf("mount workspace: %w: %s", err, strings.TrimSpace(output+detail))
}

func (subhurdDriver) Teardown(ctx context.Context, vm *VM, cell *state.Cell) error {
	return deleteSubhurd(ctx, vm, *cell)
}

func (subhurdDriver) Status(ctx context.Context, vm *VM, cell *state.Cell) (string, error) {
	return vm.Run(ctx, "/var/lib/subhurds/bin/subhurd-status "+shellQuote(cell.ID))
}

func (subhurdDriver) Exec(vm *VM, cell state.Cell, request api.ExecRequest) (*exec.Cmd, error) {
	return vm.CellSSH(cell, request.TTY, cellRemoteCommand(cell, request, false)), nil
}

func deploySubhurd(ctx context.Context, vm *VM, cell *state.Cell) error {
	if err := vm.env.ValidateForSubhurd(); err != nil {
		return err
	}
	logPath := cellLog(vm.scratch, cell.ID, "deploy.log")
	cacheDir := CellValue(cell, "HURDBOX_SUBHURD_CACHE")
	if cacheDir == "" {
		cacheDir = filepath.Join("/tmp/opencode", "hurdbox-subhurd-cache")
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	boot := os.Getenv("BOOT")
	if boot == "" {
		bootKey, err := subhurdBootKey(vm.env)
		if err != nil {
			return err
		}
		cachedBoot := filepath.Join(cacheDir, "boot-"+bootKey)
		if fileExecutable(cachedBoot) {
			boot = cachedBoot
			startupMark(ctx, "deploy.boot-cache")
		} else {
			staging, err := os.MkdirTemp(vm.scratch, "subhurd-build-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(staging)
			source := filepath.Join(staging, "source")
			if err := os.MkdirAll(filepath.Join(staging, "build"), 0o700); err != nil {
				return err
			}
			if err := os.MkdirAll(source, 0o700); err != nil {
				return err
			}
			if err := runLogged(ctx, logPath, "git", "-C", vm.env.HURD, "archive", "--format=tar", "--output="+filepath.Join(staging, "source.tar"), "HEAD"); err != nil {
				return err
			}
			if err := runLogged(ctx, logPath, "tar", "-xf", filepath.Join(staging, "source.tar"), "-C", source); err != nil {
				return err
			}
			if err := os.Symlink(filepath.Join(vm.env.SUBHURD, "patches"), filepath.Join(staging, "patches")); err != nil {
				return err
			}
			startupMark(ctx, "deploy.source")
			if err := runLogged(ctx, logPath, "make", "-C", staging, "-f", filepath.Join(vm.env.SUBHURD, "Makefile"), "boot",
				"HURD="+source, "HURDKIT_DIR="+vm.env.HURDKIT); err != nil {
				return err
			}
			built := filepath.Join(staging, "build", "hurd-boot", "boot", "boot")
			if err := cacheBootFile(built, cachedBoot); err != nil {
				return err
			}
			startupMark(ctx, "deploy.build-boot")
			boot = cachedBoot
		}
	}
	payloadKey, err := subhurdPayloadKey(vm.env, boot)
	if err != nil {
		return err
	}
	cachedPayload := filepath.Join(cacheDir, "payload-"+payloadKey+".tar")
	var archive string
	if fileExists(cachedPayload) {
		archive = cachedPayload
		startupMark(ctx, "deploy.payload-cache")
	} else {
		staging, err := os.MkdirTemp(vm.scratch, "subhurd-payload-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		payload := filepath.Join(staging, "payload")
		if err := os.MkdirAll(payload, 0o700); err != nil {
			return err
		}
		if err := runLogged(ctx, logPath, "make", "-C", vm.env.SUBHURD, "-o", "all", "install",
			"DESTDIR="+payload, "HURDKIT_DIR="+vm.env.HURDKIT, "BOOT="+boot); err != nil {
			return err
		}
		startupMark(ctx, "deploy.install")
		copies := [][2]string{
			{filepath.Join(vm.env.OVERLAYFS, "overlayfs.static"), filepath.Join(payload, "hurd", "overlayfs")},
			{filepath.Join(vm.env.SUBHURD, "build", "ext2fs.static.patched"), filepath.Join(payload, "hurd", "ext2fs.static")},
			{filepath.Join(vm.env.SUBHURD, "build", "startup.static.patched"), filepath.Join(payload, "hurd", "startup")},
			{filepath.Join(vm.env.HURDKIT, "build", "hurd-servers", "pfinet", "pfinet"), filepath.Join(payload, "hurd", "pfinet")},
		}
		for _, pair := range copies {
			if err := copyExecutable(pair[0], pair[1]); err != nil {
				return err
			}
		}
		startupMark(ctx, "deploy.copies")
		temp, err := os.CreateTemp(cacheDir, ".payload-*.tar")
		if err != nil {
			return err
		}
		tempPath := temp.Name()
		_ = temp.Close()
		defer os.Remove(tempPath)
		if err := runLogged(ctx, logPath, "tar", "-C", payload, "-cf", tempPath, "hurd", "var"); err != nil {
			return err
		}
		if err := os.Rename(tempPath, cachedPayload); err != nil {
			return err
		}
		startupMark(ctx, "deploy.tar")
		archive = cachedPayload
	}
	if err := vm.Put(ctx, archive, "/tmp/hurdbox-subhurd-payload.tar"); err != nil {
		return err
	}
	startupMark(ctx, "deploy.put")
	_, err = vm.Run(ctx, `set -e
b=/var/lib/subhurds
if ! mkdir "$b"; then
  echo "hurdbox: could not reserve $b; deploy onto a fresh VM" >&2
  exit 1
fi
tar --no-overwrite-dir -C / -xf /tmp/hurdbox-subhurd-payload.tar
rm -f /tmp/hurdbox-subhurd-payload.tar
test -s "$b/bootstrap.img"
for f in "$b/bin/boot" "$b/bin/subhurd-top" "$b/bin/subhurd-proc-list" /hurd/overlayfs /hurd/ext2fs.static /hurd/startup /hurd/pfinet; do
  test -x "$f"
done
"$b/bin/subhurd-add" --help >/dev/null`)
	if err != nil {
		return fmt.Errorf("install subhurd payload: %w", err)
	}
	startupMark(ctx, "deploy.install-guest")
	return nil
}

func addSubhurd(ctx context.Context, vm *VM, cell state.Cell) (string, error) {
	addCtx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	mask := ""
	if len(cell.Resources.Masks) > 0 {
		mask = " --mask-file /tmp/hurdbox-mask-" + cell.ID
	}
	command := "rc=0\ntimeout --foreground 75 /var/lib/subhurds/bin/subhurd-add" + mask + " " + shellQuote(cell.ID) + " </dev/null >/tmp/hurdbox-add.log 2>&1 || rc=$?\ncat /tmp/hurdbox-add.log\nexit \"$rc\""
	return vm.Run(addCtx, command)
}

func deleteSubhurd(ctx context.Context, vm *VM, cell state.Cell) error {
	_, err := vm.Run(ctx, `set -e
name=`+shellQuote(cell.ID)+`
base=/var/lib/subhurds
if test ! -e "$base/$name/config"; then exit 0; fi
slot=$(awk '/^slot / {print $2}' "$base/$name/config")
timeout 15 "$base/bin/subhurd-del" "$name"
clean=0
for attempt in 1 2 3 4 5; do
  timeout 15 "$base/bin/subhurd-gc"
  if test ! -e "$base/$name" && test ! -e "$base/upper-store/upper/$name" && test ! -e "$base/upper-store/work/$name" && test ! -e "$base/.slots/$slot"; then
    clean=1
    break
  fi
  sleep 1
done
if test "$clean" != 1; then
  echo "sandbox: cell residue after subhurd-del/gc" >&2
  ls -ld "$base/$name" "$base/upper-store/upper/$name" "$base/upper-store/work/$name" "$base/.slots/$slot" 2>&1 >&2 || true
  exit 1
fi`)
	return err
}

func runCellSSH(ctx context.Context, vm *VM, cell state.Cell, remote string) (string, error) {
	output, err := vm.CellSSH(cell, false, remote).CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("cell ssh failed: %w: %s", err, commandOutputSnippet(output))
	}
	return string(output), nil
}

func cellRemoteCommand(cell state.Cell, request api.ExecRequest, agent bool) string {
	var parts []string
	parts = append(parts, "export HURDBOX_PROXY_URL=http://10.0.2.2:"+strconv.Itoa(cell.Proxy.HostPort))
	if request.Workdir != "" {
		parts = append(parts, "cd -- "+shellQuote(request.Workdir))
	}
	keys := make([]string, 0, len(request.Env))
	for key := range request.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		parts = append(parts, "export "+key+"="+shellQuote(request.Env[key]))
	}
	command := request.Command
	if command == "" {
		command = `exec "${SHELL:-/bin/bash}" -i`
	}
	parts = append(parts, command)
	return strings.Join(parts, "\n")
}

func cellLog(scratch, id, name string) string {
	return filepath.Join(scratch, "state", "cells", id, "logs", name)
}

func runLogged(ctx context.Context, logPath, name string, args ...string) error {
	return runLoggedEnv(ctx, logPath, nil, name, args...)
}

func runLoggedEnv(ctx context.Context, logPath string, environment map[string]string, name string, args ...string) error {
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	fmt.Fprintf(file, "\n$ %s %s\n", name, strings.Join(args, " "))
	command := exec.CommandContext(ctx, name, args...)
	if environment != nil {
		command.Env = withEnv(os.Environ(), environment)
	}
	command.Stdout = file
	command.Stderr = file
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s failed: %w (see %s)", name, err, logPath)
	}
	return nil
}

func copyExecutable(source, destination string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	if err := os.WriteFile(destination, data, 0o755); err != nil {
		return fmt.Errorf("install %s: %w", destination, err)
	}
	return nil
}
