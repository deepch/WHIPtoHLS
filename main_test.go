package main

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deepch/WHIPtoHLS/internal/config"
	"github.com/deepch/WHIPtoHLS/internal/server"
)

// TestEmbeddedPages renders every page from the embedded web/ directory.
func TestEmbeddedPages(t *testing.T) {
	cfg, _, err := config.Parse([]byte(`{"streams": {"demo": {}, "studio": {"token": "x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	web, _ := fs.Sub(webFS, "web")
	srv, err := server.New(ctx, server.Options{Config: cfg, Web: web})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	for path, want := range map[string]string{
		"/play/demo":                  "Waiting for the publisher",
		"/play/demo?embed=1":          "player.js",
		"/publish/studio":             `id="token"`,
		"/publish/demo":               "Start publishing",
		"/grid":                       "/play/studio?embed=1",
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
	if resp, err := http.Get(ts.URL + "/publish/demo"); err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), `id="token"`) {
			t.Error("token field on a stream without a token")
		}
	}
}
