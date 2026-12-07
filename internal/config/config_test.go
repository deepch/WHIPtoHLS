package config

import (
	"os"
	"strings"
	"testing"
)

func TestShippedConfig(t *testing.T) {
	data, err := os.ReadFile("../../config.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := Parse(data)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("config.json: %v %v", err, warnings)
	}
	if cfg.Server.HTTPPort != ":8083" || cfg.Server.SegmentDuration != 2 || len(cfg.Streams) == 0 {
		t.Errorf("unexpected %+v", cfg)
	}
}

func TestParse(t *testing.T) {
	for _, c := range []struct {
		name, json, err string
	}{
		{"defaults", `{"streams": {"a": {}}}`, ""},
		{"any stream", `{"server": {"any_stream": true}}`, ""},
		{"nothing to publish", `{}`, "nothing can publish"},
		{"one port and a range", `{"server": {"webrtc_port": 8443, "webrtc_port_min": 5000, "webrtc_port_max": 5100}, "streams": {"a": {}}}`, "either webrtc_port"},
		{"segment", `{"server": {"segment_duration": 60}, "streams": {"a": {}}}`, "segment_duration"},
		{"part too long", `{"server": {"segment_duration": 1, "part_duration": 2}, "streams": {"a": {}}}`, "part_duration"},
		{"ll-hls", `{"server": {"segment_duration": 1, "part_duration": 0.2}, "streams": {"a": {}}}`, ""},
		{"ports", `{"server": {"webrtc_port_min": 5000}, "streams": {"a": {}}}`, "webrtc_port_min"},
	} {
		_, _, err := Parse([]byte(c.json))
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.err)
		}
	}
	if _, w, _ := Parse([]byte(`{"server": {"htp_port": ":1"}, "streams": {"a": {}}}`)); len(w) != 1 {
		t.Errorf("unknown key: warnings %v", w)
	}
	cfg, _, _ := Parse([]byte(`{"server": {"http_port": "9000"}, "streams": {"a": {}}}`))
	if cfg.Server.HTTPPort != ":9000" {
		t.Errorf("bare port: %q", cfg.Server.HTTPPort)
	}
}
