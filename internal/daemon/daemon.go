// Package daemon runs the per-scratch hurdbox host daemon.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/atomicfile"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/events"
	"github.com/venatiodecorus/hurdbox/internal/lifecycle"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Options struct {
	Scratch     string
	ConfigDir   string
	Version     string
	Environment lifecycle.Environment
}

type Daemon struct {
	options   Options
	config    *config.Store
	cells     *state.Store
	events    *events.Ring
	started   time.Time
	cancel    context.CancelFunc
	ports     *state.PortAllocator
	lifecycle *lifecycle.Manager
	runCtx    context.Context
	runs      map[string]*agentRun
	mu        sync.Mutex
}

func Run(ctx context.Context, options Options) error {
	if options.Version == "" {
		options.Version = "dev"
	}
	options.Scratch = config.CanonicalPath(options.Scratch)
	options.ConfigDir = config.CanonicalPath(options.ConfigDir)
	if len(filepath.Join(options.Scratch, "daemon.sock")) >= 100 {
		return fmt.Errorf("SCRATCH path is too long for a Unix socket: %s", options.Scratch)
	}
	for _, dir := range []string{options.Scratch, options.ConfigDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	lock, err := os.OpenFile(filepath.Join(options.Scratch, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another daemon is running for %s", options.Scratch)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	configStore, err := config.NewStore(options.ConfigDir)
	if err != nil {
		return err
	}
	cellStore, err := state.NewStore(filepath.Join(options.Scratch, "state"))
	if err != nil {
		return err
	}
	runContext, cancel := context.WithCancel(ctx)
	defer cancel()
	d := &Daemon{options: options, config: configStore, cells: cellStore, events: events.NewRing(4096), started: time.Now().UTC(), cancel: cancel, ports: state.NewPortAllocator(), runCtx: runContext, runs: map[string]*agentRun{}}
	environment := options.Environment
	if environment.Binary == "" {
		environment, err = lifecycle.DefaultEnvironment()
		if err != nil {
			return err
		}
	}
	d.options.Environment = environment
	d.lifecycle = lifecycle.NewManager(options.Scratch, configStore, cellStore, d.events, d.ports, environment)
	defer d.lifecycle.Shutdown()
	if err := d.lifecycle.Reconcile(runContext); err != nil {
		return fmt.Errorf("reconcile cells: %w", err)
	}
	for _, cell := range cellStore.List() {
		if cell.VM.SSHPort != 0 {
			_ = d.ports.Restore(cell.ID, cell.VM.SSHPort)
		}
		if cell.NineP.HostPort != 0 {
			_ = d.ports.Restore(cell.ID, cell.NineP.HostPort)
		}
	}
	if legacy := cellStore.LegacyCells(); len(legacy) > 0 {
		d.events.Publish("daemon.warning", "", map[string]any{"message": "legacy Bash cells are not adopted", "cells": legacy})
	}
	d.events.Publish("daemon.started", "", map[string]any{"pid": os.Getpid(), "version": options.Version})
	go d.lifecycle.RunHealth(runContext)

	socket := filepath.Join(options.Scratch, "daemon.sock")
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return fmt.Errorf("listen on daemon socket: %w", err)
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0o600); err != nil {
		return err
	}
	defer os.Remove(socket)
	if err := atomicfile.Write(filepath.Join(options.Scratch, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(options.Scratch, "daemon.pid"))

	server := &http.Server{Handler: d.routes(), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return runContext }}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(&sameUserListener{Listener: listener, uid: os.Geteuid()}) }()
	log.Printf("hurdbox daemon listening on %s", socket)
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-runContext.Done():
		shutdownContext, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		return server.Shutdown(shutdownContext)
	}
}

func (d *Daemon) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", d.status)
	mux.HandleFunc("/v1/events", d.eventStream)
	mux.HandleFunc("/v1/cells", d.cellsCollection)
	mux.HandleFunc("/v1/cells/", d.cellItem)
	mux.HandleFunc("/v1/config", d.configEndpoint)
	mux.HandleFunc("/v1/secrets", d.secretsCollection)
	mux.HandleFunc("/v1/secrets/", d.secretItem)
	mux.HandleFunc("/v1/daemon/stop", d.stop)
	mux.HandleFunc("/v1/agents", d.agentsEndpoint)
	mux.HandleFunc("/v1/runs", d.runsCollection)
	mux.HandleFunc("/v1/runs/", d.runItem)
	return mux
}

func (d *Daemon) status(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	d.json(w, http.StatusOK, api.Status{
		APIVersion: api.Version, Version: d.options.Version, PID: os.Getpid(),
		Scratch: d.options.Scratch, ConfigDir: d.options.ConfigDir, StartedAt: d.started,
		CellCount: len(d.cells.List()), LegacyCells: d.cells.LegacyCells(),
	})
}

func (d *Daemon) cellsCollection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		d.json(w, http.StatusOK, api.CellsResponse{Cells: d.cells.List()})
	case http.MethodPost:
		var request api.CreateCellRequest
		if err := decodeJSON(r, &request); err != nil {
			d.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if err := d.enrichCellAgent(&request); err != nil {
			d.error(w, http.StatusBadRequest, "invalid_agent", err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(d.runCtx, 15*time.Minute)
		defer cancel()
		cell, err := d.lifecycle.Up(ctx, request)
		if err != nil {
			var policyRequired *lifecycle.PolicyRequiredError
			if errors.As(err, &policyRequired) {
				d.error(w, http.StatusConflict, "policy_required", err.Error())
				return
			}
			d.error(w, http.StatusInternalServerError, "up_failed", err.Error())
			return
		}
		d.json(w, http.StatusCreated, cell)
	default:
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST required")
	}
}

func (d *Daemon) cellItem(w http.ResponseWriter, r *http.Request) {
	remainder := r.URL.Path[len("/v1/cells/"):]
	id, action, _ := strings.Cut(remainder, "/")
	if action == "exec" {
		d.execCell(w, r, id)
		return
	}
	if action == "logs" {
		d.cellLogs(w, r, id)
		return
	}
	if action != "" {
		d.error(w, http.StatusNotFound, "not_found", "unknown cell endpoint")
		return
	}
	switch r.Method {
	case http.MethodGet:
		cell, ok := d.cells.Get(id)
		if !ok {
			d.error(w, http.StatusNotFound, "not_found", "cell not found: "+id)
			return
		}
		d.json(w, http.StatusOK, cell)
	case http.MethodDelete:
		ctx, cancel := context.WithTimeout(d.runCtx, 3*time.Minute)
		defer cancel()
		if err := d.lifecycle.Down(ctx, id); err != nil {
			d.error(w, http.StatusInternalServerError, "down_failed", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or DELETE required")
	}
}

func (d *Daemon) configEndpoint(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, revision := d.config.Get()
		d.json(w, http.StatusOK, api.ConfigResponse{Config: cfg, Revision: revision})
	case http.MethodPut:
		var update api.ConfigUpdate
		if err := decodeJSON(r, &update); err != nil {
			d.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		_, current := d.config.Get()
		if update.Revision != current {
			d.error(w, http.StatusConflict, "revision_conflict", fmt.Sprintf("config revision changed: have %d, want %d", current, update.Revision))
			return
		}
		revision, err := d.config.Save(update.Config)
		if err != nil {
			d.error(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
		d.events.Publish("config.changed", "", map[string]any{"revision": revision})
		d.json(w, http.StatusOK, api.ConfigResponse{Config: update.Config.Normalized(), Revision: revision})
	default:
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or PUT required")
	}
}

func (d *Daemon) secretsCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	d.json(w, http.StatusOK, api.SecretHosts{Hosts: d.config.SecretHosts()})
}

func (d *Daemon) secretItem(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Path[len("/v1/secrets/"):]
	switch r.Method {
	case http.MethodPut:
		var value api.SecretValue
		if err := decodeJSON(r, &value); err != nil {
			d.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if err := d.config.SetSecret(host, value.Value); err != nil {
			d.error(w, http.StatusBadRequest, "invalid_secret", err.Error())
			return
		}
		d.events.Publish("config.changed", "", map[string]any{"secret_host": host, "action": "set"})
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if err := d.config.DeleteSecret(host); err != nil {
			d.error(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		d.events.Publish("config.changed", "", map[string]any{"secret_host": host, "action": "delete"})
		w.WriteHeader(http.StatusNoContent)
	default:
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "PUT or DELETE required")
	}
}

func (d *Daemon) stop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
		return
	}
	var request api.StopRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &request); err != nil {
			d.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if cells := d.cells.List(); len(cells) > 0 && !request.Force {
		d.error(w, http.StatusConflict, "cells_active", fmt.Sprintf("%d cells still exist; down them first or use --force", len(cells)))
		return
	}
	d.json(w, http.StatusAccepted, map[string]string{"status": "stopping"})
	d.events.Publish("daemon.stopping", "", map[string]any{"force": request.Force})
	go func() {
		time.Sleep(25 * time.Millisecond)
		d.cancel()
	}()
}

func (d *Daemon) eventStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		d.error(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		d.error(w, http.StatusInternalServerError, "stream_unsupported", "streaming unsupported")
		return
	}
	last, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		last, _ = strconv.ParseUint(value, 10, 64)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		batch, missed, changed := d.events.After(last)
		if missed {
			if !writeSSE(w, "resync", "", []byte(`{"message":"event replay gap; refresh state"}`)) {
				return
			}
		}
		for _, event := range batch {
			data, _ := json.Marshal(event)
			if !writeSSE(w, event.Type, strconv.FormatUint(event.ID, 10), data) {
				return
			}
			last = event.ID
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}

func writeSSE(w io.Writer, eventType, id string, data []byte) bool {
	if id != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", id); err != nil {
			return false
		}
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, data); err != nil {
		return false
	}
	return true
}

func (d *Daemon) json(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (d *Daemon) error(w http.ResponseWriter, status int, code, message string) {
	d.json(w, status, api.ErrorResponse{Error: api.Error{Code: code, Message: message}})
}

func decodeJSON(r *http.Request, output any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("invalid JSON request: %w", err)
	}
	return nil
}

type sameUserListener struct {
	net.Listener
	uid int
}

func (l *sameUserListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			conn.Close()
			continue
		}
		raw, err := unixConn.SyscallConn()
		if err != nil {
			conn.Close()
			continue
		}
		var credential *syscall.Ucred
		var credentialErr error
		if err := raw.Control(func(fd uintptr) {
			credential, credentialErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		}); err != nil {
			conn.Close()
			continue
		}
		if credentialErr != nil || credential == nil || int(credential.Uid) != l.uid {
			conn.Close()
			continue
		}
		return conn, nil
	}
}
