package lifecycle

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/proc"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type VM struct {
	env       Environment
	dir       string
	scratch   string
	sshPort   int
	key       string
	baseImage string
}

func newVM(env Environment, scratch string, cell state.Cell) *VM {
	return &VM{env: env, dir: filepath.Join(scratch, "state", "vms", "hb-"+cell.ID), scratch: scratch, sshPort: cell.VM.SSHPort,
		key: filepath.Join(env.HURDKIT, "img", "keys", "root_p384")}
}

func (v *VM) Boot(ctx context.Context, cell *state.Cell, logPath string) error {
	if err := os.MkdirAll(v.dir, 0o700); err != nil {
		return err
	}
	relayDir := cell.RelayDir
	if strings.ContainsAny(relayDir, " \t\r\n") {
		return fmt.Errorf("relay path contains whitespace, unsafe for QEMU_EXTRA: %s", relayDir)
	}
	relays := map[string]int{"9p": cell.NineP.HostPort, "proxy": cell.Proxy.HostPort}
	var network []string
	for _, name := range []string{"9p", "proxy"} {
		path := filepath.Join(relayDir, name)
		content := "#!/bin/sh\nexec " + shellQuote(v.env.Binary) + " _relay 127.0.0.1 " + strconv.Itoa(relays[name]) + "\n"
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			return err
		}
		network = append(network, "-set netdev.net0.guestfwd=tcp:10.0.2.2:"+strconv.Itoa(relays[name])+"-cmd:"+path)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command := exec.CommandContext(ctx, filepath.Join(v.env.HURDKIT, "scripts", "hurd_vm.sh"), "virtio")
	command.Stdout = logFile
	command.Stderr = logFile
	baseImage := v.baseImage
	if baseImage == "" {
		baseImage = cell.Resources.BaseImage
	}
	if baseImage == "" {
		baseImage = filepath.Join(v.env.HURDKIT, "img", "hurd.vm.qcow2")
	}
	command.Env = withEnv(os.Environ(), map[string]string{
		"NAME": "hb-" + cell.ID, "SSH_PORT": strconv.Itoa(cell.VM.SSHPort), "SSH_HOST": "127.0.0.1",
		"BASE_IMG": baseImage, "RAM_MB": strconv.Itoa(cell.Resources.RAMMB), "CPU_NUM": strconv.Itoa(cell.Resources.CPUNum),
		"MODE": "virtio", "TMPIMG": filepath.Join(v.dir, "vm.snapshot.qcow2"),
		"PIDFILE": filepath.Join(v.dir, "vm.pid"), "SERIAL_LOG": filepath.Join(v.dir, "vm-serial.log"),
		"MONITOR": filepath.Join(v.dir, "vm-monitor.sock"), "DAEMONIZE": "1", "WAIT_SSH": "12m",
		"AUX_IMG": filepath.Join(v.dir, "vm.aux.qcow2"), "AUX_REUSE": "0", "HOSTFWDS": "",
		"QEMU_EXTRA": "-set netdev.net0.restrict=on -set netdev.net0.ipv6=off " + strings.Join(network, " "),
	})
	if cell.Resources.AuxDiskGB > 0 {
		command.Env = withEnv(command.Env, map[string]string{"AUX_DISK_SIZE_GB": strconv.Itoa(cell.Resources.AuxDiskGB)})
	}
	if err := command.Run(); err != nil {
		return fmt.Errorf("boot VM: %w (see %s)", err, logPath)
	}
	pidData, err := os.ReadFile(filepath.Join(v.dir, "vm.pid"))
	if err != nil {
		return fmt.Errorf("read VM pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil {
		return fmt.Errorf("parse VM pid: %w", err)
	}
	ref, err := proc.Ref(pid)
	if err != nil {
		return err
	}
	cell.VM.ProcessRef = ref
	cell.VM.Instance = "hb-" + cell.ID
	cell.VM.BaseImage = baseImage
	cell.VM.Mode = "virtio"
	cell.VM.OwnsVM = true
	return nil
}

func (v *VM) Run(ctx context.Context, command string) (string, error) {
	args := append(v.sshOptions(), "root@127.0.0.1", command)
	output, err := exec.CommandContext(ctx, "ssh", args...).CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("guest command failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func (v *VM) Put(ctx context.Context, local, remote string) error {
	args := []string{"-q", "-i", v.key, "-P", strconv.Itoa(v.sshPort),
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
		"-o", "IdentitiesOnly=yes", "-o", "ConnectTimeout=10", local, "root@127.0.0.1:" + remote}
	output, err := exec.CommandContext(ctx, "scp", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("copy %s to guest: %w: %s", local, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func (v *VM) Probe(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	_, err := v.Run(ctx, "true")
	return err == nil
}

func (v *VM) sshOptions() []string {
	return []string{"-i", v.key, "-p", strconv.Itoa(v.sshPort),
		"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3", "-o", "TCPKeepAlive=yes",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR"}
}

func (v *VM) CellSSH(cell state.Cell, tty bool, remote string) *exec.Cmd {
	forward := append([]string{"ssh"}, v.sshOptions()...)
	forward = append(forward, "-W", "127.0.0.1:"+strconv.Itoa(cell.Runtime.SplicePort), "root@127.0.0.1")
	args := []string{"-i", v.key, "-p", strconv.Itoa(cell.Runtime.SplicePort),
		"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3", "-o", "TCPKeepAlive=yes",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
		"-o", "ProxyCommand=" + ShellJoin(forward)}
	if tty {
		args = append(args, "-t")
	}
	args = append(args, "root@127.0.0.1", remote)
	return exec.Command("ssh", args...)
}

func withEnv(base []string, values map[string]string) []string {
	out := make([]string, 0, len(base)+len(values))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[name]; !replaced {
			out = append(out, entry)
		}
	}
	for name, value := range values {
		out = append(out, name+"="+value)
	}
	return out
}

func commandOutputSnippet(output []byte) string {
	const limit = 4096
	if len(output) > limit {
		output = output[len(output)-limit:]
	}
	return string(bytes.TrimSpace(output))
}
