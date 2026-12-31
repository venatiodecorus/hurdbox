package tui

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/venatiodecorus/hurdbox/internal/agent"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type formModel struct {
	kind    string
	agent   string
	labels  []string
	inputs  []textinput.Model
	focused int
	recent  int
}

func newForm(kind string, values map[string]string, labels ...string) *formModel {
	form := &formModel{kind: kind, labels: labels}
	for _, label := range labels {
		input := textinput.New()
		input.Placeholder = label
		input.SetValue(values[label])
		input.Width = 64
		form.inputs = append(form.inputs, input)
	}
	return form
}

func newCellForm(cfg config.Config, workspace string, agents []agent.Info) *formModel {
	preset := "default-allowlist"
	if entry, ok := cfg.Workspaces[workspace]; ok {
		preset = entry.Preset
	}
	agentName := defaultAgentName(agents)
	return newForm("cell", map[string]string{
		"workspace": workspace, "mountpoint": cfg.Defaults.Mountpoint, "backend": cfg.Defaults.Backend,
		"policy": preset, "agent": agentName, "cpu": strconv.Itoa(cfg.Defaults.CPUNum),
		"ram": strconv.Itoa(cfg.Defaults.RAMMB), "aux gb": strconv.Itoa(cfg.Defaults.AuxDiskGB),
	}, "workspace", "mountpoint", "backend", "policy", "agent", "cpu", "ram", "aux gb")
}

func defaultAgentName(agents []agent.Info) string {
	for _, info := range agents {
		if info.Error == "" && info.Manifest.Name == "pi" {
			return "pi"
		}
	}
	for _, info := range agents {
		if info.Error == "" {
			return info.Manifest.Name
		}
	}
	return "none"
}

func newAgentForm(agent, workspace string) *formModel {
	form := newForm("agent", map[string]string{"workspace": workspace, "backend": "subhurd"}, "workspace", "args", "backend", "policy")
	form.agent = agent
	return form
}

func newRuleForm(rule string) *formModel { return newForm(rule, nil, "host") }

func newSecretForm() *formModel {
	form := newForm("secret", nil, "host", "secret")
	form.inputs[1].EchoMode = textinput.EchoPassword
	return form
}

func (f *formModel) focus() tea.Cmd {
	for i := range f.inputs {
		f.inputs[i].Blur()
	}
	return f.inputs[f.focused].Focus()
}

func (m Model) updateForm(msg tea.KeyMsg) (Model, tea.Cmd) {
	form := m.form
	switch msg.String() {
	case "esc":
		m.form = nil
		return m, nil
	case "ctrl+s":
		return m.submitCurrentForm()
	case "ctrl+r":
		if form.kind == "cell" && len(m.config.UI.RecentWorkspaces) > 0 {
			form.recent = (form.recent + 1) % len(m.config.UI.RecentWorkspaces)
			form.inputs[0].SetValue(m.config.UI.RecentWorkspaces[form.recent])
		}
		return m, nil
	case "tab", "down", "enter":
		if msg.String() == "enter" && form.focused == len(form.inputs)-1 {
			return m.submitCurrentForm()
		}
		form.focused = (form.focused + 1) % len(form.inputs)
		return m, form.focus()
	case "shift+tab", "up":
		form.focused = (form.focused + len(form.inputs) - 1) % len(form.inputs)
		return m, form.focus()
	}
	var cmd tea.Cmd
	form.inputs[form.focused], cmd = form.inputs[form.focused].Update(msg)
	return m, cmd
}

func (m Model) submitCurrentForm() (Model, tea.Cmd) {
	form := m.form
	m.form = nil
	if form.kind == "cell" {
		m.busy = "creating cell"
	} else {
		m.busy = "starting " + form.kind
	}
	return m, func() tea.Msg { return m.submitForm(form) }
}

func (m Model) submitForm(form *formModel) tea.Msg {
	values := map[string]string{}
	for i, label := range form.labels {
		values[label] = strings.TrimSpace(form.inputs[i].Value())
	}
	switch form.kind {
	case "cell":
		workspace := config.CanonicalPath(values["workspace"])
		backend := values["backend"]
		preset := values["policy"]
		agentName := values["agent"]
		if agentName == "none" {
			agentName = ""
		}
		cfg := m.config.Clone()
		if cfg.Workspaces == nil {
			cfg.Workspaces = map[string]config.Workspace{}
		}
		if _, ok := cfg.Workspaces[workspace]; !ok && preset != "" {
			cfg.Workspaces[workspace] = config.Workspace{Preset: preset}
		}
		cfg.UI.RecentWorkspaces = addRecent(cfg.UI.RecentWorkspaces, workspace)
		if _, err := m.api.SaveConfig(cfg, m.revision); err != nil {
			return actionMsg{err: err}
		}
		cell, err := m.api.Up(api.CreateCellRequest{Name: "cell-" + randomName(), Kind: state.KindManual,
			Agent: agentName, AgentsDir: m.agentsDir,
			Workspace: workspace, Mountpoint: values["mountpoint"], Backend: state.Backend(backend), Policy: preset,
			Resources: state.Resources{CPUNum: parsePositive(values["cpu"], m.config.Defaults.CPUNum),
				RAMMB: parsePositive(values["ram"], m.config.Defaults.RAMMB), AuxDiskGB: parseNonnegative(values["aux gb"])}})
		return actionMsg{text: "cell up: " + cell.Name, err: err}
	case "agent":
		run, err := m.api.StartRun(api.RunRequest{Agent: form.agent, Args: strings.Fields(values["args"]),
			Workspace: values["workspace"], Backend: state.Backend(values["backend"]), Policy: values["policy"],
			AgentsDir: m.agentsDir, TTY: true, Cols: 100, Rows: 30})
		return actionMsg{text: "agent started", err: err, run: &run}
	case "allow", "deny":
		cfg := m.config.Clone()
		if form.kind == "allow" {
			cfg.Policy.Allow = appendUnique(cfg.Policy.Allow, values["host"])
		} else {
			cfg.Policy.Deny = appendUnique(cfg.Policy.Deny, values["host"])
		}
		_, err := m.api.SaveConfig(cfg, m.revision)
		return actionMsg{text: form.kind + " " + values["host"], err: err}
	case "secret":
		err := m.api.SetSecret(values["host"], form.inputs[1].Value())
		return actionMsg{text: "secret stored for " + values["host"], err: err}
	}
	return nil
}

func addRecent(values []string, workspace string) []string {
	out := []string{workspace}
	for _, value := range values {
		if value != workspace && len(out) < 10 {
			out = append(out, value)
		}
	}
	return out
}

func appendUnique(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func currentDirectory() string {
	workspace, _ := os.Getwd()
	return workspace
}

func sortStrings(values []string) { sort.Strings(values) }

func parseNonnegative(value string) int {
	number, _ := strconv.Atoi(value)
	if number < 0 {
		return 0
	}
	return number
}

func randomName() string { return strconv.FormatInt(time.Now().UnixNano(), 36) }
