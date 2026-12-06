// Package config loads the server settings and the list of streams.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Config is the content of config.json.
type Config struct {
	Server  Server            `json:"server"`
	Streams map[string]Stream `json:"streams"`
}

// Server holds the HTTP, WebRTC and HLS settings.
type Server struct {
	// HTTPPort is the listen address, ":8083" or "127.0.0.1:8083".
	// A bare port such as "8083" is accepted too.
	HTTPPort string `json:"http_port"`
	// ICEServers are STUN/TURN URLs the server gathers candidates with.
	ICEServers    []string `json:"ice_servers"`
	ICEUsername   string   `json:"ice_username"`
	ICECredential string   `json:"ice_credential"`
	// ICECandidates are public IPs announced as host candidates (1:1 NAT,
	// Docker bridge network, cloud VMs).
	ICECandidates []string `json:"ice_candidates"`
	// WebRTCPortMin and WebRTCPortMax limit the UDP ports used for media.
	WebRTCPortMin uint16 `json:"webrtc_port_min"`
	WebRTCPortMax uint16 `json:"webrtc_port_max"`
	// SegmentDuration is the minimum HLS segment length in seconds; a
	// segment ends at the first key frame after it. Default 2.
	SegmentDuration float64 `json:"segment_duration"`
	// PartDuration enables Low-Latency HLS with parts of this many
	// seconds. 0 is plain HLS. Default 0.
	PartDuration float64 `json:"part_duration"`
	// CrossOriginDomains lists origins allowed by CORS. Empty means any
	// origin, without credentials.
	CrossOriginDomains []string `json:"cross_origin_domains"`
	// AnyStream accepts a publish to a name that is not in streams. Such
	// a stream has no token unless Token is set.
	AnyStream bool `json:"any_stream"`
	// Token is the bearer token for streams not listed in streams.
	Token string `json:"token"`
}

// Stream is one publishing point.
type Stream struct {
	// Token, when set, must come as "Authorization: Bearer <token>" on
	// the WHIP POST.
	Token string `json:"token"`
}

// DefaultAddr is used when no listen address is configured.
const DefaultAddr = ":8083"

// Load reads and validates a JSON config file. Unknown keys are not an
// error, they are returned as warnings so a typo does not go unnoticed.
func Load(path string) (*Config, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return Parse(data)
}

// Parse decodes and validates config JSON.
func Parse(data []byte) (*Config, []string, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, nil, fmt.Errorf("config: %w", err)
	}
	var warnings []string
	strict := json.NewDecoder(bytes.NewReader(data))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&Config{}); err != nil {
		warnings = append(warnings, "config: "+err.Error())
	}
	if err := cfg.Normalize(); err != nil {
		return nil, warnings, err
	}
	return &cfg, warnings, nil
}

// Normalize fills defaults and checks the values.
func (c *Config) Normalize() error {
	c.Server.HTTPPort = NormalizeAddr(c.Server.HTTPPort)
	if c.Streams == nil {
		c.Streams = map[string]Stream{}
	}
	if c.Server.SegmentDuration == 0 {
		c.Server.SegmentDuration = 2
	}
	var errs []error
	lo, hi := c.Server.WebRTCPortMin, c.Server.WebRTCPortMax
	if (lo == 0) != (hi == 0) || lo > hi || (lo != 0 && lo == hi) {
		errs = append(errs, fmt.Errorf("config: webrtc_port_min (%d) and webrtc_port_max (%d) must be set together and min < max", lo, hi))
	}
	if c.Server.SegmentDuration < 0.5 || c.Server.SegmentDuration > 30 {
		errs = append(errs, fmt.Errorf("config: segment_duration %v must be between 0.5 and 30 seconds", c.Server.SegmentDuration))
	}
	if p := c.Server.PartDuration; p < 0 || (p > 0 && (p < 0.1 || p > c.Server.SegmentDuration)) {
		errs = append(errs, fmt.Errorf("config: part_duration %v must be 0, or between 0.1 and segment_duration", p))
	}
	if len(c.Streams) == 0 && !c.Server.AnyStream {
		errs = append(errs, errors.New("config: no streams and any_stream is false, nothing can publish"))
	}
	for name := range c.Streams {
		if !ValidName(name) {
			errs = append(errs, fmt.Errorf("config: stream name %q: use letters, digits, '-', '_' and '.'", name))
		}
	}
	return errors.Join(errs...)
}

// ValidName reports whether name can be a stream name: it becomes a URL
// path segment, so only [A-Za-z0-9._-], up to 64 bytes, not "." or "..".
func ValidName(name string) bool {
	if name == "" || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// NormalizeAddr turns "8083" into ":8083" and "" into DefaultAddr.
func NormalizeAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return DefaultAddr
	}
	if !strings.Contains(addr, ":") {
		return ":" + addr
	}
	return addr
}
