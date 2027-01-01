package lifecycle

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/proc"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

const preparedPodmanEnv = "HURDBOX_PODMAN_PREPARED"

func podmanPreparedCache(cell *state.Cell) string {
	cache := CellValue(cell, "HURDBOX_PODMAN_CACHE")
	if cache == "" {
		cache = "/tmp/opencode/hurdbox-podman-cache"
	}
	return filepath.Join(cache, "prepared")
}

func resolvedBaseImage(env Environment, cell *state.Cell) string {
	if cell.Resources.BaseImage != "" {
		return cell.Resources.BaseImage
	}
	return filepath.Join(env.HURDKIT, "img", "hurd.vm.qcow2")
}

func podmanPreparedKey(env Environment, cell *state.Cell, artifactDir, stage, imageTar, baseImage string) (string, error) {
	parts := []string{podmanInstallScript}
	for _, path := range []string{
		baseImage, stage, imageTar,
		filepath.Join(artifactDir, "podman"),
		filepath.Join(artifactDir, "conmon-hurd"),
		filepath.Join(artifactDir, "catatonit"),
	} {
		digest, err := digestFile(path)
		if err != nil {
			return "", err
		}
		parts = append(parts, digest)
	}
	return combineDigest(parts...), nil
}

func freeHostPorts(count int) ([]int, error) {
	var listeners []net.Listener
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	ports := make([]int, 0, count)
	for range count {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, listener)
		ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func copyFileAtomic(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	temp, err := os.CreateTemp(filepath.Dir(destination), ".image-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err := io.Copy(temp, input); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, destination)
}

func (m *Manager) ensurePodmanImage(ctx context.Context, cell *state.Cell) (string, error) {
	preparedDir := podmanPreparedCache(cell)
	if err := os.MkdirAll(preparedDir, 0o700); err != nil {
		return "", err
	}
	lockFile, err := os.OpenFile(filepath.Join(preparedDir, "prepare.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

	prepareLog := filepath.Join(preparedDir, "prepare.log")
	artifactDir, stage, imageTar, err := ensurePodmanArtifacts(ctx, m.env, cell, prepareLog)
	if err != nil {
		return "", err
	}
	baseImage := resolvedBaseImage(m.env, cell)
	key, err := podmanPreparedKey(m.env, cell, artifactDir, stage, imageTar, baseImage)
	if err != nil {
		return "", err
	}
	target := filepath.Join(preparedDir, "image-"+key+".qcow2")
	if fileExists(target) {
		m.prunePodmanPreparedImages(preparedDir, target)
		return target, nil
	}

	ports, err := freeHostPorts(3)
	if err != nil {
		return "", err
	}
	template := *cell
	template.ID = "podmanprep-" + key[:12]
	template.Name = template.ID
	template.VM = state.VMState{SSHPort: ports[0]}
	template.NineP = state.ServiceProcess{HostPort: ports[1]}
	template.Proxy = state.ServiceProcess{HostPort: ports[2]}
	template.Policy = state.PolicySnapshot{}
	template.RelayDir = filepath.Join(preparedDir, "relay-"+key[:12])
	template.Resources.AuxDiskGB = 0
	template.Resources.BaseImage = baseImage
	template.Resources.Masks = nil
	template.StageScript = ""
	template.Env = nil
	if err := os.MkdirAll(template.RelayDir, 0o700); err != nil {
		return "", err
	}
	templateVM := newVM(m.env, m.scratch, template)
	templateVMDir := templateVM.dir
	_ = os.RemoveAll(templateVMDir)
	defer func() {
		if proc.Alive(template.VM.ProcessRef) {
			_ = proc.Stop(template.VM.ProcessRef, 10*time.Second)
		}
		_ = os.RemoveAll(templateVMDir)
		_ = os.RemoveAll(template.RelayDir)
		_ = os.RemoveAll(filepath.Join(m.scratch, "state", "cells", template.ID))
	}()

	bootCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	err = templateVM.Boot(bootCtx, &template, prepareLog)
	cancel()
	if err != nil {
		return "", fmt.Errorf("boot Podman template VM: %w", err)
	}
	if _, err := templateVM.Run(ctx, "mkdir -p /opt/hurdbox"); err != nil {
		return "", err
	}
	for _, item := range []struct{ local, remote string }{
		{stage, "/tmp/hurdbox-podman-stage.tgz"},
		{filepath.Join(artifactDir, "conmon-hurd"), "/tmp/hurdbox-conmon-hurd"},
		{filepath.Join(artifactDir, "podman"), "/tmp/hurdbox-podman"},
		{filepath.Join(artifactDir, "catatonit"), "/tmp/hurdbox-catatonit"},
		{imageTar, "/opt/hurdbox/agent-image.tar"},
	} {
		if err := templateVM.Put(ctx, item.local, item.remote); err != nil {
			return "", err
		}
	}
	if err := installPodmanStack(ctx, templateVM, &template, artifactDir, stage, imageTar); err != nil {
		return "", err
	}
	_, _ = templateVM.Run(ctx, "sync")
	shutdownCtx, shutdownCancel := context.WithTimeout(ctx, 15*time.Second)
	_, _ = templateVM.Run(shutdownCtx, "shutdown -h now")
	shutdownCancel()
	deadline := time.Now().Add(15 * time.Second)
	for proc.Alive(template.VM.ProcessRef) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if proc.Alive(template.VM.ProcessRef) {
		_ = proc.Stop(template.VM.ProcessRef, 10*time.Second)
	}
	if proc.Alive(template.VM.ProcessRef) {
		return "", fmt.Errorf("Podman template VM did not stop")
	}
	snapshot := filepath.Join(templateVMDir, "vm.snapshot.qcow2")
	if !fileExists(snapshot) {
		return "", fmt.Errorf("Podman template VM snapshot missing: %s", snapshot)
	}
	if err := copyFileAtomic(snapshot, target, 0o600); err != nil {
		return "", err
	}
	m.prunePodmanPreparedImages(preparedDir, target)
	return target, nil
}
