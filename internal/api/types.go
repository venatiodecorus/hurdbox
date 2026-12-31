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
