// Package lifecycle owns cell VMs, services, and backend transitions.
package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Environment struct {
	Root        string
	SiblingRoot string
	Binary      string
	HURDKIT     string
	HURD        string
	SUBHURD     string
	OVERLAYFS   string
	PODMAN      string
	GVISOR      string
	HURDGo      string
	HURDCC      string
}

func DefaultEnvironment() (Environment, error) {
	executable, err := os.Executable()
	if err != nil {
		return Environment{}, err
	}
	return environmentForExecutable(executable)
}

func environmentForExecutable(executable string) (Environment, error) {
	root := os.Getenv("HURDBOX_ROOT")
	if root == "" {
		root = filepath.Dir(filepath.Dir(executable))
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return Environment{}, err
	}
	siblingRoot := root
	if os.Getenv("HURDBOX_ROOT") == "" {
		siblingRoot = primaryRepoRoot(root)
	}
	env := Environment{Root: root, SiblingRoot: siblingRoot, Binary: executable}
	env.HURDKIT = sibling(siblingRoot, "HURDKIT", "hurdkit")
	env.HURD = sibling(siblingRoot, "HURD", "hurd")
	env.SUBHURD = sibling(siblingRoot, "SUBHURD", "subhurd-fork")
	env.OVERLAYFS = sibling(siblingRoot, "OVERLAYFS", "overlayfs")
	env.PODMAN = sibling(siblingRoot, "PODMAN", "podman")
	env.GVISOR = sibling(siblingRoot, "GVISOR", "gvisor")
	env.HURDGo = sibling(siblingRoot, "HURDBOX_HURD_GO", "hurdkit-go")
	if value := os.Getenv("HURDBOX_HURD_CC"); value != "" {
		env.HURDCC = value
	} else {
		env.HURDCC = filepath.Join(os.Getenv("HOME"), "opt", "x86_64-gnu", "bin", "x86_64-gnu-gcc")
	}
	return env, nil
}

// primaryRepoRoot resolves the main checkout behind a linked worktree. Assets
// remain rooted at the current worktree; only sibling checkouts use this path.
func primaryRepoRoot(root string) string {
	gitPath := filepath.Join(root, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return root
	}
	if info.IsDir() {
		return root
	}
	data, err := os.ReadFile(gitPath)
	if err != nil {
		return root
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	gitdir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return root
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(root, gitdir)
	}
	for dir := filepath.Clean(gitdir); ; dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".git" {
			return filepath.Dir(dir)
		}
		next := filepath.Dir(dir)
		if next == dir {
			return root
		}
	}
}

func sibling(root, variable, fallback string) string {
	if value := os.Getenv(variable); value != "" {
		if absolute, err := filepath.Abs(value); err == nil {
			return absolute
		}
		return value
	}
	return filepath.Join(root, "..", fallback)
}

func (e Environment) ValidateForSubhurd() error {
	if strings.ContainsAny(e.Binary, " \t\r\n'") {
		return fmt.Errorf("binary path contains characters unsafe for QEMU relay shims: %s", e.Binary)
	}
	for name, path := range map[string]string{
		"HURDKIT": e.HURDKIT, "HURD": e.HURD, "SUBHURD": e.SUBHURD, "OVERLAYFS": e.OVERLAYFS,
	} {
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s checkout not found at %s (set %s or HURDBOX_ROOT)", name, path, name)
		}
	}
	return nil
}

var safeShell = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(value string) string {
	if safeShell.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func ShellJoin(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = shellQuote(value)
	}
	return strings.Join(quoted, " ")
}

func RequestValue(overrides map[string]string, name string) string {
	if overrides != nil {
		// A request environment is a snapshot: absence means unset for this
		// invocation, not reuse of an older daemon-side value.
		return overrides[name]
	}
	return os.Getenv(name)
}

func RequestPositive(overrides map[string]string, name string) int {
	value, _ := strconv.Atoi(RequestValue(overrides, name))
	return value
}

func CellValue(cell *state.Cell, name string) string {
	return RequestValue(cell.Env, name)
}
