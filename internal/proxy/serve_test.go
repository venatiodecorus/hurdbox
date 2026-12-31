package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/config"
)

func TestStandaloneProxyHotReload(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"Authorization":%q,"secret":%q}`, r.Header.Get("Authorization"), testSecret)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	workspace := t.TempDir()
	store, err := config.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := store.Get()
	cfg.Defaults.ProxyUpstreamScheme = "http"
	cfg.Workspaces[workspace] = config.Workspace{Preset: "deny-all"}
	cfg.Policy.Allow = []string{"127.0.0.1"}
	if _, err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, CommandOptions{Listen: "127.0.0.1:0", ReadyFile: ready, ConfigDir: dir, Workspace: workspace})
	}()
	var address string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(ready)
		if err == nil {
			address = strings.TrimSpace(string(data))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if address == "" {
		t.Fatal("proxy did not write ready file")
	}
	authority := strings.TrimPrefix(upstream.URL, "http://")
	proxyURL := "http://" + address + "/" + authority + "/echo"
	response, err := http.Get(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || !strings.Contains(string(body), `"Authorization":""`) {
		t.Fatalf("initial response = %d %s", response.StatusCode, body)
	}

	// A separate writer updates the files; the standalone proxy must reload them.
	writer, err := config.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.SetSecret("127.0.0.1", testSecret); err != nil {
		t.Fatal(err)
	}
	response, err = http.Get(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if !strings.Contains(string(body), `"Authorization":"Bearer [REDACTED]"`) || strings.Contains(string(body), testSecret) {
		t.Fatalf("hot-reloaded secret response = %s", body)
	}
	cfg, _ = writer.Get()
	cfg.Policy.Deny = []string{"127.0.0.1"}
	if _, err := writer.Save(cfg); err != nil {
		t.Fatal(err)
	}
	response, err = http.Get(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("hot-reloaded policy status = %d", response.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("standalone proxy did not stop")
	}
}
