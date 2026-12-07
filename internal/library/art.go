// Package library is the app's own model: the credentials file, the art cache, and the worker
// that fetches and caches what the Q2's page shows. The Q2SPOT handler calls into it; the HTTP
// client it uses is internal/abs.
//
// Read-only records at this stage: nothing is written to the card but credentials and the log.
package library

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"image"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"sync"
)

// Art is the cover cache beside the Q2's rows (Q2 Pod's "art" word): one JPEG file per row at
// <dir>/<fnv1a-32 of uri + tab + context>.jpg, at most 128 px either way (the firmware takes a
// larger one for none), written whole — a temp file renamed into place — so the firmware never
// reads half of one. Covers are asked of the server at 64 px (what the firmware draws).
type Art struct {
	Dir    string
	Budget int64 // bytes of /tmp the files may take; over it the oldest go first

	mu    sync.Mutex
	have  map[string]bool // keys with a file
	miss  map[string]bool // keys whose fetch failed: not asked again this run
	files []artFile       // oldest first
	total int64
}

type artFile struct {
	key  string
	size int64
}

// NewArt starts an empty cache: the directory is cleaned, for a killed run leaves its files.
func NewArt(dir string, budget int64) (*Art, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return &Art{Dir: dir, Budget: budget, have: map[string]bool{}, miss: map[string]bool{}}, nil
}

// Key is the firmware's name for a row's cover: FNV-1a 32 over uri, a tab, context (the values,
// before the % escapes), as 8 lowercase hex digits.
func Key(uri, context string) string {
	h := fnv.New32a()
	h.Write([]byte(uri + "\t" + context))
	return hex.EncodeToString(h.Sum(nil))
}

// File is a key's file path.
func (a *Art) File(key string) string { return filepath.Join(a.Dir, key+".jpg") }

// Get puts a cover in place for key (a row's uri + tab + context), fetching it with fetch, and
// reports whether the row has one. A failed or undecodable fetch is remembered: the row stays
// plain and the server isn't asked for the same cover again.
func (a *Art) Get(ctx context.Context, key string, fetch func() ([]byte, error)) bool {
	a.mu.Lock()
	if a.have[key] {
		a.mu.Unlock()
		return true
	}
	if a.miss[key] {
		a.mu.Unlock()
		return false
	}
	a.mu.Unlock()

	b, err := fetch()
	if err == nil {
		err = checkImage(b)
	}
	if err != nil {
		a.mu.Lock()
		a.miss[key] = true
		a.mu.Unlock()
		return false
	}
	path := a.File(key)
	if err := writeWhole(path, b); err != nil {
		a.mu.Lock()
		a.miss[key] = true
		a.mu.Unlock()
		return false
	}
	a.keep(key, int64(len(b)))
	return true
}

// checkImage is whether the bytes are a picture the firmware would take: decodable, at most
// 128 px either way.
func checkImage(b []byte) error {
	if len(b) == 0 {
		return fmt.Errorf("empty cover")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("not a picture this Q2 can show: %w", err)
	}
	if cfg.Width <= 0 || cfg.Width > 128 || cfg.Height <= 0 || cfg.Height > 128 {
		return fmt.Errorf("cover is %dx%d", cfg.Width, cfg.Height)
	}
	return nil
}

// writeWhole writes data aside and renames it into place: the firmware never reads half a file.
func writeWhole(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// keep notes a stored file and evicts the oldest while the budget is past.
func (a *Art) keep(key string, size int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.have[key] {
		return
	}
	a.have[key] = true
	a.files = append(a.files, artFile{key, size})
	a.total += size
	for a.Budget > 0 && a.total > a.Budget && len(a.files) > 0 {
		old := a.files[0]
		a.files = a.files[1:]
		a.total -= old.size
		os.Remove(a.File(old.key))
		delete(a.have, old.key)
	}
}

// Have reports whether a key has a file, without fetching.
func (a *Art) Have(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.have[key]
}
