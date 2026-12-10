package api

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/zoneBen/hbdh/internal/auth"
	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
	"github.com/zoneBen/hbdh/internal/modbus"
)

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	ip := clientIP(r)
	if allowed, wait := s.limiter.Allowed(ip); !allowed {
		seconds := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "尝试次数过多，请稍后再试", "retry_after_seconds": seconds,
		})
		return
	}

	cfg := s.cfg.Get()
	usernameOK := subtle.ConstantTimeCompare([]byte(req.Username), []byte(cfg.Admin.Username)) == 1
	passwordOK := auth.VerifyPassword(cfg.Admin.PasswordHash, req.Password)
	if !usernameOK || !passwordOK {
		s.limiter.Fail(ip)
		s.log.Warn("admin login failed", "remote", ip)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}

	token, session, err := s.sessions.Create(cfg.Admin.Username)
	if err != nil {
		s.log.Error("failed to create session", "error", err)
		writeError(w, http.StatusInternalServerError, "无法创建会话")
		return
	}
	s.limiter.Reset(ip)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(time.Until(session.Expires).Seconds()),
	})
	s.log.Info("admin login succeeded", "remote", ip)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": cfg.Admin.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if token, _, ok := s.session(r); ok {
		s.sessions.Delete(token)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type statusResponse struct {
	Version        string                `json:"version"`
	UptimeSeconds  int64                 `json:"uptime_seconds"`
	ListenPort     int                   `json:"listen_port"`
	PortOffset     int                   `json:"port_offset"`
	TimeoutSeconds int                   `json:"timeout_seconds"`
	Username       string                `json:"username"`
	Mappings       []gateway.MappingView `json:"mappings"`
	Ports          []modbus.PortStatus   `json:"ports"`
	Totals         statusTotals          `json:"totals"`
}

type statusTotals struct {
	Mappings  int `json:"mappings"`
	Ports     int `json:"ports"`
	Listening int `json:"listening"`
	Alarms    int `json:"alarms"`
	Stale     int `json:"stale"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	mappings := s.engine.Snapshot()
	statuses := s.modbus.Status()
	ports := make([]modbus.PortStatus, 0, len(statuses))
	listening := 0
	for _, status := range statuses {
		ports = append(ports, status)
		if status.Listening {
			listening++
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })

	totals := statusTotals{Mappings: len(mappings), Ports: len(ports), Listening: listening}
	for _, mapping := range mappings {
		for _, port := range mapping.Ports {
			if port.SmokeState == 2 {
				totals.Alarms++
			}
			if port.CabStatus == 2 || port.SmokeStatus == 2 {
				totals.Stale++
			}
		}
	}
	_, session, _ := s.session(r)
	writeJSON(w, http.StatusOK, statusResponse{
		Version:        s.version,
		UptimeSeconds:  int64(time.Since(s.started).Seconds()),
		ListenPort:     s.Port(),
		PortOffset:     cfg.PortOffset,
		TimeoutSeconds: int(s.engine.Timeout().Seconds()),
		Username:       session.Username,
		Mappings:       mappings,
		Ports:          ports,
		Totals:         totals,
	})
}

type mappingView struct {
	ID       int    `json:"id"`
	OneKey   string `json:"onekey"`
	SourceIP string `json:"source_ip"`
}

type configResponse struct {
	ListenPort int           `json:"listen_port"`
	PortOffset int           `json:"port_offset"`
	Mappings   []mappingView `json:"mappings"`
	Username   string        `json:"username"`
}

func (s *Server) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	cfg := s.cfg.Get()
	writeJSON(w, http.StatusOK, configResponse{
		ListenPort: s.Port(),
		PortOffset: cfg.PortOffset,
		Mappings:   toMappingViews(cfg.Mappings),
		Username:   cfg.Admin.Username,
	})
}

type mappingInput struct {
	ID       int    `json:"id"`
	OneKey   string `json:"onekey"`
	SourceIP string `json:"source_ip"`
}

type updateConfigRequest struct {
	ListenPort *int            `json:"listen_port"`
	PortOffset *int            `json:"port_offset"`
	Mappings   *[]mappingInput `json:"mappings"`
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req updateConfigRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	next := s.cfg.Get()
	if req.ListenPort != nil {
		next.ListenPort = *req.ListenPort
	}
	if req.PortOffset != nil {
		next.PortOffset = *req.PortOffset
	}
	if req.Mappings != nil {
		mappings := make([]config.Mapping, 0, len(*req.Mappings))
		for i, m := range *req.Mappings {
			if m.ID < 1 || m.ID > 65535 {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 条映射的 id 必须在 1-65535 之间", i+1))
				return
			}
			mappings = append(mappings, config.Mapping{
				ID:       uint16(m.ID),
				OneKey:   strings.TrimSpace(m.OneKey),
				SourceIP: strings.TrimSpace(m.SourceIP),
			})
		}
		next.Mappings = mappings
	}
	next.Normalize()
	if err := config.Validate(next); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	currentPort := s.Port()
	portChanged := next.ListenPort != currentPort
	var prebound net.Listener
	if portChanged {
		ln, err := OpenListener(next.ListenPort)
		if err != nil {
			writeError(w, http.StatusConflict, fmt.Sprintf("端口 %d 无法监听：%v", next.ListenPort, err))
			return
		}
		prebound = ln
	}
	if err := s.cfg.Set(next); err != nil {
		if prebound != nil {
			_ = prebound.Close()
		}
		s.log.Error("failed to persist configuration", "error", err)
		writeError(w, http.StatusInternalServerError, "配置保存失败："+err.Error())
		return
	}

	s.engine.SetConfig(next.PortOffset, next.Mappings)
	if prebound != nil {
		s.Rebind(prebound, next.ListenPort)
	}
	s.log.Info("configuration updated",
		"listen_port", next.ListenPort, "port_offset", next.PortOffset,
		"mappings", len(next.Mappings), "port_changed", portChanged)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"listen_port":         next.ListenPort,
		"port_offset":         next.PortOffset,
		"mappings":            toMappingViews(next.Mappings),
		"listen_port_changed": portChanged,
	})
}

type passwordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	var req passwordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	cfg := s.cfg.Get()
	if !auth.VerifyPassword(cfg.Admin.PasswordHash, req.OldPassword) {
		writeError(w, http.StatusBadRequest, "原密码不正确")
		return
	}
	if req.NewPassword == req.OldPassword {
		writeError(w, http.StatusBadRequest, "新密码不能与原密码相同")
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	next := cfg
	next.Admin.PasswordHash = hash
	if err := s.cfg.Set(next); err != nil {
		s.log.Error("failed to persist password change", "error", err)
		writeError(w, http.StatusInternalServerError, "密码保存失败")
		return
	}
	s.sessions.DeleteAll()
	s.log.Info("admin password changed")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reauthenticate": true})
}

func toMappingViews(in []config.Mapping) []mappingView {
	out := make([]mappingView, 0, len(in))
	for _, m := range config.SortedMappings(in) {
		out = append(out, mappingView{ID: int(m.ID), OneKey: m.OneKey, SourceIP: m.SourceIP})
	}
	return out
}
