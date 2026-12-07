// Package server is the HTTP side: the pages, the WHIP endpoint that takes
// a publisher in, and the HLS that browsers play.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/deepch/vdk/format/whip"
	"github.com/pion/ice/v4"
	pion "github.com/pion/webrtc/v4"

	"github.com/deepch/WHIPtoHLS/internal/stream"
)

// Options configure the server.
type Options struct {
	ICEServers    []string
	ICEUsername   string
	ICECredential string
	ICECandidates []string
	PortMin       uint16
	PortMax       uint16
	// ICEUDPMux and ICETCPMux, when set, carry every peer on one shared
	// port (config webrtc_port).
	ICEUDPMux ice.UDPMux
	ICETCPMux ice.TCPMux
	// KeyFrameInterval is how often a publisher is asked for a key frame;
	// a segment can end only at one. Use the segment duration.
	KeyFrameInterval time.Duration
	// CORSOrigins are the allowed origins. Empty allows any origin without
	// credentials.
	CORSOrigins []string
	// Web holds templates/ and static/. Nil serves the API only.
	Web fs.FS
	// NewWHIP creates the WHIP endpoint. Default is the vdk format/whip
	// server.
	NewWHIP func(whip.Options) WHIP
}

// WHIP is the part of the vdk format/whip server the server uses: POST
// and DELETE, and Close on shutdown.
type WHIP interface {
	http.Handler
	Close() error
}

// Server serves HTTP. Create it with New.
type Server struct {
	hub  *stream.Hub
	opts Options
	whip WHIP
	tmpl *template.Template
	mux  *http.ServeMux
}

// New builds the handler. Publishers are hung up when ctx is cancelled.
func New(ctx context.Context, hub *stream.Hub, opts Options) (*Server, error) {
	if opts.NewWHIP == nil {
		opts.NewWHIP = func(o whip.Options) WHIP { return whip.NewServer(o) }
	}
	s := &Server{hub: hub, opts: opts, mux: http.NewServeMux()}
	s.whip = opts.NewWHIP(whip.Options{
		OnPublish:        s.onPublish,
		ICEServers:       s.iceServers(),
		NoDefaultSTUN:    true, // config.json ice_servers is the whole list
		ICECandidates:    opts.ICECandidates,
		PortMin:          opts.PortMin,
		PortMax:          opts.PortMax,
		KeyFrameInterval: opts.KeyFrameInterval,
		Configure:        s.configureICE,
	})
	context.AfterFunc(ctx, func() { s.whip.Close() })

	s.mux.HandleFunc("POST /whip/{name}", s.publish)
	s.mux.HandleFunc("DELETE /whip/{name}/{id}", s.hangup)
	s.mux.HandleFunc("PATCH /whip/{name}/{id}", s.trickle)
	s.mux.HandleFunc("GET /hls/{name}/{file...}", s.hls)
	s.mux.HandleFunc("GET /api/streams", s.streams)
	if opts.Web != nil {
		tmpl, err := template.ParseFS(opts.Web, "templates/*.tmpl")
		if err != nil {
			return nil, err
		}
		static, err := fs.Sub(opts.Web, "static")
		if err != nil {
			return nil, err
		}
		s.tmpl = tmpl
		s.mux.HandleFunc("GET /{$}", s.index)
		s.mux.HandleFunc("GET /stream/player/{name}", s.player)
		s.mux.HandleFunc("GET /stream/publish/{name}", s.publisher)
		s.mux.HandleFunc("GET /grid", s.grid)
		s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	}
	return s, nil
}

// ServeHTTP applies CORS and routes the request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	if origin := s.corsOrigin(r); origin != "" {
		h.Set("Access-Control-Allow-Origin", origin)
		if origin != "*" {
			// Credentials are only valid with an explicit origin.
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
		}
	}
	h.Set("Access-Control-Allow-Headers", "Origin, X-Requested-With, Content-Type, Accept, Authorization, If-Match")
	h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	// WHIP clients in a page read the session URL from Location.
	h.Set("Access-Control-Expose-Headers", "Location")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// corsOrigin is the Access-Control-Allow-Origin for the request, "" if
// its origin is not allowed.
func (s *Server) corsOrigin(r *http.Request) string {
	origin := r.Header.Get("Origin")
	switch {
	case len(s.opts.CORSOrigins) == 0:
		return "*"
	case origin != "" && (slices.Contains(s.opts.CORSOrigins, origin) || slices.Contains(s.opts.CORSOrigins, "*")):
		return origin
	}
	return ""
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	names := s.hub.Names()
	w.Header().Set("Cache-Control", "no-store")
	if len(names) > 0 {
		// 302, not 301: browsers cache 301 forever and the list may change.
		http.Redirect(w, r, "/stream/player/"+url.PathEscape(names[0]), http.StatusFound)
		return
	}
	s.render(w, "index.tmpl", s.page("", "play"))
}

func (s *Server) player(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.allowed(name); !ok {
		httpError(w, stream.ErrNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	data := s.page(name, "play")
	// ?embed=1 is the bare player for an iframe: the grid page and other
	// sites.
	data["Embed"] = r.URL.Query().Has("embed")
	s.render(w, "player.tmpl", data)
}

func (s *Server) publisher(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.allowed(name); !ok {
		httpError(w, stream.ErrNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "publish.tmpl", s.page(name, "publish"))
}

// grid shows every stream, or those in ?streams=a,b, on one page.
func (s *Server) grid(w http.ResponseWriter, r *http.Request) {
	names := s.hub.Names()
	if want := r.URL.Query().Get("streams"); want != "" {
		var picked []string
		for _, n := range strings.Split(want, ",") {
			if _, ok := s.hub.Get(n); ok {
				picked = append(picked, n)
			}
		}
		names = picked
	}
	w.Header().Set("Cache-Control", "no-store")
	data := s.page("", "grid")
	data["Streams"] = names
	data["Title"] = "All streams"
	s.render(w, "grid.tmpl", data)
}

// page is the data of a page about one stream, or none.
func (s *Server) page(name, page string) map[string]any {
	token, _ := s.allowed(name)
	return map[string]any{
		"Title":   name,
		"Page":    page,
		"Stream":  name,
		"Streams": s.hub.Names(),
		"Token":   token != "",
	}
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("http: render %s: %v", name, err)
	}
}

// allowed returns the token of a stream name and whether it can be
// published: a configured name, or any valid name with any_stream.
func (s *Server) allowed(name string) (string, bool) { return s.hub.Token(name) }

// authorize checks the stream's bearer token and answers 401 when it is
// wrong. Tokens are per stream, so the server checks them, not the WHIP
// endpoint.
func authorize(w http.ResponseWriter, r *http.Request, token string) bool {
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="whip"`)
	httpError(w, errUnauthorized)
	return false
}

// publish is the WHIP endpoint: it checks the name and the token, reserves
// the stream and hands the offer to the vdk WHIP server, which answers
// 201 with the SDP answer and the session Location.
func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	token, ok := s.allowed(name)
	if !ok {
		httpError(w, stream.ErrNotFound)
		return
	}
	if !authorize(w, r, token) {
		return
	}
	st, err := s.hub.Reserve(name)
	if err != nil {
		httpError(w, err)
		return
	}
	rw := newStatusWriter(w)
	s.whip.ServeHTTP(rw, r)
	if rw.status != http.StatusCreated {
		s.hub.Release(st)
		log.Printf("stream %q: publish from %s refused: %d", name, r.RemoteAddr, rw.status)
	}
}

// onPublish runs a session the WHIP server answered, on the stream that
// publish reserved for it.
func (s *Server) onPublish(sess *whip.Session) {
	name := strings.TrimPrefix(sess.Path(), "/whip/")
	st, ok := s.hub.Get(name)
	if !ok || st.Session() != nil {
		sess.Close()
		return
	}
	log.Printf("stream %q: publisher %s from %s", name, sess.ID(), sess.RemoteAddr())
	s.hub.Publish(st, sess)
}

// hangup is the WHIP session DELETE. It needs the stream's token too.
func (s *Server) hangup(w http.ResponseWriter, r *http.Request) {
	st, ok := s.hub.Get(r.PathValue("name"))
	if !ok {
		httpError(w, errNoSession)
		return
	}
	if sess := st.Session(); sess == nil || sess.ID() != r.PathValue("id") {
		httpError(w, errNoSession)
		return
	}
	if !authorize(w, r, st.Token()) {
		return
	}
	s.whip.ServeHTTP(newStatusWriter(w), r)
}

// trickle answers PATCH: trickle ICE and ICE restarts are optional in
// WHIP, and the answer already carries every candidate.
func (s *Server) trickle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "OPTIONS, POST, DELETE")
	http.Error(w, "trickle ICE is not supported", http.StatusMethodNotAllowed)
}

// statusWriter records the status of a WHIP response. The WHIP server
// sets its own CORS headers; the ones ServeHTTP set from config.json win.
type statusWriter struct {
	http.ResponseWriter
	status int
	cors   http.Header
}

var corsHeaders = []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers", "Access-Control-Expose-Headers"}

func newStatusWriter(w http.ResponseWriter) *statusWriter {
	cors := http.Header{}
	for _, k := range corsHeaders {
		if v := w.Header().Values(k); v != nil {
			cors[k] = v
		}
	}
	return &statusWriter{ResponseWriter: w, cors: cors}
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		h := w.Header()
		for _, k := range corsHeaders {
			h.Del(k)
			if v := w.cors[k]; v != nil {
				h[k] = v
			}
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

// hls serves the playlist, init segment and media of a live stream.
func (s *Server) hls(w http.ResponseWriter, r *http.Request) {
	st, ok := s.hub.Get(r.PathValue("name"))
	if !ok {
		httpError(w, stream.ErrNotFound)
		return
	}
	m := st.Muxer()
	if m == nil {
		httpError(w, stream.ErrNotLive)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path, r2.URL.RawPath = r.PathValue("file"), ""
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

func (s *Server) streams(w http.ResponseWriter, r *http.Request) {
	list := []StreamInfo{}
	for _, name := range s.hub.Names() {
		info := StreamInfo{Name: name, HLS: "/hls/" + name + "/index.m3u8", WHIP: "/whip/" + name}
		if st, ok := s.hub.Get(name); ok && st.Muxer() != nil {
			info.Live, info.Codecs = true, st.Codecs()
			info.Since = st.Since().UTC().Format(time.RFC3339)
		}
		list = append(list, info)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) iceServers() []whip.ICEServer {
	if len(s.opts.ICEServers) == 0 {
		return nil
	}
	return []whip.ICEServer{{URLs: s.opts.ICEServers, Username: s.opts.ICEUsername, Credential: s.opts.ICECredential}}
}

// ListenICE opens the single WebRTC port (config webrtc_port): UDP on every
// interface, and TCP for ICE-TCP, so a publisher can connect where UDP is
// blocked. Close both when done.
func ListenICE(port int) (ice.UDPMux, ice.TCPMux, error) {
	udp, err := ice.NewMultiUDPMuxFromPort(port)
	if err != nil {
		return nil, nil, fmt.Errorf("webrtc_port %d/udp: %w", port, err)
	}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{Port: port})
	if err != nil {
		udp.Close()
		return nil, nil, fmt.Errorf("webrtc_port %d/tcp: %w", port, err)
	}
	return udp, pion.NewICETCPMux(nil, ln, 32), nil
}

// configureICE puts the peer on the shared port, if there is one.
func (s *Server) configureICE(se *pion.SettingEngine) {
	if s.opts.ICEUDPMux == nil && s.opts.ICETCPMux == nil {
		return
	}
	var nets []pion.NetworkType
	if s.opts.ICEUDPMux != nil {
		se.SetICEUDPMux(s.opts.ICEUDPMux)
		nets = append(nets, pion.NetworkTypeUDP4, pion.NetworkTypeUDP6)
	}
	if s.opts.ICETCPMux != nil {
		se.SetICETCPMux(s.opts.ICETCPMux)
		nets = append(nets, pion.NetworkTypeTCP4, pion.NetworkTypeTCP6)
	}
	se.SetNetworkTypes(nets)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), statusOf(err))
}

var (
	errUnauthorized = errors.New("unauthorized")
	errNoSession    = errors.New("session not found")
)

func statusOf(err error) int {
	switch {
	case errors.Is(err, stream.ErrNotFound), errors.Is(err, stream.ErrNotLive), errors.Is(err, errNoSession):
		return http.StatusNotFound
	case errors.Is(err, errUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, stream.ErrBusy):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}
