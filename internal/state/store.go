package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/atomicfile"
)

// Store is a concurrency-safe, atomically persisted collection of cells.
type Store struct {
	mu     sync.RWMutex
	root   string
	cells  map[string]Cell
	legacy []string
}

func NewStore(root string) (*Store, error) {
	s := &Store{root: root, cells: map[string]Cell{}}
	for _, dir := range []string{root, filepath.Join(root, "cells"), filepath.Join(root, "vms"), filepath.Join(root, "relays")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "cells"))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, "cells", entry.Name(), "meta.json"))
		if err != nil {
			return nil, fmt.Errorf("load cell %s: %w", entry.Name(), err)
		}
		var cell Cell
		if err := json.Unmarshal(data, &cell); err != nil {
			return nil, fmt.Errorf("parse cell %s: %w", entry.Name(), err)
		}
		if cell.Schema != SchemaVersion || cell.ID != entry.Name() {
			return nil, fmt.Errorf("cell %s has unsupported or inconsistent state", entry.Name())
		}
		s.cells[cell.ID] = cell
	}
	legacyDir := filepath.Join(filepath.Dir(root), "overlay-sandboxes")
	if entries, err := os.ReadDir(legacyDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				s.legacy = append(s.legacy, entry.Name())
			}
		}
	}
	return s, nil
}

func (s *Store) Root() string { return s.root }

func (s *Store) LegacyCells() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.legacy...)
}

func (s *Store) List() []Cell {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Cell, 0, len(s.cells))
	for _, cell := range s.cells {
		out = append(out, clone(cell))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) Get(id string) (Cell, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cell, ok := s.cells[id]
	return clone(cell), ok
}

func (s *Store) Create(cell Cell) error {
	if err := ValidateName(cell.Name, cell.Kind); err != nil {
		return err
	}
	if cell.ID == "" {
		cell.ID = cell.Name
	}
	if cell.ID != cell.Name {
		return fmt.Errorf("cell id and name must match")
	}
	if cell.CreatedAt.IsZero() {
		cell.CreatedAt = time.Now().UTC()
	}
	cell.Schema = SchemaVersion
	cell.State = StateStarting
	cell.Health = HealthUnknown
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.cells[cell.ID]; exists {
		return fmt.Errorf("cell %q already exists", cell.ID)
	}
	if _, err := os.Stat(s.cellDir(cell.ID)); !os.IsNotExist(err) {
		return fmt.Errorf("cell state %q already exists", cell.ID)
	}
	if err := s.write(cell); err != nil {
		return err
	}
	s.cells[cell.ID] = cell
	return nil
}

func (s *Store) Save(cell Cell) error {
	cell.Schema = SchemaVersion
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.cells[cell.ID]; !exists {
		return fmt.Errorf("cell %q does not exist", cell.ID)
	}
	if err := s.write(cell); err != nil {
		return err
	}
	s.cells[cell.ID] = cell
	return nil
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.cells[id]; !exists {
		return fmt.Errorf("cell %q does not exist", id)
	}
	if err := os.RemoveAll(s.cellDir(id)); err != nil {
		return fmt.Errorf("remove cell state: %w", err)
	}
	delete(s.cells, id)
	return nil
}

func (s *Store) write(cell Cell) error {
	data, err := json.MarshalIndent(cell, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := s.cellDir(cell.ID)
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, "meta.json"), data, 0o600)
}

func (s *Store) cellDir(id string) string {
	return filepath.Join(s.root, "cells", id)
}

func clone(cell Cell) Cell {
	data, _ := json.Marshal(cell)
	var out Cell
	_ = json.Unmarshal(data, &out)
	return out
}
