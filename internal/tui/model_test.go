package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/venatiodecorus/hurdbox/internal/agent"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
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

func TestLogScrollAndStreamSwitch(t *testing.T) {
	model := NewModel(nil)
	model.height = 11 // log height 5
	model.log = &logModel{cellID: "demo", streams: []string{"a", "b"},
		lines: []string{"1", "2", "3", "4", "5", "6", "7"}, cancel: func() {}}
	view := model.logView()
	if !strings.Contains(view, "3") || !strings.Contains(view, "7") || strings.Contains(view, "1\n") {
		t.Fatalf("initial log view = %s", view)
	}
	model, _ = model.key(tea.KeyMsg{Type: tea.KeyLeft})
	if model.log.scroll != 1 {
		t.Fatalf("left arrow scroll = %d", model.log.scroll)
	}
	view = model.logView()
	if strings.Contains(view, "\n7") {
		t.Fatalf("scrolled view still shows newest line: %s", view)
	}
	model, _ = model.key(tea.KeyMsg{Type: tea.KeyRight})
	if model.log.scroll != 0 {
		t.Fatalf("right arrow did not return to tail: %d", model.log.scroll)
	}
}

func TestOpenLogFromCellsTab(t *testing.T) {
	stub := &stubAPI{logs: []string{"startup"}, logText: "line-one\n"}
	model := NewModel(stub)
	model.cells = []state.Cell{{ID: "demo", Name: "demo", State: state.StateReady}}
	model, cmd := model.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if cmd == nil {
		t.Fatal("l on cells tab returned no command")
	}
	model = updateModel(t, model, cmd())
	if model.log == nil {
		t.Fatal("log view did not open")
	}
	if view := model.View(); !strings.Contains(view, "startup") || !strings.Contains(view, "line-one") {
		t.Fatalf("log view = %s", view)
	}
}

func TestCellListDownArrowDoesNotPanic(t *testing.T) {
	model := NewModel(nil)
	model.cells = []state.Cell{{ID: "demo", Name: "demo", State: state.StateReady}}
	model, _ = model.key(tea.KeyMsg{Type: tea.KeyDown})
	if model.selected[tabCells] != 0 {
		t.Fatalf("selection = %d", model.selected[tabCells])
	}
	_ = model.View()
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

func TestCellEnterLaunchesAndAttachesAgent(t *testing.T) {
	stub := &stubAPI{}
	model := NewModel(stub)
	model.cells = []state.Cell{{ID: "demo", Name: "demo", Agent: "pi", State: state.StateReady,
		Backend: state.BackendSubhurd, Workspace: "/tmp/workspace", Mountpoint: "/workspace"}}
	model, cmd := model.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter on agent cell returned no launch command")
	}
	message := cmd()
	if action := message.(actionMsg); action.err != nil || action.run == nil {
		t.Fatalf("launch result = %+v", action)
	}
	if stub.starts != 1 || stub.lastRun.CellID != "demo" || stub.lastRun.Agent != "pi" {
		t.Fatalf("start count=%d request=%+v", stub.starts, stub.lastRun)
	}
	model.runs = []api.Run{{ID: "run-test", CellID: "demo", Agent: "pi", State: "running"}}
	_, cmd = model.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || stub.attaches != 1 || stub.starts != 1 {
		t.Fatalf("attach count=%d starts=%d", stub.attaches, stub.starts)
	}
}

func TestFormSubmissionCallsDaemon(t *testing.T) {
	stub := &stubAPI{}
	model := NewModel(stub)
	model.config = config.Default()
	model.revision = 1
	model.form = newCellForm(model.config, "/tmp/workspace", nil)
	for range 7 {
		model, _ = model.key(tea.KeyMsg{Type: tea.KeyTab})
	}
	model, cmd := model.key(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter on last field returned no submit command")
	}
	message := cmd()
	if message.(actionMsg).err != nil {
		t.Fatal(message.(actionMsg).err)
	}
	if stub.saved != 1 || stub.ups != 1 {
		t.Fatalf("SaveConfig calls=%d Up calls=%d", stub.saved, stub.ups)
	}
	if model.form != nil {
		t.Fatal("form still open after submit")
	}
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

type stubAPI struct {
	saved    int
	ups      int
	starts   int
	attaches int
	lastRun  api.RunRequest
	logs     []string
	logText  string
}

func (s *stubAPI) Status() (api.Status, error)  { return api.Status{}, nil }
func (s *stubAPI) Cells() ([]state.Cell, error) { return nil, nil }
func (s *stubAPI) Up(api.CreateCellRequest) (state.Cell, error) {
	s.ups++
	return state.Cell{Name: "cell-test"}, nil
}
func (s *stubAPI) Down(string) error             { return nil }
func (s *stubAPI) Agents() ([]agent.Info, error) { return nil, nil }
func (s *stubAPI) Runs() ([]api.Run, error)      { return nil, nil }
func (s *stubAPI) StartRun(request api.RunRequest) (api.Run, error) {
	s.starts++
	s.lastRun = request
	return api.Run{ID: "run-test", CellID: request.CellID, Agent: request.Agent, State: "starting"}, nil
}
func (s *stubAPI) AttachRun(string) (*client.Session, error) {
	s.attaches++
	return nil, nil
}
func (s *stubAPI) Exec(string, api.ExecRequest) (*client.Session, error) { return nil, nil }
func (s *stubAPI) Config() (config.Config, uint64, error)                { return config.Default(), 1, nil }
func (s *stubAPI) SaveConfig(config.Config, uint64) (uint64, error) {
	s.saved++
	return 2, nil
}
func (s *stubAPI) SecretHosts() ([]string, error)      { return nil, nil }
func (s *stubAPI) SetSecret(string, string) error      { return nil }
func (s *stubAPI) DeleteSecret(string) error           { return nil }
func (s *stubAPI) LogStreams(string) ([]string, error) { return s.logs, nil }
func (s *stubAPI) Log(string, string) (string, error)  { return s.logText, nil }
func (s *stubAPI) Events(context.Context, uint64) (<-chan events.Event, error) {
	return make(chan events.Event), nil
}
func (s *stubAPI) FollowLog(context.Context, string, string) (<-chan client.LogLine, error) {
	return make(chan client.LogLine), nil
}
