package sync

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"q2-audiobookshelf/internal/library"
)

// The state the Downloads and Downloaded pages read. Snapshot is local only — no server ask —
// so both sections work with the server unreachable; the preview's bytes come from Plan.

// Snap is the queue's state at one moment.
type Snap struct {
	Running     bool
	CanDownload bool
	Free        int64
	Gone        int // books the server deleted, dropped from the set this run
	Note        string
	Books       []BookSnap
	HasFailed   bool
}

// BookSnap is one book's row.
type BookSnap struct {
	ID, Title, Author    string
	Phase, Note          string
	Pct                  int // permille, the progress row's bar
	Have, Total          int64
	Eta                  time.Duration
	Failed, Missing      int
	NotPlayable, Skipped int
	InSet, OnCard        bool
}

// Snapshot reads the queue's state and the records: the Downloads page's rows.
func (e *Engine) Snapshot() Snap {
	e.Lock()
	defer e.Unlock()
	s := Snap{Running: e.run, CanDownload: e.CanDownload(),
		Gone: e.gone, Free: e.Free(e.card)}
	books := library.LoadBooks(e.dir) // once, not once per queued book
	for _, en := range e.set {
		bs := e.st[en.ItemID]
		b := BookSnap{ID: en.ItemID, InSet: true}
		if bs != nil {
			b.Title, b.Author, b.Phase, b.Note = bs.Title, bs.Author, bs.Phase, bs.Note
			b.Have, b.Total = bs.Have, bs.Total
			b.Failed, b.Missing, b.NotPlayable, b.Skipped =
				bs.Failed, bs.Missing, bs.NotPlayable, bs.Skipped
			if s.Running && b.Phase == PhaseActive {
				// the track in flight has moved bytes the book's Have does not know of yet
				b.Have += atomic.LoadInt64(&e.live)
			}
		}
		if rec := books[en.ItemID]; rec != nil {
			b.Title = first(b.Title, rec.Title)
			b.Author = first(b.Author, rec.Author)
			b.OnCard = e.onCard(*rec) == len(rec.PlayTracks()) && len(rec.PlayTracks()) > 0
			if b.Phase == "" {
				b.Phase = PhaseWaiting
				if b.OnCard {
					b.Phase = PhaseDone
				}
			}
		}
		if b.Total > 0 {
			b.Pct = int(float64(b.Have) / float64(b.Total) * 1000)
			if b.Pct > 1000 {
				b.Pct = 1000
			}
		}
		if s.Running && b.Phase == PhaseActive && e.rate > 0 {
			b.Eta = time.Duration(float64(b.Total-b.Have) / e.rate * float64(time.Second))
		}
		if bs != nil && bs.Failed > 0 {
			s.HasFailed = true
		}
		s.Books = append(s.Books, b)
	}
	return s
}

// first is a with b as its fallback.
func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Downloaded is one row's data for the Downloaded section.
type Downloaded struct {
	Rec     library.BookRecord
	Partial bool // files the record lists are missing from the card
}

// Downloaded lists the records with something on the card, in folder order, and notices the
// books deleted by hand: a folder that is gone drops its record and its sync-set entry (the
// design's cheap existence check).
func (e *Engine) Downloaded() []Downloaded {
	e.Lock()
	defer e.Unlock()
	var out []Downloaded
	dropped := false
	err := library.MutateBooks(e.dir, func(books library.Books) {
		for id, rec := range books {
			if rec.Folder == "" {
				continue // nothing was ever written for it
			}
			if _, err := os.Stat(rec.Folder); os.IsNotExist(err) {
				// hand-deleted over USB: the record and the set entry go with it
				delete(books, id)
				e.dropSetLocked(id)
				dropped = true
				continue
			}
			have := 0
			for _, f := range rec.Files {
				if _, err := os.Stat(f); err == nil {
					have++
				}
			}
			if have == 0 {
				continue // planned, but nothing landed: it is the Downloads page's news, not this
			}
			out = append(out, Downloaded{Rec: *rec, Partial: have < len(rec.Files)})
		}
	})
	if err != nil {
		logf("books.json: %v", err)
	}
	if dropped {
		e.plan = nil
	}
	// folder order, so the section reads like the firmware's own browser
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Rec.Folder < out[j-1].Rec.Folder; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Record is one book's record, or nothing.
func (e *Engine) Record(id string) (library.BookRecord, bool) {
	if rec := library.LoadBooks(e.dir)[id]; rec != nil {
		return *rec, true
	}
	return library.BookRecord{}, false
}

// RecordByPath is the book whose record holds a card path — a wholly local queue's revive has
// no relay line to name its item, so one of its card paths must. The scan is the whole
// books.json: tens of books of tens of files, nothing.
func (e *Engine) RecordByPath(path string) (library.BookRecord, bool) {
	for _, rec := range library.LoadBooks(e.dir) {
		for _, f := range rec.Files {
			if f == path {
				return *rec, true
			}
		}
	}
	return library.BookRecord{}, false
}

// HasFiles is whether the book's record lists at least one file that sits on the card: the
// difference between queued-or-planned and something landed. A record alone is not proof —
// the plan assigns a folder and saves a manifest record before any byte moves.
func (e *Engine) HasFiles(id string) bool {
	rec := library.LoadBooks(e.dir)[id]
	if rec == nil {
		return false
	}
	for _, f := range rec.Files {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

// SetFinished notes a Mark row's answer in the record, so the page's next look labels the row
// the other way without a server ask.
func (e *Engine) SetFinished(id string, finished bool) {
	e.Lock()
	defer e.Unlock()
	e.saveBooksLocked(func(books library.Books) {
		if r := books[id]; r != nil {
			r.Finished = finished
		}
	})
}

// RemoveBook deletes exactly the files the record lists, then the empty folder and the empty
// author folder, and the book's partials, and drops the record and its sync-set entry. Anything
// else in those folders survives. It holds the engine lock throughout, so a runner finishing a
// track cannot rename a file in after the record is gone (renameRecorded re-checks the record
// under this same lock).
func (e *Engine) RemoveBook(id string) string {
	e.Lock()
	defer e.Unlock()
	books := library.LoadBooks(e.dir)
	rec := books[id]
	if rec == nil || rec.Folder == "" {
		return "Not downloaded"
	}
	title := rec.Title
	for _, f := range rec.Files {
		os.Remove(f)
	}
	os.Remove(rec.Folder)               // only when the removal left it empty
	os.Remove(filepath.Dir(rec.Folder)) // the author folder, ditto
	// the in-flight track's partials go too: nothing of this book stays behind
	if partials, err := filepath.Glob(filepath.Join(library.PartialDir(e.dir), id+"-*.part")); err == nil {
		for _, p := range partials {
			os.Remove(p)
		}
	}
	delete(books, id)
	e.dropSetLocked(id)
	e.clearBookAttempts(id)
	e.plan = nil
	if err := library.SaveBooks(e.dir, books); err != nil {
		logf("books.json: %v", err)
	}
	return "Removed " + title
}
