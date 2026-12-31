package lifecycle

import (
	"context"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/proc"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

// RunHealth probes ready cells until the daemon stops.
func (m *Manager) RunHealth(ctx context.Context) {
	cfg, _ := m.config.Get()
	interval := time.Duration(cfg.Defaults.HealthIntervalMS) * time.Millisecond
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.probeAll(ctx)
		}
	}
}

func (m *Manager) probeAll(ctx context.Context) {
	for _, summary := range m.cells.List() {
		if summary.State != state.StateReady && summary.State != state.StateDegraded {
			continue
		}
		lock := m.cellLock(summary.ID)
		lock.Lock()
		cell, ok := m.cells.Get(summary.ID)
		if !ok {
			lock.Unlock()
			continue
		}
		health := state.HealthHealthy
		lastError := ""
		if cell.VM.OwnsVM && !proc.Alive(cell.VM.ProcessRef) {
			health = state.HealthUnhealthy
			lastError = "VM process is not running"
		} else {
			driver := m.drivers[cell.Backend]
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			output, err := driver.Status(probeCtx, newVM(m.env, m.scratch, cell), &cell)
			cancel()
			if err != nil {
				health = state.HealthUnhealthy
				lastError = err.Error()
			} else {
				m.events.Publish("cell.health", cell.ID, map[string]any{"health": health, "detail": output})
			}
		}
		if cell.Health != health || cell.LastError != lastError {
			cell.Health = health
			cell.LastError = lastError
			_ = m.cells.Save(cell)
			m.events.Publish("cell.health", cell.ID, map[string]any{"health": health, "error": lastError})
		}
		lock.Unlock()
	}
}
