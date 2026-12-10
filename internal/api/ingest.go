package api

import (
	"net/http"
	"strings"

	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
)

type uploadPayload struct {
	OneKey  flexibleString  `json:"onekey"`
	Profile *profilePayload `json:"profile"`
	Cab     []cabPayload    `json:"cab"`
	Fswe    []fswePayload   `json:"fswe"`
}

type profilePayload struct {
	OneKey  flexibleString `json:"onekey"`
	IP      flexibleString `json:"ip"`
	Version flexibleString `json:"version"`
	Temp    *flexibleFloat `json:"temp"`
	Hum     *flexibleFloat `json:"hum"`
	OTemp   *flexibleFloat `json:"otemp"`
}

type cabPayload struct {
	OneKey flexibleString `json:"onekey"`
	Num    flexibleInt    `json:"num"`
	Temp1  *flexibleFloat `json:"temp1"`
	Temp2  *flexibleFloat `json:"temp2"`
	Hum    *flexibleFloat `json:"hum"`
	Door   flexibleString `json:"door"`
	Locks  flexibleString `json:"locks"`
}

type fswePayload struct {
	OneKey flexibleString `json:"onekey"`
	Type   flexibleInt    `json:"type"`
	Num    flexibleInt    `json:"num"`
	State  flexibleInt    `json:"state"`
	Value  *flexibleFloat `json:"value"`
	Rele   flexibleInt    `json:"rele"`
	Remark flexibleString `json:"remark"`
}

type countsPayload struct {
	OneKey flexibleString `json:"onekey"`
	Air    *flexibleInt   `json:"aircount"`
	MPD    *flexibleInt   `json:"mpdcount"`
	Cab    *flexibleInt   `json:"cabcount"`
	UPS    *flexibleInt   `json:"upscount"`
	Fire   *flexibleInt   `json:"firecount"`
	Smoke  *flexibleInt   `json:"smokecount"`
	Water  *flexibleInt   `json:"watercount"`
	Elec   *flexibleInt   `json:"eleccount"`
	THC    *flexibleInt   `json:"thccount"`
}

type warnClearPayload struct {
	OneKey  flexibleString `json:"onekey"`
	Num     flexibleInt    `json:"num"`
	Type    flexibleInt    `json:"type"`
	EventID flexibleString `json:"eventid"`
}

type resolution struct {
	mapping config.Mapping
	known   bool
	allowed bool
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	var payload uploadPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		s.log.Debug("rejecting malformed upload", "remote", clientIP(r), "error", err)
		deviceError(w, http.StatusBadRequest, "invalid json")
		return
	}

	fallback := strings.TrimSpace(string(payload.OneKey))
	cache := make(map[string]resolution)
	resolve := func(onekey string) resolution {
		key := strings.TrimSpace(onekey)
		if key == "" {
			key = fallback
		}
		if cached, ok := cache[key]; ok {
			return cached
		}
		m, known := s.engine.Lookup(key)
		res := resolution{mapping: m, known: known}
		if known {
			res.allowed = config.SourceAllowed(m.SourceIP, clientIP(r))
			if !res.allowed {
				s.logRejectedSource(m, r)
			}
		} else if key != "" {
			s.logUnknownOneKey(key)
		}
		cache[key] = res
		return res
	}

	// Resolve every onekey before touching the register map so an unauthorised
	// packet can never cause a partial update.
	keys := make([]string, 0, len(payload.Cab)+len(payload.Fswe)+1)
	for _, cab := range payload.Cab {
		keys = append(keys, string(cab.OneKey))
	}
	for _, fswe := range payload.Fswe {
		keys = append(keys, string(fswe.OneKey))
	}
	if payload.Profile != nil {
		keys = append(keys, string(payload.Profile.OneKey))
	}
	for _, key := range keys {
		if res := resolve(key); res.known && !res.allowed {
			deviceError(w, http.StatusForbidden, "source not allowed")
			return
		}
	}

	if payload.Profile != nil {
		if res := resolve(string(payload.Profile.OneKey)); res.known && res.allowed {
			s.engine.ApplyProfile(res.mapping, gateway.ProfileData{
				IP:      strings.TrimSpace(string(payload.Profile.IP)),
				Version: strings.TrimSpace(string(payload.Profile.Version)),
				Temp:    payload.Profile.Temp.value(),
				Hum:     payload.Profile.Hum.value(),
				OutTemp: payload.Profile.OTemp.value(),
			})
		}
	}
	for _, cab := range payload.Cab {
		res := resolve(string(cab.OneKey))
		if !res.known || !res.allowed {
			continue
		}
		s.engine.ApplyCab(res.mapping, gateway.CabData{
			Num:   intValue(&cab.Num),
			Temp1: cab.Temp1.value(),
			Temp2: cab.Temp2.value(),
			Hum:   cab.Hum.value(),
			Door:  string(cab.Door),
			Locks: string(cab.Locks),
		})
	}
	for _, fswe := range payload.Fswe {
		res := resolve(string(fswe.OneKey))
		if !res.known || !res.allowed {
			continue
		}
		s.engine.ApplyFswe(res.mapping, gateway.FsweData{
			Type:   intValue(&fswe.Type),
			Num:    intValue(&fswe.Num),
			State:  intValue(&fswe.State),
			Value:  fswe.Value.value(),
			Rele:   intValue(&fswe.Rele),
			Remark: string(fswe.Remark),
		})
	}

	s.log.Debug("upload accepted",
		"remote", clientIP(r), "profile", payload.Profile != nil,
		"cab", len(payload.Cab), "fswe", len(payload.Fswe))
	deviceOK(w)
}

func (s *Server) handleCounts(w http.ResponseWriter, r *http.Request) {
	var payload countsPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		s.log.Debug("rejecting malformed inventory", "remote", clientIP(r), "error", err)
		deviceError(w, http.StatusBadRequest, "invalid json")
		return
	}
	onekey := strings.TrimSpace(string(payload.OneKey))
	m, known := s.engine.Lookup(onekey)
	if !known {
		s.logUnknownOneKey(onekey)
		deviceOK(w)
		return
	}
	if !config.SourceAllowed(m.SourceIP, clientIP(r)) {
		s.logRejectedSource(m, r)
		deviceError(w, http.StatusForbidden, "source not allowed")
		return
	}
	s.engine.ApplyCounts(m, gateway.Counts{
		Cab:   intValue(payload.Cab),
		Smoke: intValue(payload.Smoke),
		THC:   intValue(payload.THC),
		Air:   intValue(payload.Air),
		MPD:   intValue(payload.MPD),
		UPS:   intValue(payload.UPS),
		Fire:  intValue(payload.Fire),
		Water: intValue(payload.Water),
		Elec:  intValue(payload.Elec),
	})
	s.log.Debug("inventory accepted", "onekey", onekey,
		"cab", intValue(payload.Cab), "smoke", intValue(payload.Smoke), "thc", intValue(payload.THC))
	deviceOK(w)
}

func (s *Server) handleWarnClear(w http.ResponseWriter, r *http.Request) {
	var payload warnClearPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		deviceError(w, http.StatusBadRequest, "invalid json")
		return
	}
	onekey := strings.TrimSpace(string(payload.OneKey))
	if m, known := s.engine.Lookup(onekey); known {
		if !config.SourceAllowed(m.SourceIP, clientIP(r)) {
			s.logRejectedSource(m, r)
			deviceError(w, http.StatusForbidden, "source not allowed")
			return
		}
		s.log.Info("warning cleared by device",
			"onekey", onekey, "type", intValue(&payload.Type),
			"num", intValue(&payload.Num), "eventid", string(payload.EventID))
	} else {
		s.logUnknownOneKey(onekey)
	}
	deviceOK(w)
}

func deviceOK(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "msg": "ok"})
}

func deviceError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"code": 1, "msg": message})
}

func (s *Server) logUnknownOneKey(onekey string) {
	if onekey == "" {
		return
	}
	if s.warnLog.allow("unknown:" + onekey) {
		s.log.Warn("packet for unconfigured onekey; ignored", "onekey", onekey)
	}
}

func (s *Server) logRejectedSource(m config.Mapping, r *http.Request) {
	remote := clientIP(r)
	if s.warnLog.allow("source:" + m.OneKey + ":" + remote) {
		s.log.Warn("rejected packet from unexpected source",
			"onekey", m.OneKey, "remote", remote, "allowed", m.SourceIP)
	}
}
