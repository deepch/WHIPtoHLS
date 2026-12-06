// Package server is the HTTP side: the WHIP endpoint that takes a
// WebRTC publisher in, the HLS endpoint that browsers play, and the pages.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/deepch/vdk/av"
	"github.com/deepch/vdk/format/hls"

	"github.com/deepch/WHIPtoHLS/internal/config"
)

// Session is one WHIP publisher as the server uses it: the part of a vdk
// format/whip Session it needs.
type Session interface {
	// ID is the last element of the session's Location URL.
	ID() string
	// Path is the URL path the offer was POSTed to, "/whip/{name}".
	Path() string
	// Streams blocks until the codecs of the published tracks are known
	// (for H.264, until SPS and PPS arrived).
	Streams() ([]av.CodecData, error)
	// ReadPacket returns the next packet; an error ends the publish.
	ReadPacket() (av.Packet, error)
	// Close hangs up the peer and unblocks Streams and ReadPacket.
	Close() error
}

// WHIP is the WHIP endpoint: an http.Handler for POST and DELETE that
// calls onPublish for every session it answered.
type WHIP interface {
	http.Handler
	Close() error
}

// Options configure the server.
type Options struct {
	Config *config.Config
	// Web holds the pages and static/. Nil serves the API only.
	Web fs.FS
	// NewWHIP creates the WHIP endpoint. Default is vdk format/whip
	// (whip.go).
	NewWHIP func(c config.Server, onPublish func(Session)) WHIP
}

// Server serves HTTP. Create it with New.
type Server struct {
	opts Options
	cfg  *config.Config
	whip WHIP
	mux  *http.ServeMux

	mu      sync.Mutex
	streams map[string]*publish // name -> publisher, or a reservation
	wg      sync.WaitGroup
}

// publish is one WHIP session feeding one HLS muxer. Between the POST
// and OnPublish it is a reservation of the name with a nil session.
type publish struct {
	mu      sync.Mutex
	sess    Session
	started time.Time
	hls     *hls.Muxer // nil until codecs are known
	codecs  string
}

// New builds the handler. Publishers are hung up when ctx is cancelled.
func New(ctx context.Context, opts Options) (*Server, error) {
	if opts.Config == nil {
		return nil, errors.New("server: no config")
	}
	if opts.NewWHIP == nil {
		opts.NewWHIP = newWHIP
	}
	s := &Server{opts: opts, cfg: opts.Config, mux: http.NewServeMux(), streams: map[string]*publish{}}
	s.whip = opts.NewWHIP(opts.Config.Server, s.onPublish)

	s.mux.HandleFunc("POST /whip/{name}", s.handlePublish)
	s.mux.HandleFunc("DELETE /whip/{name}/{id}", s.handleHangup)
	s.mux.HandleFunc("PATCH /whip/{name}/{id}", func(w http.ResponseWriter, r *http.Request) {
		// Trickle ICE and ICE restarts are optional in WHIP; the answer
		// already carries every candidate.
		http.Error(w, "trickle ICE is not supported", http.StatusMethodNotAllowed)
	})
	s.mux.HandleFunc("GET /hls/{name}/{file...}", s.handleHLS)
	s.mux.HandleFunc("GET /api/streams", s.handleList)

	go func() {
		<-ctx.Done()
		s.whip.Close()
	}()

	if opts.Web != nil {
		static, err := fs.Sub(opts.Web, "static")
		if err != nil {
			return nil, err
		}
		s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
		page := func(file string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if n := r.PathValue("name"); n != "" && !config.ValidName(n) {
					http.NotFound(w, r)
					return
				}
				b, err := fs.ReadFile(opts.Web, file)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write(b)
			}
		}
		s.mux.HandleFunc("GET /{$}", page("index.html"))
		s.mux.HandleFunc("GET /play/{name}", page("player.html"))
		s.mux.HandleFunc("GET /publish/{name}", page("publish.html"))
	}
	return s, nil
}

// Wait returns when every publisher has ended.
func (s *Server) Wait() { s.wg.Wait() }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.cors(w, r) {
		return
	}
	s.mux.ServeHTTP(w, r)
}

// corsOrigin is the Access-Control-Allow-Origin for an Origin, "" if the
// origin is not allowed.
func (s *Server) corsOrigin(origin string) string {
	allowed := s.cfg.Server.CrossOriginDomains
	switch {
	case origin == "":
		return ""
	case len(allowed) == 0:
		return "*"
	case slices.Contains(allowed, origin):
		return origin
	}
	return ""
}

// cors sets the CORS headers and answers preflight requests. WHIP clients
// in a browser on another origin need it, and so do HLS players.
func (s *Server) cors(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	allow := s.corsOrigin(origin)
	if origin != "" && allow == "" {
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	}
	if allow != "" {
		w.Header().Set("Access-Control-Allow-Origin", allow)
		if allow != "*" {
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Expose-Headers", "Location")
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// token returns the bearer token a stream needs and whether the stream
// may be published at all.
func (s *Server) token(name string) (string, bool) {
	if c, ok := s.cfg.Streams[name]; ok {
		return c.Token, true
	}
	if s.cfg.Server.AnyStream && config.ValidName(name) {
		return s.cfg.Server.Token, true
	}
	return "", false
}

func authorized(r *http.Request, token string) bool {
	if token == "" {
		return true
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1
}

// handlePublish checks the stream name and its token, reserves the name
// and hands the offer to the WHIP endpoint.
func (s *Server) handlePublish(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	token, ok := s.token(name)
	if !ok {
		http.Error(w, "unknown stream", http.StatusNotFound)
		return
	}
	if !authorized(r, token) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="whip"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	p := &publish{started: time.Now()}
	s.mu.Lock()
	if _, busy := s.streams[name]; busy {
		s.mu.Unlock()
		http.Error(w, "stream is already being published", http.StatusConflict)
		return
	}
	s.streams[name] = p
	s.mu.Unlock()

	rw := &statusWriter{ResponseWriter: w, allow: s.corsOrigin(r.Header.Get("Origin"))}
	s.wg.Add(1) // done by onPublish
	s.whip.ServeHTTP(rw, r)
	if rw.status != http.StatusCreated {
		s.wg.Done()
		s.remove(name, p)
		log.Printf("%s: publish from %s rejected: %d", name, r.RemoteAddr, rw.status)
	}
}

// statusWriter records the status of the WHIP response and keeps the
// server's CORS policy over the endpoint's own headers.
type statusWriter struct {
	http.ResponseWriter
	status int
	allow  string
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		h := w.Header()
		h.Del("Access-Control-Allow-Origin")
		h.Del("Access-Control-Allow-Methods")
		h.Del("Access-Control-Allow-Headers")
		if w.allow != "" {
			h.Set("Access-Control-Allow-Origin", w.allow)
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// onPublish runs for every answered session: it takes the reservation
// made by handlePublish and feeds the packets into a new HLS muxer until
// the publisher goes away.
func (s *Server) onPublish(sess Session) {
	defer s.wg.Done()
	defer sess.Close()

	name := strings.TrimPrefix(sess.Path(), "/whip/")
	s.mu.Lock()
	p := s.streams[name]
	if p == nil || p.sess != nil {
		s.mu.Unlock()
		log.Printf("%s: session %s has no reservation, closing", name, sess.ID())
		return
	}
	p.mu.Lock()
	p.sess = sess
	p.mu.Unlock()
	s.mu.Unlock()
	defer s.remove(name, p)
	log.Printf("%s: publisher %s connecting", name, sess.ID())

	codecs, err := sess.Streams()
	if err != nil {
		log.Printf("%s: publisher %s: %v", name, sess.ID(), err)
		return
	}
	m, err := hls.NewMuxer(codecs, hls.Options{
		SegmentDuration: seconds(s.cfg.Server.SegmentDuration),
		PartDuration:    seconds(s.cfg.Server.PartDuration),
	})
	if err != nil {
		log.Printf("%s: publisher %s: %v", name, sess.ID(), err)
		return
	}
	defer m.Close()
	p.mu.Lock()
	p.hls, p.codecs = m, m.Codecs()
	p.mu.Unlock()
	log.Printf("%s: live, codecs %s", name, m.Codecs())

	for {
		pkt, err := sess.ReadPacket()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				log.Printf("%s: publisher %s: %v", name, sess.ID(), err)
			}
			break
		}
		if err := m.WritePacket(pkt); err != nil {
			log.Printf("%s: hls: %v", name, err)
			break
		}
	}
	log.Printf("%s: publisher %s gone after %s", name, sess.ID(), time.Since(p.started).Round(time.Second))
}

func (s *Server) remove(name string, p *publish) {
	s.mu.Lock()
	if s.streams[name] == p {
		delete(s.streams, name)
	}
	s.mu.Unlock()
}

// live returns the publisher of a stream and its muxer, nil if none.
func (s *Server) live(name string) (*publish, *hls.Muxer) {
	s.mu.Lock()
	p := s.streams[name]
	s.mu.Unlock()
	if p == nil {
		return nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p, p.hls
}

// handleHangup is the WHIP session DELETE. The stream's token is checked
// here, then the WHIP endpoint ends the session.
func (s *Server) handleHangup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, _ := s.live(name)
	var sess Session
	if p != nil {
		p.mu.Lock()
		sess = p.sess
		p.mu.Unlock()
	}
	if sess == nil || sess.ID() != r.PathValue("id") {
		http.NotFound(w, r)
		return
	}
	if token, _ := s.token(name); !authorized(r, token) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="whip"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.whip.ServeHTTP(&statusWriter{ResponseWriter: w, allow: s.corsOrigin(r.Header.Get("Origin"))}, r)
}

// handleHLS serves the playlist, init segment and media of a live stream.
func (s *Server) handleHLS(w http.ResponseWriter, r *http.Request) {
	_, m := s.live(r.PathValue("name"))
	if m == nil {
		http.Error(w, "stream is not live", http.StatusNotFound)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = r.PathValue("file")
	r2.URL.RawPath = ""
	m.ServeHTTP(w, r2)
}

// StreamInfo is one entry of GET /api/streams.
type StreamInfo struct {
	Name   string `json:"name"`
	Live   bool   `json:"live"`
	Codecs string `json:"codecs,omitempty"`
	Since  string `json:"since,omitempty"`
	HLS    string `json:"hls"`
	WHIP   string `json:"whip"`
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	names := map[string]bool{}
	for n := range s.cfg.Streams {
		names[n] = true
	}
	s.mu.Lock()
	for n := range s.streams {
		names[n] = true
	}
	s.mu.Unlock()
	list := []StreamInfo{}
	for n := range names {
		info := StreamInfo{Name: n, HLS: "/hls/" + n + "/index.m3u8", WHIP: "/whip/" + n}
		if p, m := s.live(n); m != nil {
			p.mu.Lock()
			info.Live, info.Codecs = true, p.codecs
			info.Since = p.started.UTC().Format(time.RFC3339)
			p.mu.Unlock()
		}
		list = append(list, info)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(list)
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
