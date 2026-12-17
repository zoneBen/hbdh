package api

import (
	"net/http"
	"strings"

	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
)

// Device-facing reply messages. Every device endpoint answers with HTTP 200
// and a JSON body {"success": bool, "msg": "..."} so that embedded HTTP
// clients do not have to inspect status codes.
const (
	deviceMsgInitOK       = "初始化成功"
	deviceMsgUploadOK     = "上传成功"
	deviceMsgClearOK      = "清除成功"
	deviceMsgBadParams    = "参数不符合规范"
	deviceMsgInactive     = "设备编号未激活"
	deviceMsgSourceDenied = "来源IP未授权"
	deviceMsgInitFailed   = "初始化失败"
)

type deviceReply struct {
	Success bool   `json:"success"`
	Msg     string `json:"msg"`
}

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

type uploadItem struct {
	onekey string
	apply  func(resolution)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	var payload uploadPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		s.log.Debug("rejecting malformed upload", "remote", clientIP(r), "error", err)
		deviceFail(w, deviceMsgBadParams)
		return
	}
	if payload.Profile == nil && len(payload.Cab) == 0 && len(payload.Fswe) == 0 {
		deviceFail(w, deviceMsgBadParams)
		return
	}

	items := make([]uploadItem, 0, len(payload.Cab)+len(payload.Fswe)+1)
	if payload.Profile != nil {
		profile := payload.Profile
		items = append(items, uploadItem{
			onekey: string(profile.OneKey),
			apply: func(res resolution) {
				s.engine.ApplyProfile(res.mapping, gateway.ProfileData{
					IP:      strings.TrimSpace(string(profile.IP)),
					Version: strings.TrimSpace(string(profile.Version)),
					Temp:    profile.Temp.value(),
					Hum:     profile.Hum.value(),
					OutTemp: profile.OTemp.value(),
				})
			},
		})
	}
	for i := range payload.Cab {
		cab := payload.Cab[i]
		if num := intValue(&cab.Num); num < 0 || num > config.MaxNum {
			deviceFail(w, deviceMsgBadParams)
			return
		}
		items = append(items, uploadItem{
			onekey: string(cab.OneKey),
			apply: func(res resolution) {
				s.engine.ApplyCab(res.mapping, gateway.CabData{
					Num:   intValue(&cab.Num),
					Temp1: cab.Temp1.value(),
					Temp2: cab.Temp2.value(),
					Hum:   cab.Hum.value(),
					Door:  string(cab.Door),
					Locks: string(cab.Locks),
				})
			},
		})
	}
	for i := range payload.Fswe {
		fswe := payload.Fswe[i]
		if num := intValue(&fswe.Num); num < 0 || num > config.MaxNum {
			deviceFail(w, deviceMsgBadParams)
			return
		}
		items = append(items, uploadItem{
			onekey: string(fswe.OneKey),
			apply: func(res resolution) {
				s.engine.ApplyFswe(res.mapping, gateway.FsweData{
					Type:   intValue(&fswe.Type),
					Num:    intValue(&fswe.Num),
					State:  intValue(&fswe.State),
					Value:  fswe.Value.value(),
					Rele:   intValue(&fswe.Rele),
					Remark: string(fswe.Remark),
				})
			},
		})
	}

	fallback := strings.TrimSpace(string(payload.OneKey))
	// Validate every onekey and source before touching the register map so an
	// invalid or unauthorised packet can never cause a partial update.
	resolutions := make([]resolution, len(items))
	cache := make(map[string]resolution)
	for i, item := range items {
		key := strings.TrimSpace(item.onekey)
		if key == "" {
			key = fallback
		}
		if !validDeviceOneKey(key) {
			deviceFail(w, deviceMsgBadParams)
			return
		}
		res, ok := cache[key]
		if !ok {
			m, known := s.engine.Lookup(key)
			res = resolution{mapping: m, known: known}
			if known {
				res.allowed = config.SourceAllowed(m.SourceIP, clientIP(r))
				if !res.allowed {
					s.logRejectedSource(m, r)
				}
			} else {
				s.logUnknownOneKey(key)
			}
			cache[key] = res
		}
		if !res.known {
			deviceFail(w, deviceMsgInactive)
			return
		}
		if !res.allowed {
			deviceFail(w, deviceMsgSourceDenied)
			return
		}
		resolutions[i] = res
	}

	for i, item := range items {
		item.apply(resolutions[i])
	}

	s.log.Debug("upload accepted",
		"remote", clientIP(r), "profile", payload.Profile != nil,
		"cab", len(payload.Cab), "fswe", len(payload.Fswe))
	deviceOK(w, deviceMsgUploadOK)
}

func (s *Server) handleCounts(w http.ResponseWriter, r *http.Request) {
	var payload countsPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		s.log.Debug("rejecting malformed inventory", "remote", clientIP(r), "error", err)
		deviceFail(w, deviceMsgBadParams)
		return
	}
	onekey := strings.TrimSpace(string(payload.OneKey))
	if !validDeviceOneKey(onekey) {
		deviceFail(w, deviceMsgBadParams)
		return
	}
	m, known := s.engine.Lookup(onekey)
	if !known {
		s.logUnknownOneKey(onekey)
		deviceFail(w, deviceMsgInactive)
		return
	}
	if !config.SourceAllowed(m.SourceIP, clientIP(r)) {
		s.logRejectedSource(m, r)
		deviceFail(w, deviceMsgSourceDenied)
		return
	}
	counts := gateway.Counts{
		Cab:   intValue(payload.Cab),
		Smoke: intValue(payload.Smoke),
		THC:   intValue(payload.THC),
		Air:   intValue(payload.Air),
		MPD:   intValue(payload.MPD),
		UPS:   intValue(payload.UPS),
		Fire:  intValue(payload.Fire),
		Water: intValue(payload.Water),
		Elec:  intValue(payload.Elec),
	}
	for _, count := range []int{counts.Cab, counts.Smoke, counts.THC, counts.Air, counts.MPD,
		counts.UPS, counts.Fire, counts.Water, counts.Elec} {
		if count < 0 {
			deviceFail(w, deviceMsgBadParams)
			return
		}
	}
	if !s.engine.ApplyCounts(m, counts) {
		s.log.Warn("failed to apply inventory", "onekey", onekey)
		deviceFail(w, deviceMsgInitFailed)
		return
	}
	s.log.Debug("inventory accepted", "onekey", onekey,
		"cab", counts.Cab, "smoke", counts.Smoke, "thc", counts.THC)
	deviceOK(w, deviceMsgInitOK)
}

func (s *Server) handleWarnClear(w http.ResponseWriter, r *http.Request) {
	var payload warnClearPayload
	if err := decodeJSON(w, r, &payload); err != nil {
		deviceFail(w, deviceMsgBadParams)
		return
	}
	onekey := strings.TrimSpace(string(payload.OneKey))
	if !validDeviceOneKey(onekey) {
		deviceFail(w, deviceMsgBadParams)
		return
	}
	if num := intValue(&payload.Num); num < 0 || num > config.MaxNum {
		deviceFail(w, deviceMsgBadParams)
		return
	}
	m, known := s.engine.Lookup(onekey)
	if !known {
		s.logUnknownOneKey(onekey)
		deviceFail(w, deviceMsgInactive)
		return
	}
	if !config.SourceAllowed(m.SourceIP, clientIP(r)) {
		s.logRejectedSource(m, r)
		deviceFail(w, deviceMsgSourceDenied)
		return
	}
	s.log.Info("warning cleared by device",
		"onekey", onekey, "type", intValue(&payload.Type),
		"num", intValue(&payload.Num), "eventid", string(payload.EventID))
	deviceOK(w, deviceMsgClearOK)
}

func validDeviceOneKey(key string) bool {
	if len(key) == 0 || len(key) > 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] <= 0x20 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

func deviceOK(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusOK, deviceReply{Success: true, Msg: msg})
}

func deviceFail(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusOK, deviceReply{Success: false, Msg: msg})
}

func (s *Server) logUnknownOneKey(onekey string) {
	if onekey == "" {
		return
	}
	if s.warnLog.allow("unknown:" + onekey) {
		s.log.Warn("packet for unconfigured onekey", "onekey", onekey)
	}
}

func (s *Server) logRejectedSource(m config.Mapping, r *http.Request) {
	remote := clientIP(r)
	if s.warnLog.allow("source:" + m.OneKey + ":" + remote) {
		s.log.Warn("rejected packet from unexpected source",
			"onekey", m.OneKey, "remote", remote, "allowed", m.SourceIP)
	}
}
