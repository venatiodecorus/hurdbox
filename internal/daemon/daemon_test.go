package daemon_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/client"
	"github.com/venatiodecorus/hurdbox/internal/daemon"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

func startDaemon(t *testing.T, scratch, configDir string) (*client.Client, context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{Scratch: scratch, ConfigDir: configDir, Version: "test"})
	}()
	c := client.New(scratch, configDir)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := c.Status(); err == nil {
			t.Cleanup(cancel)
			return c, cancel, done
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatal("daemon did not start")
	return nil, nil, nil
}

func TestConfigSecretsEventsAndStop(t *testing.T) {
	scratch := t.TempDir()
	configDir := filepath.Join(t.TempDir(), "config")
	c, _, done := startDaemon(t, scratch, configDir)
	status, err := c.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.APIVersion != 1 || status.Version != "test" || status.CellCount != 0 {
		t.Fatalf("status = %+v", status)
	}
	cfg, revision, err := c.Config()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Policy.Allow = append(cfg.Policy.Allow, "api.example.com")
	newRevision, err := c.SaveConfig(cfg, revision)
	if err != nil {
		t.Fatal(err)
	}
	if newRevision <= revision {
		t.Fatalf("revision did not advance: %d -> %d", revision, newRevision)
	}
	if _, err := c.SaveConfig(cfg, revision); err == nil {
		t.Fatal("expected stale revision conflict")
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 409 {
			t.Fatalf("stale save error = %v", err)
		}
	}
	if err := c.SetSecret("api.example.com", "do-not-return-this"); err != nil {
		t.Fatal(err)
	}
	hosts, err := c.SecretHosts()
	if err != nil || len(hosts) != 1 || hosts[0] != "api.example.com" {
		t.Fatalf("secret hosts = %v, %v", hosts, err)
	}
	if err := c.DeleteSecret("api.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSecret("api.example.com"); err == nil {
		t.Fatal("expected missing secret error")
	}

	conn, err := net.Dial("unix", filepath.Join(scratch, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprint(conn, "GET /v1/events?since=0 HTTP/1.1\r\nHost: hurdbox\r\n\r\n")
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	scanner := bufio.NewScanner(conn)
	foundConfigEvent := false
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "event: config.changed") {
			foundConfigEvent = true
			break
		}
	}
	conn.Close()
	if !foundConfigEvent {
		t.Fatalf("config event not found: %v", scanner.Err())
	}
	if err := c.Stop(false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon stop timed out")
	}
	if _, err := c.Status(); err == nil {
		t.Fatal("daemon still answers after stop")
	}
}

func TestStopRefusesLiveCellsUnlessForced(t *testing.T) {
	scratch := t.TempDir()
	store, err := state.NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(state.Cell{Name: "demo", Kind: state.KindManual, Backend: state.BackendSubhurd, Workspace: t.TempDir(), Mountpoint: "/workspace"}); err != nil {
		t.Fatal(err)
	}
	c, _, done := startDaemon(t, scratch, filepath.Join(t.TempDir(), "config"))
	if err := c.Stop(false); err == nil {
		t.Fatal("expected live-cell stop refusal")
	}
	if err := c.Stop(true); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forced stop timed out")
	}
}

func TestCellLogListReadAndFollow(t *testing.T) {
	scratch := t.TempDir()
	store, err := state.NewStore(filepath.Join(scratch, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cell := state.Cell{ID: "demo", Name: "demo", Kind: state.KindManual, Backend: state.BackendSubhurd, Workspace: t.TempDir(), Mountpoint: "/workspace"}
	if err := store.Create(cell); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(scratch, "state", "cells", "demo", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "test.log")
	if err := os.WriteFile(logPath, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, done := startDaemon(t, scratch, filepath.Join(t.TempDir(), "config"))
	conn, err := net.Dial("unix", filepath.Join(scratch, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprint(conn, "GET /v1/cells/demo/logs?stream=test&follow=1 HTTP/1.1\r\nHost: hurdbox\r\n\r\n")
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	scanner := bufio.NewScanner(conn)
	readEvent := func() bool {
		for scanner.Scan() {
			if scanner.Text() == "event: log" {
				return scanner.Scan() && strings.Contains(scanner.Text(), `"line"`)
			}
		}
		return false
	}
	if !readEvent() {
		t.Fatalf("initial log event missing: %v", scanner.Err())
	}
	file, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("two\n")
	file.Close()
	if !readEvent() {
		t.Fatalf("appended log event missing: %v", scanner.Err())
	}
	conn.Close()
	if err := c.Stop(true); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forced stop timed out")
	}
}
