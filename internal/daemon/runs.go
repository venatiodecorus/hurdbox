package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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
	log         *os.File
	subscribers map[int]chan stream.Frame
	nextSub     int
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
	d.json(w, http.StatusOK, map[string]any{"agents": agent.Sorted(d.agentManifests())})
}

func (d *Daemon) agentManifests() map[string]agent.Info {
	dirs := []string{filepath.Join(d.options.Environment.Root, "agents.d"), filepath.Join(d.options.ConfigDir, "agents")}
	if custom := os.Getenv("HURDBOX_AGENTS_DIR"); custom != "" {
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
		manifests := d.agentManifests()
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
			manifest: info.Manifest, request: request, subscribers: map[int]chan stream.Frame{}, manager: d.lifecycle, ring: d.events, done: make(chan struct{})}
		d.mu.Lock()
		if d.runs == nil {
			d.runs = map[string]*agentRun{}
		}
		d.runs[run.record.ID] = run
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
	defer d.downRunCell(run.record.CellID)
	request := run.request
	backend := request.Backend
	if backend == "" {
		backend = state.Backend(os.Getenv("HURDBOX_CELL"))
	}
	if backend == "" {
		cfg, _ := d.config.Get()
		backend = state.Backend(cfg.Defaults.Backend)
	}
	argv, err := run.manifest.CommandFor(backend)
	if err != nil {
		run.finishError(err)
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
		PolicyFile: request.PolicyFile, Resources: resources, StageScript: run.manifest.Stage})
	cancel()
	if err != nil {
		run.finishError(err)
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
	command, _, err := d.lifecycle.PrepareExec(cell.ID, api.ExecRequest{Command: remote, TTY: true,
		Cols: request.Cols, Rows: request.Rows, Workdir: cell.Mountpoint, Env: run.manifest.Env})
	if err != nil {
		run.finishError(err)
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
		run.finishError(err)
		return
	}
	run.mu.Lock()
	run.log = logFile
	run.mu.Unlock()
	terminal, err := pty.StartWithSize(command, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		run.finishError(err)
		return
	}
	run.mu.Lock()
	run.command = command
	run.terminal = terminal
	run.started = true
	run.record.State = "running"
	run.mu.Unlock()
	d.lifecycle.ChangeRuns(cell.ID, 1)
	d.events.Publish("run.started", cell.ID, map[string]any{"run_id": run.record.ID, "state": "running"})
	outputDone := make(chan struct{})
	go func() {
		run.copyOutput(terminal, d.events)
		close(outputDone)
	}()
	err = command.Wait()
	<-outputDone
	code := 0
	if err != nil {
		code = 1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			code = exitError.ExitCode()
		}
	}
	run.finish(code, "")
}

func (r *agentRun) copyOutput(terminal *os.File, ring *events.Ring) {
	buffer := make([]byte, 32*1024)
	for {
		count, err := terminal.Read(buffer)
		if count > 0 {
			chunk := append([]byte(nil), buffer[:count]...)
			r.appendOutput(chunk)
			ring.Publish("run.output", r.record.CellID, map[string]any{"run_id": r.record.ID, "output": string(chunk)})
		}
		if err != nil {
			return
		}
	}
}

func (r *agentRun) appendOutput(chunk []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log != nil {
		_, _ = r.log.Write(chunk)
	}
	for _, subscriber := range r.subscribers {
		select {
		case subscriber <- stream.Frame{Type: stream.Output, Payload: chunk}:
		default:
		}
	}
}

func (r *agentRun) finishError(err error) {
	r.appendOutput([]byte("hurdbox: " + err.Error() + "\n"))
	r.finish(1, err.Error())
}

func (r *agentRun) finish(code int, message string) {
	r.doneOnce.Do(func() {
		r.mu.Lock()
		now := time.Now().UTC()
		r.record.State = "exited"
		if message != "" {
			r.record.State = "failed"
		}
		r.record.ExitCode = &code
		r.record.EndedAt = &now
		r.record.Error = message
		if r.terminal != nil {
			_ = r.terminal.Close()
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

func (d *Daemon) downRunCell(id string) {
	if _, ok := d.cells.Get(id); !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := d.lifecycle.Down(ctx, id); err != nil {
			d.events.Publish("daemon.warning", id, map[string]any{"message": "agent cell teardown failed", "error": err.Error()})
		}
	}()
}
