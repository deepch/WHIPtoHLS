package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/deepch/vdk/codec/h264parser"
	"github.com/deepch/vdk/format/whip"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/deepch/WHIPtoHLS/internal/config"
)

func loopback(se *webrtc.SettingEngine) {
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEMulticastDNSMode(0)
}

// accessUnits is testdata/test.h264 split into Annex B access units, SPS
// and PPS kept in front of key frames as an encoder sends them.
func accessUnits(t *testing.T) [][]byte {
	raw, err := os.ReadFile("testdata/test.h264")
	if err != nil {
		t.Fatal(err)
	}
	var aus [][]byte
	var cur []byte
	nalus, _ := h264parser.SplitNALUs(raw)
	for _, n := range nalus {
		if n[0]&0x1f == 9 && len(cur) > 0 {
			aus, cur = append(aus, cur), nil
		}
		cur = append(append(cur, 0, 0, 0, 1), n...)
	}
	return append(aus, cur)
}

// TestEndToEnd publishes H.264 over real WebRTC through vdk format/whip
// and reads the HLS segments back.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("WebRTC on loopback")
	}
	cfg, _, err := config.Parse([]byte(`{"server": {"segment_duration": 0.5}, "streams": {"demo": {"token": "secret"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := New(ctx, Options{Config: cfg, NewWHIP: func(_ config.Server, onPublish func(Session)) WHIP {
		return whip.NewServer(whip.Options{
			OnPublish:     func(s *whip.Session) { onPublish(s) },
			NoDefaultSTUN: true,
			Configure:     loopback,
		})
	}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer func() { ts.Close(); cancel(); s.Wait() }()

	// The publisher: a pion peer sending the clip at 25 fps, like OBS.
	se := webrtc.SettingEngine{}
	loopback(&se)
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	track, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "e2e")
	if _, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
		t.Fatal(err)
	}
	offer, _ := pc.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-gathered

	resp, answer := do(t, "POST", ts.URL+"/whip/demo", "application/sdp", "secret", pc.LocalDescription().SDP)
	if resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, answer)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		aus := accessUnits(t)
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			track.WriteSample(media.Sample{Data: aus[i%len(aus)], Duration: 40 * time.Millisecond})
		}
	}()

	deadline := time.Now().Add(20 * time.Second)
	var playlist string
	for {
		r, err := http.Get(ts.URL + "/hls/demo/index.m3u8")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode == 200 && strings.Contains(string(b), "seg/1.m4s") {
				playlist = string(b)
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no HLS segments from the WHIP publisher")
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("playlist:\n%s", playlist)
	for _, f := range []string{"init.mp4", "seg/0.m4s", "seg/1.m4s"} {
		r, body := do(t, "GET", ts.URL+"/hls/demo/"+f, "", "", "")
		if r.StatusCode != 200 || len(body) < 100 {
			t.Errorf("%s: %d, %d bytes", f, r.StatusCode, len(body))
		}
		if f != "init.mp4" && !strings.Contains(body, "moof") {
			t.Errorf("%s: no moof box", f)
		}
	}

	// Hang up with DELETE; the stream goes away.
	if r, _ := do(t, "DELETE", ts.URL+resp.Header.Get("Location"), "", "secret", ""); r.StatusCode != 200 {
		t.Errorf("DELETE: %d", r.StatusCode)
	}
	waitFor(t, "stream gone", func() bool { return !isLive(s, "demo") })
}
