package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/venatiodecorus/hurdbox/internal/agent"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
	"github.com/venatiodecorus/hurdbox/internal/lifecycle"
	"github.com/venatiodecorus/hurdbox/internal/state"
	"github.com/venatiodecorus/hurdbox/internal/stream"
)

type agentRun struct {
	mu          sync.Mutex
	record      api.Run
	manifest    agent.Manifest
	request     api.RunRequest
	command     *exec.Cmd
	terminal    *os.File
	input       io.WriteCloser
	stdinClosed bool
	log         *os.File
	history     []stream.Frame
	historyBase int
	historySize int
	changed     chan struct{}
	attached    bool
	started     bool
	manager     *lifecycle.Manager
	ring        *events.Ring
	done        chan struct{}
	doneOnce    sync.Once
}

func (d *Daemon) agentsEndpoint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	d.json(w, http.StatusOK, map[string]any{"agents": agent.Sorted(d.agentManifests(r.URL.Query().Get("dir")))})
}

func (d *Daemon) agentManifests(overrides ...string) map[string]agent.Info {
	dirs := []string{filepath.Join(d.options.Environment.Root, "agents.d"), filepath.Join(d.options.ConfigDir, "agents")}
	custom := os.Getenv("HURDBOX_AGENTS_DIR")
	if len(overrides) > 0 && overrides[0] != "" {
		custom = overrides[0]
	}
	if custom != "" {
		dirs = append(dirs, custom)
	}
	return agent.LoadDirs(dirs...)
}

func (d *Daemon) runsCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		d.mu.Lock()
		runs := make([]api.Run, 0, len(d.runs))
		for _, run := range d.runs {
			runs = append(runs, run.snapshot())
		}
		d.mu.Unlock()
		sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.Before(runs[j].CreatedAt) })
		d.json(w, http.StatusOK, api.RunsResponse{Runs: runs})
	case http.MethodPost:
		var request api.RunRequest
		if err := decodeJSON(r, &request); err != nil {
			d.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		manifests := d.agentManifests(request.AgentsDir)
		info, ok := manifests[request.Agent]
		if !ok || info.Error != "" {
			d.error(w, http.StatusNotFound, "agent_not_found", "agent not found or invalid: "+request.Agent)
			return
		}
		workspace := config.CanonicalPath(request.Workspace)
		cfg, _ := d.config.Get()
		policy := request.Policy
		if policy == "" {
			policy = os.Getenv("HURDBOX_PROXY_POLICY")
		}
		if policy == "" && request.PolicyFile == "" {
			if _, ok := cfg.Workspaces[workspace]; !ok {
				d.error(w, http.StatusConflict, "policy_required", "select a network policy for new workspace "+workspace)
				return
			}
		}
		run := &agentRun{record: api.Run{ID: randomID(), CellID: "agent-" + request.Agent + "-" + randomID(), Agent: request.Agent,
			Args: append([]string(nil), request.Args...), State: "starting", CreatedAt: time.Now().UTC()},
			manifest: info.Manifest, request: request, manager: d.lifecycle, ring: d.events, changed: make(chan struct{}), done: make(chan struct{})}
		d.mu.Lock()
		if d.runs == nil {
			d.runs = map[string]*agentRun{}
		}
		d.runs[run.record.ID] = run
		if len(d.runs) > 100 {
			var oldest string
			for id, candidate := range d.runs {
				if candidate.record.EndedAt == nil {
					continue
				}
				if oldest == "" || candidate.record.CreatedAt.Before(d.runs[oldest].record.CreatedAt) {
					oldest = id
				}
			}
			delete(d.runs, oldest)
		}
		d.mu.Unlock()
		d.events.Publish("run.started", run.record.CellID, map[string]any{"run_id": run.record.ID, "agent": request.Agent})
		go d.startAgentRun(run)
		d.json(w, http.StatusAccepted, run.snapshot())
	default:
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST required")
	}
}

func (d *Daemon) runItem(w http.ResponseWriter, r *http.Request) {
	remainder := r.URL.Path[len("/v1/runs/"):]
	id, action, _ := strings.Cut(remainder, "/")
	d.mu.Lock()
	run := d.runs[id]
	d.mu.Unlock()
	if run == nil {
		d.error(w, http.StatusNotFound, "not_found", "run not found: "+id)
		return
	}
	switch action {
	case "":
		if r.Method != http.MethodGet {
			d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
			return
		}
		d.json(w, http.StatusOK, run.snapshot())
	case "attach":
		if r.Method != http.MethodPost {
			d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
			return
		}
		d.attachRun(w, r, run)
	default:
		d.error(w, http.StatusNotFound, "not_found", "unknown run endpoint")
	}
}

func (d *Daemon) startAgentRun(run *agentRun) {
	request := run.request
	backend := request.Backend
	if backend == "" {
		backend = state.Backend(lifecycle.RequestValue(request.Env, "HURDBOX_CELL"))
	}
	if backend == "" {
		cfg, _ := d.config.Get()
		backend = state.Backend(cfg.Defaults.Backend)
	}
	argv, err := run.manifest.CommandFor(backend)
	if err != nil {
		d.completeRunError(run, err)
		return
	}
	workspace := request.Workspace
	if workspace == "" {
		workspace, _ = os.Getwd()
	}
	mountpoint := request.Mountpoint
	if mountpoint == "" {
		mountpoint = workspace
	}
	resources := request.Resources
	resources.Masks = append(resources.Masks, run.manifest.Masks...)
	upCtx, cancel := context.WithTimeout(d.runCtx, 15*time.Minute)
	cell, err := d.lifecycle.Up(upCtx, api.CreateCellRequest{Name: run.record.CellID, Kind: state.KindAgent,
		Workspace: workspace, Mountpoint: mountpoint, Backend: backend, Policy: request.Policy,
		PolicyFile: request.PolicyFile, Resources: resources, Env: request.Env, StageScript: run.manifest.Stage})
	cancel()
	if err != nil {
		d.completeRunError(run, err)
		return
	}
	remote := "export OPENAI_API_KEY=dummy\n" +
		"export OPENAI_BASE_URL=\"$HURDBOX_PROXY_URL/api.openai.com/v1\"\n" +
		"export ANTHROPIC_API_KEY=dummy\n" +
		"export ANTHROPIC_BASE_URL=\"$HURDBOX_PROXY_URL/api.anthropic.com\"\n"
	if run.manifest.Prelude != "" {
		remote += run.manifest.Prelude + "\n"
	}
	remote += "exec " + lifecycle.ShellJoin(append(argv, request.Args...))
	command, _, err := d.lifecycle.PrepareExec(cell.ID, api.ExecRequest{Command: remote, TTY: request.TTY,
		Cols: request.Cols, Rows: request.Rows, Workdir: cell.Mountpoint, Env: run.manifest.Env})
	if err != nil {
		d.completeRunError(run, err)
		return
	}
	cols, rows := request.Cols, request.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	logPath := filepath.Join(d.options.Scratch, "state", "cells", cell.ID, "logs", "agent.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		d.completeRunError(run, err)
		return
	}
	run.mu.Lock()
	run.log = logFile
	run.mu.Unlock()
	var output sync.WaitGroup
	if request.TTY {
		terminal, startErr := pty.StartWithSize(command, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
		if startErr != nil {
			d.completeRunError(run, startErr)
			return
		}
		run.mu.Lock()
		run.terminal = terminal
		run.mu.Unlock()
		output.Add(1)
		go func() {
			defer output.Done()
			run.copyOutput(terminal, stream.Output, d.events)
		}()
	} else {
		stdin, pipeErr := command.StdinPipe()
		if pipeErr != nil {
			d.completeRunError(run, pipeErr)
			return
		}
		stdout, pipeErr := command.StdoutPipe()
		if pipeErr != nil {
			d.completeRunError(run, pipeErr)
			return
		}
		stderr, pipeErr := command.StderrPipe()
		if pipeErr != nil {
			d.completeRunError(run, pipeErr)
			return
		}
		command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if startErr := command.Start(); startErr != nil {
			d.completeRunError(run, startErr)
			return
		}
		run.setInput(stdin)
		output.Add(2)
		go func() {
			defer output.Done()
			run.copyOutput(stdout, stream.Output, d.events)
		}()
		go func() {
			defer output.Done()
			run.copyOutput(stderr, stream.Stderr, d.events)
		}()
	}
	run.mu.Lock()
	run.command = command
	run.started = true
	run.record.State = "running"
	run.mu.Unlock()
	d.lifecycle.ChangeRuns(cell.ID, 1)
	d.events.Publish("run.started", cell.ID, map[string]any{"run_id": run.record.ID, "state": "running"})
	if request.TTY {
		err = command.Wait()
		output.Wait()
	} else {
		err = waitWithDrain(command, &output)
	}
	code := 0
	if err != nil {
		code = 1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			code = exitError.ExitCode()
		}
	}
	d.completeRun(run, code, "")
}

func (r *agentRun) copyOutput(reader io.Reader, frameType byte, ring *events.Ring) {
	buffer := make([]byte, 32*1024)
	for {
		count, err := reader.Read(buffer)
		if count > 0 {
			chunk := append([]byte(nil), buffer[:count]...)
			r.appendOutput(frameType, chunk)
			ring.Publish("run.output", r.record.CellID, map[string]any{"run_id": r.record.ID, "output": string(chunk)})
		}
		if err != nil {
			return
		}
	}
}

func (r *agentRun) appendOutput(frameType byte, chunk []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log != nil {
		_, _ = r.log.Write(chunk)
	}
	r.history = append(r.history, stream.Frame{Type: frameType, Payload: append([]byte(nil), chunk...)})
	r.historySize += len(chunk)
	for r.historySize > 8<<20 && len(r.history) > 1 {
		r.historySize -= len(r.history[0].Payload)
		r.history[0].Payload = nil
		r.history = r.history[1:]
		r.historyBase++
	}
	close(r.changed)
	r.changed = make(chan struct{})
}

func (d *Daemon) completeRunError(run *agentRun, err error) {
	run.appendOutput(stream.Output, []byte("hurdbox: "+err.Error()+"\n"))
	d.completeRun(run, 1, err.Error())
}

func (d *Daemon) completeRun(run *agentRun, code int, message string) {
	if err := d.downRunCell(run.record.CellID); err != nil {
		if message != "" {
			message += "; "
		}
		message += "cell teardown failed: " + err.Error()
	}
	run.finish(code, message)
}

func (r *agentRun) finish(code int, message string) {
	r.doneOnce.Do(func() {
		r.mu.Lock()
		now := time.Now().UTC()
		r.record.State = "exited"
		if message != "" && code != 0 {
			r.record.State = "failed"
		}
		r.record.ExitCode = &code
		r.record.EndedAt = &now
		r.record.Error = message
		if r.terminal != nil {
			_ = r.terminal.Close()
		}
		if r.input != nil {
			_ = r.input.Close()
			r.input = nil
		}
		if r.log != nil {
			_ = r.log.Close()
			r.log = nil
		}
		started := r.started
		r.mu.Unlock()
		if started {
			r.manager.ChangeRuns(r.record.CellID, -1)
		}
		r.ring.Publish("run.exited", r.record.CellID, map[string]any{"run_id": r.record.ID, "state": r.record.State, "exit_code": code, "error": message})
		close(r.done)
	})
}

func (r *agentRun) snapshot() api.Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.record
}

func (r *agentRun) historySince(index int) ([]stream.Frame, int, <-chan struct{}, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gap := index < r.historyBase
	if gap {
		index = r.historyBase
	}
	if index > r.historyBase+len(r.history) {
		index = r.historyBase + len(r.history)
	}
	start := index - r.historyBase
	frames := append([]stream.Frame(nil), r.history[start:]...)
	return frames, r.historyBase + len(r.history), r.changed, r.record.EndedAt != nil, gap
}

func (r *agentRun) closeStdin() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stdinClosed = true
	if r.input != nil {
		_ = r.input.Close()
		r.input = nil
	}
}

func (r *agentRun) setInput(input io.WriteCloser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stdinClosed {
		_ = input.Close()
		return
	}
	r.input = input
}

func (d *Daemon) downRunCell(id string) error {
	if _, ok := d.cells.Get(id); !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return d.lifecycle.Down(ctx, id)
}
