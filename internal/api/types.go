// Package api defines the versioned daemon wire types.
package api

import (
	"time"

	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

const Version = 1

type Status struct {
	APIVersion  int       `json:"api_version"`
	Version     string    `json:"version"`
	PID         int       `json:"pid"`
	Scratch     string    `json:"scratch"`
	ConfigDir   string    `json:"config_dir"`
	StartedAt   time.Time `json:"started_at"`
	CellCount   int       `json:"cell_count"`
	LegacyCells []string  `json:"legacy_cells,omitempty"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ErrorResponse struct {
	Error Error `json:"error"`
}

type ConfigResponse struct {
	Config   config.Config `json:"config"`
	Revision uint64        `json:"revision"`
}

type ConfigUpdate struct {
	Config   config.Config `json:"config"`
	Revision uint64        `json:"revision"`
}

type SecretHosts struct {
	Hosts []string `json:"hosts"`
}

type SecretValue struct {
	Value string `json:"value"`
}

type CellsResponse struct {
	Cells []state.Cell `json:"cells"`
}

type StopRequest struct {
	Force bool `json:"force"`
}

type CreateCellRequest struct {
	Name        string            `json:"name"`
	Kind        state.Kind        `json:"kind,omitempty"`
	Agent       string            `json:"agent,omitempty"`
	AgentsDir   string            `json:"agents_dir,omitempty"`
	Workspace   string            `json:"workspace"`
	Mountpoint  string            `json:"mountpoint,omitempty"`
	Backend     state.Backend     `json:"backend,omitempty"`
	Policy      string            `json:"policy,omitempty"`
	PolicyFile  string            `json:"policy_file,omitempty"`
	Resources   state.Resources   `json:"resources"`
	Env         map[string]string `json:"env,omitempty"`
	StageScript string            `json:"stage_script,omitempty"`
}

type ExecRequest struct {
	Command string            `json:"command"`
	TTY     bool              `json:"tty"`
	Cols    int               `json:"cols,omitempty"`
	Rows    int               `json:"rows,omitempty"`
	Workdir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

type RunRequest struct {
	Agent      string            `json:"agent"`
	CellID     string            `json:"cell_id,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Workspace  string            `json:"workspace"`
	Mountpoint string            `json:"mountpoint,omitempty"`
	Backend    state.Backend     `json:"backend,omitempty"`
	Policy     string            `json:"policy,omitempty"`
	PolicyFile string            `json:"policy_file,omitempty"`
	Resources  state.Resources   `json:"resources"`
	AgentsDir  string            `json:"agents_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	TTY        bool              `json:"tty"`
	Cols       int               `json:"cols,omitempty"`
	Rows       int               `json:"rows,omitempty"`
}

type Run struct {
	ID        string     `json:"id"`
	CellID    string     `json:"cell_id"`
	Agent     string     `json:"agent"`
	Args      []string   `json:"args,omitempty"`
	State     string     `json:"state"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Error     string     `json:"error,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

type RunsResponse struct {
	Runs []Run `json:"runs"`
}
