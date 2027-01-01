package lifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/proc"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type warmVM struct {
	id        string
	key       string
	dir       string
	relayDir  string
	logDir    string
	sshPort   int
	ninepPort int
	proxyPort int
	vm        state.VMState
}

type warmPool struct {
	manager *Manager
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	closed  bool
	items   map[string][]*warmVM
	pending map[string]bool
	wg      sync.WaitGroup
	seq     atomic.Uint64
}

func newWarmPool(m *Manager) *warmPool {
	p := &warmPool{manager: m, items: map[string][]*warmVM{}, pending: map[string]bool{}}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.cleanupStale()
	return p
}

func (p *warmPool) cleanupStale() {
	m := p.manager
	vms, err := os.ReadDir(filepath.Join(m.scratch, "state", "vms"))
	if err == nil {
		for _, entry := range vms {
			name := entry.Name()
			if !strings.HasPrefix(name, "hb-warm-") {
				continue
			}
			dir := filepath.Join(m.scratch, "state", "vms", name)
			if data, err := os.ReadFile(filepath.Join(dir, "vm.pid")); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
					if ref, err := proc.Ref(pid); err == nil {
						_ = proc.Stop(ref, 3*time.Second)
					}
				}
			}
			_ = os.RemoveAll(dir)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(m.scratch, "state", "relays")); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "warm-") {
				_ = os.RemoveAll(filepath.Join(m.scratch, "state", "relays", entry.Name()))
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(m.scratch, "state", "cells")); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "warm-") {
				_ = os.RemoveAll(filepath.Join(m.scratch, "state", "cells", entry.Name()))
			}
		}
	}
}

func (m *Manager) warmKey(cell *state.Cell, preparedImage string) string {
	base := resolvedBaseImage(m.env, cell)
	if preparedImage != "" {
		base = preparedImage
	}
	return fmt.Sprintf("%s|%s|%d|%d|%d", cell.Backend, base,
		cell.Resources.CPUNum, cell.Resources.RAMMB, cell.Resources.AuxDiskGB)
}

func (m *Manager) maybeSpawnWarm(cell state.Cell, preparedImage string) {
	if m.env.Binary == "" || os.Getenv("HURDBOX_NO_WARM_VM") != "" || m.warm == nil {
		return
	}
	key := m.warmKey(&cell, preparedImage)
	p := m.warm
	p.mu.Lock()
	if p.closed || p.pending[key] || len(p.items[key]) > 0 {
		p.mu.Unlock()
		return
	}
	p.pending[key] = true
	ctx := p.ctx
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		defer func() {
			p.mu.Lock()
			delete(p.pending, key)
			p.mu.Unlock()
		}()
		warm := m.bootWarm(ctx, cell, preparedImage, key)
		if warm == nil {
			return
		}
		p.mu.Lock()
		keep := !p.closed && ctx.Err() == nil
		if keep {
			p.items[key] = append(p.items[key], warm)
		}
		p.mu.Unlock()
		if !keep {
			m.stopWarmVM(warm)
		}
	}()
}

func (m *Manager) bootWarm(ctx context.Context, template state.Cell, preparedImage, key string) *warmVM {
	p := m.warm
	id := fmt.Sprintf("warm-%d-%d", os.Getpid(), p.seq.Add(1))
	sshPort, err := m.ports.Allocate(id, 3800, 4199)
	if err != nil {
		return nil
	}
	ninepPort, err := m.ports.Allocate(id, 5700, 6099)
	if err != nil {
		m.ports.Release(id)
		return nil
	}
	proxyPort, err := m.ports.Allocate(id, 4200, 5699)
	if err != nil {
		m.ports.Release(id)
		return nil
	}
	relayDir := filepath.Join(m.scratch, "state", "relays", id)
	logDir := filepath.Join(m.scratch, "state", "cells", id, "logs")
	dir := filepath.Join(m.scratch, "state", "vms", "hb-"+id)
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		m.ports.Release(id)
		return nil
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		_ = os.RemoveAll(relayDir)
		m.ports.Release(id)
		return nil
	}
	warmCell := template
	warmCell.ID = id
	warmCell.Name = id
	warmCell.Kind = state.KindManual
	warmCell.VM = state.VMState{SSHPort: sshPort, OwnsVM: true}
	warmCell.NineP = state.ServiceProcess{HostPort: ninepPort}
	warmCell.Proxy = state.ServiceProcess{HostPort: proxyPort}
	warmCell.Policy = state.PolicySnapshot{}
	warmCell.StageScript = ""
	warmCell.Env = nil
	warmCell.RelayDir = relayDir
	warmCell.Runtime = state.BackendRuntime{}
	vm := newVM(m.env, m.scratch, warmCell)
	vm.baseImage = preparedImage
	bootCtx, cancel := context.WithTimeout(ctx, 13*time.Minute)
	err = m.vmBooter(bootCtx, vm, &warmCell, filepath.Join(logDir, "vm.log"))
	cancel()
	if err != nil {
		m.cleanupWarmBoot(id, dir, relayDir, logDir)
		return nil
	}
	warmCell.VM.Instance = "hb-" + id
	return &warmVM{id: id, key: key, dir: dir, relayDir: relayDir, logDir: logDir,
		sshPort: sshPort, ninepPort: ninepPort, proxyPort: proxyPort, vm: warmCell.VM}
}

func (m *Manager) cleanupWarmBoot(id, dir, relayDir, logDir string) {
	if data, err := os.ReadFile(filepath.Join(dir, "vm.pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			if ref, err := proc.Ref(pid); err == nil {
				_ = proc.Stop(ref, 3*time.Second)
			}
		}
	}
	_ = os.RemoveAll(dir)
	_ = os.RemoveAll(relayDir)
	_ = os.RemoveAll(logDir)
	_ = os.RemoveAll(filepath.Dir(logDir))
	m.ports.Release(id)
}

func (m *Manager) stopWarmVM(w *warmVM) {
	if proc.Alive(w.vm.ProcessRef) {
		_ = proc.Stop(w.vm.ProcessRef, 3*time.Second)
	}
	_ = os.RemoveAll(w.dir)
	_ = os.RemoveAll(w.relayDir)
	_ = os.RemoveAll(w.logDir)
	_ = os.RemoveAll(filepath.Dir(w.logDir))
	m.ports.Release(w.id)
}

func (m *Manager) takeWarm(key string) *warmVM {
	p := m.warm
	if p == nil {
		return nil
	}
	for {
		p.mu.Lock()
		list := p.items[key]
		if len(list) == 0 {
			p.mu.Unlock()
			return nil
		}
		w := list[len(list)-1]
		if len(list) == 1 {
			delete(p.items, key)
		} else {
			p.items[key] = list[:len(list)-1]
		}
		p.mu.Unlock()
		if proc.Alive(w.vm.ProcessRef) {
			return w
		}
		m.stopWarmVM(w)
	}
}

func (m *Manager) stopAllWarm(final bool) {
	p := m.warm
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed && final {
		p.mu.Unlock()
		return
	}
	p.cancel()
	p.mu.Unlock()
	p.wg.Wait()

	p.mu.Lock()
	var items []*warmVM
	for key, list := range p.items {
		items = append(items, list...)
		delete(p.items, key)
	}
	p.pending = map[string]bool{}
	if final {
		p.closed = true
	} else {
		p.ctx, p.cancel = context.WithCancel(context.Background())
	}
	p.mu.Unlock()
	for _, w := range items {
		m.stopWarmVM(w)
	}
}

func (m *Manager) Shutdown() {
	m.stopAllWarm(true)
}
