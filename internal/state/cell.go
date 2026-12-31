// Package state persists daemon cell metadata.
package state

import (
	"fmt"
	"regexp"
	"time"
)

const SchemaVersion = 1

type Kind string
type Backend string
type Lifecycle string
type Health string

const (
	KindManual Kind = "manual"
	KindAgent  Kind = "agent"

	BackendSubhurd Backend = "subhurd"
	BackendPodman  Backend = "podman"

	StateStarting Lifecycle = "starting"
	StateReady    Lifecycle = "ready"
	StateDegraded Lifecycle = "degraded"
	StateStopping Lifecycle = "stopping"
	StateFailed   Lifecycle = "failed"

	HealthUnknown   Health = "unknown"
	HealthHealthy   Health = "healthy"
	HealthUnhealthy Health = "unhealthy"
)

type Cell struct {
	Schema         int               `json:"schema"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Kind           Kind              `json:"kind"`
	Agent          string            `json:"agent,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	Backend        Backend           `json:"backend"`
	Workspace      string            `json:"workspace"`
	Mountpoint     string            `json:"mountpoint"`
	Policy         PolicySnapshot    `json:"policy"`
	State          Lifecycle         `json:"state"`
	Health         Health            `json:"health"`
	LastError      string            `json:"last_error,omitempty"`
	Warnings       []string          `json:"warnings,omitempty"`
	Resources      Resources         `json:"resources"`
	VM             VMState           `json:"vm"`
	NineP          ServiceProcess    `json:"ninep"`
	Proxy          ServiceProcess    `json:"proxy"`
	RelayDir       string            `json:"relay_dir,omitempty"`
	StageScript    string            `json:"-"`
	Env            map[string]string `json:"-"`
	Runtime        BackendRuntime    `json:"runtime"`
	ActiveRuns     int               `json:"active_runs"`
	ActiveSessions int               `json:"active_sessions"`
}

type PolicySnapshot struct {
	Preset         string `json:"preset"`
	PolicyFile     string `json:"policy_file,omitempty"`
	ConfigRevision uint64 `json:"config_revision"`
	UpstreamScheme string `json:"upstream_scheme"`
}

type Resources struct {
	CPUNum    int      `json:"cpu_num"`
	RAMMB     int      `json:"ram_mb"`
	AuxDiskGB int      `json:"aux_disk_gb"`
	BaseImage string   `json:"base_img"`
	Masks     []string `json:"masks,omitempty"`
}

type ProcessRef struct {
	PID       int    `json:"pid"`
	StartTime uint64 `json:"start_time"`
}

type ServiceProcess struct {
	ProcessRef
	HostPort int `json:"host_port"`
}

type VMState struct {
	ProcessRef
	Instance  string `json:"instance"`
	SSHPort   int    `json:"ssh_port"`
	BaseImage string `json:"base_img"`
	Mode      string `json:"mode"`
	OwnsVM    bool   `json:"owns_vm"`
}

type BackendRuntime struct {
	SplicePort  int    `json:"splice_port,omitempty"`
	ContainerID string `json:"container_id,omitempty"`
	ImageRef    string `json:"image_ref,omitempty"`
}

var validName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9_-]*[a-z0-9])?$`)

func ValidateName(name string, kind Kind) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid cell name %q (use lowercase letters, digits, _ and -)", name)
	}
	if kind == KindManual && len(name) >= 6 && name[:6] == "agent-" {
		return fmt.Errorf("cell name %q uses the reserved agent- prefix", name)
	}
	if kind != KindManual && kind != KindAgent {
		return fmt.Errorf("invalid cell kind %q", kind)
	}
	return nil
}
