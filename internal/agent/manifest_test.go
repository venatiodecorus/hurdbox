package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/venatiodecorus/hurdbox/internal/state"
)

func TestBuiltInManifests(t *testing.T) {
	infos := LoadDirs("../../agents.d")
	if len(infos) != 2 {
		t.Fatalf("built-in manifests = %+v", infos)
	}
	for _, name := range []string{"pi", "crush"} {
		info := infos[name]
		if info.Error != "" {
			t.Fatalf("%s: %s", name, info.Error)
		}
		for _, backend := range []state.Backend{state.BackendSubhurd, state.BackendPodman} {
			if command, err := info.Manifest.CommandFor(backend); err != nil || len(command) == 0 {
				t.Fatalf("%s %s command: %v, %v", name, backend, command, err)
			}
		}
		if info.Manifest.Stage == "" {
			t.Fatalf("%s missing stage script", name)
		}
		if _, err := os.Stat(info.Manifest.Stage); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(path, []byte("name = \"bad\"\nunknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected unknown key error")
	}
}
