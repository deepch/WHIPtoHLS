package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deepch/WHIPtoHLS/internal/server"
	"github.com/deepch/WHIPtoHLS/internal/stream"
)

// TestEmbeddedPages renders every page from the embedded web/ directory.
func TestEmbeddedPages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := stream.NewHub(ctx, stream.Options{})
	hub.Add("demo", stream.Config{})
	hub.Add("studio", stream.Config{Token: "x"})
	web, _ := fs.Sub(webFS, "web")
	srv, err := server.New(ctx, hub, server.Options{Web: web})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	for path, want := range map[string]string{
		"/stream/player/demo":         "Waiting for the publisher",
		"/stream/player/demo?embed=1": "player.js",
		"/stream/publish/studio":      `id="token"`,
		"/stream/publish/demo":        "Start publishing",
		"/grid":                       "/stream/player/studio?embed=1",
		"/static/css/app.css":         "tailwindcss",
		"/static/js/player.js":        "hls",
		"/static/js/publish.js":       "application/sdp",
		"/static/js/hls.light.min.js": "Hls",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d, no %q", path, resp.StatusCode, want)
		}
	}
	if resp, err := http.Get(ts.URL + "/stream/publish/demo"); err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), `id="token"`) {
			t.Error("token field on a stream without a token")
		}
	}
}

// TestRun starts the binary's run with a config file and stops it with
// the context.
func TestRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"server": {"http_port": "127.0.0.1:0", "webrtc_port": 0}, "streams": {"demo": {"token": "x"}}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"-config", path}, io.Discard) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("run: %v", err)
	}
}
