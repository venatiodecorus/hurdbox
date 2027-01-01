// Package tui implements the Bubble Tea hurdbox manager.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/venatiodecorus/hurdbox/internal/agent"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type API interface {
	Status() (api.Status, error)
	Cells() ([]state.Cell, error)
	Up(api.CreateCellRequest) (state.Cell, error)
	Down(string) error
	Agents() ([]agent.Info, error)
	Runs() ([]api.Run, error)
	StartRun(api.RunRequest) (api.Run, error)
	AttachRun(string) (*client.Session, error)
	Exec(string, api.ExecRequest) (*client.Session, error)
	Config() (config.Config, uint64, error)
	SaveConfig(config.Config, uint64) (uint64, error)
	SecretHosts() ([]string, error)
	SetSecret(string, string) error
	DeleteSecret(string) error
	LogStreams(string) ([]string, error)
	Log(string, string) (string, error)
	Events(context.Context, uint64) (<-chan events.Event, error)
	FollowLog(context.Context, string, string) (<-chan client.LogLine, error)
}

const (
	tabCells = iota
	tabAgents
	tabRuns
	tabPolicy
	tabSecrets
	tabPreferences
	tabCount
)

type Model struct {
	api       API
	ctx       context.Context
	cancel    context.CancelFunc
	width     int
	height    int
	tab       int
	selected  [tabCount]int
	status    api.Status
	cells     []state.Cell
	agents    []agent.Info
	runs      []api.Run
	config    config.Config
	revision  uint64
	secrets   []string
	workspace string
	agentsDir string
	busy      string
	message   string
	form      *formModel
	log       *logModel
	events    <-chan events.Event
	lastEvent uint64
}

type dataMsg struct {
	status   api.Status
	cells    []state.Cell
	agents   []agent.Info
	runs     []api.Run
	config   config.Config
	revision uint64
	secrets  []string
	err      error
}

type actionMsg struct {
	text string
	err  error
	run  *api.Run
}

type eventMsg struct{ event events.Event }
type eventsConnectedMsg struct {
	ch  <-chan events.Event
	err error
}
type tickMsg time.Time
type logMsg struct {
	line client.LogLine
	err  error
}
type logOpenedMsg struct {
	log  *logModel
	text string
	err  error
}

func NewModel(api API) Model {
	ctx, cancel := context.WithCancel(context.Background())
	return Model{api: api, ctx: ctx, cancel: cancel, config: config.Default(), workspace: currentDirectory(), agentsDir: os.Getenv("HURDBOX_AGENTS_DIR")}
}

func (m Model) Init() tea.Cmd {
	if m.api == nil {
		return nil
	}
	return tea.Batch(m.loadAll, m.connectEvents, tick())
}

func (m Model) loadAll() tea.Msg {
	var msg dataMsg
	var err error
	if msg.status, err = m.api.Status(); err != nil {
		msg.err = err
		return msg
	}
	if msg.cells, err = m.api.Cells(); err != nil {
		msg.err = err
		return msg
	}
	if msg.agents, err = m.api.Agents(); err != nil {
		msg.err = err
		return msg
	}
	if msg.runs, err = m.api.Runs(); err != nil {
		msg.err = err
		return msg
	}
	if msg.config, msg.revision, err = m.api.Config(); err != nil {
		msg.err = err
		return msg
	}
	if msg.secrets, err = m.api.SecretHosts(); err != nil {
		msg.err = err
		return msg
	}
	return msg
}

func (m Model) connectEvents() tea.Msg {
	ch, err := m.api.Events(m.ctx, m.lastEvent)
	return eventsConnectedMsg{ch: ch, err: err}
}

func (m Model) waitEvent() tea.Msg {
	ch := m.events
	if ch == nil {
		return nil
	}
	event, ok := <-ch
	if !ok {
		return eventsConnectedMsg{err: fmt.Errorf("event stream closed")}
	}
	return eventMsg{event: event}
}

func tick() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case dataMsg:
		if msg.err != nil {
			m.message = msg.err.Error()
			return m, nil
		}
		m.status, m.cells, m.agents, m.runs = msg.status, msg.cells, msg.agents, msg.runs
		m.config, m.revision, m.secrets = msg.config, msg.revision, msg.secrets
		m.clampSelections()
		return m, nil
	case actionMsg:
		m.busy = ""
		if msg.err != nil {
			var exit *client.ExitError
			if !asExit(msg.err, &exit) || exit.Code != 0 {
				m.message = msg.err.Error()
				return m, nil
			}
		}
		m.message = msg.text
		if msg.run != nil {
			return m, m.attachRun(msg.run.ID)
		}
		return m, m.loadAll
	case eventMsg:
		m.lastEvent = msg.event.ID
		if msg.event.Type != "run.output" {
			return m, tea.Batch(m.waitEvent, m.loadAll)
		}
		return m, m.waitEvent
	case eventsConnectedMsg:
		if msg.err != nil {
			m.events = nil
			return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return m.connectEvents() })
		}
		m.events = msg.ch
		return m, m.waitEvent
	case tickMsg:
		return m, tea.Batch(tick(), m.loadAll)
	case logOpenedMsg:
		if msg.err != nil {
			m.message = msg.err.Error()
			return m, nil
		}
		if msg.log == nil {
			m.message = msg.text
			return m, nil
		}
		if m.log != nil {
			m.log.cancel()
		}
		m.log = msg.log
		return m, m.waitLog
	case logMsg:
		if m.log == nil {
			return m, nil
		}
		if msg.err != nil {
			if !errors.Is(msg.err, io.EOF) {
				m.message = msg.err.Error()
			}
			return m, nil
		}
		m.log.lines = append(m.log.lines, msg.line.Line)
		if len(m.log.lines) > 2000 {
			m.log.lines = m.log.lines[len(m.log.lines)-2000:]
		}
		if m.log.scroll > 0 {
			m.log.scroll++
			if max := len(m.log.lines) - m.logHeight(); m.log.scroll > max {
				m.log.scroll = max
			}
			if m.log.scroll < 0 {
				m.log.scroll = 0
			}
		}
		return m, m.waitLog
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m Model) key(msg tea.KeyMsg) (Model, tea.Cmd) {
	if m.form != nil {
		return m.updateForm(msg)
	}
	if m.log != nil {
		switch msg.String() {
		case "esc", "q":
			m.log.cancel()
			m.log = nil
		case "up", "k", "left":
			if m.log.scroll < len(m.log.lines)-m.logHeight() {
				m.log.scroll++
			}
		case "down", "j", "right":
			if m.log.scroll > 0 {
				m.log.scroll--
			}
		case "[", "]":
			if len(m.log.streams) > 0 {
				if msg.String() == "[" {
					m.log.stream = (m.log.stream + len(m.log.streams) - 1) % len(m.log.streams)
				} else {
					m.log.stream = (m.log.stream + 1) % len(m.log.streams)
				}
				cellID, streams := m.log.cellID, m.log.streams
				m.log.scroll = 0
				return m, m.openLog(cellID, streams)
			}
		}
		return m, nil
	}
	switch msg.String() {
	case "ctrl+c", "q":
		m.cancel()
		return m, tea.Quit
	case "tab":
		m.tab = (m.tab + 1) % tabCount
	case "shift+tab":
		m.tab = (m.tab + tabCount - 1) % tabCount
	case "up", "k":
		if m.selected[m.tab] > 0 {
			m.selected[m.tab]--
		}
	case "down", "j":
		m.selected[m.tab]++
		m.clampSelections()
	case "c":
		if m.tab == tabCells {
			m.form = newCellForm(m.config, m.workspace, m.agents)
			return m, m.form.focus()
		}
	case "d":
		if m.tab == tabCells && len(m.cells) > 0 {
			id := m.cells[m.selected[m.tab]].ID
			m.busy = "down " + id
			return m, func() tea.Msg {
				err := m.api.Down(id)
				return actionMsg{text: "cell down: " + id, err: err}
			}
		}
		if m.tab == tabSecrets && len(m.secrets) > 0 {
			host := m.secrets[m.selected[m.tab]]
			return m, func() tea.Msg {
				err := m.api.DeleteSecret(host)
				return actionMsg{text: "secret deleted: " + host, err: err}
			}
		}
		if m.tab == tabPolicy {
			m.form = newRuleForm("deny")
			return m, m.form.focus()
		}
	case "a":
		if m.tab == tabAgents && len(m.agents) > 0 {
			info := m.agents[m.selected[m.tab]]
			if info.Error == "" {
				m.form = newAgentForm(info.Manifest.Name, m.workspace)
				return m, m.form.focus()
			}
		}
		if m.tab == tabPolicy {
			m.form = newRuleForm("allow")
			return m, m.form.focus()
		}
		if m.tab == tabSecrets {
			m.form = newSecretForm()
			return m, m.form.focus()
		}
	case "l":
		if m.tab == tabCells && len(m.cells) > 0 {
			return m, m.openLog(m.cells[m.selected[m.tab]].ID, nil)
		}
	case "s":
		if m.tab == tabCells && len(m.cells) > 0 {
			cell := m.cells[m.selected[m.tab]]
			return m, m.attachCellShell(cell)
		}
	case "enter":
		if m.tab == tabCells && len(m.cells) > 0 {
			cell := m.cells[m.selected[m.tab]]
			for _, run := range m.runs {
				if run.CellID == cell.ID && (run.State == "starting" || run.State == "running") {
					return m, m.attachRun(run.ID)
				}
			}
			if cell.Agent == "" {
				m.message = "cell has no agent; press s for a shell or create a new cell with an agent"
				return m, nil
			}
			m.busy = "starting " + cell.Agent
			return m, m.launchCellAgent(cell)
		}
		if m.tab == tabRuns && len(m.runs) > 0 {
			return m, m.attachRun(m.runs[m.selected[m.tab]].ID)
		}
		if m.tab == tabAgents && len(m.agents) > 0 {
			info := m.agents[m.selected[m.tab]]
			if info.Error == "" {
				m.form = newAgentForm(info.Manifest.Name, m.workspace)
				return m, m.form.focus()
			}
		}
	case "1", "2", "3":
		if m.tab == tabPolicy {
			preset := map[string]string{"1": "allow-all", "2": "default-allowlist", "3": "deny-all"}[msg.String()]
			return m, m.setPreset(preset)
		}
	case "x":
		if m.tab == tabPolicy {
			return m, m.cycleDefault()
		}
	}
	return m, nil
}

func (m Model) launchCellAgent(cell state.Cell) tea.Cmd {
	return func() tea.Msg {
		run, err := m.api.StartRun(api.RunRequest{Agent: cell.Agent, CellID: cell.ID,
			Workspace: cell.Workspace, Mountpoint: cell.Mountpoint, Backend: cell.Backend,
			AgentsDir: m.agentsDir, TTY: true, Cols: 100, Rows: 30})
		if err != nil {
			return actionMsg{err: err}
		}
		return actionMsg{text: "agent started: " + run.Agent, run: &run}
	}
}

func (m Model) attachCellShell(cell state.Cell) tea.Cmd {
	session, err := m.api.Exec(cell.ID, api.ExecRequest{TTY: true, Cols: 100, Rows: 30, Workdir: cell.Mountpoint})
	if err != nil {
		return func() tea.Msg { return actionMsg{err: err} }
	}
	return tea.Exec(&sessionExec{session: session}, func(err error) tea.Msg { return actionMsg{text: "session ended", err: err} })
}

func (m Model) attachRun(id string) tea.Cmd {
	session, err := m.api.AttachRun(id)
	if err != nil {
		return func() tea.Msg { return actionMsg{err: err} }
	}
	return tea.Exec(&sessionExec{session: session}, func(err error) tea.Msg { return actionMsg{text: "run ended", err: err} })
}

func (m Model) setPreset(preset string) tea.Cmd {
	return func() tea.Msg {
		cfg := m.config.Clone()
		workspace := m.policyWorkspace()
		if cfg.Workspaces == nil {
			cfg.Workspaces = map[string]config.Workspace{}
		}
		cfg.Workspaces[workspace] = config.Workspace{Preset: preset}
		_, err := m.api.SaveConfig(cfg, m.revision)
		return actionMsg{text: workspace + ": " + preset, err: err}
	}
}

func (m Model) cycleDefault() tea.Cmd {
	return func() tea.Msg {
		cfg := m.config.Clone()
		switch cfg.Policy.Default {
		case "":
			cfg.Policy.Default = "allow"
		case "allow":
			cfg.Policy.Default = "deny"
		default:
			cfg.Policy.Default = ""
		}
		_, err := m.api.SaveConfig(cfg, m.revision)
		return actionMsg{text: "policy default updated", err: err}
	}
}

func (m Model) policyWorkspace() string {
	if len(m.config.Workspaces) > 0 && m.selected[tabPolicy] < len(m.config.Workspaces) {
		keys := make([]string, 0, len(m.config.Workspaces))
		for key := range m.config.Workspaces {
			keys = append(keys, key)
		}
		sortStrings(keys)
		return keys[m.selected[tabPolicy]]
	}
	return m.workspace
}

func (m *Model) clampSelections() {
	limits := [tabCount]int{len(m.cells), len(m.agents), len(m.runs), len(m.config.Workspaces), len(m.secrets), 1}
	for tab, limit := range limits {
		if limit == 0 {
			m.selected[tab] = 0
		} else if m.selected[tab] >= limit {
			m.selected[tab] = limit - 1
		}
	}
}

func (m Model) openLog(cellID string, streams []string) tea.Cmd {
	previousStream := -1
	if m.log != nil && m.log.cellID == cellID {
		previousStream = m.log.stream
	}
	return func() tea.Msg {
		var err error
		if streams == nil {
			streams, err = m.api.LogStreams(cellID)
			if err != nil {
				return logOpenedMsg{err: err}
			}
		}
		if len(streams) == 0 {
			return logOpenedMsg{text: "no log streams for " + cellID}
		}
		streamIndex := 0
		if previousStream >= 0 {
			streamIndex = previousStream
			if streamIndex >= len(streams) {
				streamIndex = 0
			}
		} else {
			for i, stream := range streams {
				if stream == "startup" {
					streamIndex = i
					break
				}
			}
		}
		content, err := m.api.Log(cellID, streams[streamIndex])
		if err != nil {
			return logOpenedMsg{err: err}
		}
		ctx, cancel := context.WithCancel(m.ctx)
		ch, err := m.api.FollowLog(ctx, cellID, streams[streamIndex])
		if err != nil {
			cancel()
			return logOpenedMsg{err: err}
		}
		return logOpenedMsg{log: &logModel{cellID: cellID, streams: streams, stream: streamIndex,
			lines: strings.Split(strings.TrimSuffix(content, "\n"), "\n"), channel: ch, cancel: cancel}}
	}
}

func (m Model) waitLog() tea.Msg {
	if m.log == nil || m.log.channel == nil {
		return nil
	}
	line, ok := <-m.log.channel
	if !ok {
		return logMsg{err: io.EOF}
	}
	return logMsg{line: line}
}

type sessionExec struct{ session *client.Session }

func (s *sessionExec) Run() error          { return client.AttachTerminal(s.session, true) }
func (s *sessionExec) SetStdin(io.Reader)  {}
func (s *sessionExec) SetStdout(io.Writer) {}
func (s *sessionExec) SetStderr(io.Writer) {}

func asExit(err error, target **client.ExitError) bool {
	if exit, ok := err.(*client.ExitError); ok {
		*target = exit
		return true
	}
	return false
}

func parsePositive(value string, fallback int) int {
	number, err := strconv.Atoi(value)
	if err != nil || number <= 0 {
		return fallback
	}
	return number
}
