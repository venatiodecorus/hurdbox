package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/daemon"
	"golang.org/x/term"
)

const version = "dev"

type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "hurdbox:", err)
		var usage usageError
		if errors.As(err, &usage) {
			printUsage(os.Stderr)
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			return runTUI()
		}
		printUsage(os.Stdout)
		return nil
	}
	command := args[0]
	args = args[1:]
	switch command {
	case "help", "-h", "--help":
		printUsage(os.Stdout)
		return nil
	case "version", "--version":
		fmt.Println("hurdbox", version)
		return nil
	case "_daemon":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return daemon.Run(ctx, daemon.Options{Scratch: scratchDir(), ConfigDir: configDir(), Version: version})
	case "daemon":
		return runDaemon(args)
	case "config":
		return runConfig(args)
	case "sandbox":
		return runSandbox(args)
	case "tui":
		return runTUI()
	case "agent", "agents":
		return fmt.Errorf("agent manifests are not implemented yet")
	case "_relay":
		if len(args) != 2 {
			return usageError("usage: hurdbox _relay HOST PORT")
		}
		return relay(args[0], args[1])
	default:
		return usageError(fmt.Sprintf("unknown command %q", command))
	}
}

func runDaemon(args []string) error {
	if len(args) == 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return daemon.Run(ctx, daemon.Options{Scratch: scratchDir(), ConfigDir: configDir(), Version: version})
	}
	c := client.New(scratchDir(), configDir())
	switch args[0] {
	case "status":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox daemon status [--json]")
		}
		status, err := c.Status()
		if err != nil {
			return fmt.Errorf("daemon is not running: %w", err)
		}
		if jsonOutput {
			return writeJSON(status)
		}
		fmt.Printf("running pid=%d cells=%d scratch=%s config=%s\n", status.PID, status.CellCount, status.Scratch, status.ConfigDir)
		return nil
	case "stop":
		flags := flag.NewFlagSet("daemon stop", flag.ContinueOnError)
		force := flags.Bool("force", false, "stop even with live cells")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return usageError("usage: hurdbox daemon stop [--force]")
		}
		if err := c.Stop(*force); err != nil {
			return err
		}
		fmt.Println("hurdbox: daemon stopping")
		return nil
	case "logs":
		if len(args) != 1 {
			return usageError("usage: hurdbox daemon logs")
		}
		file, err := os.Open(filepath.Join(scratchDir(), "daemon.log"))
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(os.Stdout, file)
		return err
	default:
		return usageError("unknown daemon command")
	}
}

func runConfig(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox config show|policy|secret")
	}
	switch args[0] {
	case "show":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox config show [--json]")
		}
		c := client.New(scratchDir(), configDir())
		if err := c.Ensure(); err != nil {
			return err
		}
		cfg, revision, err := c.Config()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(api.ConfigResponse{Config: cfg, Revision: revision})
		}
		data, err := config.Encode(cfg)
		if err != nil {
			return err
		}
		fmt.Printf("# revision %d\n%s", revision, data)
		return nil
	case "policy":
		return runPolicy(args[1:])
	case "secret":
		return runSecret(args[1:])
	default:
		return usageError("unknown config command")
	}
}

func runPolicy(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox config policy allow|deny HOST | preset [PRESET] | default allow|deny | list")
	}
	c := client.New(scratchDir(), configDir())
	if err := c.Ensure(); err != nil {
		return err
	}
	cfg, revision, err := c.Config()
	if err != nil {
		return err
	}
	switch args[0] {
	case "allow", "deny":
		if len(args) != 2 {
			return usageError("usage: hurdbox config policy allow|deny HOST")
		}
		host := args[1]
		if args[0] == "allow" {
			cfg.Policy.Allow = addUnique(cfg.Policy.Allow, host)
		} else {
			cfg.Policy.Deny = addUnique(cfg.Policy.Deny, host)
		}
		revision, err = c.SaveConfig(cfg, revision)
		if err != nil {
			return err
		}
		fmt.Printf("hurdbox: %s %s (revision %d)\n", args[0], host, revision)
		return nil
	case "default":
		if len(args) != 2 || (args[1] != "allow" && args[1] != "deny") {
			return usageError("usage: hurdbox config policy default allow|deny")
		}
		cfg.Policy.Default = args[1]
		_, err = c.SaveConfig(cfg, revision)
		if err != nil {
			return err
		}
		fmt.Printf("hurdbox: policy default %s\n", args[1])
		return nil
	case "preset":
		workspace, err := os.Getwd()
		if err != nil {
			return err
		}
		workspace = config.CanonicalPath(workspace)
		if len(args) == 1 {
			if ws, ok := cfg.Workspaces[workspace]; ok {
				fmt.Println(ws.Preset)
			} else {
				fmt.Println("default-allowlist (default)")
			}
			return nil
		}
		if len(args) != 2 || !config.ValidPreset(args[1]) {
			return usageError("usage: hurdbox config policy preset [allow-all|default-allowlist|deny-all]")
		}
		if cfg.Workspaces == nil {
			cfg.Workspaces = map[string]config.Workspace{}
		}
		cfg.Workspaces[workspace] = config.Workspace{Preset: args[1]}
		if _, err := c.SaveConfig(cfg, revision); err != nil {
			return err
		}
		fmt.Printf("hurdbox: workspace policy preset set to %s (%s)\n", args[1], workspace)
		return nil
	case "list":
		if len(args) != 1 {
			return usageError("usage: hurdbox config policy list")
		}
		workspace, _ := os.Getwd()
		workspace = config.CanonicalPath(workspace)
		preset := "default-allowlist (default)"
		if ws, ok := cfg.Workspaces[workspace]; ok {
			preset = ws.Preset
		}
		fmt.Printf("workspace: %s\npreset: %s\nallow: %s\ndeny: %s\nbundles: %s\ndefault override: %s\n",
			workspace, preset, strings.Join(cfg.Policy.Allow, " "), strings.Join(cfg.Policy.Deny, " "),
			strings.Join(cfg.Policy.Bundles, " "), cfg.Policy.Default)
		return nil
	default:
		return usageError("unknown policy command")
	}
}

func runSecret(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox config secret set|list|delete [HOST]")
	}
	c := client.New(scratchDir(), configDir())
	if err := c.Ensure(); err != nil {
		return err
	}
	switch args[0] {
	case "set":
		if len(args) != 2 {
			return usageError("usage: hurdbox config secret set HOST")
		}
		value, err := readSecret(args[1])
		if err != nil {
			return err
		}
		if err := c.SetSecret(args[1], value); err != nil {
			return err
		}
		fmt.Printf("hurdbox: secret stored for %s\n", args[1])
		return nil
	case "list":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox config secret list [--json]")
		}
		hosts, err := c.SecretHosts()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(api.SecretHosts{Hosts: hosts})
		}
		for _, host := range hosts {
			fmt.Println(host)
		}
		return nil
	case "delete":
		if len(args) != 2 {
			return usageError("usage: hurdbox config secret delete HOST")
		}
		if err := c.DeleteSecret(args[1]); err != nil {
			return err
		}
		fmt.Printf("hurdbox: secret deleted for %s\n", args[1])
		return nil
	default:
		return usageError("unknown secret command")
	}
}

func runSandbox(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox sandbox up|down|run|enter|status|list")
	}
	c := client.New(scratchDir(), configDir())
	if err := c.Ensure(); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox sandbox list [--json]")
		}
		cells, err := c.Cells()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(api.CellsResponse{Cells: cells})
		}
		for _, cell := range cells {
			fmt.Println(cell.Name)
		}
		return nil
	case "status":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 1 {
			return usageError("usage: hurdbox sandbox status NAME [--json]")
		}
		cell, err := c.Cell(rest[0])
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(cell)
		}
		fmt.Printf("%s: %s backend=%s health=%s workspace=%s\n", cell.Name, cell.State, cell.Backend, cell.Health, cell.Workspace)
		return nil
	case "up", "down", "run", "enter":
		return fmt.Errorf("sandbox %s is not implemented yet; the subhurd backend milestone is next", args[0])
	default:
		return usageError("unknown sandbox command")
	}
}

func runTUI() error {
	c := client.New(scratchDir(), configDir())
	if err := c.Ensure(); err != nil {
		return err
	}
	status, err := c.Status()
	if err != nil {
		return err
	}
	fmt.Printf("hurdbox TUI is not implemented yet; daemon is running (pid %d, %d cells).\n", status.PID, status.CellCount)
	return nil
}

func readSecret(host string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintf(os.Stderr, "Enter secret for %s (input hidden): ", host)
		value, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if len(value) == 0 {
			return "", fmt.Errorf("empty secret")
		}
		return string(value), nil
	}
	value, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	value = strings.TrimRight(value, "\r\n")
	if value == "" {
		return "", fmt.Errorf("empty secret")
	}
	return value, nil
}

func relay(host, portText string) error {
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid relay port %q", portText)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(os.Stdout, conn)
	<-done
	return nil
}

func scratchDir() string {
	if value := os.Getenv("SCRATCH"); value != "" {
		return config.CanonicalPath(value)
	}
	return "/tmp/opencode/hurdbox"
}

func configDir() string {
	if value := os.Getenv("HURDBOX_CONFIG"); value != "" {
		return config.CanonicalPath(value)
	}
	if value := os.Getenv("HURDBOX_PROXY_CONFIG"); value != "" {
		return config.CanonicalPath(value)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return config.CanonicalPath("~/.config/hurdbox")
	}
	return filepath.Join(home, ".config", "hurdbox")
}

func takeFlag(args *[]string, name string) bool {
	found := false
	out := (*args)[:0]
	for _, arg := range *args {
		if arg == name {
			found = true
		} else {
			out = append(out, arg)
		}
	}
	*args = out
	return found
}

func addUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func writeJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: hurdbox                         open the TUI (TTY only)
       hurdbox tui
       hurdbox daemon [status|stop [--force]|logs]
       hurdbox config show [--json]
       hurdbox config policy allow|deny HOST | preset [PRESET] | default allow|deny | list
       hurdbox config secret set HOST | list [--json] | delete HOST
       hurdbox sandbox list [--json] | status NAME [--json]
       hurdbox sandbox up|down|run|enter ...   (backend milestones)

The Go binary is being introduced as bin/hurdbox-go; bin/hurdbox remains the
legacy CLI until the subhurd and Podman integration gates pass.`)
}
