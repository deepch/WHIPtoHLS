package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/deepch/vdk/codec"
	"github.com/deepch/vdk/codec/h264parser"
	"github.com/deepch/vdk/codec/opusparser"
	"github.com/deepch/vdk/format/hls"

	"github.com/deepch/WHIPtoHLS/internal/config"
)

// clip is testdata/test.h264: 2 s, 25 fps, a key frame every 10 frames.
func clip(t *testing.T) ([]av.CodecData, []av.Packet) {
	t.Helper()
	raw, err := os.ReadFile("testdata/test.h264")
	if err != nil {
		t.Fatal(err)
	}
	var sps, pps []byte
	var pkts []av.Packet
	var au [][]byte
	key := false
	flush := func() {
		if len(au) == 0 {
			return
		}
		var b []byte
		for _, n := range au {
			b = append(append(b, 0, 0, 0, 1), n...)
		}
		pkts = append(pkts, av.Packet{IsKeyFrame: key, Data: b, Time: time.Duration(len(pkts)) * 40 * time.Millisecond})
		au, key = nil, false
	}
	nalus, _ := h264parser.SplitNALUs(raw)
	for _, n := range nalus {
		switch typ := n[0] & 0x1f; typ {
		case 9:
			flush()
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
	return []av.CodecData{cd}, pkts
}

// fakeSession plays packets, then blocks until closed. Without codecs,
// Streams blocks until closed (a publisher that never sends media).
type fakeSession struct {
	id, path string
	codecs   []av.CodecData
	pkts     chan av.Packet
	once     sync.Once
	closed   chan struct{}

	// changeAt > 0 reports errCodecChanged before packet changeAt.
	changeAt, read int
}

func (f *fakeSession) ID() string   { return f.id }
func (f *fakeSession) Path() string { return f.path }

func (f *fakeSession) Streams() ([]av.CodecData, error) {
	if f.codecs == nil {
		<-f.closed
		return nil, errors.New("no media")
	}
	return f.codecs, nil
}

func (f *fakeSession) ReadPacket() (av.Packet, error) {
	if f.changeAt > 0 && f.read == f.changeAt {
		f.changeAt = 0
		return av.Packet{}, errCodecChanged
	}
	f.read++
	select {
	case p := <-f.pkts:
		return p, nil
	case <-f.closed:
		return av.Packet{}, io.EOF
	}
}

func (f *fakeSession) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// fakeWHIP behaves like vdk format/whip.Server on the wire.
type fakeWHIP struct {
	codecs    []av.CodecData
	pkts      []av.Packet
	changeAt  int
	onPublish func(Session)

	mu       sync.Mutex
	n        int
	sessions map[string]*fakeSession
}

func (f *fakeWHIP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*") // as format/whip does
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case "DELETE":
		id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		s := f.sessions[id]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		s.Close()
		delete(f.sessions, id)
		return
	case "POST":
		if r.Header.Get("Content-Type") != "application/sdp" {
			http.Error(w, "Content-Type must be application/sdp", http.StatusUnsupportedMediaType)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(string(b), "v=0") {
			http.Error(w, "bad offer", http.StatusBadRequest)
			return
		}
		f.n++
		s := &fakeSession{id: fmt.Sprint("s", f.n), path: r.URL.Path, codecs: f.codecs, pkts: make(chan av.Packet, len(f.pkts)), closed: make(chan struct{}), changeAt: f.changeAt}
		for _, p := range f.pkts {
			s.pkts <- p
		}
		f.sessions[s.id] = s
		w.Header().Set("Location", r.URL.Path+"/"+s.id)
		w.Header().Set("Content-Type", "application/sdp")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, "v=0\r\nanswer\r\n")
		go f.onPublish(s)
	}
}

func (f *fakeWHIP) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		s.Close()
	}
	return nil
}

func newServer(t *testing.T, cfgJSON string, codecs []av.CodecData, pkts []av.Packet) (*Server, *httptest.Server) {
	t.Helper()
	cfg, _, err := config.Parse([]byte(cfgJSON))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	web := fstest.MapFS{
		"templates/player.tmpl":  {Data: []byte("player {{ .Stream }} {{ len .Streams }}")},
		"templates/publish.tmpl": {Data: []byte("publish {{ .Stream }} {{ .Token }}")},
		"templates/grid.tmpl":    {Data: []byte("grid {{ len .Streams }}")},
		"static/js/app.js":       {Data: []byte("js")},
	}
	s, err := New(ctx, Options{
		Config: cfg,
		Web:    web,
		NewWHIP: func(_ config.Server, onPublish func(Session)) WHIP {
			return &fakeWHIP{codecs: codecs, pkts: pkts, onPublish: onPublish, sessions: map[string]*fakeSession{}}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(func() {
		ts.Close()
		cancel()
		s.Wait()
	})
	return s, ts
}

func isLive(s *Server, name string) bool {
	p, _ := s.live(name)
	return p != nil
}

func do(t *testing.T, method, url, ctype, token, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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

const cfgDemo = `{"server": {"segment_duration": 0.5}, "streams": {"demo": {"token": "secret"}}}`

func TestPublishToHLS(t *testing.T) {
	codecs, pkts := clip(t)
	s, ts := newServer(t, cfgDemo, codecs, pkts)

	// Not live yet.
	if resp, _ := do(t, "GET", ts.URL+"/hls/demo/index.m3u8", "", "", ""); resp.StatusCode != 404 {
		t.Fatalf("before publish: %d", resp.StatusCode)
	}

	resp, body := do(t, "POST", ts.URL+"/whip/demo", "application/sdp", "secret", "v=0\r\noffer\r\n")
	if resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/sdp" {
		t.Errorf("answer Content-Type %q", ct)
	}
	if !strings.Contains(body, "answer") {
		t.Errorf("answer body %q", body)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/whip/demo/") {
		t.Fatalf("Location %q", loc)
	}

	// A second publisher to the same name is refused.
	if resp, _ := do(t, "POST", ts.URL+"/whip/demo", "application/sdp", "secret", "v=0\r\n"); resp.StatusCode != 409 {
		t.Errorf("second publisher: %d", resp.StatusCode)
	}

	// The clip is 2 s with a key frame every 0.4 s, so 0.5 s segments
	// complete at once.
	waitFor(t, "playlist", func() bool {
		resp, body := do(t, "GET", ts.URL+"/hls/demo/index.m3u8", "", "", "")
		return resp.StatusCode == 200 && strings.Contains(body, "#EXTM3U")
	})
	resp, body = do(t, "GET", ts.URL+"/hls/demo/index.m3u8", "", "", "")
	if !strings.Contains(body, "#EXT-X-MAP") || !strings.Contains(body, "seg/0.m4s") {
		t.Errorf("playlist:\n%s", body)
	}
	for _, f := range []string{"init.mp4", "seg/0.m4s"} {
		resp, body := do(t, "GET", ts.URL+"/hls/demo/"+f, "", "", "")
		if resp.StatusCode != 200 || len(body) < 100 {
			t.Errorf("%s: %d, %d bytes", f, resp.StatusCode, len(body))
		}
	}

	resp, body = do(t, "GET", ts.URL+"/api/streams", "", "", "")
	var list []StreamInfo
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) != 1 || !list[0].Live || !strings.HasPrefix(list[0].Codecs, "avc1.") {
		t.Errorf("api/streams: %v %s", err, body)
	}

	// DELETE needs the token too, then ends the stream.
	if resp, _ := do(t, "DELETE", ts.URL+loc, "", "", ""); resp.StatusCode != 401 {
		t.Errorf("DELETE without token: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", ts.URL+loc, "", "secret", ""); resp.StatusCode != 200 {
		t.Errorf("DELETE: %d", resp.StatusCode)
	}
	waitFor(t, "stream gone", func() bool { return !isLive(s, "demo") })
	if resp, _ := do(t, "GET", ts.URL+"/hls/demo/index.m3u8", "", "", ""); resp.StatusCode != 404 {
		t.Errorf("after hangup: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", ts.URL+loc, "", "secret", ""); resp.StatusCode != 404 {
		t.Errorf("second DELETE: %d", resp.StatusCode)
	}
}

func TestPublishRejected(t *testing.T) {
	_, ts := newServer(t, cfgDemo, nil, nil)
	for _, c := range []struct {
		name, path, ctype, token, body string
		want                           int
	}{
		{"unknown stream", "/whip/other", "application/sdp", "secret", "v=0", 404},
		{"bad name", "/whip/a%20b", "application/sdp", "secret", "v=0", 404},
		{"no token", "/whip/demo", "application/sdp", "", "v=0", 401},
		{"wrong token", "/whip/demo", "application/sdp", "nope", "v=0", 401},
		{"wrong type", "/whip/demo", "text/plain", "secret", "v=0", 415},
		{"empty", "/whip/demo", "application/sdp", "secret", "", 400},
		{"not sdp", "/whip/demo", "application/sdp", "secret", "hello", 400},
	} {
		if resp, body := do(t, "POST", ts.URL+c.path, c.ctype, c.token, c.body); resp.StatusCode != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, resp.StatusCode, body, c.want)
		}
	}
}

func TestShutdownHangsUp(t *testing.T) {
	// A publisher that never sends media keeps the name until shutdown.
	s, ts := newServer(t, `{"server": {"any_stream": true}}`, nil, nil)
	if resp, body := do(t, "POST", ts.URL+"/whip/cam1", "application/sdp", "", "v=0"); resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, body)
	}
	if !isLive(s, "cam1") {
		t.Fatal("not registered")
	}
	if resp, _ := do(t, "POST", ts.URL+"/whip/cam1", "application/sdp", "", "v=0"); resp.StatusCode != 409 {
		t.Errorf("second publisher: %d", resp.StatusCode)
	}
	// Cleanup cancels the context and Wait must return.
}

func TestCORSAndPages(t *testing.T) {
	_, ts := newServer(t, `{"server": {"cross_origin_domains": ["https://a.example"]}, "streams": {"demo": {}}}`, nil, nil)
	req, _ := http.NewRequest("OPTIONS", ts.URL+"/whip/demo", nil)
	req.Header.Set("Origin", "https://a.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://a.example" {
		t.Errorf("preflight: %d %q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}
	if !strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "Location") {
		t.Error("Location not exposed")
	}
	req.Header.Set("Origin", "https://evil.example")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("foreign preflight: %d", resp.StatusCode)
	}

	for path, want := range map[string]string{"/": "player demo 1", "/play/demo": "player demo 1", "/publish/demo": "publish demo false", "/grid": "grid 1", "/static/js/app.js": "js"} {
		if resp, body := do(t, "GET", ts.URL+path, "", "", ""); resp.StatusCode != 200 || body != want {
			t.Errorf("%s: %d %q", path, resp.StatusCode, body)
		}
	}
	if resp, _ := do(t, "GET", ts.URL+"/play/other", "", "", ""); resp.StatusCode != 404 {
		t.Errorf("unknown stream page: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "PATCH", ts.URL+"/whip/demo/x", "application/trickle-ice-sdpfrag", "", ""); resp.StatusCode != 405 {
		t.Errorf("PATCH: %d", resp.StatusCode)
	}
}

// format/whip may hand over G.711 audio; HLS drops it and keeps the video.
func TestG711IsDropped(t *testing.T) {
	codecs, pkts := clip(t)
	codecs = append(codecs, codec.NewPCMAlawCodecData())
	pkts = append([]av.Packet{{Idx: 1, Data: make([]byte, 160)}}, pkts...)
	s, ts := newServer(t, cfgDemo, codecs, pkts)
	if resp, body := do(t, "POST", ts.URL+"/whip/demo", "application/sdp", "secret", "v=0"); resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, body)
	}
	waitFor(t, "live", func() bool { _, m := s.live("demo"); return m != nil })
	_, m := s.live("demo")
	if c := m.Codecs(); !strings.HasPrefix(c, "avc1.") || strings.Contains(c, ",") {
		t.Errorf("codecs %q", c)
	}
	if resp, _ := do(t, "GET", ts.URL+"/hls/demo/seg/0.m4s", "", "", ""); resp.StatusCode != 200 {
		t.Errorf("segment: %d", resp.StatusCode)
	}
}

func TestFixOpusInit(t *testing.T) {
	m, err := hls.NewMuxer(append(clipCodecs(t), opusparser.NewCodecData(2)), hls.Options{})
	if err != nil {
		t.Fatal(err)
	}
	fixed := fixOpusInit(m.Init())
	i := bytes.Index(fixed, []byte("dOps"))
	if i < 0 || binary.BigEndian.Uint32(fixed[i+8:]) != 48000 {
		t.Fatalf("dOps not fixed: % x", fixed[i:])
	}
	if again := fixOpusInit(fixed); !bytes.Equal(again, fixed) {
		t.Error("a fixed init changed again")
	}
	if v := clipInit(t); !bytes.Equal(fixOpusInit(v), v) {
		t.Error("an init without Opus changed")
	}
}

func clipCodecs(t *testing.T) []av.CodecData {
	codecs, _ := clip(t)
	return codecs
}

func clipInit(t *testing.T) []byte {
	m, err := hls.NewMuxer(clipCodecs(t), hls.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return m.Init()
}

// A codec change starts a new muxer; the stream stays live and the new
// muxer makes segments from the packets after the change.
func TestCodecChange(t *testing.T) {
	codecs, pkts := clip(t)
	cfg, _, _ := config.Parse([]byte(cfgDemo))
	ctx, cancel := context.WithCancel(context.Background())
	s, err := New(ctx, Options{Config: cfg, NewWHIP: func(_ config.Server, onPublish func(Session)) WHIP {
		return &fakeWHIP{codecs: codecs, pkts: pkts, changeAt: 10, onPublish: onPublish, sessions: map[string]*fakeSession{}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer func() { ts.Close(); cancel(); s.Wait() }()
	if resp, body := do(t, "POST", ts.URL+"/whip/demo", "application/sdp", "secret", "v=0"); resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, body)
	}
	// The first 10 packets (0.4 s) cannot complete a 0.5 s segment; the 40
	// after the change (key frames every 0.4 s) complete one in the new
	// muxer.
	waitFor(t, "a segment after the change", func() bool {
		resp, body := do(t, "GET", ts.URL+"/hls/demo/index.m3u8", "", "", "")
		return resp.StatusCode == 200 && strings.Contains(body, "seg/0.m4s")
	})
	if !isLive(s, "demo") {
		t.Error("stream ended on a codec change")
	}
}
