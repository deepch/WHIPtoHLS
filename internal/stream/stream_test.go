package stream

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/deepch/vdk/av"
	"github.com/deepch/vdk/codec"
	"github.com/deepch/vdk/codec/h264parser"
	"github.com/deepch/vdk/codec/opusparser"
	"github.com/deepch/vdk/format/whip"
)

// clip is testdata/test.h264: 2 s, 25 fps, a key frame every 10 frames.
func clip(t testing.TB) ([]av.CodecData, []av.Packet) {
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

// session is a fake WHIP session: it plays packets, then waits for Close.
// Nil codecs make Streams wait for Close too (no media). changeAt > 0
// reports whip.ErrCodecChanged before that packet.
type session struct {
	codecs   []av.CodecData
	pkts     []av.Packet
	changeAt int

	once   sync.Once
	closed chan struct{}
}

func newSession(codecs []av.CodecData, pkts []av.Packet) *session {
	return &session{codecs: codecs, pkts: pkts, closed: make(chan struct{})}
}

func (s *session) ID() string { return "s1" }

func (s *session) Streams() ([]av.CodecData, error) {
	if s.codecs == nil {
		<-s.closed
		return nil, whip.ErrProbeTimeout
	}
	return s.codecs, nil
}

func (s *session) ReadPacket() (av.Packet, error) {
	if s.changeAt > 0 && len(s.pkts) == s.changeAt {
		s.changeAt = 0
		return av.Packet{}, whip.ErrCodecChanged
	}
	if len(s.pkts) > 0 {
		p := s.pkts[0]
		s.pkts = s.pkts[1:]
		return p, nil
	}
	<-s.closed
	return av.Packet{}, io.EOF
}

func (s *session) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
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

func playlist(t *testing.T, s *Stream) string {
	t.Helper()
	m := s.Muxer()
	if m == nil {
		return ""
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/index.m3u8", nil))
	return rec.Body.String()
}

func newHub(t *testing.T, opts Options) *Hub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if opts.SegmentDuration == 0 {
		opts.SegmentDuration = 500 * time.Millisecond
	}
	h := NewHub(ctx, opts)
	t.Cleanup(func() { cancel(); h.Wait() })
	return h
}

func TestPublishMakesHLS(t *testing.T) {
	h := newHub(t, Options{})
	if err := h.Add("demo", Config{Token: "secret"}); err != nil {
		t.Fatal(err)
	}
	st, err := h.Reserve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Reserve("demo"); !errors.Is(err, ErrBusy) {
		t.Errorf("second reserve: %v", err)
	}
	codecs, pkts := clip(t)
	sess := newSession(codecs, pkts)
	go h.Publish(st, sess)

	waitFor(t, "segments", func() bool { return strings.Contains(playlist(t, st), "seg/1.m4s") })
	if !strings.HasPrefix(st.Codecs(), "avc1.") || st.Session() == nil {
		t.Errorf("codecs %q, session %v", st.Codecs(), st.Session())
	}

	sess.Close()
	waitFor(t, "publish end", func() bool { return st.Muxer() == nil && st.Session() == nil })
	if _, ok := h.Get("demo"); !ok {
		t.Error("a configured stream was forgotten")
	}
	again, err := h.Reserve("demo")
	if err != nil {
		t.Fatalf("reserve after the publisher left: %v", err)
	}
	h.Release(again)
}

func TestNames(t *testing.T) {
	h := newHub(t, Options{AnyStream: true, Token: "any"})
	for _, n := range []string{"b", "a"} {
		if err := h.Add(n, Config{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "..", "a/b", "a b", strings.Repeat("x", 65)} {
		if err := h.Add(bad, Config{}); err == nil {
			t.Errorf("Add(%q) accepted", bad)
		}
	}
	if err := h.Add("a", Config{}); err == nil {
		t.Error("duplicate accepted")
	}
	if tok, ok := h.Token("cam"); !ok || tok != "any" {
		t.Errorf("any stream token %q %v", tok, ok)
	}
	if _, ok := h.Token("a b"); ok {
		t.Error("an invalid name is publishable")
	}
	// An ephemeral stream is listed while published and forgotten after.
	st, err := h.Reserve("cam")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.Names(), ","); got != "a,b,cam" {
		t.Errorf("names %s", got)
	}
	h.Release(st)
	if got := strings.Join(h.Names(), ","); got != "a,b" {
		t.Errorf("names after release %s", got)
	}
	if _, err := h.Reserve("nope/x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("reserve invalid name: %v", err)
	}
}

func TestNotFound(t *testing.T) {
	h := newHub(t, Options{})
	if _, err := h.Reserve("cam"); !errors.Is(err, ErrNotFound) {
		t.Errorf("reserve unknown: %v", err)
	}
	if _, ok := h.Token("cam"); ok {
		t.Error("unknown stream is publishable")
	}
}

// A codec change starts a new muxer; the stream stays live.
func TestCodecChange(t *testing.T) {
	h := newHub(t, Options{})
	h.Add("demo", Config{})
	st, _ := h.Reserve("demo")
	codecs, pkts := clip(t)
	sess := newSession(codecs, pkts)
	sess.changeAt = 40 // after 10 packets (0.4 s): too short for a segment
	go h.Publish(st, sess)

	waitFor(t, "a muxer", func() bool { return st.Muxer() != nil })
	// The 40 packets after the change complete a segment in a new muxer.
	waitFor(t, "a segment after the change", func() bool { return strings.Contains(playlist(t, st), "seg/0.m4s") })
	if st.Muxer() == nil || st.Session() == nil {
		t.Error("stream ended on a codec change")
	}
}

// G.711 audio from the publisher is dropped; the video stays.
func TestG711IsDropped(t *testing.T) {
	h := newHub(t, Options{})
	h.Add("demo", Config{})
	st, _ := h.Reserve("demo")
	codecs, pkts := clip(t)
	codecs = append(codecs, codec.NewPCMAlawCodecData())
	pkts = append([]av.Packet{{Idx: 1, Data: make([]byte, 160)}}, pkts...)
	go h.Publish(st, newSession(codecs, pkts))
	waitFor(t, "segments", func() bool { return strings.Contains(playlist(t, st), "seg/0.m4s") })
	if c := st.Codecs(); !strings.HasPrefix(c, "avc1.") || strings.Contains(c, ",") {
		t.Errorf("codecs %q", c)
	}
}

// Opus is packaged so that Chrome plays it: the dOps box carries the
// input sample rate (vdk v0.0.33, deepch/vdk#151).
func TestOpus(t *testing.T) {
	h := newHub(t, Options{})
	h.Add("demo", Config{})
	st, _ := h.Reserve("demo")
	codecs, pkts := clip(t)
	go h.Publish(st, newSession(append(codecs, opusparser.NewCodecData(2)), pkts))
	waitFor(t, "live", func() bool { return st.Muxer() != nil })
	if c := st.Codecs(); c != codecs[0].(h264parser.CodecData).Tag()+",opus" {
		t.Errorf("codecs %q", c)
	}
	init := st.Muxer().Init()
	i := strings.Index(string(init), "dOps")
	if i < 0 || string(init[i+8:i+12]) != "\x00\x00\xbb\x80" {
		t.Errorf("dOps % x", init[i:])
	}
}

// Without media the publish waits until the session is closed, and the
// hub context closes it on shutdown.
func TestShutdownHangsUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHub(ctx, Options{})
	h.Add("demo", Config{})
	st, _ := h.Reserve("demo")
	sess := newSession(nil, nil)
	go h.Publish(st, sess)
	waitFor(t, "running", func() bool { return st.Session() != nil })
	cancel()
	done := make(chan struct{})
	go func() { h.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the context ended")
	}
}
