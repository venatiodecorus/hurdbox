package lifecycle

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const preparedImageMaxAge = 24 * time.Hour

func (m *Manager) prunePodmanPreparedImages(dir, keep string) {
	inUse := map[string]bool{}
	if m.cells != nil {
		for _, cell := range m.cells.List() {
			if cell.VM.BaseImage != "" {
				inUse[cell.VM.BaseImage] = true
			}
		}
	}
	if m.warm != nil {
		m.warm.mu.Lock()
		for _, list := range m.warm.items {
			for _, warm := range list {
				if warm.vm.BaseImage != "" {
					inUse[warm.vm.BaseImage] = true
				}
			}
		}
		m.warm.mu.Unlock()
	}
	prunePreparedImages(dir, keep, inUse, time.Now(), preparedImageMaxAge)
}

// Delete only old, unreferenced prepared images. Current-cell/warm-spare base
// images and the just-selected target are kept, and the grace period avoids
// deleting an image while another daemon's cell boot is still using it.
func prunePreparedImages(dir, keep string, inUse map[string]bool, now time.Time, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "image-") || !strings.HasSuffix(entry.Name(), ".qcow2") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if path == keep || inUse[path] {
			continue
		}
		info, err := entry.Info()
		if err != nil || now.Sub(info.ModTime()) <= maxAge {
			continue
		}
		_ = os.Remove(path)
	}
}
