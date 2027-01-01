package lifecycle

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/atomicfile"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type podmanDriver struct{}

func (podmanDriver) Prepare(ctx context.Context, vm *VM, cell *state.Cell) error {
	if cell.Resources.AuxDiskGB == 0 && CellValue(cell, preparedPodmanEnv) != "" {
		ref, err := vm.Run(ctx, "cat /opt/hurdbox/image-ref")
		if err != nil {
			return fmt.Errorf("read prepared Podman image reference: %w", err)
		}
		cell.Runtime.ImageRef = strings.TrimSpace(ref)
		if cell.Runtime.ImageRef == "" {
			return fmt.Errorf("prepared Podman image has no image reference")
		}
		startupMark(ctx, "podman.prepared")
		return nil
	}
	if cell.Resources.AuxDiskGB > 0 {
		_, err := vm.Run(ctx, `set -e
mkdir -p /opt/hurdbox
settrans -ca /opt/hurdbox /hurd/ext2fs /dev/wd1 >/tmp/hurdbox-aux.log 2>&1 </dev/null
test "$(df -Pk /opt/hurdbox | awk 'NR==2 {print $1}')" = /dev/wd1`)
		if err != nil {
			return fmt.Errorf("mount Podman aux disk: %w", err)
		}
		startupMark(ctx, "podman.aux")
	}
	if err := deployPodman(ctx, vm, cell); err != nil {
		return err
	}
	return nil
}

func (podmanDriver) Setup(ctx context.Context, vm *VM, cell *state.Cell) error {
	if err := checkPodmanSpace(ctx, vm, cell); err != nil {
		return err
	}
	startupMark(ctx, "podman.check")
	mount := shellQuote(cell.Mountpoint)
	_, err := vm.Run(ctx, `set -e
mkdir -p -- `+mount+` || { echo "sandbox: mkdir mount point failed" >&2; exit 1; }
settrans -ca `+mount+` /hurd/9pfs 10.0.2.2:`+strconv.Itoa(cell.NineP.HostPort)+` </dev/null >/tmp/hurdbox-9p.log 2>&1 || { cat /tmp/hurdbox-9p.log >&2; exit 1; }
ls -a -- `+mount+` >/dev/null || { echo "sandbox: listing workspace failed" >&2; exit 1; }`)
	if err != nil {
		return fmt.Errorf("mount Podman workspace: %w", err)
	}
	startupMark(ctx, "podman.mount")
	tmpfs := ""
	if cell.Mountpoint != "/tmp" {
		tmpfs = "--tmpfs /tmp "
	}
	image := shellQuote(cell.Runtime.ImageRef)
	volume := shellQuote(cell.Mountpoint + ":" + cell.Mountpoint + ":rw")
	agents := shellQuote("/opt/hurdbox/agents:/opt/hurdbox/agents:ro")
	command := `set -e
mkdir -p /opt/hurdbox/agents
/usr/local/bin/podman run -d --name cell --label io.hurdbox.cell=` + shellQuote(cell.ID) + ` ` + tmpfs + `--init --network=host --workdir ` + mount + ` -v ` + volume + ` -v ` + agents + ` ` + image + ` /bin/sleep 2147483647`
	output, err := vm.Run(ctx, command)
	if err != nil {
		_ = resetPodmanStorage(ctx, vm)
		return fmt.Errorf("start Podman container: %w", err)
	}
	cell.Runtime.ContainerID = strings.TrimSpace(output)
	startupMark(ctx, "podman.run")
	running := false
	for range 20 {
		status, _ := vm.Run(ctx, `/usr/local/bin/podman inspect -f '{{.State.Status}}' cell 2>/dev/null`)
		if strings.TrimSpace(status) == "running" {
			running = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !running {
		_ = resetPodmanStorage(ctx, vm)
		return fmt.Errorf("Podman container did not reach running state")
	}
	startupMark(ctx, "podman.wait")
	if len(cell.Resources.Masks) > 0 {
		var script strings.Builder
		for _, mask := range cell.Resources.Masks {
			script.WriteString("mkdir -p -- " + shellQuote(filepath.Dir(mask)) + "; : > " + shellQuote(mask) + "; ")
		}
		if _, err := vm.Run(ctx, "/usr/local/bin/podman exec cell /bin/sh -c "+shellQuote(script.String())); err != nil {
			return fmt.Errorf("apply Podman masks: %w", err)
		}
		startupMark(ctx, "podman.masks")
	}
	return nil
}

func (podmanDriver) Teardown(ctx context.Context, vm *VM, cell *state.Cell) error {
	_, err := vm.Run(ctx, `set -e
timeout 45 /usr/local/bin/podman rm -f cell >/tmp/hurdbox-rm.log 2>&1 || true
if test -n "$(timeout 10 /usr/local/bin/podman ps -aq 2>/dev/null)"; then
  echo 'sandbox: podman containers remain after rm' >&2
  exit 1
fi`)
	if err != nil {
		return err
	}
	return resetPodmanStorage(ctx, vm)
}

func (podmanDriver) Status(ctx context.Context, vm *VM, cell *state.Cell) (string, error) {
	status, err := vm.Run(ctx, `/usr/local/bin/podman inspect --format '{{.State.Status}}' cell`)
	return strings.TrimSpace(status), err
}

func (podmanDriver) Exec(vm *VM, cell state.Cell, request api.ExecRequest) (*exec.Cmd, error) {
	workdir := request.Workdir
	if workdir == "" {
		workdir = cell.Mountpoint
	}
	request.Workdir = ""
	remote := "/usr/local/bin/podman exec -i"
	if request.TTY {
		remote += " -t"
	}
	remote += " -w " + shellQuote(workdir) + " -e HURDBOX_PROXY_URL=" + shellQuote("http://10.0.2.2:"+strconv.Itoa(cell.Proxy.HostPort)) +
		" cell /bin/sh -c " + shellQuote(cellRemoteCommand(cell, request, false))
	args := append(vm.sshOptions(), "root@127.0.0.1", remote)
	return exec.Command("ssh", args...), nil
}

func deployPodman(ctx context.Context, vm *VM, cell *state.Cell) error {
	if _, err := vm.Run(ctx, "mkdir -p /opt/hurdbox"); err != nil {
		return err
	}
	cache := CellValue(cell, "HURDBOX_PODMAN_CACHE")
	if cache == "" {
		cache = "/tmp/opencode/hurdbox-podman-cache"
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return err
	}
	logPath := cellLog(vm.scratch, cell.ID, "deploy.log")
	artifactDir, stage, imageTar, err := ensurePodmanArtifacts(ctx, vm.env, cell, logPath)
	if err != nil {
		return err
	}
	startupMark(ctx, "podman.artifacts")
	for _, item := range []struct{ local, remote string }{
		{stage, "/tmp/hurdbox-podman-stage.tgz"},
		{filepath.Join(artifactDir, "conmon-hurd"), "/tmp/hurdbox-conmon-hurd"},
		{filepath.Join(artifactDir, "podman"), "/tmp/hurdbox-podman"},
		{filepath.Join(artifactDir, "catatonit"), "/tmp/hurdbox-catatonit"},
		{imageTar, "/opt/hurdbox/agent-image.tar"},
	} {
		if err := vm.Put(ctx, item.local, item.remote); err != nil {
			return err
		}
	}
	startupMark(ctx, "podman.put")
	if err := installPodmanStack(ctx, vm, cell, artifactDir, stage, imageTar); err != nil {
		return err
	}
	startupMark(ctx, "podman.install")
	ref, err := vm.Run(ctx, "cat /opt/hurdbox/image-ref")
	if err != nil {
		return fmt.Errorf("read loaded Podman image reference: %w", err)
	}
	cell.Runtime.ImageRef = strings.TrimSpace(ref)
	if cell.Runtime.ImageRef == "" {
		return fmt.Errorf("Podman deploy did not produce an image reference")
	}
	return nil
}

func ensurePodmanArtifacts(ctx context.Context, env Environment, cell *state.Cell, logPath string) (artifactDir, stage, imageTar string, err error) {
	cache := CellValue(cell, "HURDBOX_PODMAN_CACHE")
	if cache == "" {
		cache = "/tmp/opencode/hurdbox-podman-cache"
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return "", "", "", err
	}
	artifactDir = CellValue(cell, "HURDBOX_PODMAN_ARTIFACT_DIR")
	if artifactDir == "" {
		artifactDir = filepath.Join(cache, "artifacts")
	}
	if !fileExecutable(filepath.Join(artifactDir, "podman")) || !fileExecutable(filepath.Join(artifactDir, "conmon-hurd")) || !fileExists(filepath.Join(artifactDir, "catatonit")) {
		if artifactDir != filepath.Join(cache, "artifacts") {
			return "", "", "", fmt.Errorf("incomplete HURDBOX_PODMAN_ARTIFACT_DIR: %s", artifactDir)
		}
		build := filepath.Join(env.PODMAN, "hack", "hurd-build.sh")
		if !fileExecutable(build) {
			return "", "", "", fmt.Errorf("Podman fork build script missing: %s", build)
		}
		if err := runLoggedEnv(ctx, logPath, map[string]string{
			"GOROOT": env.HURDGo, "CC": env.HURDCC, "OUT": artifactDir,
			"GOCACHE": envDefault(cell, "GOCACHE", "/tmp/opencode/gocache-hurd-podman"),
		}, build); err != nil {
			return "", "", "", err
		}
	}
	stage = CellValue(cell, "HURDBOX_PODMAN_STAGE_TGZ")
	if stage == "" {
		stage = filepath.Join(cache, "gvisor-stage.tgz")
	}
	if !fileExists(stage) {
		script := filepath.Join(env.GVISOR, "sync-go-export-hurd.sh")
		if !fileExecutable(script) {
			return "", "", "", fmt.Errorf("gVisor fork sync script missing: %s", script)
		}
		ref := envDefault(cell, "HURDBOX_GVISOR_REF", "hurdbox-cell")
		if err := runLoggedEnv(ctx, logPath, map[string]string{
			"GOROOT": env.HURDGo, "CC": env.HURDCC, "GVISOR": env.GVISOR,
			"HURD_REF": ref, "STAGE_TGZ": stage,
			"GO_EXPORT": envDefault(cell, "GO_EXPORT", filepath.Join(cache, "gvisor-go-export")),
			"GOCACHE":   envDefault(cell, "GOCACHE", "/tmp/opencode/gocache-hurd-gvisor"),
		}, script); err != nil {
			return "", "", "", err
		}
	}
	imageTar = CellValue(cell, "HURDBOX_PODMAN_IMAGE_TAR")
	if imageTar == "" {
		imageTar = filepath.Join(cache, "agent-image.tar")
	}
	if !fileExists(imageTar) {
		image := envDefault(cell, "HURDBOX_AGENT_IMAGE", "hurdbox-agent:latest")
		if err := runLogged(ctx, logPath, "docker", "build", "-t", image, filepath.Join(env.Root, "image", "agent")); err != nil {
			return "", "", "", err
		}
		tmp, err := os.CreateTemp(filepath.Dir(imageTar), ".agent-image-*")
		if err != nil {
			return "", "", "", err
		}
		tmpPath := tmp.Name()
		tmp.Close()
		defer os.Remove(tmpPath)
		if err := runLogged(ctx, logPath, "docker", "save", "-o", tmpPath, image); err != nil {
			return "", "", "", err
		}
		if err := os.Rename(tmpPath, imageTar); err != nil {
			return "", "", "", err
		}
	}
	return artifactDir, stage, imageTar, nil
}

func installPodmanStack(ctx context.Context, vm *VM, cell *state.Cell, artifactDir, stage, imageTar string) error {
	install := filepath.Join(vm.scratch, "state", "cells", cell.ID, "podman-install.sh")
	if err := os.MkdirAll(filepath.Dir(install), 0o700); err != nil {
		return err
	}
	minFree := envPositiveDefault(cell, "HURDBOX_PODMAN_MIN_FREE_MB", 256)
	warnFree := envPositiveDefault(cell, "HURDBOX_PODMAN_WARN_FREE_MB", 512)
	if err := atomicfile.Write(install, []byte(podmanInstallScript), 0o700); err != nil {
		return err
	}
	if err := vm.Put(ctx, install, "/tmp/hurdbox-podman-install.sh"); err != nil {
		return err
	}
	startupMark(ctx, "podman.install.put")
	if _, err := vm.Run(ctx, "set -e; sh /tmp/hurdbox-podman-install.sh "+strconv.Itoa(minFree)+" "+strconv.Itoa(warnFree)); err != nil {
		return fmt.Errorf("install Podman stack: %w", err)
	}
	return nil
}

func checkPodmanSpace(ctx context.Context, vm *VM, cell *state.Cell) error {
	output, err := vm.Run(ctx, `df -Pk /opt/hurdbox | awk 'NR==2 {print int($4/1024)}'`)
	if err != nil {
		return err
	}
	free, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil {
		return fmt.Errorf("could not parse free space on /opt/hurdbox: %q", output)
	}
	minFree := envPositiveDefault(cell, "HURDBOX_PODMAN_MIN_FREE_MB", 256)
	warnFree := envPositiveDefault(cell, "HURDBOX_PODMAN_WARN_FREE_MB", 512)
	if free < minFree {
		return fmt.Errorf("podman preflight: %d MB free on /opt/hurdbox, below required %d MB (use an aux disk or smaller image)", free, minFree)
	}
	if free < warnFree {
		cell.Warnings = append(cell.Warnings, fmt.Sprintf("%d MB free on /opt/hurdbox (< %d MB); container start may exhaust disk", free, warnFree))
	}
	return nil
}

func resetPodmanStorage(ctx context.Context, vm *VM) error {
	_, err := vm.Run(ctx, `set -e
if test ! -x /usr/local/bin/podman; then exit 0; fi
timeout 20 /usr/local/bin/podman rm -f cell >/dev/null 2>&1 || true
timeout 30 /usr/local/bin/podman system reset -f >/tmp/hurdbox-reset.log 2>&1
for dir in /opt/hurdbox/podman-storage/vfs/dir/*; do
  test ! -e "$dir" || { echo "sandbox: orphaned vfs clone: $dir" >&2; exit 1; }
done`)
	return err
}

func fileExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func envDefault(cell *state.Cell, name, fallback string) string {
	if value := CellValue(cell, name); value != "" {
		return value
	}
	return fallback
}

func envPositiveDefault(cell *state.Cell, name string, fallback int) int {
	if value := RequestPositive(cell.Env, name); value > 0 {
		return value
	}
	return fallback
}

const podmanInstallScript = `#!/bin/sh
set -e
min_free_mb=$1
warn_free_mb=$2
mkdir -p /usr/local/bin /usr/local/libexec/podman /usr/libexec/podman /etc/containers /run/podman-runroot /opt/hurdbox/podman-storage /opt/hurdbox/agents
tar -xzf /tmp/hurdbox-podman-stage.tgz -C /usr/local/bin
install -m 0755 /tmp/hurdbox-conmon-hurd /usr/local/libexec/podman/conmon
install -m 0755 /tmp/hurdbox-catatonit /usr/local/libexec/podman/catatonit
install -m 0755 /tmp/hurdbox-catatonit /usr/libexec/podman/catatonit
install -m 0755 /tmp/hurdbox-podman /usr/local/bin/podman
cat > /etc/containers/storage.conf <<'EOF'
[storage]
driver = "vfs"
graphroot = "/opt/hurdbox/podman-storage"
runroot = "/run/podman-runroot"
EOF
cat > /etc/containers/policy.json <<'EOF'
{"default":[{"type":"insecureAcceptAnything"}]}
EOF
/usr/local/bin/podman load -i /opt/hurdbox/agent-image.tar >/tmp/hurdbox-load.log 2>&1
ref=$(sed -n 's/^Loaded image: //p' /tmp/hurdbox-load.log | tail -1)
test -n "$ref" || { cat /tmp/hurdbox-load.log >&2; exit 1; }
printf '%s\n' "$ref" > /tmp/hurdbox-image-ref
printf '%s\n' "$ref" > /opt/hurdbox/image-ref
rm -f /tmp/hurdbox-podman-stage.tgz /tmp/hurdbox-conmon-hurd /tmp/hurdbox-catatonit /tmp/hurdbox-podman /opt/hurdbox/agent-image.tar
/usr/local/bin/podman version >/dev/null
free_mb=$(df -Pk /opt/hurdbox | awk 'NR==2 {print int($4/1024)}')
case "$free_mb" in
  ''|*[!0-9]*) echo "could not determine free space on /opt/hurdbox" >&2; exit 1 ;;
esac
if [ "$free_mb" -lt "$min_free_mb" ]; then
  echo "podman preflight: ${free_mb} MB free, below required ${min_free_mb} MB" >&2
  exit 1
fi
if [ "$free_mb" -lt "$warn_free_mb" ]; then
  echo "warning: ${free_mb} MB free on /opt/hurdbox (< ${warn_free_mb} MB)" >&2
fi
echo "$ref"
`
