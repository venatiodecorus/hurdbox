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
	Root      string
	Binary    string
	HURDKIT   string
	HURD      string
	SUBHURD   string
	OVERLAYFS string
	PODMAN    string
	GVISOR    string
	HURDGo    string
	HURDCC    string
}

func DefaultEnvironment() (Environment, error) {
	executable, err := os.Executable()
	if err != nil {
		return Environment{}, err
	}
	root := os.Getenv("HURDBOX_ROOT")
	if root == "" {
		root = filepath.Dir(filepath.Dir(executable))
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return Environment{}, err
	}
	env := Environment{Root: root, Binary: executable}
	env.HURDKIT = sibling(root, "HURDKIT", "hurdkit")
	env.HURD = sibling(root, "HURD", "hurd")
	env.SUBHURD = sibling(root, "SUBHURD", "subhurd-fork")
	env.OVERLAYFS = sibling(root, "OVERLAYFS", "overlayfs")
	env.PODMAN = sibling(root, "PODMAN", "podman")
	env.GVISOR = sibling(root, "GVISOR", "gvisor")
	env.HURDGo = sibling(root, "HURDBOX_HURD_GO", "hurdkit-go")
	if value := os.Getenv("HURDBOX_HURD_CC"); value != "" {
		env.HURDCC = value
	} else {
		env.HURDCC = filepath.Join(os.Getenv("HOME"), "opt", "x86_64-gnu", "bin", "x86_64-gnu-gcc")
	}
	return env, nil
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
