// Package stream keeps one WHIP publisher per stream and packages its
// packets as HLS with vdk format/hls.
//
// A Hub holds named streams. A stream is configured (Add) or, with
// Options.AnyStream, created by its first publish and forgotten when that
// publisher leaves. A publish reserves the name while WebRTC is being
// negotiated (Reserve), then runs (Publish): it waits for the codecs, feeds
// every packet into an HLS muxer, and starts a new muxer when the
// publisher changes resolution.
//
//	hub := stream.NewHub(ctx, stream.Options{SegmentDuration: 2 * time.Second})
//	hub.Add("studio", stream.Config{Token: "secret"})
//	st, err := hub.Reserve("studio") // before the WHIP answer
//	go hub.Publish(st, session)       // after it, until the publisher leaves
//	m := st.Muxer()                   // serve the HLS, nil while not live
package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/deepch/vdk/av"
	"github.com/deepch/vdk/format/hls"
	"github.com/deepch/vdk/format/whip"
)

// Errors reported by the hub.
var (
	ErrNotFound = errors.New("stream not found")
	ErrBusy     = errors.New("stream is already being published")
	ErrNotLive  = errors.New("stream is not live")
)

// Config describes one configured stream.
type Config struct {
	// Token, when set, must come as "Authorization: Bearer <token>" on the
	// WHIP requests. The hub stores it; the server checks it.
	Token string
}

// Options tune a Hub. Zero values take the defaults.
type Options struct {
	// SegmentDuration is the minimum HLS segment length. Default 2s.
	SegmentDuration time.Duration
	// PartDuration enables Low-Latency HLS parts. 0 is plain HLS.
	PartDuration time.Duration
	// AnyStream accepts a publish to a name that was not added; such a
	// stream uses Token.
	AnyStream bool
	Token     string
}

// Session is a WHIP publisher: the part of a vdk format/whip Session the
// hub uses.
type Session interface {
	// ID is the last element of the session's Location URL.
	ID() string
	// Streams blocks until the codecs are known (H.264 SPS and PPS).
	Streams() ([]av.CodecData, error)
	// ReadPacket returns the next packet. whip.ErrCodecChanged means
	// Streams has new codecs; any other error ends the publish.
	ReadPacket() (av.Packet, error)
	Close() error
}

// Hub is the registry of streams. It is safe for concurrent use.
type Hub struct {
	ctx  context.Context
	opts Options

	mu      sync.Mutex
	streams map[string]*Stream
	wg      sync.WaitGroup
}

// NewHub creates a hub. Publishers are hung up when ctx is cancelled.
func NewHub(ctx context.Context, opts Options) *Hub {
	if opts.SegmentDuration <= 0 {
		opts.SegmentDuration = 2 * time.Second
	}
	return &Hub{ctx: ctx, opts: opts, streams: map[string]*Stream{}}
}

// Add registers a configured stream.
func (h *Hub) Add(name string, cfg Config) error {
	if !ValidName(name) {
		return fmt.Errorf("stream name %q: use letters, digits, '-', '_' and '.'", name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.streams[name]; ok {
		return fmt.Errorf("stream %q already exists", name)
	}
	h.streams[name] = &Stream{name: name, cfg: cfg}
	return nil
}

// Get returns a configured or live stream by name.
func (h *Hub) Get(name string) (*Stream, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.streams[name]
	return s, ok
}

// Token returns the bearer token a publish to name needs, and whether
// name may be published at all.
func (h *Hub) Token(name string) (string, bool) {
	if s, ok := h.Get(name); ok {
		return s.cfg.Token, true
	}
	if h.opts.AnyStream && ValidName(name) {
		return h.opts.Token, true
	}
	return "", false
}

// ValidName reports whether name can be a stream name: it is a URL path
// segment, so only [A-Za-z0-9._-], up to 64 bytes, not "." or "..".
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

// Names returns the configured and live stream names, sorted.
func (h *Hub) Names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	names := make([]string, 0, len(h.streams))
	for name := range h.streams {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Wait blocks until every publish has ended. Cancel the hub context first.
func (h *Hub) Wait() { h.wg.Wait() }

// Reserve claims a stream for a new publisher, before the WebRTC
// negotiation, so two publishers cannot race for one name. Release it if
// the negotiation fails, or pass it to Publish.
func (h *Hub) Reserve(name string) (*Stream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.streams[name]
	if !ok {
		if !h.opts.AnyStream || !ValidName(name) {
			return nil, ErrNotFound
		}
		s = &Stream{name: name, cfg: Config{Token: h.opts.Token}, ephemeral: true}
		h.streams[name] = s
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reserved {
		return nil, ErrBusy
	}
	s.reserved, s.since = true, time.Now()
	h.wg.Add(1)
	return s, nil
}

// Release gives up a reservation that never became a publish.
func (h *Hub) Release(s *Stream) {
	h.end(s)
	h.wg.Done()
}

// Publish runs a publisher of a reserved stream until it leaves or the
// hub context ends, and always closes the session.
func (h *Hub) Publish(s *Stream, sess Session) {
	defer h.wg.Done()
	defer h.end(s)
	defer sess.Close()

	s.mu.Lock()
	s.sess = sess
	s.mu.Unlock()
	stop := context.AfterFunc(h.ctx, func() { sess.Close() })
	defer stop()

	err := h.forward(s, sess)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	log.Printf("stream %q: publisher %s left after %s: %v", s.name, sess.ID(), time.Since(s.Since()).Round(time.Second), err)
}

// forward copies packets from the session into the stream's HLS muxer.
// A codec change (new SPS/PPS) starts a new muxer: the old init segment
// cannot decode the new pictures, and players reload.
func (h *Hub) forward(s *Stream, sess Session) error {
	for {
		codecs, err := sess.Streams()
		if err != nil {
			return err
		}
		m, err := hls.NewMuxer(codecs, hls.Options{SegmentDuration: h.opts.SegmentDuration, PartDuration: h.opts.PartDuration})
		if err != nil {
			return err
		}
		s.setMuxer(m)
		log.Printf("stream %q: live, codecs %s", s.name, m.Codecs())
		err = copyPackets(m, sess)
		m.Close()
		if !errors.Is(err, whip.ErrCodecChanged) {
			return err
		}
	}
}

func copyPackets(m *hls.Muxer, sess Session) error {
	for {
		pkt, err := sess.ReadPacket()
		if err != nil {
			return err
		}
		if err := m.WritePacket(pkt); err != nil {
			return err
		}
	}
}

// end clears the publisher of a stream and forgets an ephemeral one.
func (h *Hub) end(s *Stream) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s.mu.Lock()
	s.reserved, s.sess, s.muxer, s.codecs = false, nil, nil, ""
	s.mu.Unlock()
	if s.ephemeral && h.streams[s.name] == s {
		delete(h.streams, s.name)
	}
}

// Stream is one publishing point.
type Stream struct {
	name      string
	cfg       Config
	ephemeral bool

	mu       sync.Mutex
	reserved bool
	since    time.Time
	sess     Session    // nil while negotiating
	muxer    *hls.Muxer // nil until the codecs are known
	codecs   string
}

// Name is the stream name.
func (s *Stream) Name() string { return s.name }

// Token is the bearer token of the stream, "" if it is open.
func (s *Stream) Token() string { return s.cfg.Token }

// Muxer returns the HLS muxer of the live publisher, nil if none.
func (s *Stream) Muxer() *hls.Muxer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.muxer
}

// Codecs returns the RFC 6381 codecs of the live publisher, "" if none.
func (s *Stream) Codecs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.codecs
}

// Since is when the current publisher arrived.
func (s *Stream) Since() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since
}

// Session returns the current publisher, nil if none.
func (s *Stream) Session() Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess
}

func (s *Stream) setMuxer(m *hls.Muxer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muxer, s.codecs = m, m.Codecs()
}
