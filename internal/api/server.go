// Package api exposes the device upload endpoints and the embedded admin UI.
package api

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/auth"
	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
	"github.com/zoneBen/hbdh/internal/modbus"
	"github.com/zoneBen/hbdh/internal/platform"
)

//go:embed assets/*
var assetsFS embed.FS

const (
	sessionCookieName = "hbdh_session"
	sessionTTL        = 12 * time.Hour
	maxBodyBytes      = 1 << 20
)

type assetSpec struct {
	path        string
	contentType string
}

var assets = map[string]assetSpec{
	"index.html":  {path: "assets/index.html", contentType: "text/html; charset=utf-8"},
	"app.js":      {path: "assets/app.js", contentType: "application/javascript; charset=utf-8"},
	"style.css":   {path: "assets/style.css", contentType: "text/css; charset=utf-8"},
	"console.css": {path: "assets/console.css", contentType: "text/css; charset=utf-8"},
	"favicon.svg": {path: "assets/favicon.svg", contentType: "image/svg+xml"},
}

// Server owns the HTTP listener. The listener can be moved to a new port at
// runtime without dropping the admin session.
type Server struct {
	cfg      *config.Manager
	engine   *gateway.Engine
	modbus   *modbus.Manager
	log      *slog.Logger
	version  string
	started  time.Time
	sessions *auth.SessionStore
	limiter  *auth.LoginLimiter
	warnLog  *repeatLimiter
	handler  http.Handler

	mu   sync.Mutex
	srv  *http.Server
	ln   net.Listener
	port int
}

// Options configures the HTTP server.
type Options struct {
	Config  *config.Manager
	Engine  *gateway.Engine
	Modbus  *modbus.Manager
	Logger  *slog.Logger
	Version string
}

// New builds the HTTP server and its route table.
func New(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:      opts.Config,
		engine:   opts.Engine,
		modbus:   opts.Modbus,
		log:      logger,
		version:  opts.Version,
		started:  time.Now(),
		sessions: auth.NewSessionStore(sessionTTL),
		limiter:  auth.NewLoginLimiter(5, 10*time.Minute, 5*time.Minute),
		warnLog:  newRepeatLimiter(time.Minute),
	}
	mux := http.NewServeMux()

	// Device upload endpoints (no authentication; source IP is validated per
	// mapping when configured).
	mux.HandleFunc("POST /registChest", s.handleCounts)
	mux.HandleFunc("POST /resetModule", s.handleCounts)
	mux.HandleFunc("POST /uploadInfo", s.handleUpload)
	mux.HandleFunc("POST /warnInfoClear", s.handleWarnClear)

	// Admin API. Only GET and POST are used so modest firewall rules that
	// allow just those methods keep working.
	mux.HandleFunc("POST /api/login", s.mutate(s.handleLogin))
	mux.HandleFunc("POST /api/logout", s.mutate(s.handleLogout))
	mux.HandleFunc("GET /api/status", s.auth(s.handleStatus))
	mux.HandleFunc("GET /api/config", s.auth(s.handleGetConfig))
	mux.HandleFunc("POST /api/config", s.mutate(s.auth(s.handleUpdateConfig)))
	mux.HandleFunc("POST /api/password", s.mutate(s.auth(s.handlePassword)))
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Embedded UI.
	mux.HandleFunc("GET /assets/{name}", s.handleAsset)
	mux.HandleFunc("GET /", s.handleIndex)

	s.handler = s.securityHeaders(s.recoverPanics(s.accessLog(mux)))
	return s
}

// Start binds the configured port and begins serving.
func (s *Server) Start(ctx context.Context, port int) error {
	ln, err := platform.ListenTCP(ctx, port)
	if err != nil {
		return fmt.Errorf("listen on port %d: %w", port, err)
	}
	s.mu.Lock()
	s.srv = newHTTPServer(s.handler)
	s.ln = ln
	s.port = port
	srv := s.srv
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("http server stopped unexpectedly", "error", err)
		}
	}()
	go s.cleanupSessions(ctx)
	s.log.Info("http server started", "port", port)
	return nil
}

// OpenListener pre-binds a port for an atomic configuration change.
func OpenListener(port int) (net.Listener, error) {
	return platform.ListenTCP(context.Background(), port)
}

// Rebind atomically moves HTTP service to an already-bound listener.
func (s *Server) Rebind(ln net.Listener, port int) {
	s.mu.Lock()
	old := s.srv
	newSrv := newHTTPServer(s.handler)
	s.srv = newSrv
	s.ln = ln
	s.port = port
	s.mu.Unlock()

	go func() {
		if err := newSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("http server on new port stopped unexpectedly", "port", port, "error", err)
		}
	}()
	if old != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = old.Shutdown(ctx)
		}()
	}
	s.log.Info("http listener moved", "port", port)
}

// Port returns the currently bound HTTP port.
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// Shutdown stops the HTTP server gracefully.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func (s *Server) cleanupSessions(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sessions.Cleanup()
		}
	}
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic serving http request",
					"path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		level := slog.LevelDebug
		if rec.status >= 500 {
			level = slog.LevelWarn
		}
		s.log.Log(r.Context(), level, "http request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"remote", clientIP(r), "duration_ms", time.Since(start).Milliseconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// mutate enforces a custom header and same-origin origin check for
// state-changing admin requests.
func (s *Server) mutate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-HBDH-CSRF") != "1" {
			writeError(w, http.StatusForbidden, "缺少防跨站请求头")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, r.Host) {
				writeError(w, http.StatusForbidden, "请求来源不被允许")
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := s.session(r); !ok {
			writeError(w, http.StatusUnauthorized, "未登录或会话已过期")
			return
		}
		next(w, r)
	}
}

func (s *Server) session(r *http.Request) (string, auth.Session, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", auth.Session{}, false
	}
	sess, ok := s.sessions.Get(cookie.Value)
	if !ok {
		return "", auth.Session{}, false
	}
	return cookie.Value, sess, true
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := assetsFS.ReadFile("assets/index.html")
	if err != nil {
		s.log.Error("embedded index missing", "error", err)
		http.Error(w, "ui unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	spec, ok := assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := assetsFS.ReadFile(spec.path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", spec.contentType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	return decoder.Decode(dst)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}
