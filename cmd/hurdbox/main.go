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
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/daemon"
	"github.com/venatiodecorus/hurdbox/internal/lifecycle"
	"github.com/venatiodecorus/hurdbox/internal/proxy"
	"github.com/venatiodecorus/hurdbox/internal/state"
	"github.com/venatiodecorus/hurdbox/internal/tui"
	"golang.org/x/term"
)

var version = "dev"

type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	if err := run(os.Args[1:]); err != nil {
		var exit *client.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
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
	case "agent":
		return runAgent(args)
	case "agents":
		return runAgent(append([]string{"list"}, args...))
	case "_relay":
		if len(args) != 2 {
			return usageError("usage: hurdbox _relay HOST PORT")
		}
		return relay(args[0], args[1])
	case "_proxy":
		return runProxy(args)
	case "_vm-helper":
		return runVMHelper(args)
	default:
		return runAgent(append([]string{"run", command}, args...))
	}
}

func runDaemon(args []string) error {
	if len(args) == 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return daemon.Run(ctx, daemon.Options{Scratch: scratchDir(), ConfigDir: configDir(), Version: version})
	}
	c := client.New(scratchDir(), configDir(), version)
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
		c := client.New(scratchDir(), configDir(), version)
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
	c := client.New(scratchDir(), configDir(), version)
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
	c := client.New(scratchDir(), configDir(), version)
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

func runAgent(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox agent run|list|runs|attach ...")
	}
	c := client.New(scratchDir(), configDir(), version)
	if err := c.Ensure(); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox agent list [--json]")
		}
		agents, err := c.Agents()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(agents)
		}
		for _, info := range agents {
			if info.Error != "" {
				fmt.Printf("%s (invalid: %s)\n", info.Manifest.Name, info.Error)
			} else {
				fmt.Printf("%s\t%s\n", info.Manifest.Name, info.Manifest.Description)
			}
		}
		return nil
	case "runs":
		rest := args[1:]
		jsonOutput := takeFlag(&rest, "--json")
		if len(rest) != 0 {
			return usageError("usage: hurdbox agent runs [--json]")
		}
		runs, err := c.Runs()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(api.RunsResponse{Runs: runs})
		}
		for _, run := range runs {
			fmt.Printf("%s\t%s\t%s\t%s\n", run.ID, run.Agent, run.CellID, run.State)
		}
		return nil
	case "attach":
		if len(args) != 2 {
			return usageError("usage: hurdbox agent attach RUN_ID")
		}
		session, err := c.AttachRun(args[1])
		if err != nil {
			return err
		}
		defer session.Close()
		return client.AttachTerminal(session, term.IsTerminal(int(os.Stdin.Fd())))
	case "run":
		flags := flag.NewFlagSet("agent run", flag.ContinueOnError)
		request := api.RunRequest{}
		backend := flags.String("backend", "", "subhurd or podman")
		policy := flags.String("policy", "", "workspace policy preset")
		policyFile := flags.String("policy-file", "", "per-cell policy file")
		workspace := flags.String("workspace", "", "workspace directory")
		cellID := flags.String("cell", "", "run inside an existing staged cell")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() < 1 {
			return usageError("usage: hurdbox agent run [--backend B] [--policy P] [--workspace DIR] AGENT [ARGS...]")
		}
		request.Agent = flags.Arg(0)
		request.CellID = *cellID
		request.AgentsDir = os.Getenv("HURDBOX_AGENTS_DIR")
		request.Env = cellEnvironment()
		request.Args = flags.Args()[1:]
		request.Backend = state.Backend(*backend)
		request.Policy = *policy
		request.PolicyFile = *policyFile
		request.Workspace = *workspace
		if request.Workspace == "" {
			request.Workspace, _ = os.Getwd()
		}
		request.TTY = term.IsTerminal(int(os.Stdin.Fd()))
		if request.TTY {
			request.Cols, request.Rows, _ = term.GetSize(int(os.Stdin.Fd()))
		}
		run, err := c.StartRun(request)
		if err != nil {
			var apiErr *client.APIError
			if errors.As(err, &apiErr) && apiErr.Code == "policy_required" {
				preset, promptErr := promptWorkspacePolicy(request.Workspace)
				if promptErr != nil {
					return promptErr
				}
				if err := saveWorkspacePreset(c, request.Workspace, preset); err != nil {
					return err
				}
				request.Policy = preset
				run, err = c.StartRun(request)
			}
			if err != nil {
				return err
			}
		}
		session, err := c.AttachRun(run.ID)
		if err != nil {
			return err
		}
		defer session.Close()
		return client.AttachTerminal(session, request.TTY)
	default:
		return usageError("unknown agent command")
	}
}

func saveWorkspacePreset(c *client.Client, workspace, preset string) error {
	cfg, revision, err := c.Config()
	if err != nil {
		return err
	}
	workspace = config.CanonicalPath(workspace)
	if cfg.Workspaces == nil {
		cfg.Workspaces = map[string]config.Workspace{}
	}
	cfg.Workspaces[workspace] = config.Workspace{Preset: preset}
	_, err = c.SaveConfig(cfg, revision)
	return err
}

func runSandbox(args []string) error {
	if len(args) == 0 {
		return usageError("usage: hurdbox sandbox up|down|run|enter|status|list")
	}
	c := client.New(scratchDir(), configDir(), version)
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
	case "up":
		return runSandboxUp(c, args[1:])
	case "down":
		if len(args) != 2 {
			return usageError("usage: hurdbox sandbox down NAME")
		}
		if err := c.Down(args[1]); err != nil {
			return err
		}
		fmt.Printf("sandbox: down (%s)\n", args[1])
		return nil
	case "run":
		return runSandboxExec(c, args[1:], false)
	case "enter":
		return runSandboxExec(c, args[1:], true)
	default:
		return usageError("unknown sandbox command")
	}
}

func runSandboxExec(c *client.Client, args []string, enter bool) error {
	request := api.ExecRequest{TTY: enter || term.IsTerminal(int(os.Stdin.Fd()))}
	if enter {
		if len(args) != 1 {
			return usageError("usage: hurdbox sandbox enter NAME")
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return fmt.Errorf("sandbox enter requires a TTY")
		}
	} else {
		if len(args) == 0 {
			return usageError("usage: hurdbox sandbox run NAME CMD [ARGS...]")
		}
	}
	cellName := args[0]
	args = args[1:]
	if !enter {
		if len(args) == 0 {
			return usageError("usage: hurdbox sandbox run NAME CMD [ARGS...]")
		}
		if len(args) == 1 {
			request.Command = args[0]
		} else {
			request.Command = lifecycle.ShellJoin(args)
		}
	}
	if request.TTY {
		cols, rows, err := term.GetSize(int(os.Stdin.Fd()))
		if err == nil {
			request.Cols, request.Rows = cols, rows
		}
	}
	cell, err := c.Cell(cellName)
	if err != nil {
		return err
	}
	request.Workdir = cell.Mountpoint
	session, err := c.Exec(cellName, request)
	if err != nil {
		return err
	}
	defer session.Close()
	return client.AttachTerminal(session, request.TTY)
}

func runSandboxUp(c *client.Client, args []string) error {
	var request api.CreateCellRequest
	var positionals []string
	jsonOutput := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() (string, error) {
			i++
			if i >= len(args) {
				return "", usageError("missing value for " + arg)
			}
			return args[i], nil
		}
		var err error
		switch arg {
		case "--json":
			jsonOutput = true
		case "--backend":
			value, e := next()
			err = e
			request.Backend = state.Backend(value)
		case "--agent":
			request.Agent, err = next()
		case "--policy":
			request.Policy, err = next()
		case "--policy-file":
			request.PolicyFile, err = next()
		case "--mask-file":
			var path string
			path, err = next()
			if err == nil {
				request.Resources.Masks, err = readMasks(path)
			}
		case "--cpu", "--ram", "--aux-disk-gb":
			var value string
			value, err = next()
			if err != nil {
				break
			}
			number, parseErr := strconv.Atoi(value)
			if parseErr != nil {
				return usageError("invalid integer for " + arg)
			}
			switch arg {
			case "--cpu":
				request.Resources.CPUNum = number
			case "--ram":
				request.Resources.RAMMB = number
			case "--aux-disk-gb":
				request.Resources.AuxDiskGB = number
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return usageError("unknown sandbox up flag " + arg)
			}
			positionals = append(positionals, arg)
		}
		if err != nil {
			return err
		}
	}
	if len(positionals) < 1 || len(positionals) > 3 {
		return usageError("usage: hurdbox sandbox up NAME [DIR [MOUNTPOINT]] [flags]")
	}
	request.Name = positionals[0]
	request.Env = cellEnvironment()
	request.AgentsDir = os.Getenv("HURDBOX_AGENTS_DIR")
	request.Kind = state.KindManual
	if len(positionals) > 1 {
		request.Workspace = positionals[1]
	} else {
		request.Workspace, _ = os.Getwd()
	}
	if len(positionals) > 2 {
		request.Mountpoint = positionals[2]
	}
	cell, err := c.Up(request)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Code == "policy_required" {
			preset, promptErr := promptWorkspacePolicy(request.Workspace)
			if promptErr != nil {
				return promptErr
			}
			cfg, revision, configErr := c.Config()
			if configErr != nil {
				return configErr
			}
			workspace := config.CanonicalPath(request.Workspace)
			if cfg.Workspaces == nil {
				cfg.Workspaces = map[string]config.Workspace{}
			}
			cfg.Workspaces[workspace] = config.Workspace{Preset: preset}
			if _, configErr = c.SaveConfig(cfg, revision); configErr != nil {
				return configErr
			}
			request.Policy = preset
			cell, err = c.Up(request)
		}
		if err != nil {
			return err
		}
	}
	if jsonOutput {
		return writeJSON(cell)
	}
	fmt.Printf("sandbox: up (%s, %s -> %s)\n", cell.Name, cell.Workspace, cell.Mountpoint)
	return nil
}

func readMasks(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var masks []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !filepath.IsAbs(line) {
			return nil, fmt.Errorf("mask path must be absolute: %s", line)
		}
		masks = append(masks, line)
	}
	return masks, nil
}

func promptWorkspacePolicy(workspace string) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("new workspace %s requires --policy allow-all|default-allowlist|deny-all (or HURDBOX_PROXY_POLICY) in non-interactive use", workspace)
	}
	fmt.Fprintf(os.Stderr, "hurdbox: new workspace: %s\n", workspace)
	fmt.Fprintln(os.Stderr, "hurdbox: select a network security posture:")
	fmt.Fprintln(os.Stderr, "  1) allow-all          all outbound traffic allowed")
	fmt.Fprintln(os.Stderr, "  2) default-allowlist  default deny, common AI provider endpoints allowed")
	fmt.Fprintln(os.Stderr, "  3) deny-all           all outbound traffic denied unless explicitly allowed")
	reader := bufio.NewReader(os.Stdin)
	for range 3 {
		fmt.Fprint(os.Stderr, "hurdbox: choice [2]: ")
		choice, err := reader.ReadString('\n')
		if err != nil {
			return "", fmt.Errorf("could not read policy choice; use --policy")
		}
		switch strings.TrimSpace(choice) {
		case "", "2", "default-allowlist":
			return "default-allowlist", nil
		case "1", "allow-all":
			return "allow-all", nil
		case "3", "deny-all":
			return "deny-all", nil
		default:
			fmt.Fprintln(os.Stderr, "hurdbox: invalid choice")
		}
	}
	return "", fmt.Errorf("too many invalid policy choices")
}

func runTUI() error {
	c := client.New(scratchDir(), configDir(), version)
	if err := c.Ensure(); err != nil {
		return err
	}
	program := tea.NewProgram(tui.NewModel(c), tea.WithAltScreen())
	_, err := program.Run()
	return err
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

func runVMHelper(args []string) error {
	flags := flag.NewFlagSet("_vm-helper", flag.ContinueOnError)
	port := flags.Int("ssh-port", 0, "VM SSH port")
	key := flags.String("key", "", "VM SSH private key")
	if err := flags.Parse(args); err != nil {
		return err
	}
	args = flags.Args()
	if *port <= 0 || *key == "" || len(args) < 1 {
		return usageError("usage: hurdbox _vm-helper --ssh-port N --key PATH put|get|run|putdir ...")
	}
	sshArgs := []string{"-i", *key, "-p", strconv.Itoa(*port), "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR"}
	run := func(name string, commandArgs ...string) error {
		command := exec.Command(name, commandArgs...)
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
		return command.Run()
	}
	switch args[0] {
	case "put", "get":
		if len(args) != 3 {
			return usageError("usage: _vm-helper put LOCAL REMOTE | get REMOTE LOCAL")
		}
		scpArgs := []string{"-q", "-i", *key, "-P", strconv.Itoa(*port), "-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "IdentitiesOnly=yes"}
		if args[0] == "put" {
			scpArgs = append(scpArgs, args[1], "root@127.0.0.1:"+args[2])
		} else {
			scpArgs = append(scpArgs, "root@127.0.0.1:"+args[1], args[2])
		}
		return run("scp", scpArgs...)
	case "run":
		if len(args) < 2 {
			return usageError("usage: _vm-helper run CMD [ARGS...]")
		}
		command := args[1]
		if len(args) > 2 {
			command = lifecycle.ShellJoin(args[1:])
		}
		return run("ssh", append(sshArgs, "root@127.0.0.1", command)...)
	case "putdir":
		if len(args) != 3 {
			return usageError("usage: _vm-helper putdir LOCAL_DIR REMOTE_DIR")
		}
		tar := exec.Command("tar", "-C", args[1], "-cf", "-", ".")
		ssh := exec.Command("ssh", append(sshArgs, "root@127.0.0.1", "mkdir -p "+lifecycle.ShellJoin([]string{args[2]})+" && tar -C "+lifecycle.ShellJoin([]string{args[2]})+" -xf -")...)
		pipe, err := ssh.StdinPipe()
		if err != nil {
			return err
		}
		tar.Stdout = pipe
		tar.Stderr = os.Stderr
		ssh.Stdout = os.Stdout
		ssh.Stderr = os.Stderr
		if err := tar.Start(); err != nil {
			return err
		}
		if err := ssh.Start(); err != nil {
			return err
		}
		tarErr := tar.Wait()
		pipe.Close()
		sshErr := ssh.Wait()
		if tarErr != nil {
			return tarErr
		}
		return sshErr
	default:
		return usageError("unknown _vm-helper action")
	}
}

func runProxy(args []string) error {
	flags := flag.NewFlagSet("_proxy", flag.ContinueOnError)
	options := proxy.CommandOptions{}
	flags.StringVar(&options.Listen, "listen", "127.0.0.1:0", "loopback listen address")
	flags.StringVar(&options.ReadyFile, "ready-file", "", "write actual listen address here")
	flags.StringVar(&options.ConfigDir, "config-dir", configDir(), "hurdbox config directory")
	flags.StringVar(&options.Workspace, "workspace", "", "canonical cell workspace")
	flags.StringVar(&options.Preset, "policy", os.Getenv("HURDBOX_PROXY_POLICY"), "workspace preset override")
	flags.StringVar(&options.PolicyFile, "policy-file", os.Getenv("HURDBOX_PROXY_POLICY_FILE"), "per-cell policy override")
	flags.StringVar(&options.UpstreamScheme, "upstream-scheme", os.Getenv("HURDBOX_PROXY_UPSTREAM_SCHEME"), "http or https")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError("usage: hurdbox _proxy --workspace PATH [--listen HOST:PORT] [--ready-file PATH]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return proxy.Serve(ctx, options)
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

func cellEnvironment() map[string]string {
	overrides := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "HURDBOX_PROXY_") || strings.HasPrefix(name, "HURDBOX_PODMAN_") ||
			name == "HURDBOX_CELL" || name == "CPU_NUM" || name == "RAM_MB" || name == "BASE_IMG" ||
			name == "HURDBOX_GVISOR_REF" || name == "HURDBOX_AGENT_IMAGE" || name == "GOCACHE" || name == "GO_EXPORT" {
			overrides[name] = value
		}
	}
	return overrides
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

The Go binary provides the CLI, daemon, credential proxy, and Bubble Tea TUI.`)
}
