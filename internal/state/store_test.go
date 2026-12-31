package state

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCellStoreRoundTrip(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	cell := Cell{Name: "demo", Kind: KindManual, Backend: BackendSubhurd, Workspace: t.TempDir(), Mountpoint: "/workspace"}
	if err := store.Create(cell); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(cell); err == nil {
		t.Fatal("expected duplicate cell error")
	}
	stored, ok := store.Get("demo")
	if !ok || stored.State != StateStarting || stored.CreatedAt.IsZero() {
		t.Fatalf("stored cell = %+v, %v", stored, ok)
	}
	stored.State = StateReady
	stored.CreatedAt = time.Now().UTC()
	if err := store.Save(stored); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	loaded, ok := reloaded.Get("demo")
	if !ok || loaded.State != StateReady {
		t.Fatalf("reloaded cell = %+v, %v", loaded, ok)
	}
	if err := reloaded.Delete("demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get("demo"); ok {
		t.Fatal("deleted cell still present")
	}
}

func TestValidateName(t *testing.T) {
	for _, name := range []string{"demo", "demo-1", "a", "with_under"} {
		if err := ValidateName(name, KindManual); err != nil {
			t.Errorf("%q rejected: %v", name, err)
		}
	}
	for _, name := range []string{"", "-bad", "bad-", "Bad", "agent-demo", "has space"} {
		if err := ValidateName(name, KindManual); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
	if err := ValidateName("agent-pi-abc123", KindAgent); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyCellsReportedNotAdopted(t *testing.T) {
	scratch := t.TempDir()
	legacy := filepath.Join(scratch, "overlay-sandboxes", "old-cell")
	if err := osMkdirAll(legacy); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if got := store.LegacyCells(); len(got) != 1 || got[0] != "old-cell" {
		t.Fatalf("legacy = %v", got)
	}
	if got := store.List(); len(got) != 0 {
		t.Fatalf("adopted legacy cells: %v", got)
	}
}

func TestPortAllocator(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	occupied := listener.Addr().(*net.TCPAddr).Port
	allocator := NewPortAllocator()
	port, err := allocator.Allocate("one", occupied, occupied+1)
	if err != nil {
		t.Fatal(err)
	}
	if port == occupied {
		t.Fatal("allocated occupied port")
	}
	if err := allocator.Restore("two", port); err == nil {
		t.Fatal("expected reservation conflict")
	}
	allocator.Release("one")
	if err := allocator.Restore("two", port); err != nil {
		t.Fatal(err)
	}
}

func osMkdirAll(path string) error {
	return os.MkdirAll(path, 0o700)
}
