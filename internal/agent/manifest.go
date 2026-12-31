// Package agent loads declarative TOML agent manifests.
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Manifest struct {
	Name        string            `toml:"name" json:"name"`
	Description string            `toml:"description" json:"description"`
	Env         map[string]string `toml:"env" json:"env"`
	Masks       []string          `toml:"masks" json:"masks"`
	Prelude     string            `toml:"prelude" json:"prelude"`
	Stage       string            `toml:"stage" json:"stage"`
	Subhurd     Command           `toml:"subhurd" json:"subhurd"`
	Podman      Command           `toml:"podman" json:"podman"`
	Source      string            `toml:"-" json:"source"`
}

type Command struct {
	Cmd []string `toml:"cmd" json:"cmd"`
}

type Info struct {
	Manifest Manifest `json:"manifest"`
	Error    string   `json:"error,omitempty"`
}

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var validEnv = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func Load(path string) (Manifest, error) {
	var manifest Manifest
	md, err := toml.DecodeFile(path, &manifest)
	if err != nil {
		return manifest, err
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return manifest, fmt.Errorf("unknown key %s", unknown[0])
	}
	manifest.Source = path
	if !validName.MatchString(manifest.Name) {
		return manifest, fmt.Errorf("invalid agent name %q", manifest.Name)
	}
	if expected := strings.TrimSuffix(filepath.Base(path), ".toml"); manifest.Name != expected {
		return manifest, fmt.Errorf("manifest name %q must match filename %q", manifest.Name, expected)
	}
	if len(manifest.Subhurd.Cmd) == 0 && len(manifest.Podman.Cmd) == 0 {
		return manifest, fmt.Errorf("agent %s defines no backend command", manifest.Name)
	}
	for key := range manifest.Env {
		if !validEnv.MatchString(key) {
			return manifest, fmt.Errorf("invalid environment variable %q", key)
		}
	}
	for _, mask := range manifest.Masks {
		if !filepath.IsAbs(mask) || strings.Contains(mask, "\n") {
			return manifest, fmt.Errorf("invalid mask path %q", mask)
		}
	}
	if manifest.Stage != "" && !filepath.IsAbs(manifest.Stage) {
		manifest.Stage = filepath.Join(filepath.Dir(path), manifest.Stage)
	}
	return manifest, nil
}

func (m Manifest) CommandFor(backend state.Backend) ([]string, error) {
	var command []string
	switch backend {
	case state.BackendSubhurd:
		command = m.Subhurd.Cmd
	case state.BackendPodman:
		command = m.Podman.Cmd
	default:
		return nil, fmt.Errorf("unknown backend %q", backend)
	}
	if len(command) == 0 {
		return nil, fmt.Errorf("agent %s has no command for backend %s", m.Name, backend)
	}
	return append([]string(nil), command...), nil
}

// LoadDirs loads directories in order; later manifests replace earlier names.
func LoadDirs(dirs ...string) map[string]Info {
	agents := map[string]Info{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".toml") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			manifest, err := Load(path)
			if err != nil {
				agents[strings.TrimSuffix(entry.Name(), ".toml")] = Info{Manifest: Manifest{Name: strings.TrimSuffix(entry.Name(), ".toml"), Source: path}, Error: err.Error()}
				continue
			}
			agents[manifest.Name] = Info{Manifest: manifest}
		}
	}
	return agents
}

func Sorted(infos map[string]Info) []Info {
	out := make([]Info, 0, len(infos))
	for _, info := range infos {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.Name < out[j].Manifest.Name })
	return out
}
