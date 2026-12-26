package library

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/mp3parts"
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
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	Author    string        `json:"author"` // the first author's name
	Series    string        `json:"series,omitempty"`
	Sequence  string        `json:"sequence,omitempty"`
	Duration  float64       `json:"duration"`
	Size      int64         `json:"size"`               // the manifest's whole-book bytes
	Updated   int64         `json:"updated,omitempty"`  // the server's updatedAt (ms) at fetch time
	Finished  bool          `json:"finished,omitempty"` // the server's isFinished at fetch time
	FetchedAt time.Time     `json:"fetchedAt"`
	Tracks    []Track       `json:"tracks"`
	Chapters  []abs.Chapter `json:"chapters,omitempty"` // server chapters, for planning MP3 parts
	MP3       bool          `json:"mp3,omitempty"`      // the Q2 uses the derived MP3 parts instead of the source file
	Parts     []Track       `json:"parts,omitempty"`    // derived MP3 parts; downloaded as numbered card files
	Folder    string        `json:"folder,omitempty"`   // the book's folder under Audiobooks/, absolute
	Files     []string      `json:"files,omitempty"`    // what the app wrote: tracks, then cover.jpg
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

// MP3Mode is whether this record uses the derived MP3 parts. A downloaded MP3-parts book keeps
// MP3Mode even when the sidecar is unreachable: its files are local MP3s.
func (r BookRecord) MP3Mode() bool { return r.MP3 && len(r.Parts) > 0 }

// PlayTracks is the track list playback, relay lookup and the UI should use: the derived MP3
// parts in MP3 mode, otherwise the server manifest's tracks.
func (r BookRecord) PlayTracks() []Track {
	if r.MP3Mode() {
		return r.Parts
	}
	return r.Tracks
}

// CardSingleFile is whether the card's files use the single-file <Book>.m4b layout. An MP3-parts
// book always uses numbered `<NN> - <part>.mp3` files even though the server file is one M4B.
func (r BookRecord) CardSingleFile() bool { return r.SingleFile() && !r.MP3Mode() }

// SidecarPartURL is the sidecar route for one part of a book. The server origin is prepended by
// the Abs client; the token travels in a header server-side, never in this URL.
func SidecarPartURL(itemID string, index int) string {
	return "/q2-audio/v1/items/" + url.PathEscape(itemID) + "/parts/" +
		strconv.Itoa(index) + ".mp3"
}

// BuildParts turns the record's duration and chapters into derived MP3 tracks. It does not
// change the record; EnableMP3 stores the result and marks the record as MP3 mode.
func (r BookRecord) BuildParts() []Track {
	plan := mp3parts.Plan(r.Duration, r.Chapters)
	if len(plan) == 0 {
		return nil
	}
	out := make([]Track, 0, len(plan))
	for _, p := range plan {
		out = append(out, Track{
			Index: p.Index, StartOffset: p.Start, Duration: p.Duration,
			Title: p.Title, Filename: p.Title + ".mp3", Ext: ".mp3",
			Size: p.Bytes, Codec: "mp3",
			ContentURL: SidecarPartURL(r.ID, p.Index),
		})
	}
	return out
}

// BuildPartsFromPlan builds tracks from the sidecar's own part plan, so the app and sidecar
// always agree on part boundaries even if a cached chapter list is stale.
func (r BookRecord) BuildPartsFromPlan(plan []abs.SidecarPart) []Track {
	if len(plan) == 0 {
		return nil
	}
	out := make([]Track, 0, len(plan))
	for i, p := range plan {
		idx := p.Index
		if idx <= 0 {
			idx = i + 1
		}
		title := p.Title
		if title == "" {
			title = "Part " + strconv.Itoa(idx)
		}
		size := p.Bytes
		if size <= 0 {
			size = mp3parts.EstimateBytes(p.Duration)
		}
		out = append(out, Track{
			Index: idx, StartOffset: p.Start, Duration: p.Duration,
			Title: title, Filename: title + ".mp3", Ext: ".mp3",
			Size: size, Codec: "mp3",
			ContentURL: SidecarPartURL(r.ID, idx),
		})
	}
	return out
}

// EnableMP3 switches a single-file M4B/M4A record to derived MP3 parts from the sidecar's plan.
func (r *BookRecord) EnableMP3WithPlan(plan []abs.SidecarPart) bool {
	if !r.SingleFile() || r.Duration <= 0 {
		return false
	}
	parts := r.BuildPartsFromPlan(plan)
	if len(parts) == 0 {
		return false
	}
	r.Parts, r.MP3 = parts, true
	return true
}

// EnableMP3 switches a single-file M4B/M4A record to the derived MP3 parts. It reports whether
// the record is in MP3 mode afterwards; a multi-file book or one without a duration stays as is.
func (r *BookRecord) EnableMP3() bool {
	if !r.SingleFile() || r.Duration <= 0 {
		return false
	}
	if len(r.Parts) == 0 {
		r.Parts = r.BuildParts()
	}
	if len(r.Parts) == 0 {
		return false
	}
	r.MP3 = true
	return true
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
