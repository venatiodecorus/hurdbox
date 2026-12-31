// Package client is the CLI/TUI client for a per-scratch hurdbox daemon.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/agent"
	"github.com/venatiodecorus/hurdbox/internal/api"
	"github.com/venatiodecorus/hurdbox/internal/config"
	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Client struct {
	Scratch      string
	ConfigDir    string
	BuildVersion string
	http         *http.Client
}

type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Message }

func New(scratch, configDir string, buildVersion ...string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(scratch, "daemon.sock"))
		},
	}
	client := &Client{Scratch: scratch, ConfigDir: configDir, http: &http.Client{Transport: transport}}
	if len(buildVersion) > 0 {
		client.BuildVersion = buildVersion[0]
	}
	return client
}

func (c *Client) Status() (api.Status, error) {
	var status api.Status
	err := c.do(http.MethodGet, "/v1/status", nil, &status)
	return status, err
}

func (c *Client) Cells() ([]state.Cell, error) {
	var response api.CellsResponse
	err := c.do(http.MethodGet, "/v1/cells", nil, &response)
	return response.Cells, err
}

func (c *Client) Cell(id string) (state.Cell, error) {
	var cell state.Cell
	err := c.do(http.MethodGet, "/v1/cells/"+url.PathEscape(id), nil, &cell)
	return cell, err
}

func (c *Client) Up(request api.CreateCellRequest) (state.Cell, error) {
	var cell state.Cell
	err := c.do(http.MethodPost, "/v1/cells", request, &cell)
	return cell, err
}

func (c *Client) Down(id string) error {
	return c.do(http.MethodDelete, "/v1/cells/"+url.PathEscape(id), nil, nil)
}

func (c *Client) Config() (config.Config, uint64, error) {
	var response api.ConfigResponse
	err := c.do(http.MethodGet, "/v1/config", nil, &response)
	return response.Config, response.Revision, err
}

func (c *Client) SaveConfig(cfg config.Config, revision uint64) (uint64, error) {
	var response api.ConfigResponse
	err := c.do(http.MethodPut, "/v1/config", api.ConfigUpdate{Config: cfg, Revision: revision}, &response)
	return response.Revision, err
}

func (c *Client) SecretHosts() ([]string, error) {
	var response api.SecretHosts
	err := c.do(http.MethodGet, "/v1/secrets", nil, &response)
	return response.Hosts, err
}

func (c *Client) SetSecret(host, value string) error {
	return c.do(http.MethodPut, "/v1/secrets/"+url.PathEscape(host), api.SecretValue{Value: value}, nil)
}

func (c *Client) DeleteSecret(host string) error {
	return c.do(http.MethodDelete, "/v1/secrets/"+url.PathEscape(host), nil, nil)
}

func (c *Client) Stop(force bool) error {
	return c.do(http.MethodPost, "/v1/daemon/stop", api.StopRequest{Force: force}, nil)
}

func (c *Client) Agents() ([]agent.Info, error) {
	return c.AgentsDir(os.Getenv("HURDBOX_AGENTS_DIR"))
}

func (c *Client) AgentsDir(dir string) ([]agent.Info, error) {
	var response struct {
		Agents []agent.Info `json:"agents"`
	}
	path := "/v1/agents"
	if dir != "" {
		path += "?dir=" + url.QueryEscape(dir)
	}
	err := c.do(http.MethodGet, path, nil, &response)
	return response.Agents, err
}

func (c *Client) Runs() ([]api.Run, error) {
	var response api.RunsResponse
	err := c.do(http.MethodGet, "/v1/runs", nil, &response)
	return response.Runs, err
}

func (c *Client) StartRun(request api.RunRequest) (api.Run, error) {
	var run api.Run
	err := c.do(http.MethodPost, "/v1/runs", request, &run)
	return run, err
}

// Ensure starts a detached daemon when necessary and validates its identity.
func (c *Client) Ensure() error {
	if status, err := c.Status(); err == nil {
		return c.validate(status)
	}
	if err := os.MkdirAll(c.Scratch, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.Scratch, "daemon.start.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock daemon startup: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if status, err := c.Status(); err == nil {
		return c.validate(status)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(c.Scratch, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer null.Close()
	command := exec.Command(executable, "_daemon")
	command.Env = replaceEnv(os.Environ(), "SCRATCH", c.Scratch)
	command.Env = replaceEnv(command.Env, "HURDBOX_CONFIG", c.ConfigDir)
	command.Stdin = null
	command.Stdout = logFile
	command.Stderr = logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	_ = command.Process.Release()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if status, err := c.Status(); err == nil {
			return c.validate(status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become ready; see %s", filepath.Join(c.Scratch, "daemon.log"))
}

func (c *Client) validate(status api.Status) error {
	if status.APIVersion != api.Version {
		return fmt.Errorf("daemon API version %d is incompatible with client version %d; run hurdbox daemon stop", status.APIVersion, api.Version)
	}
	if config.CanonicalPath(status.ConfigDir) != config.CanonicalPath(c.ConfigDir) {
		return fmt.Errorf("running daemon uses config %s, not %s; run hurdbox daemon stop before changing HURDBOX_CONFIG", status.ConfigDir, c.ConfigDir)
	}
	if c.BuildVersion != "" && status.Version != c.BuildVersion {
		return fmt.Errorf("running daemon build %q differs from client build %q; run hurdbox daemon stop, then retry", status.Version, c.BuildVersion)
	}
	return nil
}

func (c *Client) do(method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, "http://hurdbox"+path, body)
	if err != nil {
		return err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure api.ErrorResponse
		_ = json.NewDecoder(response.Body).Decode(&failure)
		if failure.Error.Message == "" {
			failure.Error.Message = response.Status
		}
		return &APIError{Status: response.StatusCode, Code: failure.Error.Code, Message: failure.Error.Message}
	}
	if output != nil {
		if err := json.NewDecoder(response.Body).Decode(output); err != nil {
			return fmt.Errorf("decode daemon response: %w", err)
		}
	}
	return nil
}

func replaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

// SocketAddress is used in diagnostics and tests.
func (c *Client) SocketAddress() string { return "unix://" + filepath.Join(c.Scratch, "daemon.sock") }
