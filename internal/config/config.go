// Package config defines the persistent configuration model, its validation
// rules and the register/port addressing scheme shared by every component.
package config

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
)

const (
	// BasePort is the first port of the Modbus port range.
	BasePort = 10000
	// PortsPerID is the number of ports reserved for a single mapping ID.
	PortsPerID = 100
	// MaxNum is the largest cabinet/sensor number addressable per ID.
	MaxNum = PortsPerID - 1
	// MinDynamicPort avoids privileged ports for generated Modbus listeners.
	MinDynamicPort = 1024
	// MaxPort is the largest valid TCP port.
	MaxPort = 65535
	// CurrentVersion is the configuration schema version.
	CurrentVersion = 1
	// DefaultListenPort is the default HTTP port (device upload + admin UI).
	DefaultListenPort = 8600
	// MaxListenPort and MinListenPort bound the HTTP listener.
	MinListenPort = 1
	MaxListenPort = 65535
)

var oneKeyPattern = regexp.MustCompile(`^[\x21-\x7E]{1,64}$`)

// Admin holds the administrator credentials. Only a password hash is stored.
type Admin struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
}

// Mapping associates a device onekey with a stable numeric ID and an optional
// source address restriction.
type Mapping struct {
	ID       uint16 `json:"id"`
	OneKey   string `json:"onekey"`
	SourceIP string `json:"source_ip,omitempty"`
}

// Config is the complete persistent configuration of the gateway.
type Config struct {
	Version    int       `json:"version"`
	ListenPort int       `json:"listen_port"`
	PortOffset int       `json:"port_offset"`
	Admin      Admin     `json:"admin"`
	Mappings   []Mapping `json:"mappings"`
}

// Default returns a configuration with the documented factory credentials.
// passwordHash must be a hash produced by the auth package.
func Default(passwordHash string) Config {
	return Config{
		Version:    CurrentVersion,
		ListenPort: DefaultListenPort,
		PortOffset: 0,
		Admin: Admin{
			Username:     "admin",
			PasswordHash: passwordHash,
		},
		Mappings: []Mapping{},
	}
}

// PortFor computes the Modbus TCP port for a mapping ID and cabinet number.
func PortFor(offset int, id uint16, num int) int {
	return BasePort + offset + int(id)*PortsPerID + num
}

// Clone returns a deep copy so callers can never mutate stored configuration.
func (c Config) Clone() Config {
	out := c
	out.Mappings = make([]Mapping, len(c.Mappings))
	copy(out.Mappings, c.Mappings)
	return out
}

// Normalize trims user supplied strings in place. It does not attempt to fix
// invalid values; Validate reports those.
func (c *Config) Normalize() {
	c.Admin.Username = strings.TrimSpace(c.Admin.Username)
	for i := range c.Mappings {
		c.Mappings[i].OneKey = strings.TrimSpace(c.Mappings[i].OneKey)
		c.Mappings[i].SourceIP = strings.TrimSpace(c.Mappings[i].SourceIP)
	}
	if c.Mappings == nil {
		c.Mappings = []Mapping{}
	}
}

// Validate returns a descriptive error when the configuration cannot be
// applied safely. It is used both when loading from disk and before saving and
// applying an update from the admin UI.
func Validate(c Config) error {
	if c.Version != CurrentVersion {
		return fmt.Errorf("unsupported config version %d (want %d)", c.Version, CurrentVersion)
	}
	if c.ListenPort < MinListenPort || c.ListenPort > MaxListenPort {
		return fmt.Errorf("listen port %d is outside %d-%d", c.ListenPort, MinListenPort, MaxListenPort)
	}
	if c.PortOffset < -50000 || c.PortOffset > 50000 {
		return fmt.Errorf("port offset %d is outside -50000..50000", c.PortOffset)
	}
	if strings.TrimSpace(c.Admin.Username) == "" {
		return fmt.Errorf("admin username must not be empty")
	}
	if len(c.Admin.PasswordHash) < 16 {
		return fmt.Errorf("admin password hash is missing or malformed")
	}

	if len(c.Mappings) > 512 {
		return fmt.Errorf("too many mappings (%d); the limit is 512", len(c.Mappings))
	}
	ids := make(map[uint16]struct{}, len(c.Mappings))
	keys := make(map[string]struct{}, len(c.Mappings))
	for i, m := range c.Mappings {
		label := fmt.Sprintf("mapping #%d", i+1)
		if m.ID < 1 {
			return fmt.Errorf("%s: id must be at least 1", label)
		}
		if _, dup := ids[m.ID]; dup {
			return fmt.Errorf("%s: duplicate id %d", label, m.ID)
		}
		ids[m.ID] = struct{}{}
		if !oneKeyPattern.MatchString(m.OneKey) {
			return fmt.Errorf("%s: onekey must be 1-64 printable characters without spaces", label)
		}
		if _, dup := keys[m.OneKey]; dup {
			return fmt.Errorf("%s: duplicate onekey %q", label, m.OneKey)
		}
		keys[m.OneKey] = struct{}{}
		if err := ValidateSourceSpec(m.SourceIP); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		for num := 0; num <= MaxNum; num++ {
			port := PortFor(c.PortOffset, m.ID, num)
			if port < MinDynamicPort || port > MaxPort {
				return fmt.Errorf("%s: computed port %d for num %d is outside %d-%d; adjust the id or port offset",
					label, port, num, MinDynamicPort, MaxPort)
			}
			if port == c.ListenPort {
				return fmt.Errorf("%s: computed port %d for num %d collides with the web listen port", label, port, num)
			}
		}
	}
	return nil
}

// ValidateSourceSpec accepts an empty value, a single IP/CIDR, or a
// comma/space separated list of them.
func ValidateSourceSpec(spec string) error {
	tokens := splitSourceSpec(spec)
	if len(tokens) > 32 {
		return fmt.Errorf("source ip list is too long (max 32 entries)")
	}
	for _, token := range tokens {
		if strings.Contains(token, "/") {
			if _, _, err := net.ParseCIDR(token); err != nil {
				return fmt.Errorf("invalid source CIDR %q", token)
			}
			continue
		}
		if net.ParseIP(token) == nil {
			return fmt.Errorf("invalid source IP %q", token)
		}
	}
	return nil
}

// SourceAllowed reports whether remoteIP passes the mapping's source
// restriction. An empty spec allows every address.
func SourceAllowed(spec, remoteIP string) bool {
	tokens := splitSourceSpec(spec)
	if len(tokens) == 0 {
		return true
	}
	ip := net.ParseIP(strings.TrimSpace(remoteIP))
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, token := range tokens {
		if strings.Contains(token, "/") {
			_, network, err := net.ParseCIDR(token)
			if err == nil && network.Contains(ip) {
				return true
			}
			continue
		}
		candidate := net.ParseIP(token)
		if candidate == nil {
			continue
		}
		if v4 := candidate.To4(); v4 != nil {
			candidate = v4
		}
		if candidate.Equal(ip) {
			return true
		}
	}
	return false
}

func splitSourceSpec(spec string) []string {
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// SortedMappings returns a copy ordered by ID for deterministic output.
func SortedMappings(in []Mapping) []Mapping {
	out := make([]Mapping, len(in))
	copy(out, in)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
