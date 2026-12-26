package library

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"q2-audiobookshelf/internal/abs"
)

// The manifest: an expanded item fetch is a book's download plan (media.tracks[] is ordered and
// complete), cached in books.json. The cache rule (the plan's §9.2, Subsonic's, simplified):
// within a day's freshness the record serves as it stands; after that the items list's
// updatedAt — which the minified items already carry — decides whether the expanded manifest is
// fetched again. A book the server no longer has is reported, not silently skipped forever.

// ErrBookGone is a book deleted on the server.
var ErrBookGone = errors.New("the book is gone from the server")

// manifestFresh is how long a fetched manifest stands without a re-check.
const manifestFresh = 24 * time.Hour

// walkPages bounds the updatedAt walk over the library's items.
const walkPages = 10

// RecordFromItem builds a book record from an expanded item. A track's codec comes from the
// manifest's audioFiles[] — matched by index, then by filename, then by extension, with the
// MIME type as the last resort — for it is the codec field that gates what may be downloaded
// (the plan's §12.1). Some servers fill mimeType and leave codec empty; a book they serve must
// not be refused for the field's absence.
func RecordFromItem(it abs.Item) BookRecord {
	codec := map[int]string{}
	byName := map[string]string{}
	byExt := map[string]string{}
	mime := map[int]string{}
	mimeName := map[string]string{}
	for _, af := range it.Media.AudioFiles {
		name, ext := af.Metadata.Filename, af.Metadata.Ext
		if name == "" {
			name = af.Filename
		}
		if ext == "" {
			ext = af.Ext
		}
		if c := normCodec(af.Codec); c != "" {
			codec[af.Index] = c
			byName[name] = c
			byExt[ext] = c
		}
		if c := mimeCodec(af.MimeType); c != "" {
			mime[af.Index] = c
			mimeName[name] = c
		}
	}
	m := it.Media.Metadata
	rec := BookRecord{
		ID: it.ID, Title: m.Title, Duration: it.Media.Duration, Size: it.Media.Size,
		Updated: int64(it.Updated), FetchedAt: time.Now(),
		Chapters: append([]abs.Chapter(nil), it.Media.Chapters...),
	}
	if it.Progress != nil {
		rec.Finished = it.Progress.IsFinished
	}
	if names := m.Authors.Names(); len(names) > 0 {
		rec.Author = names[0]
	} else if m.AuthorName != "" {
		rec.Author = m.AuthorName
	}
	if len(m.Series) > 0 {
		rec.Series, rec.Sequence = m.Series[0].Name, strings.TrimSpace(string(m.Series[0].Sequence))
	}
	for _, mt := range it.Media.Tracks {
		t := Track{
			Index: mt.Index, StartOffset: mt.StartOffset, Duration: mt.Duration,
			Title: mt.Title, Filename: mt.Metadata.Filename, Ext: mt.Metadata.Ext,
			Size: mt.Metadata.Size, ContentURL: mt.ContentURL,
		}
		switch {
		case codec[mt.Index] != "":
			t.Codec = codec[mt.Index]
		case byName[mt.Metadata.Filename] != "":
			t.Codec = byName[mt.Metadata.Filename]
		case mime[mt.Index] != "":
			t.Codec = mime[mt.Index]
		case byExt[mt.Metadata.Ext] != "":
			t.Codec = byExt[mt.Metadata.Ext]
		default:
			t.Codec = mimeName[mt.Metadata.Filename]
		}
		if t.Codec == "" {
			t.Codec = mimeCodec(mt.MimeType) // the track row's own MIME, the very last resort
		}
		rec.Tracks = append(rec.Tracks, t)
	}
	return rec
}

// normCodec folds a manifest codec into the lower-case name the playable gate reads, with the
// one alias that matters: an mp4 audio file is m4a's container (aac or alac inside).
func normCodec(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	if c == "mp4" {
		return "m4a"
	}
	return c
}

// mimeCodec maps the MIME types a server may report for audio the Q2 plays; anything else
// answers "" and stays refused, exactly as an unknown codec does.
func mimeCodec(m string) string {
	return normCodec(map[string]string{
		"audio/mpeg": "mp3", "audio/mp3": "mp3",
		"audio/mp4": "m4a", "audio/x-m4a": "m4a", "audio/m4a": "m4a",
		"audio/x-m4b": "m4b", "audio/m4b": "m4b",
		"audio/aac": "aac", "audio/aacp": "aac", "audio/x-hx-aac-adts-aac": "aac",
		"audio/flac": "flac", "audio/x-flac": "flac",
		"audio/wav": "wav", "audio/x-wav": "wav", "audio/wave": "wav", "audio/vnd.wave": "wav",
		"audio/ape": "ape", "audio/x-ape": "ape",
	}[strings.ToLower(strings.TrimSpace(m))])
}

// Manifest is a book's record from books.json, re-checked against the server: within a day the
// record serves as it stands; after that, the items list's updatedAt decides — an unchanged one
// serves the cache, a changed (or unknown) one fetches the expanded manifest again. A book the
// server deleted answers ErrBookGone.
func (s *Store) Manifest(ctx context.Context, id string) (BookRecord, error) {
	books := LoadBooks(s.Dir)
	if rec := books[id]; rec != nil && time.Since(rec.FetchedAt) < manifestFresh && len(rec.Tracks) > 0 {
		return *rec, nil
	}
	cur, ok := s.itemUpdatedAt(ctx, id)
	if rec := books[id]; rec != nil && ok && int64(cur) == rec.Updated && len(rec.Tracks) > 0 {
		return *rec, nil
	}
	c := s.Client()
	if c == nil {
		return BookRecord{}, ErrNoCredentials
	}
	it, err := c.Item(ctx, id)
	if err != nil {
		if errors.Is(err, abs.ErrNotFound) {
			return BookRecord{}, ErrBookGone
		}
		return BookRecord{}, err
	}
	rec := RecordFromItem(it)
	if old := books[id]; old != nil {
		// the card's side of the book survives the refresh: the folder it lives in, the files
		// listed as downloaded, the finished flag. A bare RecordFromItem owns nothing — a
		// routine refresh would then look like an unowned book and everything would download
		// again into a fresh ` (2)` folder.
		rec.Folder, rec.Files, rec.Finished = old.Folder, old.Files, old.Finished
		if old.MP3Mode() {
			// Keep the card's exact part sizes and URLs when the server's part plan still
			// matches; a changed chapter plan derives fresh parts (a Re-download brings them
			// down under their new names).
			rec.MP3 = true
			fresh := rec.BuildParts()
			if samePartPlan(old.Parts, fresh) {
				rec.Parts = old.Parts
			} else {
				rec.Parts = fresh
				if len(rec.Parts) == 0 {
					rec.MP3 = false
				}
			}
		}
	}
	if err := MutateBooks(s.Dir, func(all Books) { all[id] = &rec }); err != nil {
		return rec, err
	}
	return rec, nil
}

// samePartPlan reports whether two MP3 part lists describe the same ranges and titles, so a
// manifest refresh can keep the record's exact sizes and downloaded file names.
func samePartPlan(a, b []Track) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i].Index != b[i].Index || a[i].Title != b[i].Title ||
			a[i].StartOffset != b[i].StartOffset || a[i].Duration != b[i].Duration {
			return false
		}
	}
	return true
}

// itemUpdatedAt is an item's updatedAt from the library's minified items, walking their pages
// (bounded, each page cached like the rest of the store): the cheap freshness check that spares
// the expanded manifest. ok is false when the walk found nothing.
func (s *Store) itemUpdatedAt(ctx context.Context, id string) (abs.FlexInt64, bool) {
	c := s.Client()
	if c == nil {
		return 0, false
	}
	for page := 0; page < walkPages; page++ {
		items, err := get(s, "walk:"+itoa(page), func() ([]abs.Item, error) {
			return c.Items(ctx, s.Creds().LibraryID, abs.ItemsQuery{Page: page})
		})
		if err != nil {
			return 0, false
		}
		for _, it := range items {
			if it.ID == id {
				return it.Updated, true
			}
		}
		if len(items) < abs.PageLimit() {
			break
		}
	}
	return 0, false
}

// PartialDir is the app's folder for in-flight downloads.
func PartialDir(dir string) string { return filepath.Join(dir, "partial") }
