package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
	"github.com/zoneBen/hbdh/internal/modbus"
)

type testStack struct {
	server   *Server
	config   *config.Manager
	engine   *gateway.Engine
	http     *httptest.Server
	client   *http.Client
	listener int
}

func newTestStack(t *testing.T, mappings []config.Mapping, listenPort int) *testStack {
	t.Helper()
	manager, _, err := config.NewManager(t.TempDir())
	if err != nil {
		t.Fatalf("config manager: %v", err)
	}
	cfg := manager.Get()
	cfg.ListenPort = listenPort
	cfg.Mappings = mappings
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("set config: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := gateway.New(cfg, nil, 5*time.Minute, logger, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	modbusManager := modbus.NewManager(ctx, engine.Registers, logger)

	server := New(Options{Config: manager, Engine: engine, Modbus: modbusManager, Logger: logger, Version: "test"})
	server.mu.Lock()
	server.port = listenPort
	server.mu.Unlock()

	httpServer := httptest.NewServer(server.handler)
	t.Cleanup(httpServer.Close)

	jar, _ := cookiejar.New(nil)
	return &testStack{
		server:   server,
		config:   manager,
		engine:   engine,
		http:     httpServer,
		client:   &http.Client{Jar: jar, Timeout: 5 * time.Second},
		listener: listenPort,
	}
}

func (s *testStack) request(t *testing.T, method, path string, body any, headers map[string]string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, s.http.URL+path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("request %s %s: %v", method, path, err)
	}
	return resp
}

func (s *testStack) login(t *testing.T) {
	t.Helper()
	resp := s.request(t, http.MethodPost, "/api/login",
		map[string]any{"username": "admin", "password": "dtct+123"},
		map[string]string{"X-HBDH-CSRF": "1"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status %d", resp.StatusCode)
	}
}

func readJSON(t *testing.T, resp *http.Response, dst any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}

func floatAt(regs []uint16, addr int) float32 {
	bits := uint32(regs[addr])<<16 | uint32(regs[addr+1])
	return math.Float32frombits(bits)
}

func TestIngestUploadFlow(t *testing.T) {
	stack := newTestStack(t, []config.Mapping{{ID: 1, OneKey: "26100206"}}, 8600)

	upload := map[string]any{
		"cab": []map[string]any{{
			"onekey": "26100206",
			"num":    2,
			"temp1":  "21.1",
			"temp2":  21.2,
			"hum":    "18",
			"door":   "10",
			"locks":  "00",
		}},
	}
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo", upload, nil), true, deviceMsgUploadOK)

	regs, ok := stack.engine.Registers(10102)
	if !ok {
		t.Fatalf("port 10102 not created")
	}
	if regs[0] != 1 {
		t.Fatalf("hum status=%d", regs[0])
	}
	if got := floatAt(regs, 100); math.Abs(float64(got-21.1)) > 0.01 {
		t.Fatalf("temp1=%v", got)
	}
	if got := floatAt(regs, 102); math.Abs(float64(got-21.2)) > 0.01 {
		t.Fatalf("temp2=%v", got)
	}
	if got := floatAt(regs, 104); math.Abs(float64(got-18)) > 0.01 {
		t.Fatalf("hum=%v", got)
	}

	profile := map[string]any{"profile": map[string]any{
		"onekey": "26100206", "ip": "192.168.12.2", "version": "M5.54",
		"temp": 22, "hum": 45, "otemp": 30,
	}}
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo", profile, nil), true, deviceMsgUploadOK)
	regs, _ = stack.engine.Registers(10102)
	if got := floatAt(regs, 106); got != 22 {
		t.Fatalf("avg temp=%v", got)
	}
	if got := floatAt(regs, 108); got != 30 {
		t.Fatalf("out temp=%v", got)
	}
	if got := floatAt(regs, 104); got != 18 {
		t.Fatalf("cabinet hum should win, got %v", got)
	}

	smoke := map[string]any{"fswe": []map[string]any{{
		"onekey": "26100206", "type": 2, "num": 2, "state": 1, "value": -1, "rele": -1,
	}}}
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo", smoke, nil), true, deviceMsgUploadOK)
	regs, _ = stack.engine.Registers(10102)
	if regs[1] != 1 || regs[3] != 2 {
		t.Fatalf("smoke status=%d state=%d", regs[1], regs[3])
	}
}

func TestIngestSourceRestriction(t *testing.T) {
	stack := newTestStack(t, []config.Mapping{{ID: 1, OneKey: "dev", SourceIP: "10.0.0.5"}}, 8600)
	payload := map[string]any{"cab": []map[string]any{{"onekey": "dev", "num": 1, "temp1": 21}}}
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo", payload, nil), false, deviceMsgSourceDenied)
	if ports := stack.engine.PortNumbers(); len(ports) != 0 {
		t.Fatalf("unauthorised packet changed registers: %v", ports)
	}
}

func TestIngestUnknownOneKeyAndMalformed(t *testing.T) {
	stack := newTestStack(t, nil, 8600)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo",
		map[string]any{"cab": []map[string]any{{"onekey": "nobody", "num": 1}}}, nil), false, deviceMsgInactive)

	req, _ := http.NewRequest(http.MethodPost, stack.http.URL+"/uploadInfo", strings.NewReader("{broken"))
	resp, err := stack.client.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	assertDeviceReply(t, resp, false, deviceMsgBadParams)
}

func TestIngestCountsPreopensPorts(t *testing.T) {
	stack := newTestStack(t, []config.Mapping{{ID: 1, OneKey: "dev"}}, 8600)
	payload := map[string]any{"onekey": "dev", "cabcount": 5, "smokecount": 5, "thccount": 5}
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/registChest", payload, nil), true, deviceMsgInitOK)
	ports := stack.engine.PortNumbers()
	if len(ports) != 5 || ports[0] != 10101 || ports[4] != 10105 {
		t.Fatalf("ports=%v", ports)
	}
}

func TestAdminAuthAndConfigUpdate(t *testing.T) {
	stack := newTestStack(t, nil, 8600)

	resp := stack.request(t, http.MethodGet, "/api/status", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without auth=%d", resp.StatusCode)
	}

	stack.login(t)

	resp = stack.request(t, http.MethodGet, "/api/status", nil, nil)
	var status statusResponse
	readJSON(t, resp, &status)
	if status.ListenPort != 8600 || status.Username != "admin" {
		t.Fatalf("unexpected status %+v", status)
	}

	update := map[string]any{
		"listen_port": 8600,
		"port_offset": 100,
		"mappings":    []map[string]any{{"id": 2, "onekey": "dev-2", "source_ip": ""}},
	}
	resp = stack.request(t, http.MethodPost, "/api/config", update, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing csrf status=%d", resp.StatusCode)
	}

	resp = stack.request(t, http.MethodPost, "/api/config", update, map[string]string{"X-HBDH-CSRF": "1"})
	var updated map[string]any
	readJSON(t, resp, &updated)
	if resp.StatusCode != http.StatusOK || updated["ok"] != true {
		t.Fatalf("update failed: %d %+v", resp.StatusCode, updated)
	}
	if got := stack.config.Get().PortOffset; got != 100 {
		t.Fatalf("offset=%d", got)
	}

	resp = stack.request(t, http.MethodPost, "/registChest",
		map[string]any{"onekey": "dev-2", "cabcount": 3}, nil)
	resp.Body.Close()
	ports := stack.engine.PortNumbers()
	if len(ports) != 3 || ports[0] != 10301 || ports[2] != 10303 {
		t.Fatalf("ports after update=%v", ports)
	}

	resp = stack.request(t, http.MethodGet, "/api/config", nil, nil)
	var cfgBody configResponse
	readJSON(t, resp, &cfgBody)
	if cfgBody.PortOffset != 100 || len(cfgBody.Mappings) != 1 || cfgBody.Mappings[0].OneKey != "dev-2" {
		t.Fatalf("config=%+v", cfgBody)
	}
}

func TestAdminPasswordChange(t *testing.T) {
	stack := newTestStack(t, nil, 8600)
	stack.login(t)

	resp := stack.request(t, http.MethodPost, "/api/password",
		map[string]any{"old_password": "wrong", "new_password": "newpass123"},
		map[string]string{"X-HBDH-CSRF": "1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong old password status=%d", resp.StatusCode)
	}

	resp = stack.request(t, http.MethodPost, "/api/password",
		map[string]any{"old_password": "dtct+123", "new_password": "newpass123"},
		map[string]string{"X-HBDH-CSRF": "1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("password change status=%d", resp.StatusCode)
	}

	resp = stack.request(t, http.MethodGet, "/api/status", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session survived password change: %d", resp.StatusCode)
	}

	stack.client.Jar, _ = cookiejar.New(nil)
	resp = stack.request(t, http.MethodPost, "/api/login",
		map[string]any{"username": "admin", "password": "dtct+123"},
		map[string]string{"X-HBDH-CSRF": "1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old password accepted: %d", resp.StatusCode)
	}
	resp = stack.request(t, http.MethodPost, "/api/login",
		map[string]any{"username": "admin", "password": "newpass123"},
		map[string]string{"X-HBDH-CSRF": "1"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new password rejected: %d", resp.StatusCode)
	}
}

func TestEmbeddedUIAndHealth(t *testing.T) {
	stack := newTestStack(t, nil, 8600)

	resp := stack.request(t, http.MethodGet, "/", nil, nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "HBDH") {
		t.Fatalf("index status=%d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("missing CSP header")
	}

	resp = stack.request(t, http.MethodGet, "/assets/app.js", nil, nil)
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), "bootstrap") {
		t.Fatalf("asset status=%d", resp.StatusCode)
	}

	resp = stack.request(t, http.MethodGet, "/healthz", nil, nil)
	text, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(text)) != "ok" {
		t.Fatalf("health status=%d body=%q", resp.StatusCode, text)
	}
}

func assertDeviceReply(t *testing.T, resp *http.Response, wantSuccess bool, wantMsg string) {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("device endpoint status=%d want 200", resp.StatusCode)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Fatalf("content type %q", contentType)
	}
	var reply deviceReply
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		t.Fatalf("decode device reply: %v", err)
	}
	if reply.Success != wantSuccess || reply.Msg != wantMsg {
		t.Fatalf("reply=%+v want success=%v msg=%q", reply, wantSuccess, wantMsg)
	}
}

func TestDeviceReplyFormat(t *testing.T) {
	stack := newTestStack(t, []config.Mapping{{ID: 1, OneKey: "dev"}}, 8600)

	// /registChest and /resetModule
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/registChest",
		map[string]any{"onekey": "dev", "cabcount": 2, "smokecount": 2}, nil), true, deviceMsgInitOK)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/resetModule",
		map[string]any{"onekey": "dev", "cabcount": 2}, nil), true, deviceMsgInitOK)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/registChest",
		map[string]any{"onekey": "unknown", "cabcount": 2}, nil), false, deviceMsgInactive)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/registChest",
		map[string]any{"cabcount": 2}, nil), false, deviceMsgBadParams)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/resetModule",
		map[string]any{"onekey": "dev", "cabcount": -1}, nil), false, deviceMsgBadParams)

	// /uploadInfo
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo",
		map[string]any{}, nil), false, deviceMsgBadParams)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo",
		map[string]any{"cab": []map[string]any{{"num": 1}}}, nil), false, deviceMsgBadParams)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo",
		map[string]any{"cab": []map[string]any{{"onekey": "dev", "num": 100}}}, nil), false, deviceMsgBadParams)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/uploadInfo",
		map[string]any{"cab": []map[string]any{{"onekey": "dev", "num": 1}, {"onekey": "ghost", "num": 2}}}, nil),
		false, deviceMsgInactive)
	if ports := stack.engine.PortNumbers(); len(ports) != 2 || ports[1] != 10102 {
		// Ports 10101/10102 were already created by the successful inventory above.
		t.Fatalf("unexpected ports after mixed packet: %v", ports)
	}
	regs, _ := stack.engine.Registers(10101)
	if regs[0] != 0 {
		t.Fatalf("mixed packet partially applied: %v", regs[0])
	}

	// /warnInfoClear
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/warnInfoClear",
		map[string]any{"onekey": "dev", "num": 1, "type": 1, "eventid": "e1"}, nil), true, deviceMsgClearOK)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/warnInfoClear",
		map[string]any{"onekey": "ghost", "num": 1}, nil), false, deviceMsgInactive)
	assertDeviceReply(t, stack.request(t, http.MethodPost, "/warnInfoClear",
		map[string]any{"num": 1}, nil), false, deviceMsgBadParams)
}

func TestListenPortChangeRebind(t *testing.T) {
	manager, _, err := config.NewManager(t.TempDir())
	if err != nil {
		t.Fatalf("config manager: %v", err)
	}
	port1 := freePort(t)
	port2 := freePort(t)
	cfg := manager.Get()
	cfg.ListenPort = port1
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("set config: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := gateway.New(cfg, nil, 5*time.Minute, logger, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	modbusManager := modbus.NewManager(ctx, engine.Registers, logger)
	server := New(Options{Config: manager, Engine: engine, Modbus: modbusManager, Logger: logger, Version: "test"})
	if err := server.Start(ctx, port1); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
		modbusManager.Stop()
	}()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	base1 := fmt.Sprintf("http://127.0.0.1:%d", port1)

	login, err := http.NewRequest(http.MethodPost, base1+"/api/login",
		strings.NewReader(`{"username":"admin","password":"dtct+123"}`))
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	login.Header.Set("Content-Type", "application/json")
	login.Header.Set("X-HBDH-CSRF", "1")
	resp, err := client.Do(login)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d", resp.StatusCode)
	}

	updateBody := fmt.Sprintf(`{"listen_port":%d,"port_offset":0,"mappings":[]}`, port2)
	update, err := http.NewRequest(http.MethodPost, base1+"/api/config", strings.NewReader(updateBody))
	if err != nil {
		t.Fatalf("update request: %v", err)
	}
	update.Header.Set("Content-Type", "application/json")
	update.Header.Set("X-HBDH-CSRF", "1")
	resp, err = client.Do(update)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update status=%d", resp.StatusCode)
	}

	base2 := fmt.Sprintf("http://127.0.0.1:%d", port2)
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(base2 + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("new port never became healthy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := server.Port(); got != port2 {
		t.Fatalf("server port=%d want %d", got, port2)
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
