// q2-audiomp3 serves MP3 parts of single-file M4B/M4A books for the Q2 audiobookshelf app.
// It runs beside Audiobookshelf on the server, validates the caller's Abs token against Abs,
// reads the original file from a read-only mount, and caches encoded parts locally.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"q2-audiobookshelf/internal/sidecar"
)

type roots []string

func (r *roots) String() string { return strings.Join(*r, ",") }
func (r *roots) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*r = append(*r, p)
		}
	}
	return nil
}

func main() {
	var cfg sidecar.Config
	var rootsFlag roots
	flag.StringVar(&cfg.AbsBase, "abs", "http://audiobookshelf:80", "Audiobookshelf base URL")
	flag.Var(&rootsFlag, "root", "allowed audiobook root directory (repeatable or comma-separated)")
	flag.StringVar(&cfg.CacheDir, "cache", "/cache", "MP3 cache directory")
	flag.Int64Var(&cfg.MaxCacheBytes, "max-cache-bytes", 20<<30, "prune the MP3 cache above this size (0 disables)")
	flag.StringVar(&cfg.Ffmpeg, "ffmpeg", "ffmpeg", "ffmpeg binary")
	flag.StringVar(&cfg.Bitrate, "bitrate", "64k", "MP3 bitrate")
	flag.IntVar(&cfg.Channels, "channels", 1, "output channels (1 = mono)")
	flag.IntVar(&cfg.MaxEncodes, "max-encodes", 2, "concurrent ffmpeg encodes")
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()
	cfg.Roots = rootsFlag
	s, err := sidecar.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "q2-audiomp3:", err)
		os.Exit(2)
	}
	srv := &http.Server{Addr: *addr, Handler: s.Handler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	log.Printf("q2-audiomp3 listening on %s (cache %s)", *addr, cfg.CacheDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
