package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/venatiodecorus/hurdbox/internal/client"
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	mutedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
)

func (m Model) View() string {
	if m.form != nil {
		return m.formView()
	}
	if m.log != nil {
		return m.logView()
	}
	tabs := []string{"Cells", "Agents", "Runs", "Policy", "Secrets", "Preferences"}
	var rendered []string
	for i, tab := range tabs {
		if i == m.tab {
			rendered = append(rendered, titleStyle.Render("["+tab+"]"))
		} else {
			rendered = append(rendered, mutedStyle.Render(" "+tab+" "))
		}
	}
	var body string
	switch m.tab {
	case tabCells:
		body = m.cellsView()
	case tabAgents:
		body = m.agentsView()
	case tabRuns:
		body = m.runsView()
	case tabPolicy:
		body = m.policyView()
	case tabSecrets:
		body = m.secretsView()
	case tabPreferences:
		body = m.preferencesView()
	}
	footer := mutedStyle.Render("tab switch · ↑/↓ select · enter agent/attach · s shell · c create · a add · d down/delete · l logs · q quit")
	if m.tab == tabPolicy {
		footer = mutedStyle.Render("a allow · d deny · 1/2/3 workspace preset · x default override · tab switch · q quit")
	}
	message := m.message
	if m.busy != "" {
		message = "working: " + m.busy
	}
	return strings.Join(rendered, " ") + "\n\n" + body + "\n\n" + errorStyle.Render(message) + "\n" + footer
}

func (m Model) cellsView() string {
	if len(m.cells) == 0 {
		return mutedStyle.Render("No cells. Press c to create one.")
	}
	var out []string
	for i, cell := range m.cells {
		marker := "  "
		if i == m.selected[tabCells] {
			marker = "> "
		}
		out = append(out, fmt.Sprintf("%s%-28s %-8s %-9s %-9s %s", marker, cell.Name, cell.Backend, cell.State, cell.Health, cell.Workspace))
	}
	cell := m.cells[m.selected[tabCells]]
	agent := cell.Agent
	if agent == "" {
		agent = "(none)"
	}
	out = append(out, "", mutedStyle.Render("agent: "+agent+" · mount: "+cell.Mountpoint+" · proxy: "+fmt.Sprint(cell.Proxy.HostPort)+" · VM: "+cell.VM.Instance))
	if cell.LastError != "" {
		out = append(out, errorStyle.Render(cell.LastError))
	}
	return strings.Join(out, "\n")
}

func (m Model) agentsView() string {
	if len(m.agents) == 0 {
		return "No agent manifests found."
	}
	var out []string
	for i, info := range m.agents {
		marker := "  "
		if i == m.selected[tabAgents] {
			marker = "> "
		}
		if info.Error != "" {
			out = append(out, marker+info.Manifest.Name+"  "+errorStyle.Render(info.Error))
		} else {
			out = append(out, marker+info.Manifest.Name+"  "+info.Manifest.Description)
		}
	}
	out = append(out, "", mutedStyle.Render("enter/a: configure and launch the selected agent"))
	return strings.Join(out, "\n")
}

func (m Model) runsView() string {
	if len(m.runs) == 0 {
		return "No agent runs."
	}
	var out []string
	for i, run := range m.runs {
		marker := "  "
		if i == m.selected[tabRuns] {
			marker = "> "
		}
		line := fmt.Sprintf("%s%-14s %-16s %-12s %-10s %s", marker, run.ID, run.Agent, run.CellID, run.State, run.CreatedAt.Format("15:04:05"))
		if run.ExitCode != nil {
			line += fmt.Sprintf(" exit=%d", *run.ExitCode)
		}
		out = append(out, line)
		if run.Error != "" && i == m.selected[tabRuns] {
			out = append(out, errorStyle.Render(run.Error))
		}
	}
	out = append(out, "", mutedStyle.Render("enter: attach to the selected run (detaching leaves it running)"))
	return strings.Join(out, "\n")
}

func (m Model) policyView() string {
	cfg := m.config
	out := []string{
		fmt.Sprintf("allow:   %s", strings.Join(cfg.Policy.Allow, " ")),
		fmt.Sprintf("deny:    %s", strings.Join(cfg.Policy.Deny, " ")),
		fmt.Sprintf("bundles: %s", strings.Join(cfg.Policy.Bundles, " ")),
		fmt.Sprintf("default override: %s", cfg.Policy.Default),
		"",
		"Workspace presets (1 allow-all, 2 default-allowlist, 3 deny-all):",
	}
	if len(cfg.Workspaces) == 0 {
		out = append(out, "  "+m.workspace+"  (default-allowlist when selected)")
	}
	keys := make([]string, 0, len(cfg.Workspaces))
	for key := range cfg.Workspaces {
		keys = append(keys, key)
	}
	sortStrings(keys)
	for i, key := range keys {
		marker := "  "
		if i == m.selected[tabPolicy] {
			marker = "> "
		}
		out = append(out, fmt.Sprintf("%s%s  %s", marker, key, cfg.Workspaces[key].Preset))
	}
	return strings.Join(out, "\n")
}

func (m Model) secretsView() string {
	if len(m.secrets) == 0 {
		return "No secrets stored. Press a to set one.\nValues are never displayed."
	}
	var out []string
	for i, host := range m.secrets {
		marker := "  "
		if i == m.selected[tabSecrets] {
			marker = "> "
		}
		out = append(out, marker+host)
	}
	out = append(out, "", mutedStyle.Render("a set secret · d delete · values are never displayed"))
	return strings.Join(out, "\n")
}

func (m Model) preferencesView() string {
	d := m.config.Defaults
	out := []string{
		fmt.Sprintf("default backend: %s", d.Backend),
		fmt.Sprintf("mountpoint: %s", d.Mountpoint),
		fmt.Sprintf("resources: %d CPU / %d MB RAM / %d GB aux", d.CPUNum, d.RAMMB, d.AuxDiskGB),
		fmt.Sprintf("health probe: %d ms", d.HealthIntervalMS),
		fmt.Sprintf("proxy upstream: %s", d.ProxyUpstreamScheme),
		"",
		"Recent workspaces (ctrl+r in the create form):",
	}
	if len(m.config.UI.RecentWorkspaces) == 0 {
		out = append(out, "  (none)")
	}
	for _, workspace := range m.config.UI.RecentWorkspaces {
		out = append(out, "  "+workspace)
	}
	return strings.Join(out, "\n")
}

func (m Model) formView() string {
	var out []string
	out = append(out, titleStyle.Render("New "+m.form.kind))
	for i, input := range m.form.inputs {
		label := m.form.labels[i]
		out = append(out, fmt.Sprintf("%-12s %s", label+":", input.View()))
	}
	out = append(out, "", mutedStyle.Render("tab/enter next · ctrl+s submit · ctrl+r recent workspace · esc cancel"))
	return strings.Join(out, "\n")
}

type logModel struct {
	cellID  string
	streams []string
	stream  int
	scroll  int
	lines   []string
	channel <-chan client.LogLine
	cancel  context.CancelFunc
}

func (m Model) logHeight() int {
	height := m.height - 6
	if height < 5 {
		height = 20
	}
	return height
}

func (m Model) logView() string {
	height := m.logHeight()
	lines := m.log.lines
	scroll := m.log.scroll
	if scroll > len(lines) {
		scroll = len(lines)
	}
	end := len(lines) - scroll
	start := end - height
	if start < 0 {
		start = 0
	}
	lines = lines[start:end]
	title := fmt.Sprintf("Logs: %s · %s (%d/%d) · ←/→ ↑/↓ scroll · [ ] stream · esc back",
		m.log.cellID, m.log.streams[m.log.stream], m.log.stream+1, len(m.log.streams))
	if m.log.scroll > 0 {
		title += fmt.Sprintf(" · scrolled %d", m.log.scroll)
	}
	return titleStyle.Render(title) + "\n\n" + strings.Join(lines, "\n")
}
