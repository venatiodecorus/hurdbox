package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(filepath.Join(dir, "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Backend != "subhurd" || cfg.Defaults.CPUNum != 2 {
		t.Fatalf("unexpected defaults: %+v", cfg.Defaults)
	}
	workspace := filepath.Join(dir, "workspace")
	cfg.Workspaces[workspace] = Workspace{Preset: "deny-all"}
	cfg.Policy.Allow = []string{"api.example.com"}
	data, err := Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Workspaces[workspace].Preset != "deny-all" || loaded.Policy.Allow[0] != "api.example.com" {
		t.Fatalf("round trip lost settings: %+v", loaded)
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("version = 1\nunknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected unknown key error")
	}
}

func TestOutsideWorkspace(t *testing.T) {
	ws := t.TempDir()
	if OutsideWorkspace(ws, filepath.Join(ws, "policy.toml")) {
		t.Fatal("workspace child must not be considered outside")
	}
	if !OutsideWorkspace(ws, filepath.Join(filepath.Dir(ws), "config.toml")) {
		t.Fatal("sibling must be outside")
	}
}

func TestPolicyPrecedenceAndMatching(t *testing.T) {
	cfg := Default()
	cfg.Policy.Allow = []string{"api.example.com", "*.internal", "**.openai.com"}
	cfg.Policy.Deny = []string{"api.example.com"}
	resolved, err := Resolve(cfg, t.TempDir(), "deny-all", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		host string
		want bool
	}{
		{"api.example.com", false},
		{"foo.internal", true},
		{"internal", false},
		{"openai.com", true},
		{"api.openai.com", true},
		{"notopenai.com", false},
		{"other.test", false},
	} {
		if got := resolved.Allowed(test.host); got != test.want {
			t.Errorf("Allowed(%q) = %v, want %v", test.host, got, test.want)
		}
	}
}

func TestPolicyDefaultAllowlistAndOverrideFile(t *testing.T) {
	cfg := Default()
	cfg.Policy.Allow = []string{"global.example"}
	resolved, err := Resolve(cfg, t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Allowed("api.anthropic.com") || resolved.Allowed("pypi.org") || !resolved.Allowed("global.example") {
		t.Fatalf("unexpected default policy: %+v", resolved)
	}
	override := filepath.Join(t.TempDir(), "policy")
	content := "deny api.anthropic.com\nallow 127.0.0.1\nbundle package-managers\n"
	if err := os.WriteFile(override, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err = Resolve(cfg, t.TempDir(), "", override)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Allowed("api.anthropic.com") || !resolved.Allowed("pypi.org") || !resolved.Allowed("127.0.0.1") || resolved.Allowed("global.example") {
		t.Fatalf("override semantics differ from legacy policy: %+v", resolved)
	}
}

func TestSecretStorePermissionsAndUpdates(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret("api.example.com", "secret-value"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "secrets.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode = %04o", info.Mode().Perm())
	}
	if got, ok := store.Secret("api.example.com"); !ok || got != "secret-value" {
		t.Fatalf("secret lookup = %q, %v", got, ok)
	}
	if hosts := store.SecretHosts(); len(hosts) != 1 || hosts[0] != "api.example.com" {
		t.Fatalf("hosts = %v", hosts)
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reloaded.Secret("api.example.com"); got != "secret-value" {
		t.Fatalf("reloaded secret = %q", got)
	}
	if err := os.Chmod(filepath.Join(dir, "secrets.toml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dir); err == nil {
		t.Fatal("expected insecure secrets file to be rejected")
	}
}
