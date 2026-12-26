package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/playback"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sync"
)

// The Downloaded and Downloads sections, and the sync-set and queue ops. Downloaded reads the
// card's records only — it works with the server unreachable. Downloads shows the queue live
// (a refresh reply every 2 s while it runs, the plan's preview otherwise). The pause, resume
// and cancel rows are actions beside each progress row: the firmware ignores presses and holds
// on a progress row.

// background is a clock for the ops whose reply is a toast: the store's asks carry the HTTP
// client's own timeout, so a slow server answers as words instead of a hang.
func (a *app) background() context.Context { return context.Background() }

// syncAdd is a hold Play/Pause on a book row: the book joins or leaves the sync set, and the
// toast names what happened.
func (a *app) syncAdd(id string) q2spot.Reply {
	msg := a.engine.Toggle(a.background(), id)
	if msg == "Removed from Sync" {
		a.autoMute(id) // the user took it out: auto-download leaves it out
	}
	return q2spot.Reply{Message: msg}
}

// downloadsPage is the queue: the plan's preview and Start when stopped, live progress rows
// while it runs.
func (a *app) downloadsPage() q2spot.Reply {
	snap := a.engine.Snapshot()
	if !snap.CanDownload {
		return q2spot.Reply{Rows: []q2spot.Row{info("Your account can't download",
			"The server's user lacks the permission")}}
	}
	var rows []q2spot.Row
	if snap.Gone > 0 {
		rows = append(rows, info(plural(snap.Gone, "book")+" gone from the server",
			"Dropped from the queue"))
	}
	if snap.Note != "" {
		rows = append(rows, info(cutRow(snap.Note), ""))
	}
	// the plan's numbers (a 30 s cache inside): the waiting books' bytes and the Start row
	var plan *sync.Plan
	if len(snap.Books) > 0 {
		ctx, cancel := sectionCtx()
		defer cancel()
		if p, err := a.engine.Plan(ctx); err == nil {
			plan = &p
		}
	}
	for _, b := range snap.Books {
		switch b.Phase {
		case sync.PhaseDone:
			rows = append(rows, info(b.Title, "Downloaded"))
		case sync.PhaseWaiting, sync.PhaseActive, sync.PhasePaused,
			sync.PhasePartial, sync.PhaseFailed:
			rows = append(rows, q2spot.Row{Kind: "progress", Title: b.Title,
				Subtitle: dlSub(b), Position: strconv.Itoa(b.Pct)})
			if b.Phase == sync.PhaseActive {
				rows = append(rows, actCtx("syncpause", "Pause", b.Title, b.ID))
			}
			if b.Phase == sync.PhasePaused {
				rows = append(rows, actCtx("syncresume", "Resume", b.Title, b.ID))
			}
			if b.Phase != sync.PhaseDone {
				rows = append(rows, actCtx("synccancel", "Cancel", b.Title, b.ID))
			}
		}
	}
	if len(rows) == 0 && snap.Note == "" {
		rows = append(rows, info("Nothing queued", "Hold Play/Pause on a book to add it"))
	}
	if plan != nil && !snap.Running && plan.Total > 0 {
		if plan.Total > plan.Free {
			rows = append(rows, info("The card needs "+humanSize(plan.Total)+" free",
				"It has "+humanSize(plan.Free)))
		} else {
			rows = append(rows, act("syncstart", "Start",
				plural(len(plan.Books), "book")+" · "+humanSize(plan.Total)))
		}
	}
	if snap.HasFailed {
		rows = append(rows, act("syncretry", "Retry failed", ""))
	}
	if len(snap.Books) > 0 {
		rows = append(rows, act("syncstop", "Cancel all", ""))
	}
	r := q2spot.Reply{Rows: rows}
	if snap.Running {
		r.Message = "refresh" // the live page: asked again every 2 s while it is on top
	}
	return r
}

// dlSub is a download row's detail, the plan's `34% · 412 of 1200 MB · 8 min left`.
func dlSub(b sync.BookSnap) string {
	var parts []string
	if b.Total > 0 {
		parts = append(parts, strconv.Itoa(b.Pct/10)+"%",
			humanSize(b.Have)+" of "+humanSize(b.Total))
	}
	if b.Eta > 0 {
		parts = append(parts, humanDur(b.Eta.Seconds())+" left")
	}
	switch {
	case b.Failed > 0:
		parts = append(parts, plural(b.Failed, "track")+" failed")
	case b.Missing > 0:
		parts = append(parts, plural(b.Missing, "track")+" missing")
	case b.Skipped > 0:
		parts = append(parts, plural(b.Skipped, "track")+" skipped")
	case b.NotPlayable > 0:
		parts = append(parts, plural(b.NotPlayable, "track")+" not playable")
	}
	return strings.Join(nonEmpty(parts), " · ")
}

// downloadedPage lists what is on the card, from the records: it works with the server
// unreachable, and a book deleted by hand over USB drops out here.
func (a *app) downloadedPage() q2spot.Reply {
	var rows []q2spot.Row
	for _, d := range a.engine.Downloaded() {
		state := "Downloaded"
		if d.Partial {
			state = "Partial"
		}
		r := list("dbook", d.Rec.Title,
			strings.Join(nonEmpty([]string{d.Rec.Author, humanSize(d.Rec.Size), state}), " · "),
			d.Rec.ID)
		r.Position = "syncadd"
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		rows = append(rows, info("Nothing downloaded yet",
			"Hold Play/Pause on a book, or press Download on its page"))
	}
	return q2spot.Reply{Rows: rows}
}

// dbookPage is a downloaded book's page, read from the record: no server in the loop.
func (a *app) dbookPage(id string) q2spot.Reply {
	rec, ok := a.engine.Record(id)
	if !ok {
		return q2spot.Fail(q2spot.Unavailable, "Not downloaded")
	}
	var rows []q2spot.Row
	state := "Downloaded"
	if rec.MP3Mode() {
		state += " · " + plural(len(rec.Parts), "MP3 part")
	} else if rec.SingleFile() {
		state += " · one file"
	}
	rows = append(rows, info(rec.Title,
		strings.Join(nonEmpty([]string{rec.Author, humanDur(rec.Duration),
			humanSize(rec.Size), state}), " · ")))
	if rec.Series != "" {
		sub := ""
		if rec.Sequence != "" {
			sub = "Book " + rec.Sequence + " in the series"
		}
		rows = append(rows, info("Series: "+rec.Series, sub))
	}
	if rec.Finished {
		rows = append(rows, info("Finished", ""))
	}
	// The play rows: Continue at the local record's place (the press compares it with the
	// server's newest), Play from the start.
	contSub := "Where you left off"
	if b, ok := a.player.Position(id); ok {
		contSub = "At " + clock(b.BookTime)
	}
	if note := streamNote(playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)); note != "" {
		contSub += " · " + note
	}
	rows = append(rows,
		actCtx("dcontinue", "Continue", contSub, id),
		actCtx("dplay", "Play from start", "", id),
		actCtx("dremove", "Remove", "From the card — press twice", id),
		list("dtracks", "Chapters", plural(len(rec.PlayTracks()), "track"), id),
		actCtx("dredownload", "Re-download", "Check the server for changes", id),
		list("details", "Details", "Record, paths, server updated", id))
	if rec.Finished {
		rows = append(rows, actCtx("dmark", "Mark not finished", "", id+" 0"))
	} else {
		rows = append(rows, actCtx("dmark", "Mark finished", "On the server too", id+" 1"))
	}
	loc, err := filepath.Rel(a.opts.card, rec.Folder)
	if err != nil || strings.HasPrefix(loc, "..") {
		loc = rec.Folder
	}
	rows = append(rows, info("Lives in "+loc, ""))
	return q2spot.Reply{Rows: rows}
}

// dtracksPage is a downloaded book's track list, from the record. A single-file M4B carries its
// own chapters; the firmware reads them from the file.
func (a *app) dtracksPage(id string) q2spot.Reply {
	rec, ok := a.engine.Record(id)
	if !ok {
		return q2spot.Fail(q2spot.Unavailable, "Not downloaded")
	}
	if rec.CardSingleFile() {
		return q2spot.Reply{Rows: []q2spot.Row{info("One file",
			"The firmware reads its chapters from the file")}}
	}
	var rows []q2spot.Row
	for _, t := range rec.PlayTracks() {
		// A press plays from the track: the queue starts there, streamed when the file
		// is not on the card.
		rows = append(rows, actCtx("dtrackplay", fmtIdx(t.Index)+" · "+trackTitle(t),
			clock(t.StartOffset), id+" "+strconv.Itoa(t.Index)))
	}
	if len(rows) == 0 {
		rows = append(rows, info("No tracks", "The record holds none"))
	}
	return q2spot.Reply{Rows: rows}
}

// trackTitle is a record track's display name: its own title, the filename less extension, or
// Chapter N — the same fallbacks the card file's name went through.
func trackTitle(t library.Track) string {
	s := strings.TrimSpace(t.Title)
	if s != "" && t.Ext != "" && strings.HasSuffix(s, t.Ext) {
		s = strings.TrimSpace(s[:len(s)-len(t.Ext)])
	}
	if s == "" {
		s = strings.TrimSuffix(strings.TrimSpace(t.Filename), t.Ext)
	}
	if s == "" {
		s = "Chapter " + strconv.Itoa(t.Index)
	}
	return s
}

// fmtIdx is a track index as the card names it: at least two digits.
func fmtIdx(n int) string {
	s := strconv.Itoa(n)
	if len(s) < 2 {
		s = "0" + s
	}
	return s
}

// syncStart is the preview's Start press: the queue goes, books in add order.
func (a *app) syncStart() q2spot.Reply {
	if err := a.engine.Start(); err != nil {
		return q2spot.Reply{Message: cutMsg(err.Error())}
	}
	return q2spot.Reply{Message: "Downloading"}
}

func (a *app) syncPause(id string) q2spot.Reply {
	a.engine.Pause(id)
	return q2spot.Reply{Message: "Paused"}
}

func (a *app) syncResume(id string) q2spot.Reply {
	a.engine.Resume(id)
	return q2spot.Reply{Message: "Resumed"}
}

// syncCancel takes a book out of the queue; a running download of it stops after its current
// track.
func (a *app) syncCancel(id string) q2spot.Reply {
	a.autoMute(id) // a book taken out of the queue stays out of auto-download
	a.engine.Cancel(id)
	return q2spot.Reply{Message: "Removed from Sync"}
}

func (a *app) syncStop() q2spot.Reply {
	for _, id := range a.engine.Set() {
		a.autoMute(id)
	}
	a.engine.CancelAll()
	return q2spot.Reply{Message: "Queue cleared"}
}

func (a *app) syncRetry() q2spot.Reply {
	a.engine.RetryFailed()
	return q2spot.Reply{Message: "Retrying failed tracks"}
}

// rmArm remembers a Remove row's first press, per book: the second press inside the window
// removes, anything else asks again.
const rmArmWindow = 10 * time.Second

func (a *app) dremove(id string) q2spot.Reply {
	a.mu.Lock()
	t0, ok := a.rmArm[id]
	fresh := ok && time.Since(t0) < rmArmWindow
	if fresh {
		delete(a.rmArm, id)
	} else {
		a.rmArm[id] = time.Now()
	}
	a.mu.Unlock()
	if !fresh {
		return q2spot.Reply{Message: "Press again to remove"}
	}
	msg := a.engine.RemoveBook(id)
	if strings.HasPrefix(msg, "Removed ") {
		a.autoMute(id) // a book removed from the card is not auto-downloaded back
	}
	return q2spot.Reply{Message: msg}
}

// dmark sets the book's finished flag on the server; the record follows so the row's label
// flips without another ask.
func (a *app) dmark(id, flag string) q2spot.Reply {
	finished := flag == "1"
	if !a.syncOn() {
		// Sync Progress Off: no server write at all — the local record's flag changes,
		// and turning the switch On does not carry a manual mark back.
		a.engine.SetFinished(id, finished)
		if finished {
			return q2spot.Reply{Message: "Marked finished · Sync Progress is Off"}
		}
		return q2spot.Reply{Message: "Marked not finished · Sync Progress is Off"}
	}
	c := a.store.Client()
	if c == nil {
		return q2spot.Reply{Message: "The server is unreachable"}
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	if err := c.MarkFinished(ctx, id, finished); err != nil {
		msg := "The server refused"
		switch {
		case errors.Is(err, abs.ErrOffline):
			msg = "The server is unreachable"
		case errors.Is(err, abs.ErrAuth):
			msg = "Signed out — sign in again"
		}
		return q2spot.Reply{Message: msg}
	}
	a.engine.SetFinished(id, finished)
	if finished {
		return q2spot.Reply{Message: "Marked finished"}
	}
	return q2spot.Reply{Message: "Marked not finished"}
}
