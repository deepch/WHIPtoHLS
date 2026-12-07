package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/deepch/vdk/av"
	"github.com/deepch/vdk/codec/h264parser"
	"github.com/deepch/vdk/format/whip"

	"github.com/deepch/WHIPtoHLS/internal/stream"
)

// clip is ../stream/testdata/test.h264: 2 s, 25 fps, a key frame every 10
// frames. It returns the codecs and packets, and the raw Annex B access
// units (SPS and PPS in front of key frames) for a real publisher.
func clip(t testing.TB) ([]av.CodecData, []av.Packet, [][]byte) {
	t.Helper()
	raw, err := os.ReadFile("../stream/testdata/test.h264")
	if err != nil {
		t.Fatal(err)
	}
	var sps, pps, cur []byte
	var pkts []av.Packet
	var aus, au [][]byte
	key := false
	flush := func() {
		if len(au) > 0 {
			var b []byte
			for _, n := range au {
				b = append(append(b, 0, 0, 0, 1), n...)
			}
			pkts = append(pkts, av.Packet{IsKeyFrame: key, Data: b, Time: time.Duration(len(pkts)) * 40 * time.Millisecond})
		}
		if len(cur) > 0 {
			aus = append(aus, cur)
		}
		au, key, cur = nil, false, nil
	}
	nalus, _ := h264parser.SplitNALUs(raw)
	for _, n := range nalus {
		typ := n[0] & 0x1f
		if typ == 9 {
			flush()
		}
		cur = append(append(cur, 0, 0, 0, 1), n...)
		switch typ {
		case 7:
			sps = n
		case 8:
			pps = n
		case 1, 5:
			key = key || typ == 5
			au = append(au, n)
		}
	}
	flush()
	cd, err := h264parser.NewCodecDataFromSPSAndPPS(sps, pps)
	if err != nil {
		t.Fatal(err)
	}
	return []av.CodecData{cd}, pkts, aus
}

// session is a fake publisher: it plays packets, then waits for Close.
type session struct {
	id     string
	codecs []av.CodecData
	pkts   []av.Packet
	once   sync.Once
	closed chan struct{}
}

func (s *session) ID() string                       { return s.id }
func (s *session) Streams() ([]av.CodecData, error) { return s.codecs, nil }
func (s *session) Close() error                     { s.once.Do(func() { close(s.closed) }); return nil }
func (s *session) ReadPacket() (av.Packet, error) {
	if len(s.pkts) > 0 {
		p := s.pkts[0]
		s.pkts = s.pkts[1:]
		return p, nil
	}
	<-s.closed
	return av.Packet{}, io.EOF
}

// fakeWHIP stands in for the vdk WHIP server: it records requests,
// refuses POSTs (a real session needs WebRTC, see e2e_test.go) and ends
// sessions on DELETE.
type fakeWHIP struct {
	mu       sync.Mutex
	requests []string
	hangup   func()
}

func (f *fakeWHIP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	w.Header().Set("Access-Control-Allow-Origin", "*") // as format/whip does
	if r.Method == http.MethodDelete {
		if f.hangup != nil {
			f.hangup()
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Error(w, "bad offer", http.StatusBadRequest)
}

func (f *fakeWHIP) Close() error { return nil }

var web = fstest.MapFS{
	"templates/index.tmpl":   {Data: []byte("index")},
	"templates/player.tmpl":  {Data: []byte("player {{ .Stream }} {{ len .Streams }} {{ .Embed }}")},
	"templates/publish.tmpl": {Data: []byte("publish {{ .Stream }} {{ .Token }}")},
	"templates/grid.tmpl":    {Data: []byte("grid {{ range .Streams }}{{ . }} {{ end }}")},
	"static/js/app.js":       {Data: []byte("js")},
}

type env struct {
	hub  *stream.Hub
	whip *fakeWHIP
	ts   *httptest.Server
}

func newEnv(t *testing.T, hopts stream.Options, opts Options, streams map[string]string) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if hopts.SegmentDuration == 0 {
		hopts.SegmentDuration = 500 * time.Millisecond
	}
	hub := stream.NewHub(ctx, hopts)
	for name, token := range streams {
		if err := hub.Add(name, stream.Config{Token: token}); err != nil {
			t.Fatal(err)
		}
	}
	e := &env{hub: hub, whip: &fakeWHIP{}}
	opts.NewWHIP = func(whip.Options) WHIP { return e.whip }
	if opts.Web == nil {
		opts.Web = web
	}
	srv, err := New(ctx, hub, opts)
	if err != nil {
		t.Fatal(err)
	}
	e.ts = httptest.NewServer(srv)
	t.Cleanup(func() { e.ts.Close(); cancel(); hub.Wait() })
	return e
}

// live publishes the clip to a stream directly through the hub.
func (e *env) live(t *testing.T, name string) *session {
	t.Helper()
	st, err := e.hub.Reserve(name)
	if err != nil {
		t.Fatal(err)
	}
	codecs, pkts, _ := clip(t)
	sess := &session{id: "s1", codecs: codecs, pkts: pkts, closed: make(chan struct{})}
	go e.hub.Publish(st, sess)
	waitFor(t, "live", func() bool { return st.Muxer() != nil })
	return sess
}

func do(t *testing.T, method, url string, header map[string]string, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var sdp = map[string]string{"Content-Type": "application/sdp", "Authorization": "Bearer secret"}

func TestPublishRefused(t *testing.T) {
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": "secret", "open": ""})
	for _, c := range []struct {
		name, path, token string
		want              int
	}{
		{"unknown stream", "/whip/other", "secret", 404},
		{"bad name", "/whip/a%20b", "secret", 404},
		{"no token", "/whip/demo", "", 401},
		{"wrong token", "/whip/demo", "nope", 401},
		{"refused by WHIP", "/whip/demo", "secret", 400},
		{"open stream, refused by WHIP", "/whip/open", "", 400},
	} {
		h := map[string]string{"Content-Type": "application/sdp"}
		if c.token != "" {
			h["Authorization"] = "Bearer " + c.token
		}
		resp, body := do(t, "POST", e.ts.URL+c.path, h, "v=0")
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, resp.StatusCode, body, c.want)
		}
		if c.want == 401 && resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate", c.name)
		}
	}
	// A refused offer releases the name, and only checked requests reach
	// the WHIP server.
	if st, err := e.hub.Reserve("demo"); err != nil {
		t.Errorf("reservation kept after a refused offer: %v", err)
	} else {
		e.hub.Release(st)
	}
	if got := strings.Join(e.whip.requests, ","); got != "POST /whip/demo,POST /whip/open" {
		t.Errorf("WHIP server got %s", got)
	}
}

func TestPublishBusy(t *testing.T) {
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": "secret"})
	e.live(t, "demo")
	if resp, _ := do(t, "POST", e.ts.URL+"/whip/demo", sdp, "v=0"); resp.StatusCode != 409 {
		t.Errorf("second publisher: %d", resp.StatusCode)
	}
}

func TestHLS(t *testing.T) {
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": "", "idle": ""})
	if resp, _ := do(t, "GET", e.ts.URL+"/hls/demo/index.m3u8", nil, ""); resp.StatusCode != 404 {
		t.Errorf("before publish: %d", resp.StatusCode)
	}
	e.live(t, "demo")
	var playlist string
	waitFor(t, "segments", func() bool {
		resp, body := do(t, "GET", e.ts.URL+"/hls/demo/index.m3u8", nil, "")
		playlist = body
		return resp.StatusCode == 200 && strings.Contains(body, "seg/1.m4s")
	})
	if !strings.Contains(playlist, `#EXT-X-MAP:URI="init.mp4"`) {
		t.Errorf("playlist:\n%s", playlist)
	}
	for _, f := range []string{"init.mp4", "seg/0.m4s"} {
		resp, body := do(t, "GET", e.ts.URL+"/hls/demo/"+f, nil, "")
		if resp.StatusCode != 200 || len(body) < 100 {
			t.Errorf("%s: %d, %d bytes", f, resp.StatusCode, len(body))
		}
	}
	for _, path := range []string{"/hls/idle/index.m3u8", "/hls/nope/index.m3u8"} {
		if resp, _ := do(t, "GET", e.ts.URL+path, nil, ""); resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}

	resp, body := do(t, "GET", e.ts.URL+"/api/streams", nil, "")
	var list []StreamInfo
	if err := json.Unmarshal([]byte(body), &list); err != nil || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("api/streams: %v %s", err, body)
	}
	if len(list) != 2 || list[0].Name != "demo" || !list[0].Live || !strings.HasPrefix(list[0].Codecs, "avc1.") || list[1].Live {
		t.Errorf("api/streams: %s", body)
	}
}

func TestHangup(t *testing.T) {
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": "secret"})
	sess := e.live(t, "demo")
	e.whip.hangup = func() { sess.Close() }
	auth := map[string]string{"Authorization": "Bearer secret"}
	if resp, _ := do(t, "DELETE", e.ts.URL+"/whip/demo/other", auth, ""); resp.StatusCode != 404 {
		t.Errorf("wrong session: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", e.ts.URL+"/whip/demo/s1", nil, ""); resp.StatusCode != 401 {
		t.Errorf("no token: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", e.ts.URL+"/whip/demo/s1", auth, ""); resp.StatusCode != 200 {
		t.Errorf("DELETE: %d", resp.StatusCode)
	}
	st, _ := e.hub.Get("demo")
	waitFor(t, "publisher gone", func() bool { return st.Session() == nil })
	if resp, _ := do(t, "DELETE", e.ts.URL+"/whip/demo/s1", auth, ""); resp.StatusCode != 404 {
		t.Errorf("second DELETE: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "PATCH", e.ts.URL+"/whip/demo/s1", nil, ""); resp.StatusCode != 405 {
		t.Errorf("PATCH: %d", resp.StatusCode)
	}
}

func TestCORS(t *testing.T) {
	// Any origin by default.
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": ""})
	resp, _ := do(t, "POST", e.ts.URL+"/whip/demo", map[string]string{"Content-Type": "application/sdp", "Origin": "https://a.example"}, "v=0")
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" || resp.Header.Get("Access-Control-Expose-Headers") != "Location" {
		t.Errorf("default CORS: %v", resp.Header)
	}

	e = newEnv(t, stream.Options{}, Options{CORSOrigins: []string{"https://a.example"}}, map[string]string{"demo": ""})
	resp, _ = do(t, "OPTIONS", e.ts.URL+"/whip/demo", map[string]string{"Origin": "https://a.example"}, "")
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://a.example" || resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if !strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "DELETE") {
		t.Errorf("methods %q", resp.Header.Get("Access-Control-Allow-Methods"))
	}
	// The WHIP server sets "*" itself; config.json wins.
	resp, _ = do(t, "POST", e.ts.URL+"/whip/demo", map[string]string{"Content-Type": "application/sdp", "Origin": "https://evil.example"}, "v=0")
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("foreign origin allowed: %q", got)
	}
}

func TestPages(t *testing.T) {
	e := newEnv(t, stream.Options{}, Options{}, map[string]string{"demo": "", "studio": "x"})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(e.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/stream/player/demo" {
		t.Errorf("/: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for path, want := range map[string]string{
		"/stream/player/demo":         "player demo 2 false",
		"/stream/player/demo?embed=1": "player demo 2 true",
		"/stream/publish/studio":      "publish studio true",
		"/stream/publish/demo":        "publish demo false",
		"/grid":                       "grid demo studio ",
		"/grid?streams=studio,nope":   "grid studio ",
		"/static/js/app.js":           "js",
	} {
		if resp, body := do(t, "GET", e.ts.URL+path, nil, ""); resp.StatusCode != 200 || body != want {
			t.Errorf("%s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	for _, path := range []string{"/stream/player/other", "/stream/publish/a%20b"} {
		if resp, _ := do(t, "GET", e.ts.URL+path, nil, ""); resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}

	// Without streams, / is the empty page; any_stream opens any name.
	e = newEnv(t, stream.Options{AnyStream: true}, Options{}, nil)
	if resp, body := do(t, "GET", e.ts.URL+"/", nil, ""); resp.StatusCode != 200 || body != "index" {
		t.Errorf("/ without streams: %d %q", resp.StatusCode, body)
	}
	if resp, body := do(t, "GET", e.ts.URL+"/stream/player/cam", nil, ""); resp.StatusCode != 200 || body != "player cam 0 false" {
		t.Errorf("any_stream page: %d %q", resp.StatusCode, body)
	}
}
