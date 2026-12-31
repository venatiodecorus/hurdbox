package config

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"strings"
)

var bundles = map[string][]string{
	"default-ai-services": {
		"**.chatgpt.com", "**.oaistatic.com", "**.oaiusercontent.com", "**.openai.com",
		"api.anthropic.com", "api.perplexity.ai", "cdn.openaimerge.com", "chatgpt.com",
		"gemini.google.com", "generativelanguage.googleapis.com", "models.dev",
		"nanoclaw.dev", "platform.claude.com", "play.googleapis.com", "statsig.anthropic.com",
	},
	"package-managers": {
		"pypi.org", "files.pythonhosted.org", "registry.npmjs.org", "proxy.golang.org",
		"crates.io", "static.crates.io",
	},
	"code-hosts": {
		"github.com", "codeload.github.com", "objects.githubusercontent.com",
		"raw.githubusercontent.com",
	},
}

var presets = map[string]struct {
	defaultAllow bool
	bundles      []string
}{
	"allow-all":         {defaultAllow: true},
	"default-allowlist": {bundles: []string{"default-ai-services"}},
	"deny-all":          {},
}

func KnownBundle(name string) bool {
	_, ok := bundles[name]
	return ok
}

// ResolvedPolicy is an immutable policy snapshot for one cell or proxy request.
type ResolvedPolicy struct {
	Preset       string   `json:"preset"`
	DefaultAllow bool     `json:"default_allow"`
	Allow        []string `json:"allow"`
	Deny         []string `json:"deny"`
}

// Resolve applies a workspace preset and global rules. An override file replaces
// global rules but retains the workspace preset, matching the legacy proxy.
func Resolve(cfg Config, workspace, presetOverride, overrideFile string) (ResolvedPolicy, error) {
	workspace = CanonicalPath(workspace)
	preset := presetOverride
	if preset == "" {
		if ws, ok := cfg.Workspaces[workspace]; ok {
			preset = ws.Preset
		} else {
			preset = "default-allowlist"
		}
	}
	if !ValidPreset(preset) {
		return ResolvedPolicy{}, fmt.Errorf("invalid policy preset %q", preset)
	}
	p := presets[preset]
	resolved := ResolvedPolicy{Preset: preset, DefaultAllow: p.defaultAllow}
	resolved.Allow = append(resolved.Allow, expandBundles(p.bundles)...)
	if overrideFile == "" {
		resolved.Allow = append(resolved.Allow, expandBundles(cfg.Policy.Bundles)...)
		resolved.Allow = append(resolved.Allow, cfg.Policy.Allow...)
		resolved.Deny = append(resolved.Deny, cfg.Policy.Deny...)
		if cfg.Policy.Default != "" {
			resolved.DefaultAllow = cfg.Policy.Default == "allow"
		}
		return resolved, nil
	}
	if err := applyPolicyFile(&resolved, overrideFile); err != nil {
		return ResolvedPolicy{}, err
	}
	return resolved, nil
}

func expandBundles(names []string) []string {
	var out []string
	for _, name := range names {
		out = append(out, bundles[name]...)
	}
	return out
}

func applyPolicyFile(policy *ResolvedPolicy, filename string) error {
	f, err := os.Open(filename)
	if err != nil {
		return fmt.Errorf("read policy file: %w", err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(strings.SplitN(scanner.Text(), "#", 2)[0])
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return fmt.Errorf("policy file %s:%d: expected two fields", filename, lineNo)
		}
		switch fields[0] {
		case "allow":
			policy.Allow = append(policy.Allow, fields[1])
		case "deny":
			policy.Deny = append(policy.Deny, fields[1])
		case "bundle":
			if !KnownBundle(fields[1]) {
				return fmt.Errorf("policy file %s:%d: unknown bundle %q", filename, lineNo, fields[1])
			}
			policy.Allow = append(policy.Allow, expandBundles([]string{fields[1]})...)
		case "default":
			if fields[1] != "allow" && fields[1] != "deny" {
				return fmt.Errorf("policy file %s:%d: default must be allow or deny", filename, lineNo)
			}
			policy.DefaultAllow = fields[1] == "allow"
		default:
			return fmt.Errorf("policy file %s:%d: unknown rule %q", filename, lineNo, fields[0])
		}
	}
	return scanner.Err()
}

func (p ResolvedPolicy) Allowed(host string) bool {
	if matchAny(p.Deny, host) {
		return false
	}
	if matchAny(p.Allow, host) {
		return true
	}
	return p.DefaultAllow
}

func matchAny(patterns []string, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, pattern := range patterns {
		p := strings.TrimSuffix(strings.ToLower(pattern), ".")
		switch {
		case p == "*" || p == "**":
			return true
		case strings.HasPrefix(p, "**."):
			base := p[3:]
			if host == base || strings.HasSuffix(host, "."+base) {
				return true
			}
		case strings.HasPrefix(p, "*."):
			if strings.HasSuffix(host, "."+p[2:]) {
				return true
			}
		case strings.HasPrefix(p, "."):
			if strings.HasSuffix(host, p) {
				return true
			}
		case strings.ContainsAny(p, "*?["):
			if matched, err := path.Match(p, host); err == nil && matched {
				return true
			}
		case host == p:
			return true
		}
	}
	return false
}
