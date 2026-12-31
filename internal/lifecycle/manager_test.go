package lifecycle

import (
	"path/filepath"
	"testing"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

func TestNewCellAssignsIDAndDefaults(t *testing.T) {
	scratch := t.TempDir()
	configStore, err := config.NewStore(filepath.Join(t.TempDir(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	cells, err := state.NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(scratch, configStore, cells, events.NewRing(8), state.NewPortAllocator(), Environment{})
	cell, err := manager.newCell(api.CreateCellRequest{Name: "demo", Kind: state.KindManual,
		Workspace: t.TempDir(), Backend: state.BackendSubhurd, Policy: "deny-all"})
	if err != nil {
		t.Fatal(err)
	}
	if cell.ID != "demo" || cell.Name != "demo" || cell.CreatedAt.IsZero() {
		t.Fatalf("cell identity = %+v", cell)
	}
	if cell.Resources.CPUNum != 2 || cell.Resources.RAMMB != 4096 || cell.Mountpoint != "/workspace" {
		t.Fatalf("cell defaults = %+v", cell)
	}
	if err := cells.Create(cell); err != nil {
		t.Fatal(err)
	}
	if err := cells.Save(cell); err != nil {
		t.Fatal(err)
	}
}

func TestNewCellRequiresWorkspacePolicy(t *testing.T) {
	scratch := t.TempDir()
	configStore, err := config.NewStore(filepath.Join(t.TempDir(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	cells, err := state.NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(scratch, configStore, cells, events.NewRing(8), state.NewPortAllocator(), Environment{})
	_, err = manager.newCell(api.CreateCellRequest{Name: "demo", Workspace: t.TempDir(), Backend: state.BackendSubhurd})
	if _, ok := err.(*PolicyRequiredError); !ok {
		t.Fatalf("expected PolicyRequiredError, got %v", err)
	}
}
