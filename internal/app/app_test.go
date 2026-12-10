package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
)

func TestRunLifecycle(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if err := paths.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	manager, _, err := config.NewManager(paths.ConfigDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	port := freePort(t)
	cfg := manager.Get()
	cfg.ListenPort = port
	cfg.Mappings = []config.Mapping{{ID: 1, OneKey: "dev"}}
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("Set: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Home: home, LogLevel: "error", Console: false})
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("gateway never became healthy")
		}
		time.Sleep(40 * time.Millisecond)
	}

	// A second instance must be rejected by the file lock.
	if err := Run(context.Background(), Options{Home: home, LogLevel: "error", Console: false}); err == nil {
		t.Fatalf("second instance was not rejected")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Run did not stop")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}
