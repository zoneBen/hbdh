// Package gateway turns the device JSON uploads into the fixed Modbus
// register map described in docs/设计规范.txt.
package gateway

import (
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
)

// RegisterCount is the number of holding registers exposed on every Modbus
// port. Addresses 0-119 cover every documented register.
const RegisterCount = 120

// Register addresses for function code 3.
const (
	RegHumStatus   = 0   // 1=data normal, 2=data timed out
	RegSmokeStatus = 1   // 1=data normal, 2=data timed out
	RegSmokeState  = 3   // 0=uninitialized, 1=normal, 2=alarm
	RegTemp1       = 100 // FLOAT32, hot aisle
	RegTemp2       = 102 // FLOAT32, cold aisle
	RegHum         = 104 // FLOAT32
	RegAvgTemp     = 106 // FLOAT32, average / cabinet internal
	RegOutTemp     = 108 // FLOAT32, room temperature, 127 means missing
)

const defaultOutTemp = float32(127)

// CabData is one cabinet temperature/humidity sample.
type CabData struct {
	Num   int
	Temp1 *float64
	Temp2 *float64
	Hum   *float64
	Door  string
	Locks string
}

// ProfileData is the device-wide summary packet.
type ProfileData struct {
	IP      string
	Version string
	Temp    *float64
	Hum     *float64
	OutTemp *float64
}

// FsweData is one fire/smoke/water/electric sample.
type FsweData struct {
	Type   int
	Num    int
	State  int
	Value  *float64
	Rele   int
	Remark string
}

// Counts is the module inventory reported by registChest/resetModule.
type Counts struct {
	Cab   int
	Smoke int
	THC   int
	Air   int
	MPD   int
	UPS   int
	Fire  int
	Water int
	Elec  int
}

type portKey struct {
	ID  uint16
	Num int
}

type portState struct {
	num       int
	regs      [RegisterCount]uint16
	createdAt time.Time
	cabLast   time.Time
	cabEver   bool
	smokeLast time.Time
	smokeEver bool
	cabHum    bool // a cabinet packet supplied humidity, which wins over profile humidity
}

type deviceState struct {
	onekey      string
	slots       int
	profileSeen time.Time
	lastSeen    time.Time
	hasHum      bool
	hum         float32
	hasAvgTemp  bool
	avgTemp     float32
	hasOutTemp  bool
	outTemp     float32
	deviceIP    string
	version     string
}

// PortView is the UI-facing snapshot of a single Modbus port.
type PortView struct {
	Num              int     `json:"num"`
	Port             int     `json:"port"`
	CabStatus        uint16  `json:"cab_status"`
	SmokeStatus      uint16  `json:"smoke_status"`
	SmokeState       uint16  `json:"smoke_state"`
	Temp1            float32 `json:"temp1"`
	Temp2            float32 `json:"temp2"`
	Hum              float32 `json:"hum"`
	AvgTemp          float32 `json:"avg_temp"`
	OutTemp          float32 `json:"out_temp"`
	HumFromCab       bool    `json:"hum_from_cab"`
	LastCabSeconds   *int64  `json:"last_cab_seconds"`
	LastSmokeSeconds *int64  `json:"last_smoke_seconds"`
}

// MappingView is the UI-facing snapshot of one mapping.
type MappingView struct {
	ID              uint16     `json:"id"`
	OneKey          string     `json:"onekey"`
	SourceIP        string     `json:"source_ip"`
	Slots           int        `json:"slots"`
	DeviceIP        string     `json:"device_ip,omitempty"`
	DeviceVersion   string     `json:"device_version,omitempty"`
	LastSeenSeconds *int64     `json:"last_seen_seconds"`
	Ports           []PortView `json:"ports"`
}

// Engine is the single source of truth for the register map.
type Engine struct {
	mu          sync.RWMutex
	offset      int
	mappings    map[uint16]config.Mapping
	order       []uint16
	devices     map[uint16]*deviceState
	ports       map[portKey]*portState
	numberIndex map[int]portKey
	slots       map[string]int
	timeout     time.Duration
	now         func() time.Time
	notify      chan struct{}
	onSlot      func(onekey string, slot int)
	log         *slog.Logger
}

// New creates an engine and immediately opens the configured port set.
func New(cfg config.Config, slots map[string]int, timeout time.Duration, log *slog.Logger, onSlot func(string, int)) *Engine {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	e := &Engine{
		mappings:    map[uint16]config.Mapping{},
		devices:     map[uint16]*deviceState{},
		ports:       map[portKey]*portState{},
		numberIndex: map[int]portKey{},
		slots:       make(map[string]int, len(slots)),
		timeout:     timeout,
		now:         time.Now,
		notify:      make(chan struct{}, 1),
		onSlot:      onSlot,
		log:         log,
	}
	for key, slot := range slots {
		if slot < 0 {
			continue
		}
		if slot > config.MaxNum {
			slot = config.MaxNum
		}
		e.slots[key] = slot
	}
	e.SetConfig(cfg.PortOffset, cfg.Mappings)
	return e
}

// Changed signals that the set of exposed Modbus ports may have changed.
func (e *Engine) Changed() <-chan struct{} { return e.notify }

// Lookup resolves a device onekey to its mapping.
func (e *Engine) Lookup(onekey string) (config.Mapping, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, id := range e.order {
		if e.mappings[id].OneKey == onekey {
			return e.mappings[id], true
		}
	}
	return config.Mapping{}, false
}

// SetConfig replaces the mapping and offset configuration while preserving
// live register state for mappings that did not change.
func (e *Engine) SetConfig(offset int, mappings []config.Mapping) {
	e.mu.Lock()
	oldMappings := e.mappings
	oldDevices := e.devices
	oldPorts := e.ports

	newMappings := make(map[uint16]config.Mapping, len(mappings))
	order := make([]uint16, 0, len(mappings))
	for _, m := range mappings {
		newMappings[m.ID] = m
		order = append(order, m.ID)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })

	newDevices := make(map[uint16]*deviceState, len(order))
	for _, id := range order {
		m := newMappings[id]
		dev, ok := oldDevices[id]
		if !ok || dev.onekey != m.OneKey {
			dev = &deviceState{onekey: m.OneKey}
		}
		if slot := e.slots[m.OneKey]; slot > dev.slots {
			dev.slots = slot
		}
		newDevices[id] = dev
	}

	e.offset = offset
	e.mappings = newMappings
	e.order = order
	e.devices = newDevices
	e.ports = make(map[portKey]*portState, len(oldPorts))

	changed := false
	for key, p := range oldPorts {
		old, existed := oldMappings[key.ID]
		current, stillConfigured := newMappings[key.ID]
		if !existed || !stillConfigured || old.OneKey != current.OneKey {
			changed = true
			continue
		}
		e.ports[key] = p
	}
	for _, id := range order {
		if e.ensureUpToLocked(id, newDevices[id].slots) {
			changed = true
		}
	}
	e.rebuildIndexLocked()
	e.mu.Unlock()
	if changed {
		e.signal()
	}
}

// ApplyCab updates one cabinet's registers.
func (e *Engine) ApplyCab(m config.Mapping, data CabData) {
	if data.Num < 0 || data.Num > config.MaxNum {
		e.log.Warn("cabinet packet with out-of-range num", "onekey", m.OneKey, "num", data.Num)
		return
	}
	now := e.now()
	e.mu.Lock()
	dev := e.devices[m.ID]
	if dev == nil || dev.onekey != m.OneKey {
		e.mu.Unlock()
		return
	}
	key := portKey{ID: m.ID, Num: data.Num}
	_, existed := e.ports[key]
	p := e.ensurePortLocked(m.ID, data.Num)
	p.regs[RegHumStatus] = 1
	p.cabEver = true
	p.cabLast = now
	dev.lastSeen = now

	if data.Temp1 != nil && validTemp(*data.Temp1) {
		putFloat32(&p.regs, RegTemp1, float32(*data.Temp1))
	} else if data.Temp1 != nil {
		e.log.Debug("ignoring invalid temp1", "onekey", m.OneKey, "num", data.Num, "value", *data.Temp1)
	}
	if data.Temp2 != nil && validTemp(*data.Temp2) {
		putFloat32(&p.regs, RegTemp2, float32(*data.Temp2))
	} else if data.Temp2 != nil {
		e.log.Debug("ignoring invalid temp2", "onekey", m.OneKey, "num", data.Num, "value", *data.Temp2)
	}
	if data.Hum != nil && validHum(*data.Hum) {
		putFloat32(&p.regs, RegHum, float32(*data.Hum))
		p.cabHum = true
	} else if data.Hum != nil {
		e.log.Debug("ignoring invalid humidity", "onekey", m.OneKey, "num", data.Num, "value", *data.Hum)
	}

	changed := !existed
	slotOneKey, slotValue := "", 0
	if data.Num > dev.slots {
		dev.slots = data.Num
		e.slots[dev.onekey] = dev.slots
		slotOneKey, slotValue = dev.onekey, dev.slots
		if e.ensureUpToLocked(m.ID, dev.slots) {
			changed = true
		}
	}
	if changed {
		e.rebuildIndexLocked()
	}
	e.mu.Unlock()

	if changed {
		e.signal()
	}
	e.saveSlot(slotOneKey, slotValue)
}

// ApplyProfile updates device-wide values and applies them to every known port
// of the mapping.
func (e *Engine) ApplyProfile(m config.Mapping, data ProfileData) {
	now := e.now()
	e.mu.Lock()
	dev := e.devices[m.ID]
	if dev == nil || dev.onekey != m.OneKey {
		e.mu.Unlock()
		return
	}
	if data.IP != "" {
		dev.deviceIP = data.IP
	}
	if data.Version != "" {
		dev.version = data.Version
	}
	dev.profileSeen = now
	dev.lastSeen = now

	if data.Temp != nil && validTemp(*data.Temp) {
		dev.avgTemp = float32(*data.Temp)
		dev.hasAvgTemp = true
		for key, p := range e.ports {
			if key.ID == m.ID {
				putFloat32(&p.regs, RegAvgTemp, dev.avgTemp)
			}
		}
	} else if data.Temp != nil {
		e.log.Debug("ignoring invalid profile temperature", "onekey", m.OneKey, "value", *data.Temp)
	}
	if data.OutTemp != nil && validOutTemp(*data.OutTemp) {
		dev.outTemp = float32(*data.OutTemp)
		dev.hasOutTemp = true
		for key, p := range e.ports {
			if key.ID == m.ID {
				putFloat32(&p.regs, RegOutTemp, dev.outTemp)
			}
		}
	} else if data.OutTemp != nil {
		e.log.Debug("ignoring invalid profile outside temperature", "onekey", m.OneKey, "value", *data.OutTemp)
	}
	if data.Hum != nil && validHum(*data.Hum) {
		dev.hum = float32(*data.Hum)
		dev.hasHum = true
		for key, p := range e.ports {
			if key.ID == m.ID && !p.cabHum {
				putFloat32(&p.regs, RegHum, dev.hum)
			}
		}
	} else if data.Hum != nil {
		e.log.Debug("ignoring invalid profile humidity", "onekey", m.OneKey, "value", *data.Hum)
	}
	for key, p := range e.ports {
		if key.ID == m.ID {
			p.regs[RegHumStatus] = 1
			p.cabEver = true
			p.cabLast = now
		}
	}
	e.mu.Unlock()
}

// ApplyFswe updates smoke sensor registers. Only type 2 (smoke) is mapped;
// other sensor types are acknowledged but not exposed.
func (e *Engine) ApplyFswe(m config.Mapping, data FsweData) {
	if data.Type != 2 {
		return
	}
	if data.Num < 0 || data.Num > config.MaxNum {
		e.log.Warn("smoke packet with out-of-range num", "onekey", m.OneKey, "num", data.Num)
		return
	}
	now := e.now()
	e.mu.Lock()
	dev := e.devices[m.ID]
	if dev == nil || dev.onekey != m.OneKey {
		e.mu.Unlock()
		return
	}
	key := portKey{ID: m.ID, Num: data.Num}
	_, existed := e.ports[key]
	p := e.ensurePortLocked(m.ID, data.Num)
	switch data.State {
	case 0:
		p.regs[RegSmokeState] = 1
	case 1:
		p.regs[RegSmokeState] = 2
	default:
		e.log.Debug("ignoring unknown smoke state", "onekey", m.OneKey, "num", data.Num, "state", data.State)
	}
	p.regs[RegSmokeStatus] = 1
	p.smokeEver = true
	p.smokeLast = now
	dev.lastSeen = now

	changed := !existed
	slotOneKey, slotValue := "", 0
	if data.Num > dev.slots {
		dev.slots = data.Num
		e.slots[dev.onekey] = dev.slots
		slotOneKey, slotValue = dev.onekey, dev.slots
		if e.ensureUpToLocked(m.ID, dev.slots) {
			changed = true
		}
	}
	if changed {
		e.rebuildIndexLocked()
	}
	e.mu.Unlock()

	if changed {
		e.signal()
	}
	e.saveSlot(slotOneKey, slotValue)
}

// ApplyCounts pre-opens the ports implied by a module inventory packet. It
// reports false when the mapping is no longer active.
func (e *Engine) ApplyCounts(m config.Mapping, c Counts) bool {
	slot := maxInt(c.Cab, c.Smoke, c.THC)
	if slot > config.MaxNum {
		slot = config.MaxNum
	}
	now := e.now()
	e.mu.Lock()
	dev := e.devices[m.ID]
	if dev == nil || dev.onekey != m.OneKey {
		e.mu.Unlock()
		return false
	}
	dev.lastSeen = now
	slotOneKey, slotValue := "", 0
	changed := false
	if slot > dev.slots {
		dev.slots = slot
		e.slots[dev.onekey] = slot
		if e.ensureUpToLocked(m.ID, slot) {
			changed = true
			e.rebuildIndexLocked()
		}
		slotOneKey, slotValue = dev.onekey, slot
	}
	e.mu.Unlock()
	if changed {
		e.signal()
	}
	e.saveSlot(slotOneKey, slotValue)
	return true
}

// Sweep marks data-freshness registers stale when no packet has arrived within
// the configured timeout.
func (e *Engine) Sweep(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range e.ports {
		if p.regs[RegHumStatus] != 2 {
			if p.cabEver {
				if now.Sub(p.cabLast) > e.timeout {
					p.regs[RegHumStatus] = 2
				}
			} else if now.Sub(p.createdAt) > e.timeout {
				p.regs[RegHumStatus] = 2
			}
		}
		if p.regs[RegSmokeStatus] != 2 {
			if p.smokeEver {
				if now.Sub(p.smokeLast) > e.timeout {
					p.regs[RegSmokeStatus] = 2
				}
			} else if now.Sub(p.createdAt) > e.timeout {
				p.regs[RegSmokeStatus] = 2
			}
		}
	}
}

// Registers returns a consistent copy of one port's register bank.
func (e *Engine) Registers(port int) ([]uint16, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	key, ok := e.numberIndex[port]
	if !ok {
		return nil, false
	}
	p, ok := e.ports[key]
	if !ok {
		return nil, false
	}
	out := make([]uint16, RegisterCount)
	copy(out, p.regs[:])
	return out, true
}

// PortNumbers returns the sorted list of Modbus ports that should be listening.
func (e *Engine) PortNumbers() []int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]int, 0, len(e.numberIndex))
	for port := range e.numberIndex {
		out = append(out, port)
	}
	sort.Ints(out)
	return out
}

// Snapshot returns the complete state used by the admin dashboard.
func (e *Engine) Snapshot() []MappingView {
	now := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]MappingView, 0, len(e.order))
	for _, id := range e.order {
		m := e.mappings[id]
		dev := e.devices[id]
		view := MappingView{
			ID:       m.ID,
			OneKey:   m.OneKey,
			SourceIP: m.SourceIP,
			Ports:    []PortView{},
		}
		if dev != nil {
			view.Slots = dev.slots
			view.DeviceIP = dev.deviceIP
			view.DeviceVersion = dev.version
			view.LastSeenSeconds = secondsSince(now, dev.lastSeen)
		}
		for key, p := range e.ports {
			if key.ID != id {
				continue
			}
			pv := PortView{
				Num:              key.Num,
				Port:             config.PortFor(e.offset, key.ID, key.Num),
				CabStatus:        p.regs[RegHumStatus],
				SmokeStatus:      p.regs[RegSmokeStatus],
				SmokeState:       p.regs[RegSmokeState],
				Temp1:            readFloat32(&p.regs, RegTemp1),
				Temp2:            readFloat32(&p.regs, RegTemp2),
				Hum:              readFloat32(&p.regs, RegHum),
				AvgTemp:          readFloat32(&p.regs, RegAvgTemp),
				OutTemp:          readFloat32(&p.regs, RegOutTemp),
				HumFromCab:       p.cabHum,
				LastCabSeconds:   secondsSince(now, p.cabLast),
				LastSmokeSeconds: secondsSince(now, p.smokeLast),
			}
			view.Ports = append(view.Ports, pv)
		}
		sort.Slice(view.Ports, func(i, j int) bool { return view.Ports[i].Num < view.Ports[j].Num })
		out = append(out, view)
	}
	return out
}

// Timeout returns the configured data freshness timeout.
func (e *Engine) Timeout() time.Duration { return e.timeout }

// RegisterSnapshotVersion identifies the on-disk register snapshot schema.
const RegisterSnapshotVersion = 1

// RegisterSnapshot is the complete recoverable register state of the gateway.
type RegisterSnapshot struct {
	Version int              `json:"version"`
	SavedAt time.Time        `json:"saved_at"`
	Devices []DeviceSnapshot `json:"devices,omitempty"`
	Ports   []PortSnapshot   `json:"ports,omitempty"`
}

// DeviceSnapshot preserves device-wide values such as profile fallbacks.
type DeviceSnapshot struct {
	ID            uint16    `json:"id"`
	OneKey        string    `json:"onekey"`
	Slots         int       `json:"slots"`
	ProfileSeen   time.Time `json:"profile_seen"`
	LastSeen      time.Time `json:"last_seen"`
	HasHum        bool      `json:"has_hum"`
	Hum           float32   `json:"hum"`
	HasAvgTemp    bool      `json:"has_avg_temp"`
	AvgTemp       float32   `json:"avg_temp"`
	HasOutTemp    bool      `json:"has_out_temp"`
	OutTemp       float32   `json:"out_temp"`
	DeviceIP      string    `json:"device_ip,omitempty"`
	DeviceVersion string    `json:"device_version,omitempty"`
}

// PortSnapshot preserves one Modbus port's registers and freshness metadata.
type PortSnapshot struct {
	ID        uint16    `json:"id"`
	OneKey    string    `json:"onekey"`
	Num       int       `json:"num"`
	Registers []uint16  `json:"registers"`
	CreatedAt time.Time `json:"created_at"`
	CabLast   time.Time `json:"cab_last"`
	CabEver   bool      `json:"cab_ever"`
	SmokeLast time.Time `json:"smoke_last"`
	SmokeEver bool      `json:"smoke_ever"`
	CabHum    bool      `json:"cab_hum"`
}

// ExportRegisters returns a consistent copy of every device and port.
func (e *Engine) ExportRegisters() RegisterSnapshot {
	now := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()
	snapshot := RegisterSnapshot{Version: RegisterSnapshotVersion, SavedAt: now}
	snapshot.Devices = make([]DeviceSnapshot, 0, len(e.order))
	for _, id := range e.order {
		dev := e.devices[id]
		if dev == nil {
			continue
		}
		snapshot.Devices = append(snapshot.Devices, DeviceSnapshot{
			ID: id, OneKey: dev.onekey, Slots: dev.slots,
			ProfileSeen: dev.profileSeen, LastSeen: dev.lastSeen,
			HasHum: dev.hasHum, Hum: dev.hum,
			HasAvgTemp: dev.hasAvgTemp, AvgTemp: dev.avgTemp,
			HasOutTemp: dev.hasOutTemp, OutTemp: dev.outTemp,
			DeviceIP: dev.deviceIP, DeviceVersion: dev.version,
		})
	}
	snapshot.Ports = make([]PortSnapshot, 0, len(e.ports))
	for key, port := range e.ports {
		mapping := e.mappings[key.ID]
		registers := make([]uint16, RegisterCount)
		copy(registers, port.regs[:])
		snapshot.Ports = append(snapshot.Ports, PortSnapshot{
			ID: key.ID, OneKey: mapping.OneKey, Num: key.Num,
			Registers: registers, CreatedAt: port.createdAt,
			CabLast: port.cabLast, CabEver: port.cabEver,
			SmokeLast: port.smokeLast, SmokeEver: port.smokeEver,
			CabHum: port.cabHum,
		})
	}
	sort.Slice(snapshot.Ports, func(i, j int) bool {
		if snapshot.Ports[i].ID != snapshot.Ports[j].ID {
			return snapshot.Ports[i].ID < snapshot.Ports[j].ID
		}
		return snapshot.Ports[i].Num < snapshot.Ports[j].Num
	})
	return snapshot
}

// RestoreRegisters merges a persisted snapshot into the engine. Entries that
// no longer match the current mapping configuration are skipped. Freshness
// registers are recomputed from the persisted timestamps so an old snapshot
// immediately reports stale data instead of masquerading as fresh.
func (e *Engine) RestoreRegisters(snapshot RegisterSnapshot) int {
	if snapshot.Version != RegisterSnapshotVersion {
		e.log.Warn("ignoring register snapshot with unsupported version",
			"version", snapshot.Version, "want", RegisterSnapshotVersion)
		return 0
	}
	now := e.now()
	e.mu.Lock()
	changed := false
	restored := 0
	slotUpdates := make(map[string]int)

	for _, ds := range snapshot.Devices {
		dev := e.devices[ds.ID]
		if dev == nil || dev.onekey != ds.OneKey {
			continue
		}
		if !ds.ProfileSeen.IsZero() {
			dev.profileSeen = ds.ProfileSeen
		}
		if !ds.LastSeen.IsZero() {
			dev.lastSeen = ds.LastSeen
		}
		if ds.HasHum {
			dev.hasHum, dev.hum = true, ds.Hum
		}
		if ds.HasAvgTemp {
			dev.hasAvgTemp, dev.avgTemp = true, ds.AvgTemp
		}
		if ds.HasOutTemp {
			dev.hasOutTemp, dev.outTemp = true, ds.OutTemp
		}
		if ds.DeviceIP != "" {
			dev.deviceIP = ds.DeviceIP
		}
		if ds.DeviceVersion != "" {
			dev.version = ds.DeviceVersion
		}
		if ds.Slots > dev.slots {
			dev.slots = ds.Slots
			if dev.slots > config.MaxNum {
				dev.slots = config.MaxNum
			}
			e.slots[dev.onekey] = dev.slots
			slotUpdates[dev.onekey] = dev.slots
		}
	}

	for _, ps := range snapshot.Ports {
		mapping, ok := e.mappings[ps.ID]
		if !ok || mapping.OneKey != ps.OneKey {
			continue
		}
		if ps.Num < 0 || ps.Num > config.MaxNum || len(ps.Registers) != RegisterCount {
			e.log.Warn("skipping malformed register snapshot entry", "id", ps.ID, "num", ps.Num)
			continue
		}
		dev := e.devices[ps.ID]
		if dev == nil {
			continue
		}
		key := portKey{ID: ps.ID, Num: ps.Num}
		port, existed := e.ports[key]
		if !existed {
			port = e.ensurePortLocked(ps.ID, ps.Num)
			changed = true
		}
		copy(port.regs[:], ps.Registers)
		port.createdAt = ps.CreatedAt
		if port.createdAt.IsZero() {
			port.createdAt = now
		}
		port.cabLast, port.cabEver = ps.CabLast, ps.CabEver
		port.smokeLast, port.smokeEver = ps.SmokeLast, ps.SmokeEver
		port.cabHum = ps.CabHum

		switch {
		case port.cabEver:
			if now.Sub(port.cabLast) > e.timeout {
				port.regs[RegHumStatus] = 2
			} else {
				port.regs[RegHumStatus] = 1
			}
		case now.Sub(port.createdAt) > e.timeout:
			port.regs[RegHumStatus] = 2
		default:
			port.regs[RegHumStatus] = 0
		}
		switch {
		case port.smokeEver:
			if now.Sub(port.smokeLast) > e.timeout {
				port.regs[RegSmokeStatus] = 2
			} else {
				port.regs[RegSmokeStatus] = 1
			}
		case now.Sub(port.createdAt) > e.timeout:
			port.regs[RegSmokeStatus] = 2
		default:
			port.regs[RegSmokeStatus] = 0
		}

		if ps.Num > dev.slots {
			dev.slots = ps.Num
			e.slots[dev.onekey] = dev.slots
			slotUpdates[dev.onekey] = dev.slots
		}
		restored++
	}

	for _, id := range e.order {
		if e.ensureUpToLocked(id, e.devices[id].slots) {
			changed = true
		}
	}
	e.rebuildIndexLocked()
	e.mu.Unlock()

	if changed {
		e.signal()
	}
	for onekey, slot := range slotUpdates {
		e.saveSlot(onekey, slot)
	}
	return restored
}

func (e *Engine) ensurePortLocked(id uint16, num int) *portState {
	key := portKey{ID: id, Num: num}
	if p, ok := e.ports[key]; ok {
		return p
	}
	now := e.now()
	p := &portState{num: num, createdAt: now}
	putFloat32(&p.regs, RegOutTemp, defaultOutTemp)
	if dev := e.devices[id]; dev != nil {
		if dev.hasAvgTemp {
			putFloat32(&p.regs, RegAvgTemp, dev.avgTemp)
		}
		if dev.hasOutTemp {
			putFloat32(&p.regs, RegOutTemp, dev.outTemp)
		}
		if dev.hasHum {
			putFloat32(&p.regs, RegHum, dev.hum)
		}
		if !dev.profileSeen.IsZero() && now.Sub(dev.profileSeen) <= e.timeout {
			p.regs[RegHumStatus] = 1
			p.cabEver = true
			p.cabLast = dev.profileSeen
		}
	}
	e.ports[key] = p
	return p
}

func (e *Engine) ensureUpToLocked(id uint16, upTo int) bool {
	if upTo < 0 {
		return false
	}
	if upTo > config.MaxNum {
		upTo = config.MaxNum
	}
	dev := e.devices[id]
	if dev == nil {
		return false
	}
	if upTo > dev.slots {
		dev.slots = upTo
		e.slots[dev.onekey] = upTo
	}
	created := false
	for num := 1; num <= upTo; num++ {
		if _, ok := e.ports[portKey{ID: id, Num: num}]; !ok {
			e.ensurePortLocked(id, num)
			created = true
		}
	}
	return created
}

func (e *Engine) rebuildIndexLocked() {
	index := make(map[int]portKey, len(e.ports))
	for key := range e.ports {
		index[config.PortFor(e.offset, key.ID, key.Num)] = key
	}
	e.numberIndex = index
}

func (e *Engine) signal() {
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

func (e *Engine) saveSlot(onekey string, slot int) {
	if onekey == "" || slot <= 0 || e.onSlot == nil {
		return
	}
	e.onSlot(onekey, slot)
}

func secondsSince(now, then time.Time) *int64 {
	if then.IsZero() {
		return nil
	}
	v := int64(now.Sub(then).Seconds())
	if v < 0 {
		v = 0
	}
	return &v
}

func putFloat32(regs *[RegisterCount]uint16, addr int, v float32) {
	if addr < 0 || addr+1 >= RegisterCount {
		return
	}
	bits := math.Float32bits(v)
	regs[addr] = uint16(bits >> 16)
	regs[addr+1] = uint16(bits)
}

func readFloat32(regs *[RegisterCount]uint16, addr int) float32 {
	if addr < 0 || addr+1 >= RegisterCount {
		return 0
	}
	bits := uint32(regs[addr])<<16 | uint32(regs[addr+1])
	return math.Float32frombits(bits)
}

func validTemp(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= -100 && v <= 200
}

func validOutTemp(v float64) bool {
	return v == 127 || validTemp(v)
}

func validHum(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100
}

func maxInt(values ...int) int {
	best := 0
	for _, v := range values {
		if v > best {
			best = v
		}
	}
	return best
}
