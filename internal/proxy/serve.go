package proxy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/atomicfile"
	"github.com/venatiodecorus/hurdbox/internal/config"
)

type CommandOptions struct {
	Listen         string
	ReadyFile      string
	ConfigDir      string
	Workspace      string
	Preset         string
	PolicyFile     string
	UpstreamScheme string
}

// Serve runs one standalone per-cell proxy until ctx is canceled.
func Serve(ctx context.Context, options CommandOptions) error {
	if options.Listen == "" {
		options.Listen = "127.0.0.1:0"
	}
	if options.Workspace == "" {
		return fmt.Errorf("proxy workspace is required")
	}
	store, err := config.NewStore(options.ConfigDir)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", options.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	if tcp, ok := listener.Addr().(*net.TCPAddr); !ok || !tcp.IP.IsLoopback() {
		return fmt.Errorf("credential proxy must listen on loopback, got %s", listener.Addr())
	}
	cfg, _ := store.Get()
	scheme := options.UpstreamScheme
	if scheme == "" {
		scheme = cfg.Defaults.ProxyUpstreamScheme
	}
	logger := log.New(os.Stdout, "", 0)
	resolve := func() (config.ResolvedPolicy, error) {
		if err := store.Reload(); err != nil {
			return config.ResolvedPolicy{}, err
		}
		current, _ := store.Get()
		return config.Resolve(current, options.Workspace, options.Preset, options.PolicyFile)
	}
	handler := New(Options{
		Allowed: func(host string) bool {
			policy, err := resolve()
			if err != nil {
				logger.Printf("policy reload failed: %v", err)
				return false
			}
			return policy.Allowed(host)
		},
		SecretFor: func(host string) (string, bool) {
			if err := store.Reload(); err != nil {
				logger.Printf("secret reload failed: %v", err)
			}
			return store.Secret(host)
		},
		UpstreamScheme: scheme,
		Logger:         logger,
	})
	if options.ReadyFile != "" {
		if err := atomicfile.Write(options.ReadyFile, []byte(listener.Addr().String()+"\n"), 0o600); err != nil {
			return err
		}
	}
	logger.Printf("credproxy: listening on %s (config=%s)", listener.Addr(), options.ConfigDir)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdownContext)
	}
}
