// WHIPtoHLS takes a WebRTC stream published over WHIP and serves it to
// browsers as HLS, without ffmpeg.
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pion/ice/v4"

	"github.com/deepch/WHIPtoHLS/internal/config"
	"github.com/deepch/WHIPtoHLS/internal/server"
	"github.com/deepch/WHIPtoHLS/internal/stream"
)

//go:embed web
var webFS embed.FS

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stderr); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	cfg, err := loadConfig(args, stderr)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	segment := seconds(cfg.Server.SegmentDuration)
	hub := stream.NewHub(ctx, stream.Options{
		SegmentDuration: segment,
		PartDuration:    seconds(cfg.Server.PartDuration),
		AnyStream:       cfg.Server.AnyStream,
		Token:           cfg.Server.Token,
	})
	for name, s := range cfg.Streams {
		if err := hub.Add(name, stream.Config{Token: s.Token}); err != nil {
			return err
		}
	}

	var udpMux ice.UDPMux
	var tcpMux ice.TCPMux
	if port := int(cfg.Server.WebRTCPort); port != 0 {
		u, t, err := server.ListenICE(port)
		if err != nil {
			return err
		}
		defer u.Close()
		defer t.Close()
		udpMux, tcpMux = u, t
		log.Printf("WebRTC on port %d (UDP and TCP)", port)
	}

	web, _ := fs.Sub(webFS, "web")
	srv, err := server.New(ctx, hub, server.Options{
		ICEUDPMux:        udpMux,
		ICETCPMux:        tcpMux,
		ICEServers:       cfg.Server.ICEServers,
		ICEUsername:      cfg.Server.ICEUsername,
		ICECredential:    cfg.Server.ICECredential,
		ICECandidates:    cfg.Server.ICECandidates,
		PortMin:          cfg.Server.WebRTCPortMin,
		PortMax:          cfg.Server.WebRTCPortMax,
		KeyFrameInterval: segment,
		CORSOrigins:      cfg.Server.CrossOriginDomains,
		Web:              web,
	})
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Addr: cfg.Server.HTTPPort, Handler: srv, ReadHeaderTimeout: 10 * time.Second}

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.ListenAndServe() }()
	log.Printf("listening on %s, %d stream(s): publish to /whip/{name}, play /hls/{name}/index.m3u8", cfg.Server.HTTPPort, len(cfg.Streams))

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Print("shutting down")
	cancel()
	shutdownCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	err = httpSrv.Shutdown(shutdownCtx)
	hub.Wait()
	return err
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// loadConfig reads -config, or builds a config from flags when the default
// config.json does not exist.
func loadConfig(args []string, stderr io.Writer) (*config.Config, error) {
	fl := flag.NewFlagSet("whiptohls", flag.ContinueOnError)
	fl.SetOutput(stderr)
	path := fl.String("config", "config.json", "path to the config file")
	listen := fl.String("listen", config.DefaultAddr, "HTTP listen address, used without a config file")
	token := fl.String("token", "", "bearer token for publishing, used without a config file")
	iceServer := fl.String("ice_server", "stun:stun.l.google.com:19302", "STUN/TURN URL, used without a config file")
	if err := fl.Parse(args); err != nil {
		return nil, err
	}
	explicit := false
	fl.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })

	cfg, warnings, err := config.Load(*path)
	for _, w := range warnings {
		log.Print(w)
	}
	switch {
	case err == nil:
		return cfg, nil
	case explicit || !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	log.Printf("%s not found, using flags: any stream name can publish", *path)
	cfg = &config.Config{Server: config.Server{HTTPPort: *listen, AnyStream: true, Token: *token, ICEServers: []string{*iceServer}}}
	return cfg, cfg.Normalize()
}
