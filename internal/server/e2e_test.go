package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/deepch/WHIPtoHLS/internal/stream"
)

// TestEndToEnd publishes H.264 over real WebRTC, through the vdk WHIP
// server, and reads the HLS segments back.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("real WebRTC")
	}
	endToEnd(t, Options{})
}

// TestEndToEndOnePort does the same with every peer on one port
// (config webrtc_port).
func TestEndToEndOnePort(t *testing.T) {
	if testing.Short() {
		t.Skip("real WebRTC")
	}
	udpMux, tcpMux, err := ListenICE(0)
	if err != nil {
		t.Fatal(err)
	}
	defer udpMux.Close()
	defer tcpMux.Close()
	endToEnd(t, Options{ICEUDPMux: udpMux, ICETCPMux: tcpMux})
}

func endToEnd(t *testing.T, opts Options) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := stream.NewHub(ctx, stream.Options{SegmentDuration: 500 * time.Millisecond})
	hub.Add("demo", stream.Config{Token: "secret"})
	opts.KeyFrameInterval = 500 * time.Millisecond
	srv, err := New(ctx, hub, opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer func() { ts.Close(); cancel(); hub.Wait() }()

	// The publisher: a pion peer sending the clip at 25 fps, like OBS.
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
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

	resp, answer := do(t, "POST", ts.URL+"/whip/demo", sdp, pc.LocalDescription().SDP)
	if resp.StatusCode != 201 {
		t.Fatalf("publish: %d %s", resp.StatusCode, answer)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	_, _, aus := clip(t)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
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

	var playlist string
	deadline := time.Now().Add(20 * time.Second)
	for {
		r, body := do(t, "GET", ts.URL+"/hls/demo/index.m3u8", nil, "")
		if r.StatusCode == 200 && strings.Contains(body, "seg/1.m4s") {
			playlist = body
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no HLS segments from the WHIP publisher")
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("playlist:\n%s", playlist)
	for _, f := range []string{"init.mp4", "seg/0.m4s", "seg/1.m4s"} {
		r, body := do(t, "GET", ts.URL+"/hls/demo/"+f, nil, "")
		if r.StatusCode != 200 || len(body) < 100 {
			t.Errorf("%s: %d, %d bytes", f, r.StatusCode, len(body))
		}
		if f != "init.mp4" && !strings.Contains(body, "moof") {
			t.Errorf("%s: no moof box", f)
		}
	}

	// Hang up with DELETE; the stream goes idle.
	if r, _ := do(t, "DELETE", ts.URL+resp.Header.Get("Location"), map[string]string{"Authorization": "Bearer secret"}, ""); r.StatusCode != 200 {
		t.Errorf("DELETE: %d", r.StatusCode)
	}
	st, _ := hub.Get("demo")
	waitFor(t, "stream idle", func() bool { return st.Session() == nil })
}
