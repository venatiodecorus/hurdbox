package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

func TestModelCellLifecycleViewsAndForm(t *testing.T) {
	model := NewModel(nil)
	model = updateModel(t, model, tea.WindowSizeMsg{Width: 120, Height: 40})
	cell := state.Cell{ID: "demo", Name: "demo", Kind: state.KindManual, Backend: state.BackendSubhurd,
		Workspace: "/tmp/workspace", Mountpoint: "/workspace", State: state.StateReady, Health: state.HealthHealthy,
		CreatedAt: time.Now()}
	model = updateModel(t, model, dataMsg{cells: []state.Cell{cell}, config: model.config, revision: 1})
	if view := model.View(); !strings.Contains(view, "demo") || !strings.Contains(view, "subhurd") {
		t.Fatalf("cells view missing cell: %s", view)
	}
	model, _ = model.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if model.form == nil {
		t.Fatal("create form did not open")
	}
	if view := model.View(); !strings.Contains(view, "New cell") || !strings.Contains(view, "ctrl+s") {
		t.Fatalf("form view = %s", view)
	}
	model, _ = model.key(tea.KeyMsg{Type: tea.KeyEsc})
	if model.form != nil {
		t.Fatal("escape did not close form")
	}
}

func TestModelTabsRunsPolicySecretsAndLogTail(t *testing.T) {
	model := NewModel(nil)
	model.runs = []api.Run{{ID: "run1", Agent: "fixture", CellID: "agent-fixture-run1", State: "running", CreatedAt: time.Now()}}
	model.tab = tabRuns
	if view := model.View(); !strings.Contains(view, "run1") || !strings.Contains(view, "fixture") {
		t.Fatalf("runs view = %s", view)
	}
	model.tab = tabPolicy
	if view := model.View(); !strings.Contains(view, "Workspace presets") {
		t.Fatalf("policy view = %s", view)
	}
	model.tab = tabSecrets
	if view := model.View(); !strings.Contains(view, "Values are never displayed") {
		t.Fatalf("secrets view = %s", view)
	}
	model.log = &logModel{cellID: "demo", streams: []string{"agent"}, lines: []string{"one"}, cancel: func() {}}
	model = updateModel(t, model, logMsg{line: client.LogLine{Stream: "agent", Line: "two"}})
	if view := model.logView(); !strings.Contains(view, "one") || !strings.Contains(view, "two") {
		t.Fatalf("log view = %s", view)
	}
}

func updateModel(t *testing.T, model Model, message tea.Msg) Model {
	t.Helper()
	updated, _ := model.Update(message)
	return updated.(Model)
}

func TestAddRecent(t *testing.T) {
	values := addRecent([]string{"/a", "/b"}, "/b")
	if len(values) != 2 || values[0] != "/b" || values[1] != "/a" {
		t.Fatalf("recent = %v", values)
	}
	values = nil
	for i := 0; i < 20; i++ {
		values = addRecent(values, string(rune('a'+i)))
	}
	if len(values) != 10 {
		t.Fatalf("recent cap = %d", len(values))
	}
}
