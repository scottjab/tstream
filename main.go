package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"syscall"

	"tailscale.com/tsnet"
)

func main() {
	hostname := flag.String("hostname", "tstream", "tsnet hostname")
	dataDir := flag.String("data-dir", "", "tsnet state directory")
	broadcastersFlag := flag.String("broadcasters", "", "comma-separated allowed broadcaster login names (empty = anyone)")
	verbose := flag.Bool("verbose", false, "enable verbose logging")
	flag.Parse()

	var broadcasters []string
	if *broadcastersFlag != "" {
		for _, b := range strings.Split(*broadcastersFlag, ",") {
			b = strings.TrimSpace(b)
			if b != "" {
				broadcasters = append(broadcasters, b)
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ts := &tsnet.Server{
		Hostname: *hostname,
	}
	if *dataDir != "" {
		ts.Dir = *dataDir
	}
	if *verbose {
		ts.Logf = log.Printf
	}
	defer ts.Close()

	lc, err := ts.LocalClient()
	if err != nil {
		log.Fatalf("failed to get local client: %v", err)
	}

	chat := NewChatHub()
	go chat.Run()

	engine := NewWebRTCEngine()
	defer engine.Stop()

	stream := NewStreamManager()
	defer stream.Stop()

	srv := NewServer(ts, lc, chat, engine, stream, broadcasters)

	// Listen for RTMP on :1935 (TCP).
	rtmpLn, err := ts.Listen("tcp", ":1935")
	if err != nil {
		log.Fatalf("failed to listen on :1935: %v", err)
	}
	defer rtmpLn.Close()
	go srv.AcceptRTMP(ctx, rtmpLn)

	// Listen for HTTPS on :443.
	var httpLn net.Listener
	tlsLn, err := ts.ListenTLS("tcp", ":443")
	if err != nil {
		log.Printf("TLS listen failed, falling back to :80: %v", err)
		httpLn, err = ts.Listen("tcp", ":80")
		if err != nil {
			log.Fatalf("failed to listen on :80: %v", err)
		}
	} else {
		httpLn = tlsLn
	}
	defer httpLn.Close()

	log.Printf("tstream is running at https://%s/", *hostname)

	httpSrv := &http.Server{
		Handler: srv.Handler(),
	}

	go func() {
		if err := httpSrv.Serve(httpLn); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down...")
	httpSrv.Close()
}
