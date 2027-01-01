package lifecycle

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	cell, err := manager.newCell(api.CreateCellRequest{Name: "demo", Kind: state.KindManual, Agent: "fixture",
		Workspace: t.TempDir(), Backend: state.BackendSubhurd, Policy: "deny-all"})
	if err != nil {
		t.Fatal(err)
	}
	if cell.ID != "demo" || cell.Name != "demo" || cell.Agent != "fixture" || cell.CreatedAt.IsZero() {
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

type fakeDriver struct{}

func (fakeDriver) Prepare(context.Context, *VM, *state.Cell) error  { return nil }
func (fakeDriver) Setup(context.Context, *VM, *state.Cell) error    { return nil }
func (fakeDriver) Teardown(context.Context, *VM, *state.Cell) error { return nil }
func (fakeDriver) Status(context.Context, *VM, *state.Cell) (string, error) {
	return "fake-ok", nil
}
func (fakeDriver) Exec(*VM, state.Cell, api.ExecRequest) (*exec.Cmd, error) {
	return exec.Command("true"), nil
}

func TestRequestValueSnapshotSemantics(t *testing.T) {
	t.Setenv("HURDBOX_TEST_VALUE", "daemon-default")
	if got := RequestValue(map[string]string{}, "HURDBOX_TEST_VALUE"); got != "" {
		t.Fatalf("empty request snapshot inherited %q", got)
	}
	if got := RequestValue(nil, "HURDBOX_TEST_VALUE"); got != "daemon-default" {
		t.Fatalf("nil request lost daemon default %q", got)
	}
	if got := RequestValue(map[string]string{"HURDBOX_TEST_VALUE": "request"}, "HURDBOX_TEST_VALUE"); got != "request" {
		t.Fatalf("request override = %q", got)
	}
}

func TestPortBindFailureSignatures(t *testing.T) {
	for _, text := range []string{"Address already in use", "Failed to bind socket", "Could not set up host forwarding rule 'tcp:127.0.0.1:3800-:22'"} {
		if !isPortBindFailure(text) {
			t.Errorf("not recognized: %q", text)
		}
	}
	if isPortBindFailure("image not found") {
		t.Fatal("unrelated error recognized as bind conflict")
	}
}

func TestUpReadyDownWithFakeBackend(t *testing.T) {
	scratch := t.TempDir()
	configStore, err := config.NewStore(filepath.Join(t.TempDir(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	cells, err := state.NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(scratch, configStore, cells, events.NewRing(16), state.NewPortAllocator(), Environment{})
	manager.drivers[state.BackendSubhurd] = fakeDriver{}
	manager.ninePStarter = func(cell *state.Cell) error {
		cell.NineP.HostPort = 5700
		return nil
	}
	manager.proxyStarter = func(cell *state.Cell, _ bool) error {
		cell.Proxy.HostPort = 40000
		return nil
	}
	manager.vmBooter = func(_ context.Context, _ *VM, cell *state.Cell, _ string) error {
		cell.VM.OwnsVM = false
		cell.VM.Instance = "fake"
		return nil
	}
	cell, err := manager.Up(context.Background(), api.CreateCellRequest{Name: "demo", Kind: state.KindManual,
		Workspace: t.TempDir(), Backend: state.BackendSubhurd, Policy: "deny-all"})
	if err != nil {
		t.Fatal(err)
	}
	if cell.State != state.StateReady || cell.Runtime.SplicePort != 0 {
		t.Fatalf("cell = %+v", cell)
	}
	startup, err := os.ReadFile(cellLog(scratch, "demo", "startup.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"cell.prepare", "vm.boot", "driver.setup", "ready"} {
		if !strings.Contains(string(startup), step) {
			t.Fatalf("startup log missing %s:\n%s", step, startup)
		}
	}
	if status, err := manager.Status(context.Background(), "demo"); err != nil || status != "fake-ok" {
		t.Fatalf("status = %q, %v", status, err)
	}
	if err := manager.Down(context.Background(), "demo"); err != nil {
		t.Fatal(err)
	}
	if got := cells.List(); len(got) != 0 {
		t.Fatalf("cells remain after down: %+v", got)
	}
}
