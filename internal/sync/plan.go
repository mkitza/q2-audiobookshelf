package sync

import (
	"context"
	"errors"
	"os"
	"time"

	"q2-audiobookshelf/internal/library"
)

// The plan (the spec's Plan and preview): what is missing or size-mismatched on the card, the
// bytes to move, the refused tracks, the single-file M4B's length guard, and the card's free
// space. Nothing downloads until Start.

// Plan is the whole queue's work.
type Plan struct {
	Books []BookPlan
	Total int64    // bytes to move over all books
	Free  int64    // the card's free bytes
	Gone  []string // books deleted on the server, dropped from the set
}

// BookPlan is one book's work.
type BookPlan struct {
	ID, Title, Author string
	Folder            string // the card folder this book's files go to
	Count             int    // the record's whole track count: the name width's source
	Tracks            []TrackPlan
	Bytes             int64 // bytes still to move
	Total             int64 // the playable tracks' whole size
	OnCard            int   // tracks already on the card whole
	NotPlayable       int   // refused by the codec gate
	LongM4B           bool  // single-file M4B over M4BWarnHours
	VeryLongM4B       bool  // single-file M4B over M4BStopHours
	SingleFile        bool  // one M4B/M4A file, named by the book's title
}

// TrackPlan is one track's work order.
type TrackPlan struct {
	Track library.Track
	Have  int64 // bytes of the partial already on the card
}

// pathFor is a track's card path: a single-file M4B book names its one file by the book's
// title, the rest carry the NN - title layout.
func (bp BookPlan) pathFor(t library.Track) string {
	if bp.SingleFile {
		return BookFilePath(bp.Folder, bp.Title, t.Ext)
	}
	return TrackPath(bp.Folder, t, bp.Count)
}

// ErrNothing is a plan over an empty sync set.
var ErrNothing = errors.New("nothing in the sync set")

// Plan computes the work over the sync set, in add order. A book whose manifest cannot be
// reached and whose cache is empty fails the plan; a book the server deleted is dropped with a
// note. The folders are assigned here (the design's (2) rule at plan time) and saved.
func (e *Engine) Plan(ctx context.Context) (Plan, error) {
	e.Lock()
	if e.plan != nil && time.Since(e.planAt) < planWindow {
		p := *e.plan
		e.Unlock()
		return p, nil
	}
	set := make([]library.SyncEntry, len(e.set))
	copy(set, e.set)
	e.Unlock()
	if len(set) == 0 {
		return Plan{}, ErrNothing
	}

	books := library.LoadBooks(e.dir)
	var p Plan
	p.Free = e.Free(e.card)
	for _, en := range set {
		rec, err := e.store.Manifest(ctx, en.ItemID)
		if errors.Is(err, library.ErrBookGone) {
			p.Gone = append(p.Gone, en.ItemID)
			e.Lock()
			e.dropSetLocked(en.ItemID)
			e.gone++
			e.Unlock()
			continue
		}
		if err != nil {
			if cached := books[en.ItemID]; cached != nil && len(cached.Tracks) > 0 {
				rec = *cached // the server is out of reach: the cache plans what it knows
			} else {
				return Plan{}, err
			}
		}
		e.enableMP3(ctx, &rec, true)
		bp := e.bookPlan(&rec, books)
		p.Books = append(p.Books, bp)
		p.Total += bp.Bytes
	}
	e.Lock()
	if len(p.Gone) > 0 {
		e.saveSetLocked()
	}
	e.plan, e.planAt = &p, time.Now()
	e.Unlock()
	return p, nil
}

// dropSetLocked takes a book out of the set; the caller holds the lock.
func (e *Engine) dropSetLocked(id string) {
	for i, en := range e.set {
		if en.ItemID == id {
			e.set = append(e.set[:i], e.set[i+1:]...)
			delete(e.st, id)
			return
		}
	}
}

// bookPlan is one book's work: the codec gate first, then the card's state per track, then the
// folder when work remains.
func (e *Engine) bookPlan(rec *library.BookRecord, books library.Books) BookPlan {
	tracks := rec.PlayTracks()
	bp := BookPlan{ID: rec.ID, Title: rec.Title, Author: rec.Author,
		Folder: rec.Folder, Count: len(tracks), SingleFile: rec.CardSingleFile()}
	for _, t := range tracks {
		if !playable[t.Codec] {
			bp.NotPlayable++
			continue
		}
		if st, err := os.Stat(bp.pathFor(t)); err == nil && st.Size() == t.Size {
			bp.OnCard++
			continue
		}
		have := int64(0)
		if st, err := os.Stat(e.partialPath(rec.ID, t.Index)); err == nil && st.Size() <= t.Size {
			have = st.Size()
		}
		bp.Tracks = append(bp.Tracks, TrackPlan{Track: t, Have: have})
		bp.Bytes += t.Size - have
		bp.Total += t.Size
	}
	// the single-file M4B's length guard, from the manifest's whole-book duration (seconds)
	if rec.CardSingleFile() && len(bp.Tracks) > 0 {
		h := rec.Duration / 3600
		bp.LongM4B = h > M4BWarnHours
		bp.VeryLongM4B = h > M4BStopHours
	}
	if len(bp.Tracks) > 0 && rec.Folder == "" {
		folder := e.folderFor(rec, books)
		rec.Folder = folder
		bp.Folder = folder
		books[rec.ID] = rec // this pass's next book must see the folder, or both take the same one
		// persisted through the one serialization the record writes have, so a track landing
		// mid-plan cannot have its Files entry clobbered by this save
		if err := library.MutateBooks(e.dir, func(all library.Books) {
			if r := all[rec.ID]; r != nil && r.Folder == "" {
				r.Folder = folder
			}
		}); err != nil {
			logf("books.json: %v", err)
		}
	}
	return bp
}

// folderFor picks a book's folder: its own when a record holds it, else the author+title base,
// else the next ` (n)` — a colliding folder is taken whatever wrote it (the design's rule).
func (e *Engine) folderFor(rec *library.BookRecord, books library.Books) string {
	base := BookFolder(e.card, rec.Author, rec.Title)
	cand := base
	for n := 2; ; n++ {
		taken := false
		for _, other := range books {
			if other.ID != rec.ID && other.Folder == cand {
				taken = true
				break
			}
		}
		if !taken {
			if _, err := os.Stat(cand); os.IsNotExist(err) {
				return cand
			}
			taken = true // on the card, unowned: not this book's to reuse
		}
		cand = base + " (" + itoa(n) + ")"
	}
}
