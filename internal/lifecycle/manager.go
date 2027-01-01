package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
	"github.com/venatiodecorus/hurdbox/internal/proc"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Manager struct {
	scratch      string
	config       *config.Store
	cells        *state.Store
	events       *events.Ring
	ports        *state.PortAllocator
	env          Environment
	drivers      map[state.Backend]Driver
	ninePStarter func(*state.Cell) error
	proxyStarter func(*state.Cell, bool) error
	vmBooter     func(context.Context, *VM, *state.Cell, string) error
	warm         *warmPool
	locksMu      sync.Mutex
	locks        map[string]*sync.Mutex
}

type PolicyRequiredError struct{ Workspace string }

func (e *PolicyRequiredError) Error() string {
	return "select a network policy for new workspace " + e.Workspace
}

func NewManager(scratch string, cfg *config.Store, cells *state.Store, eventRing *events.Ring, ports *state.PortAllocator, env Environment) *Manager {
	m := &Manager{scratch: scratch, config: cfg, cells: cells, events: eventRing, ports: ports, env: env,
		drivers: map[state.Backend]Driver{state.BackendSubhurd: subhurdDriver{}, state.BackendPodman: podmanDriver{}}, locks: map[string]*sync.Mutex{}}
	m.ninePStarter = m.startNineP
	m.proxyStarter = m.startProxy
	m.vmBooter = func(ctx context.Context, vm *VM, cell *state.Cell, logPath string) error {
		return vm.Boot(ctx, cell, logPath)
	}
	m.warm = newWarmPool(m)
	return m
}

func (m *Manager) Up(ctx context.Context, request api.CreateCellRequest) (result state.Cell, retErr error) {
	start := time.Now()
	cell, err := m.newCell(request)
	if err != nil {
		return state.Cell{}, err
	}
	timer := newStartupTimer(m.scratch, cell.ID, start)
	ctx = withStartupTimer(ctx, timer)
	lock := m.cellLock(cell.ID)
	lock.Lock()
	defer lock.Unlock()
	if err := m.cells.Create(cell); err != nil {
		return state.Cell{}, err
	}
	timer.mark("cell.prepare")
	defer func() {
		if retErr == nil {
			return
		}
		if logDir := m.preserveFailureLogs(cell); logDir != "" {
			retErr = fmt.Errorf("%w (failure logs: %s)", retErr, logDir)
		}
		cleanupErr := m.cleanup(context.Background(), &cell)
		if cleanupErr == nil {
			_ = m.cells.Delete(cell.ID)
		} else {
			cell.State = state.StateFailed
			cell.LastError = retErr.Error() + "; cleanup: " + cleanupErr.Error()
			_ = m.cells.Save(cell)
			retErr = fmt.Errorf("%w; cleanup incomplete: %v", retErr, cleanupErr)
		}
		m.events.Publish("cell.state", cell.ID, map[string]any{"state": "failed", "error": retErr.Error()})
	}()
	preparedImage := ""
	if cell.Backend == state.BackendPodman && cell.Resources.AuxDiskGB == 0 {
		preparedImage, err = m.ensurePodmanImage(ctx, &cell)
		if err != nil {
			return state.Cell{}, fmt.Errorf("prepare Podman image: %w", err)
		}
		if cell.Env == nil {
			cell.Env = map[string]string{}
		}
		cell.Env[preparedPodmanEnv] = preparedImage
		startupMark(ctx, "podman.prepare-image")
	}
	warm := m.takeWarm(m.warmKey(&cell, preparedImage))
	if warm != nil {
		m.ports.Release(warm.id)
		targetDir := filepath.Join(m.scratch, "state", "vms", "hb-"+cell.ID)
		_ = os.RemoveAll(targetDir)
		if err := os.Rename(warm.dir, targetDir); err != nil {
			m.stopWarmVM(warm)
			warm = nil
		} else {
			_ = os.RemoveAll(warm.logDir)
			_ = os.RemoveAll(filepath.Dir(warm.logDir))
			cell.VM = warm.vm
			cell.VM.Instance = "hb-" + cell.ID
			cell.VM.SSHPort = warm.sshPort
			cell.NineP.HostPort = warm.ninepPort
			cell.Proxy.HostPort = warm.proxyPort
			cell.RelayDir = warm.relayDir
			if err := m.ports.Restore(cell.ID, warm.sshPort); err != nil {
				return state.Cell{}, err
			}
			if err := m.ports.Restore(cell.ID, warm.ninepPort); err != nil {
				return state.Cell{}, err
			}
			if err := m.ports.Restore(cell.ID, warm.proxyPort); err != nil {
				return state.Cell{}, err
			}
		}
	}
	if warm == nil {
		vmPort, err := m.ports.Allocate(cell.ID, 3800, 4199)
		if err != nil {
			return state.Cell{}, err
		}
		ninePPort, err := m.ports.Allocate(cell.ID, 5700, 6099)
		if err != nil {
			return state.Cell{}, err
		}
		cell.VM.SSHPort = vmPort
		cell.VM.OwnsVM = true
		cell.NineP.HostPort = ninePPort
		cell.RelayDir = filepath.Join(m.scratch, "state", "relays", cell.ID)
		if err := os.MkdirAll(cell.RelayDir, 0o700); err != nil {
			return state.Cell{}, err
		}
	}
	if err := m.cells.Save(cell); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "cell.create")
	m.events.Publish("cell.created", cell.ID, map[string]any{"backend": cell.Backend, "workspace": cell.Workspace})
	var ninePErr error
	for range 20 {
		ninePErr = m.ninePStarter(&cell)
		if ninePErr == nil {
			break
		}
		if !strings.Contains(ninePErr.Error(), "Address already in use") && !strings.Contains(ninePErr.Error(), "EADDRINUSE") {
			return state.Cell{}, ninePErr
		}
		retryPort, err := m.ports.Allocate(cell.ID, 5700, 6099)
		if err != nil {
			return state.Cell{}, err
		}
		cell.NineP.HostPort = retryPort
		if err := m.cells.Save(cell); err != nil {
			return state.Cell{}, err
		}
	}
	if ninePErr != nil {
		return state.Cell{}, ninePErr
	}
	startupMark(ctx, "services.9p")
	if err := m.proxyStarter(&cell, false); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "services.proxy")
	m.events.Publish("cell.service", cell.ID, map[string]any{"services": "9p and proxy ready"})
	vm := newVM(m.env, m.scratch, cell)
	vm.baseImage = preparedImage
	if warm != nil {
		startupMark(ctx, "vm.warm")
	} else {
		var bootErr error
		for range 10 {
			vm = newVM(m.env, m.scratch, cell)
			vm.baseImage = preparedImage
			bootCtx, cancel := context.WithTimeout(ctx, 13*time.Minute)
			bootErr = m.vmBooter(bootCtx, vm, &cell, cellLog(m.scratch, cell.ID, "vm.log"))
			cancel()
			if bootErr == nil {
				break
			}
			logData, _ := os.ReadFile(cellLog(m.scratch, cell.ID, "vm.log"))
			logText := strings.ToLower(string(logData))
			if !isPortBindFailure(logText) {
				return state.Cell{}, bootErr
			}
			if proc.Alive(cell.VM.ProcessRef) {
				return state.Cell{}, bootErr
			}
			_ = os.RemoveAll(vm.dir)
			cell.VM.ProcessRef = state.ProcessRef{}
			vmPort, err := m.ports.Allocate(cell.ID, 3800, 4199)
			if err != nil {
				return state.Cell{}, err
			}
			cell.VM.SSHPort = vmPort
			if err := m.cells.Save(cell); err != nil {
				return state.Cell{}, err
			}
		}
		if bootErr != nil {
			return state.Cell{}, bootErr
		}
		startupMark(ctx, "vm.boot")
	}
	if err := m.cells.Save(cell); err != nil {
		return state.Cell{}, err
	}
	driver := m.drivers[cell.Backend]
	if driver == nil {
		return state.Cell{}, fmt.Errorf("backend %q is not implemented", cell.Backend)
	}
	if err := driver.Prepare(ctx, vm, &cell); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "driver.prepare")
	if err := runStageHook(ctx, vm, &cell); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "stage")
	if err := driver.Setup(ctx, vm, &cell); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "driver.setup")
	cell.State = state.StateReady
	cell.Health = state.HealthUnknown
	if err := m.cells.Save(cell); err != nil {
		return state.Cell{}, err
	}
	startupMark(ctx, "ready")
	m.events.Publish("cell.state", cell.ID, map[string]any{"state": cell.State, "backend": cell.Backend})
	m.maybeSpawnWarm(cell, preparedImage)
	return cell, nil
}

func (m *Manager) newCell(request api.CreateCellRequest) (state.Cell, error) {
	cfg, revision := m.config.Get()
	if request.Kind == "" {
		request.Kind = state.KindManual
	}
	if err := state.ValidateName(request.Name, request.Kind); err != nil {
		return state.Cell{}, err
	}
	if request.Workspace == "" {
		return state.Cell{}, fmt.Errorf("workspace is required")
	}
	workspace := config.CanonicalPath(request.Workspace)
	info, err := os.Stat(workspace)
	if err != nil || !info.IsDir() {
		return state.Cell{}, fmt.Errorf("workspace is not a directory: %s", workspace)
	}
	if request.Backend == "" {
		request.Backend = state.Backend(RequestValue(request.Env, "HURDBOX_CELL"))
	}
	if request.Backend == "" {
		request.Backend = state.Backend(cfg.Defaults.Backend)
	}
	if request.Backend != state.BackendSubhurd && request.Backend != state.BackendPodman {
		return state.Cell{}, fmt.Errorf("unknown backend %q", request.Backend)
	}
	if request.Mountpoint == "" {
		request.Mountpoint = cfg.Defaults.Mountpoint
	}
	if !filepath.IsAbs(request.Mountpoint) || request.Mountpoint == "/" {
		return state.Cell{}, fmt.Errorf("mountpoint must be an absolute path other than /")
	}
	resources := request.Resources
	resources.CPUNum = defaultPositive(resources.CPUNum, RequestPositive(request.Env, "CPU_NUM"), cfg.Defaults.CPUNum)
	resources.RAMMB = defaultPositive(resources.RAMMB, RequestPositive(request.Env, "RAM_MB"), cfg.Defaults.RAMMB)
	if resources.AuxDiskGB == 0 {
		resources.AuxDiskGB = RequestPositive(request.Env, "HURDBOX_PODMAN_AUX_DISK_GB")
	}
	if resources.BaseImage == "" {
		resources.BaseImage = RequestValue(request.Env, "BASE_IMG")
	}
	if resources.CPUNum <= 0 || resources.RAMMB <= 0 || resources.AuxDiskGB < 0 {
		return state.Cell{}, fmt.Errorf("invalid cell resources")
	}
	for _, mask := range resources.Masks {
		if !filepath.IsAbs(mask) || strings.Contains(mask, "\n") {
			return state.Cell{}, fmt.Errorf("invalid mask path %q", mask)
		}
	}
	policy := request.Policy
	if policy == "" {
		policy = RequestValue(request.Env, "HURDBOX_PROXY_POLICY")
	}
	policyFile := request.PolicyFile
	if policyFile == "" {
		policyFile = RequestValue(request.Env, "HURDBOX_PROXY_POLICY_FILE")
	}
	if policyFile != "" {
		policyFile = config.CanonicalPath(policyFile)
		if info, err := os.Stat(policyFile); err != nil || !info.Mode().IsRegular() {
			return state.Cell{}, fmt.Errorf("policy file is not readable: %s", policyFile)
		}
		if !config.OutsideWorkspace(workspace, policyFile) {
			return state.Cell{}, fmt.Errorf("per-cell policy file must be outside the shared workspace")
		}
	}
	for _, path := range []string{m.config.Dir(), filepath.Join(m.config.Dir(), "config.toml"), filepath.Join(m.config.Dir(), "secrets.toml")} {
		if !config.OutsideWorkspace(workspace, path) {
			return state.Cell{}, fmt.Errorf("proxy configuration must be outside the shared workspace")
		}
	}
	if policy == "" && policyFile == "" {
		if _, ok := cfg.Workspaces[workspace]; !ok {
			return state.Cell{}, &PolicyRequiredError{Workspace: workspace}
		}
	}
	if policy != "" && !config.ValidPreset(policy) {
		return state.Cell{}, fmt.Errorf("invalid policy preset %q", policy)
	}
	resolved, err := config.Resolve(cfg, workspace, policy, policyFile)
	if err != nil {
		return state.Cell{}, err
	}
	scheme := RequestValue(request.Env, "HURDBOX_PROXY_UPSTREAM_SCHEME")
	if scheme == "" {
		scheme = cfg.Defaults.ProxyUpstreamScheme
	}
	return state.Cell{ID: request.Name, Name: request.Name, Kind: request.Kind, Agent: request.Agent, CreatedAt: time.Now().UTC(), Backend: request.Backend, Workspace: workspace,
		Mountpoint: request.Mountpoint, Resources: resources, StageScript: request.StageScript, Env: request.Env,
		Policy: state.PolicySnapshot{Preset: resolved.Preset, PolicyFile: policyFile, ConfigRevision: revision, UpstreamScheme: scheme}}, nil
}

func (m *Manager) startNineP(cell *state.Cell) error {
	command := exec.Command("python3", filepath.Join(m.env.HURDKIT, "toolchain", "9p-server.py"), cell.Workspace,
		fmt.Sprintf("127.0.0.1:%d", cell.NineP.HostPort))
	return m.startService(cell, "9p", command, "", "9p-server: serving ")
}

func (m *Manager) startProxy(cell *state.Cell, restart bool) error {
	listen := fmt.Sprintf("127.0.0.1:%d", cell.Proxy.HostPort)
	if !restart && cell.Proxy.HostPort == 0 {
		listen = "127.0.0.1:0"
	}
	ready := filepath.Join(m.scratch, "state", "cells", cell.ID, "proxy.ready")
	_ = os.Remove(ready)
	command := exec.Command(m.env.Binary, "_proxy", "--listen", listen, "--ready-file", ready,
		"--config-dir", m.config.Dir(), "--workspace", cell.Workspace, "--policy", cell.Policy.Preset,
		"--upstream-scheme", cell.Policy.UpstreamScheme)
	if cell.Policy.PolicyFile != "" {
		command.Args = append(command.Args, "--policy-file", cell.Policy.PolicyFile)
	}
	if err := m.startService(cell, "proxy", command, ready, ""); err != nil {
		return err
	}
	address, err := os.ReadFile(ready)
	if err != nil {
		return err
	}
	_, portText, err := net.SplitHostPort(strings.TrimSpace(string(address)))
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return err
	}
	cell.Proxy.HostPort = port
	return m.cells.Save(*cell)
}

func (m *Manager) startService(cell *state.Cell, name string, command *exec.Cmd, readyFile, logReady string) error {
	logPath := cellLog(m.scratch, cell.ID, name+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		logFile.Close()
		return err
	}
	command.Stdin = null
	command.Stdout = logFile
	command.Stderr = logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		null.Close()
		logFile.Close()
		return fmt.Errorf("start %s: %w", name, err)
	}
	_ = null.Close()
	_ = logFile.Close()
	go func() { _ = command.Wait() }()
	ref, err := proc.Ref(command.Process.Pid)
	if err != nil {
		return err
	}
	switch name {
	case "9p":
		cell.NineP.ProcessRef = ref
	case "proxy":
		cell.Proxy.ProcessRef = ref
	}
	if err := m.cells.Save(*cell); err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if readyFile != "" {
			if data, err := os.ReadFile(readyFile); err == nil && len(strings.TrimSpace(string(data))) > 0 {
				return nil
			}
		}
		if logReady != "" {
			if data, err := os.ReadFile(logPath); err == nil && strings.Contains(string(data), logReady) {
				return nil
			}
		}
		if !proc.Alive(ref) {
			data, _ := os.ReadFile(logPath)
			return fmt.Errorf("%s exited during startup: %s", name, commandOutputSnippet(data))
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s did not become ready; see %s", name, logPath)
}

func (m *Manager) Down(ctx context.Context, id string) error {
	lock := m.cellLock(id)
	lock.Lock()
	defer lock.Unlock()
	cell, ok := m.cells.Get(id)
	if !ok {
		return fmt.Errorf("cell %q does not exist", id)
	}
	cell.State = state.StateStopping
	if err := m.cells.Save(cell); err != nil {
		return err
	}
	if err := m.cleanup(ctx, &cell); err != nil {
		cell.State = state.StateFailed
		cell.LastError = err.Error()
		_ = m.cells.Save(cell)
		return err
	}
	if err := m.cells.Delete(id); err != nil {
		return err
	}
	m.events.Publish("cell.state", id, map[string]any{"state": "down"})
	if len(m.cells.List()) == 0 {
		m.stopAllWarm(false)
	}
	return nil
}

func (m *Manager) cleanup(ctx context.Context, cell *state.Cell) error {
	var failures []error
	vm := newVM(m.env, m.scratch, *cell)
	if cell.VM.OwnsVM && cell.VM.ProcessRef.PID == 0 {
		if data, err := os.ReadFile(filepath.Join(vm.dir, "vm.pid")); err == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data))); parseErr == nil {
				if ref, refErr := proc.Ref(pid); refErr == nil {
					cell.VM.ProcessRef = ref
				}
			}
		}
	}
	if cell.VM.OwnsVM {
		if proc.Alive(cell.VM.ProcessRef) {
			if vm.Probe(ctx) {
				if driver := m.drivers[cell.Backend]; driver != nil {
					if err := driver.Teardown(ctx, vm, cell); err != nil {
						failures = append(failures, err)
					}
				}
			} else {
				m.events.Publish("daemon.warning", cell.ID, map[string]any{"message": "VM not responding; discarding its state"})
			}
		}
	}
	for name, service := range map[string]state.ServiceProcess{"proxy": cell.Proxy, "9p": cell.NineP} {
		if err := proc.Stop(service.ProcessRef, 5*time.Second); err != nil {
			failures = append(failures, fmt.Errorf("stop %s: %w", name, err))
		}
	}
	if err := proc.Stop(cell.VM.ProcessRef, 10*time.Second); err != nil {
		failures = append(failures, fmt.Errorf("stop VM: %w", err))
	}
	if !proc.Alive(cell.VM.ProcessRef) && cell.VM.Instance != "" {
		if err := os.RemoveAll(vm.dir); err != nil {
			failures = append(failures, fmt.Errorf("remove VM state: %w", err))
		}
	}
	if cell.RelayDir != "" {
		if err := os.RemoveAll(cell.RelayDir); err != nil {
			failures = append(failures, fmt.Errorf("remove relays: %w", err))
		}
	}
	m.ports.Release(cell.ID)
	return errors.Join(failures...)
}

func (m *Manager) Status(ctx context.Context, id string) (string, error) {
	cell, ok := m.cells.Get(id)
	if !ok {
		return "", fmt.Errorf("cell %q does not exist", id)
	}
	driver := m.drivers[cell.Backend]
	if driver == nil {
		return "", fmt.Errorf("backend %q is not implemented", cell.Backend)
	}
	return driver.Status(ctx, newVM(m.env, m.scratch, cell), &cell)
}

func (m *Manager) PrepareExec(id string, request api.ExecRequest) (*exec.Cmd, state.Cell, error) {
	cell, ok := m.cells.Get(id)
	if !ok {
		return nil, state.Cell{}, fmt.Errorf("cell %q does not exist", id)
	}
	if cell.State != state.StateReady && cell.State != state.StateDegraded {
		return nil, state.Cell{}, fmt.Errorf("cell %q is not ready (%s)", id, cell.State)
	}
	driver := m.drivers[cell.Backend]
	if driver == nil {
		return nil, state.Cell{}, fmt.Errorf("backend %q is not implemented", cell.Backend)
	}
	command, err := driver.Exec(newVM(m.env, m.scratch, cell), cell, request)
	return command, cell, err
}

func (m *Manager) ChangeSessions(id string, delta int) {
	m.changeActivity(id, delta, false)
}

func (m *Manager) ChangeRuns(id string, delta int) {
	m.changeActivity(id, delta, true)
}

func (m *Manager) changeActivity(id string, delta int, run bool) {
	cell, ok := m.cells.Get(id)
	if !ok {
		return
	}
	if run {
		cell.ActiveRuns += delta
		if cell.ActiveRuns < 0 {
			cell.ActiveRuns = 0
		}
	} else {
		cell.ActiveSessions += delta
		if cell.ActiveSessions < 0 {
			cell.ActiveSessions = 0
		}
	}
	_ = m.cells.Save(cell)
	eventType := "cell.session.ended"
	if delta > 0 {
		eventType = "cell.session.started"
	}
	if run {
		eventType = "run.started"
		if delta < 0 {
			eventType = "run.exited"
		}
	}
	m.events.Publish(eventType, id, map[string]any{"active_sessions": cell.ActiveSessions, "active_runs": cell.ActiveRuns})
}

func (m *Manager) Reconcile(ctx context.Context) error {
	for _, cell := range m.cells.List() {
		changed := false
		if cell.ActiveSessions > 0 || cell.ActiveRuns > 0 {
			m.events.Publish("run.interrupted", cell.ID, map[string]any{"reason": "daemon restarted"})
			if cell.ActiveRuns > 0 {
				if cell.Kind == state.KindAgent {
					cell.State = state.StateDegraded
				}
				cell.LastError = "agent run interrupted by daemon restart"
			}
			cell.ActiveSessions = 0
			cell.ActiveRuns = 0
			changed = true
		}
		if cell.State == state.StateStarting || cell.State == state.StateStopping {
			cell.State = state.StateDegraded
			cell.LastError = "operation interrupted by daemon restart"
			changed = true
		}
		if cell.VM.OwnsVM && !proc.Alive(cell.VM.ProcessRef) {
			cell.State = state.StateDegraded
			cell.Health = state.HealthUnhealthy
			cell.LastError = "VM process is not running"
			changed = true
		} else if cell.State == state.StateReady {
			if !proc.Alive(cell.NineP.ProcessRef) {
				if err := m.startNineP(&cell); err != nil {
					return fmt.Errorf("restart 9p for %s: %w", cell.ID, err)
				}
				changed = true
			}
			if !proc.Alive(cell.Proxy.ProcessRef) {
				if err := m.startProxy(&cell, true); err != nil {
					cell.State = state.StateDegraded
					cell.LastError = "proxy restart failed: " + err.Error()
				}
				changed = true
			}
		}
		if changed {
			if err := m.cells.Save(cell); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *Manager) preserveFailureLogs(cell state.Cell) string {
	source := filepath.Join(m.scratch, "state", "cells", cell.ID, "logs")
	entries, err := os.ReadDir(source)
	if err != nil || len(entries) == 0 {
		return ""
	}
	destination := filepath.Join(m.scratch, "failures", cell.ID+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(destination, 0o700); err != nil {
		return ""
	}
	copied := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(destination, entry.Name()), data, 0o600); err == nil {
			copied = true
		}
	}
	if !copied {
		return ""
	}
	return destination
}

func (m *Manager) cellLock(id string) *sync.Mutex {
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
	if m.locks[id] == nil {
		m.locks[id] = &sync.Mutex{}
	}
	return m.locks[id]
}

func isPortBindFailure(logText string) bool {
	logText = strings.ToLower(logText)
	for _, signature := range []string{"address already in use", "failed to bind", "could not set up host forwarding rule"} {
		if strings.Contains(logText, signature) {
			return true
		}
	}
	return false
}

func defaultPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func envPositive(name string) int {
	value, _ := strconv.Atoi(os.Getenv(name))
	return value
}
