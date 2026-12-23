package library

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/q2"
)

// The card's own records of downloaded books and the sync set, as JSON in
// .audiobookshelf/books.json and sync.json (PLAN §10). Both are written whole (temp + rename,
// q2.WriteFile) and read defensively: a missing file is the default, a corrupt one is dropped —
// records are a cache and a download's memory, losing one costs a refetch, never data.

// Track is one audio file of a book, as the server's manifest (media.tracks[]) names it.
type Track struct {
	Index       int     `json:"index"`
	StartOffset float64 `json:"startOffset,omitempty"`
	Duration    float64 `json:"duration"`
	Title       string  `json:"title"`      // the track's own title, as the server has it
	Filename    string  `json:"filename"`   // the server's file name
	Ext         string  `json:"ext"`        // ".mp3", with the dot
	Size        int64   `json:"size"`       // bytes the manifest promises
	Codec       string  `json:"codec"`      // mp3, aac, flac… from the manifest's audioFiles
	ContentURL  string  `json:"contentUrl"` // /s/item/:id/<filename>, the download source
}

// BookRecord is one book the app knows: the manifest it fetched (the download plan's source),
// and what landed on the card. It is the books.json entry and the UI's offline memory.
type BookRecord struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Author    string    `json:"author"` // the first author's name
	Series    string    `json:"series,omitempty"`
	Sequence  string    `json:"sequence,omitempty"`
	Duration  float64   `json:"duration"`
	Size      int64     `json:"size"`               // the manifest's whole-book bytes
	Updated   int64     `json:"updated,omitempty"`  // the server's updatedAt (ms) at fetch time
	Finished  bool      `json:"finished,omitempty"` // the server's isFinished at fetch time
	FetchedAt time.Time `json:"fetchedAt"`
	Tracks    []Track   `json:"tracks"`
	Folder    string    `json:"folder,omitempty"` // the book's folder under Audiobooks/, absolute
	Files     []string  `json:"files,omitempty"`  // what the app wrote: tracks, then cover.jpg
}

// SingleFile is whether the book is one M4B/M4A file, named by its title alone. The extension
// comes from the manifest's metadata.ext; a server or record that left it empty falls back to
// the file name, so a long single-file M4B cannot slip past the length and memory guards.
func (r BookRecord) SingleFile() bool {
	if len(r.Tracks) != 1 {
		return false
	}
	ext := r.Tracks[0].Ext
	if ext == "" {
		ext = filepath.Ext(r.Tracks[0].Filename)
	}
	ext = strings.ToLower(ext)
	return ext == ".m4b" || ext == ".m4a"
}

// Books is the books.json set, by item id.
type Books map[string]*BookRecord

// LoadBooks reads books.json: the default when the file is missing or unreadable.
func LoadBooks(dir string) Books {
	b, err := os.ReadFile(filepath.Join(dir, "books.json"))
	if err != nil {
		return Books{}
	}
	var out Books
	if json.Unmarshal(b, &out) != nil || out == nil {
		return Books{}
	}
	return out
}

// booksMu serializes the load-modify-save cycles on books.json within this process: a manifest
// refresh and the engine's record writes must not interleave half-way, or one of them silently
// loses its change (a lost Files entry strands files the app no longer knows it owns).
var booksMu sync.Mutex

// MutateBooks applies fn to the books map and saves it, the whole cycle under one lock. The
// caller's fn may close over its own data; it must not call back into the library.
func MutateBooks(dir string, fn func(Books)) error {
	booksMu.Lock()
	defer booksMu.Unlock()
	books := LoadBooks(dir)
	fn(books)
	return SaveBooks(dir, books)
}

// SaveBooks writes books.json whole, records ordered by id so the file is stable.
func SaveBooks(dir string, b Books) error {
	if b == nil {
		b = Books{}
	}
	ids := make([]string, 0, len(b))
	for id := range b {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	m := make(map[string]*BookRecord, len(b))
	for _, id := range ids {
		m[id] = b[id]
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return q2.WriteFile(filepath.Join(dir, "books.json"), data)
}

// SyncEntry is one book in the sync set, kept in the order it was asked for.
type SyncEntry struct {
	ItemID      string    `json:"itemId"`
	RequestedAt time.Time `json:"requestedAt"`
}

// LoadSync reads sync.json: the default (empty set) when the file is missing or unreadable.
func LoadSync(dir string) []SyncEntry {
	b, err := os.ReadFile(filepath.Join(dir, "sync.json"))
	if err != nil {
		return nil
	}
	var out []SyncEntry
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// SaveSync writes sync.json whole.
func SaveSync(dir string, s []SyncEntry) error {
	if s == nil {
		s = []SyncEntry{}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return q2.WriteFile(filepath.Join(dir, "sync.json"), data)
}
