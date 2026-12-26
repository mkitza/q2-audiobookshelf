// Package sidecar serves MP3 parts of single-file M4B/M4A audiobooks for the Q2. It asks the
// Audiobookshelf server for item metadata using the caller's Bearer token, reads the original
// file from a read-only library mount, encodes requested parts with ffmpeg into a local cache,
// and serves the cached MP3s with HTTP Range support. Audiobookshelf itself stays untouched.
package sidecar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/mp3parts"
)

// Config is the sidecar's settings.
type Config struct {
	AbsBase       string                                                                  // Audiobookshelf base URL, e.g. http://audiobookshelf:80
	Roots         []string                                                                // allowed audiobook root directories (paths as ABS sees them)
	CacheDir      string                                                                  // where encoded MP3s live
	MaxCacheBytes int64                                                                   // prune the cache over this many bytes (0 = no limit)
	Ffmpeg        string                                                                  // ffmpeg binary; "" means "ffmpeg"
	Bitrate       string                                                                  // MP3 bitrate; "" means "64k"
	Channels      int                                                                     // output channels; 0 means 1 (mono, spoken audio)
	MaxEncodes    int                                                                     // concurrent ffmpeg encodes; 0 means 2
	Agent         string                                                                  // User-Agent when asking Abs
	Logf          func(string, ...any)                                                    // nil = log.Printf; pass a no-op to silence tests
	Encode        func(ctx context.Context, out, source string, start, dur float64) error // test hook
}

// Server is the HTTP handler for the sidecar endpoints.
type Server struct {
	cfg    Config
	mu     sync.Mutex
	jobs   map[string]*job
	sem    chan struct{} // bounds concurrent ffmpeg encodes
	pruned time.Time
}

type job struct {
	done chan struct{}
	err  error
}

// New builds the sidecar, validating its settings.
func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.AbsBase) == "" {
		return nil, errors.New("sidecar: AbsBase is required")
	}
	if cfg.CacheDir == "" {
		return nil, errors.New("sidecar: CacheDir is required")
	}
	if len(cfg.Roots) == 0 {
		return nil, errors.New("sidecar: at least one Root is required")
	}
	roots := make([]string, 0, len(cfg.Roots))
	for _, r := range cfg.Roots {
		a, err := filepath.Abs(r)
		if err != nil {
			return nil, fmt.Errorf("sidecar root %q: %w", r, err)
		}
		roots = append(roots, filepath.Clean(a))
	}
	cfg.Roots = roots
	if err := os.MkdirAll(cfg.CacheDir, 0o755); err != nil {
		return nil, err
	}
	if cfg.Ffmpeg == "" {
		cfg.Ffmpeg = "ffmpeg"
	}
	if cfg.Bitrate == "" {
		cfg.Bitrate = "64k"
	}
	if cfg.Channels <= 0 {
		cfg.Channels = 1
	}
	if cfg.MaxEncodes <= 0 {
		cfg.MaxEncodes = 2
	}
	if cfg.Agent == "" {
		cfg.Agent = "q2-audiomp3"
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	return &Server{cfg: cfg, jobs: map[string]*job{}, sem: make(chan struct{}, cfg.MaxEncodes)}, nil
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// Handler returns the HTTP handler with all sidecar routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /q2-audio/healthz", s.health)
	mux.HandleFunc("GET /q2-audio/v1/items/{id}/parts", s.parts)
	mux.HandleFunc("GET /q2-audio/v1/items/{id}/parts/{file}", s.part)
	return mux
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

// PartsResponse is the JSON reply of GET .../parts.
type PartsResponse struct {
	ItemID   string          `json:"itemId"`
	Duration float64         `json:"duration"`
	Parts    []mp3parts.Part `json:"parts"`
}

func (s *Server) item(r *http.Request) (abs.Item, *abs.Client, error) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || tok == "" {
		return abs.Item{}, nil, abs.ErrAuth
	}
	c, err := abs.New(s.cfg.AbsBase, tok, s.cfg.Agent, 10*time.Second)
	if err != nil {
		return abs.Item{}, nil, err
	}
	it, err := c.Item(r.Context(), r.PathValue("id"))
	if err != nil {
		return abs.Item{}, c, err
	}
	return it, c, nil
}

func authError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, abs.ErrAuth):
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case errors.Is(err, abs.ErrNotFound):
		http.Error(w, "no such book", http.StatusNotFound)
	default:
		http.Error(w, "the server could not be reached", http.StatusBadGateway)
	}
}

func (s *Server) parts(w http.ResponseWriter, r *http.Request) {
	it, _, err := s.item(r)
	if err != nil {
		authError(w, err)
		return
	}
	resp := PartsResponse{ItemID: it.ID, Duration: it.Media.Duration,
		Parts: mp3parts.Plan(it.Media.Duration, it.Media.Chapters)}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) part(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !strings.HasSuffix(name, ".mp3") {
		http.Error(w, "bad part", http.StatusBadRequest)
		return
	}
	n, err := strconv.Atoi(strings.TrimSuffix(name, ".mp3"))
	if err != nil || n < 1 {
		http.Error(w, "bad part", http.StatusBadRequest)
		return
	}
	it, _, err := s.item(r)
	if err != nil {
		authError(w, err)
		return
	}
	plan := mp3parts.Plan(it.Media.Duration, it.Media.Chapters)
	if n < 1 || n > len(plan) {
		http.Error(w, "no such part", http.StatusNotFound)
		return
	}
	p := plan[n-1]
	source, err := s.sourceFile(it)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	st, err := os.Stat(source)
	if err != nil || !st.Mode().IsRegular() {
		http.Error(w, "source file is missing", http.StatusNotFound)
		return
	}
	key := s.cacheKey(it.ID, it.Updated, source, st, p)
	dest := filepath.Join(s.cfg.CacheDir, key+".mp3")
	if err := s.ensure(r.Context(), dest, source, p); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			http.Error(w, "encode cancelled", http.StatusServiceUnavailable)
			return
		}
		s.logf("sidecar: encode %s part %d: %v", it.ID, n, err)
		http.Error(w, "could not encode the part", http.StatusInternalServerError)
		return
	}
	f, err := os.Open(dest)
	if err != nil {
		http.Error(w, "part cache is missing", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	pst, err := f.Stat()
	if err != nil {
		http.Error(w, "part cache is missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	http.ServeContent(w, r, name, pst.ModTime(), f)
}

// sourceFile validates the item's single-file audio source inside the configured roots.
func (s *Server) sourceFile(it abs.Item) (string, error) {
	tracks := it.Media.Tracks
	if len(tracks) != 1 {
		return "", errors.New("not a single-file book")
	}
	ext := strings.ToLower(tracks[0].Metadata.Ext)
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(tracks[0].ContentURL))
	}
	if ext != ".m4b" && ext != ".m4a" {
		return "", errors.New("not an M4B/M4A book")
	}
	for _, af := range it.Media.AudioFiles {
		if af.Exclude {
			continue
		}
		if p := af.Path(); p != "" {
			return s.allowed(p)
		}
	}
	return "", errors.New("the item has no source path")
}

func (s *Server) allowed(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("the source path is not absolute")
	}
	clean := filepath.Clean(p)
	for _, root := range s.cfg.Roots {
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return clean, nil
		}
	}
	return "", errors.New("the source path is outside the audiobook roots")
}

func (s *Server) cacheKey(itemID string, updated abs.FlexInt64, source string, st os.FileInfo, p mp3parts.Part) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%d\n%s\n%d\n%d\n%.3f\n%.3f\n%s\n%s\n%d\n",
		itemID, int64(updated), source, st.Size(), st.ModTime().UnixNano(),
		p.Start, p.Duration, p.Title, s.cfg.Bitrate, s.cfg.Channels)
	return hex.EncodeToString(h.Sum(nil))[:40]
}

// ensure returns when dest is cached whole, starting at most one encode for it. The encode runs
// on its own bounded context so a cancelled first request does not fail every waiter; waiters
// still stop waiting when their own request ends.
func (s *Server) ensure(reqCtx context.Context, dest, source string, p mp3parts.Part) error {
	s.mu.Lock()
	if st, err := os.Stat(dest); err == nil && st.Size() > 0 {
		s.mu.Unlock()
		return nil
	}
	j := s.jobs[dest]
	if j == nil {
		j = &job{done: make(chan struct{})}
		s.jobs[dest] = j
		go s.runEncode(j, dest, source, p)
	}
	s.mu.Unlock()
	select {
	case <-j.done:
		return j.err
	case <-reqCtx.Done():
		return reqCtx.Err()
	}
}

func (s *Server) runEncode(j *job, dest, source string, p mp3parts.Part) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		s.mu.Lock()
		j.err = ctx.Err()
		delete(s.jobs, dest)
		close(j.done)
		s.mu.Unlock()
		return
	}
	err := s.encode(ctx, dest, source, p)
	s.mu.Lock()
	j.err = err
	delete(s.jobs, dest)
	close(j.done)
	s.mu.Unlock()
}

func (s *Server) encode(ctx context.Context, dest, source string, p mp3parts.Part) error {
	if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
		return err
	}
	s.maybePrune()
	tmp := dest + ".tmp-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	defer os.Remove(tmp)
	var err error
	if s.cfg.Encode != nil {
		err = s.cfg.Encode(ctx, tmp, source, p.Start, p.Duration)
	} else {
		args := []string{"-hide_banner", "-loglevel", "error", "-nostdin",
			"-ss", fmt.Sprintf("%.3f", p.Start),
			"-t", fmt.Sprintf("%.3f", p.Duration),
			"-i", source,
			"-map_metadata", "-1", "-vn",
			"-ac", strconv.Itoa(s.cfg.Channels),
			"-ar", "44100",
			"-c:a", "libmp3lame", "-b:a", s.cfg.Bitrate,
			"-compression_level", "0",
			"-f", "mp3", "-y", tmp}
		cmd := exec.CommandContext(ctx, s.cfg.Ffmpeg, args...)
		out, cerr := cmd.CombinedOutput()
		if cerr != nil {
			err = fmt.Errorf("ffmpeg: %w: %s", cerr, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		return err
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return errors.New("ffmpeg produced an empty file")
	}
	return os.Rename(tmp, dest)
}

// maybePrune removes the oldest cached parts when the cache is over MaxCacheBytes, running at
// most once a minute. Best effort: a failed prune never blocks a part.
func (s *Server) maybePrune() {
	if s.cfg.MaxCacheBytes <= 0 {
		return
	}
	s.mu.Lock()
	if time.Since(s.pruned) < time.Minute {
		s.mu.Unlock()
		return
	}
	s.pruned = time.Now()
	s.mu.Unlock()
	ents, err := os.ReadDir(s.cfg.CacheDir)
	if err != nil {
		return
	}
	type ent struct {
		path string
		size int64
		mod  time.Time
	}
	var files []ent
	var total int64
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mp3") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, ent{filepath.Join(s.cfg.CacheDir, e.Name()), info.Size(), info.ModTime()})
		total += info.Size()
	}
	if total <= s.cfg.MaxCacheBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	target := s.cfg.MaxCacheBytes * 9 / 10
	for _, f := range files {
		if total <= target {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}
