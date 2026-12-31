// Package config loads and validates hurdbox's host-side TOML configuration.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const CurrentVersion = 1

type Config struct {
	Version    int                  `toml:"version" json:"version"`
	Defaults   Defaults             `toml:"defaults" json:"defaults"`
	Policy     Policy               `toml:"policy" json:"policy"`
	Workspaces map[string]Workspace `toml:"workspaces" json:"workspaces"`
	UI         UI                   `toml:"ui" json:"ui"`
}

type Defaults struct {
	Backend             string `toml:"backend" json:"backend"`
	Mountpoint          string `toml:"mountpoint" json:"mountpoint"`
	CPUNum              int    `toml:"cpu_num" json:"cpu_num"`
	RAMMB               int    `toml:"ram_mb" json:"ram_mb"`
	AuxDiskGB           int    `toml:"aux_disk_gb" json:"aux_disk_gb"`
	HealthIntervalMS    int    `toml:"health_interval_ms" json:"health_interval_ms"`
	ProxyUpstreamScheme string `toml:"proxy_upstream_scheme" json:"proxy_upstream_scheme"`
	PodmanMinFreeMB     int    `toml:"podman_min_free_mb" json:"podman_min_free_mb"`
	PodmanWarnFreeMB    int    `toml:"podman_warn_free_mb" json:"podman_warn_free_mb"`
}

type Policy struct {
	Allow   []string `toml:"allow" json:"allow"`
	Deny    []string `toml:"deny" json:"deny"`
	Bundles []string `toml:"bundles" json:"bundles"`
	Default string   `toml:"default,omitempty" json:"default,omitempty"`
}

type Workspace struct {
	Preset string `toml:"preset" json:"preset"`
}

type UI struct {
	RecentWorkspaces []string `toml:"recent_workspaces" json:"recent_workspaces"`
}

func Default() Config {
	return Config{
		Version: CurrentVersion,
		Defaults: Defaults{
			Backend: "subhurd", Mountpoint: "/workspace", CPUNum: 2, RAMMB: 4096,
			HealthIntervalMS: 5000, ProxyUpstreamScheme: "https",
			PodmanMinFreeMB: 256, PodmanWarnFreeMB: 512,
		},
		Policy:     Policy{Allow: []string{}, Deny: []string{}, Bundles: []string{}},
		Workspaces: map[string]Workspace{},
		UI:         UI{RecentWorkspaces: []string{}},
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return cfg, nil
	}
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return Config{}, fmt.Errorf("parse %s: unknown key %s", path, unknown[0])
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate %s: %w", path, err)
	}
	return cfg.Normalized(), nil
}

func Encode(cfg Config) ([]byte, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg = cfg.Normalized()
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return nil, fmt.Errorf("encode config: %w", err)
	}
	return buf.Bytes(), nil
}

func (c Config) Validate() error {
	if c.Version != CurrentVersion {
		return fmt.Errorf("config version must be %d", CurrentVersion)
	}
	d := c.Defaults
	if d.Backend != "subhurd" && d.Backend != "podman" {
		return fmt.Errorf("defaults.backend must be subhurd or podman")
	}
	if !filepath.IsAbs(d.Mountpoint) || d.Mountpoint == "/" {
		return fmt.Errorf("defaults.mountpoint must be an absolute path other than /")
	}
	if d.CPUNum <= 0 || d.RAMMB <= 0 || d.AuxDiskGB < 0 || d.HealthIntervalMS <= 0 {
		return fmt.Errorf("cpu_num, ram_mb and health_interval_ms must be positive; aux_disk_gb cannot be negative")
	}
	if d.ProxyUpstreamScheme != "http" && d.ProxyUpstreamScheme != "https" {
		return fmt.Errorf("defaults.proxy_upstream_scheme must be http or https")
	}
	if d.PodmanMinFreeMB <= 0 || d.PodmanWarnFreeMB <= 0 {
		return fmt.Errorf("podman free-space thresholds must be positive")
	}
	if c.Policy.Default != "" && c.Policy.Default != "allow" && c.Policy.Default != "deny" {
		return fmt.Errorf("policy.default must be allow or deny")
	}
	for _, bundle := range c.Policy.Bundles {
		if !KnownBundle(bundle) {
			return fmt.Errorf("unknown policy bundle %q", bundle)
		}
	}
	for _, host := range append(append([]string{}, c.Policy.Allow...), c.Policy.Deny...) {
		if strings.TrimSpace(host) == "" {
			return fmt.Errorf("policy hosts cannot be empty")
		}
	}
	for path, ws := range c.Workspaces {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("workspace %q is not absolute", path)
		}
		if !ValidPreset(ws.Preset) {
			return fmt.Errorf("workspace %q has invalid preset %q", path, ws.Preset)
		}
	}
	return nil
}

func (c Config) Normalized() Config {
	out := c.Clone()
	for path, ws := range out.Workspaces {
		canonical := CanonicalPath(path)
		if canonical != path {
			delete(out.Workspaces, path)
			out.Workspaces[canonical] = ws
		}
	}
	return out
}

func (c Config) Clone() Config {
	out := c
	out.Policy.Allow = append([]string(nil), c.Policy.Allow...)
	out.Policy.Deny = append([]string(nil), c.Policy.Deny...)
	out.Policy.Bundles = append([]string(nil), c.Policy.Bundles...)
	out.UI.RecentWorkspaces = append([]string(nil), c.UI.RecentWorkspaces...)
	out.Workspaces = make(map[string]Workspace, len(c.Workspaces))
	for path, ws := range c.Workspaces {
		out.Workspaces[path] = ws
	}
	return out
}

func ValidPreset(preset string) bool {
	_, ok := presets[preset]
	return ok
}

// CanonicalPath resolves symlinks in the existing portion of a path.
func CanonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// Resolve the nearest existing parent for paths that do not exist yet.
	parent := abs
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved)
		}
		next := filepath.Dir(parent)
		if next == parent {
			return filepath.Clean(abs)
		}
		suffix = append(suffix, filepath.Base(parent))
		parent = next
	}
}

func OutsideWorkspace(workspace, path string) bool {
	ws := CanonicalPath(workspace)
	p := CanonicalPath(path)
	return p != ws && !strings.HasPrefix(p, strings.TrimSuffix(ws, string(filepath.Separator))+string(filepath.Separator))
}
