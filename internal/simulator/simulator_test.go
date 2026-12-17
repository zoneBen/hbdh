package simulator

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedRequest struct {
	path string
	body map[string]any
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRunOnceSendsCompleteRound(t *testing.T) {
	var (
		mu       sync.Mutex
		captured []capturedRequest
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode %s: %v", r.URL.Path, err)
		}
		mu.Lock()
		captured = append(captured, capturedRequest{path: r.URL.Path, body: body})
		mu.Unlock()
		_, _ = w.Write([]byte(`{"success":true,"msg":"ok"}`))
	}))
	defer server.Close()

	err := RunOnce(context.Background(), Config{
		BaseURL: server.URL, OneKey: "dev", Cabinets: 3,
		BaseTemp: 21, BaseHum: 20, Jitter: 0.5, OutTemp: 127,
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 8 {
		t.Fatalf("requests=%d want 8", len(captured))
	}
	counts := map[string]int{}
	cabNums := map[float64]bool{}
	fsweNums := map[float64]bool{}
	profileSeen := false
	for _, request := range captured {
		counts[request.path]++
		if request.path == "/registChest" {
			if request.body["onekey"] != "dev" || request.body["cabcount"].(float64) != 3 {
				t.Fatalf("bad inventory: %+v", request.body)
			}
		}
		if request.path == "/uploadInfo" {
			if profile, ok := request.body["profile"].(map[string]any); ok {
				profileSeen = true
				if profile["onekey"] != "dev" {
					t.Fatalf("bad profile: %+v", profile)
				}
			}
			if cabs, ok := request.body["cab"].([]any); ok {
				cab := cabs[0].(map[string]any)
				cabNums[cab["num"].(float64)] = true
				if _, ok := cab["temp1"].(string); !ok {
					t.Fatalf("temp1 should be a string: %+v", cab)
				}
			}
			if fswe, ok := request.body["fswe"].([]any); ok {
				item := fswe[0].(map[string]any)
				fsweNums[item["num"].(float64)] = true
				if item["type"].(float64) != 2 {
					t.Fatalf("fswe type=%v", item["type"])
				}
			}
		}
	}
	if counts["/registChest"] != 1 || counts["/uploadInfo"] != 7 {
		t.Fatalf("path counts=%v", counts)
	}
	if !profileSeen || len(cabNums) != 3 || len(fsweNums) != 3 {
		t.Fatalf("profile=%v cabs=%v fswe=%v", profileSeen, cabNums, fsweNums)
	}
}

func TestRunOnceRejectsBusinessFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"msg":"设备编号未激活"}`))
	}))
	defer server.Close()
	err := RunOnce(context.Background(), Config{
		BaseURL: server.URL, Cabinets: 1, Logger: discardLogger(),
	})
	if err == nil || !strings.Contains(err.Error(), "设备编号未激活") {
		t.Fatalf("expected business failure, got %v", err)
	}
}

func TestRunOncePropagatesHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	err := RunOnce(context.Background(), Config{
		BaseURL: server.URL, Cabinets: 1, Logger: discardLogger(),
	})
	if err == nil {
		t.Fatalf("expected an error for HTTP 500")
	}
}

func TestNormalizeAndValidation(t *testing.T) {
	runner, err := newRunner(Config{BaseURL: "127.0.0.1:8600"})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	if runner.cfg.BaseURL != "http://127.0.0.1:8600" {
		t.Fatalf("base URL not normalized: %q", runner.cfg.BaseURL)
	}
	if runner.cfg.Cabinets != DefaultCabinets || runner.cfg.Interval != DefaultInterval {
		t.Fatalf("defaults not applied: %+v", runner.cfg)
	}

	bad := []Config{
		{BaseURL: "ftp://example.com"},
		{Cabinets: 100},
		{Interval: 10 * time.Millisecond},
		{Jitter: -1},
	}
	for i, cfg := range bad {
		if _, err := newRunner(cfg); err == nil {
			t.Fatalf("config %d was accepted: %+v", i, cfg)
		}
	}
}

func TestRunStopsOnContextCancel(t *testing.T) {
	first := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(first) })
		_, _ = w.Write([]byte(`{"success":true,"msg":"ok"}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			BaseURL: server.URL, Cabinets: 1, Interval: 200 * time.Millisecond,
			BaseTemp: 21, BaseHum: 20, Jitter: 0.5, OutTemp: 127,
			Logger: discardLogger(),
		})
	}()
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatalf("simulator never contacted the server")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not stop")
	}
}
