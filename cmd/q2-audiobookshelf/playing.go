package main

// The play intents and the playing page: every way a listen starts (Play, Continue, a chapter,
// a track) writes the same kind of queue, and Now Playing's ⋯ opens the playing book's actions.

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/playback"
	"q2-audiobookshelf/internal/q2spot"
)

// relayLine is a queue line's address as the player sees it: a relay URL.
func relayLine(path string) bool {
	return strings.HasPrefix(path, "http://127.0.0.1:")
}

// streamNote counts a book's relay lines into words for a play or continue row: all of the
// book streams when nothing landed on the card, part of it when the card holds some.
func streamNote(book playback.Book) string {
	miss := 0
	for _, l := range book.Tracks {
		if relayLine(l.Path) {
			miss++
		}
	}
	if miss == 0 {
		return ""
	}
	if miss == len(book.Tracks) {
		return "streams over Wi-Fi"
	}
	return fmt.Sprintf("%d of %d tracks stream", miss, len(book.Tracks))
}

// playIntent is Play or Continue on a book's page. The queue is the same either way; the place
// differs: from the start, or where the newest record — the server's or the local one — says
// the listener stands.
func (a *app) playIntent(id string, fromStart bool) q2spot.Reply {
	rec, ok := a.playRecord(id)
	if !ok {
		return q2spot.Fail(q2spot.Unavailable,
			"Not on the card — press Download while the server is in reach")
	}
	if len(rec.PlayTracks()) == 0 {
		return q2spot.Fail(q2spot.Unavailable, "The book has no audio tracks")
	}
	book := playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)
	if a.streamM4BTooLong(rec, book) {
		return q2spot.Fail(q2spot.Unavailable, "Too long to play on the Q2 — split it into parts")
	}
	toast := "Playing"
	at := 0.0
	if !fromStart {
		var src string
		at, src = a.player.Continue(id)
		if src != "none" {
			toast = "Continuing at " + clock(at)
		}
	}
	var err error
	if fromStart {
		err = a.player.Play(book, 0, time.Now())
	} else {
		err = a.player.PlayAt(book, at, time.Now())
	}
	if err != nil {
		return q2spot.Fail(q2spot.Unavailable, cutMsg(err.Error()))
	}
	if note := streamNote(book); note != "" {
		toast += " · " + note
	}
	return q2spot.Reply{Message: cutMsg(toast)}
}

// playChapter plays from a chapter row of the server book page: the queue starts at the track
// containing the chapter's start.
func (a *app) playChapter(id, arg string) q2spot.Reply {
	ch := atoi(arg)
	ctx, cancel := sectionCtx()
	defer cancel()
	it, err := a.store.Book(ctx, id)
	if err != nil {
		return failFor(err)
	}
	if ch < 0 || ch >= len(it.Media.Chapters) {
		return q2spot.Fail(q2spot.Unavailable, "No such chapter")
	}
	rec, ok := a.playRecordItem(it)
	if !ok || len(rec.PlayTracks()) == 0 {
		return q2spot.Fail(q2spot.Unavailable, "The book has no audio tracks")
	}
	book := playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)
	if a.streamM4BTooLong(rec, book) {
		return q2spot.Fail(q2spot.Unavailable, "Too long to play on the Q2 — split it into parts")
	}
	at := it.Media.Chapters[ch].Start
	if err := a.player.PlayAt(book, at, time.Now()); err != nil {
		return q2spot.Fail(q2spot.Unavailable, cutMsg(err.Error()))
	}
	msg := "Playing from " + it.Media.Chapters[ch].Title
	if note := streamNote(book); note != "" {
		msg += " · " + note
	}
	return q2spot.Reply{Message: cutMsg(msg)}
}

// playTrack plays from a track row of the downloaded book's list: the queue starts at that
// track. The row's number is the record's own (1-based, the card names'); the queue line is
// 0-based.
func (a *app) playTrack(id, arg string) q2spot.Reply {
	n := atoi(arg)
	rec, ok := a.playRecord(id)
	if !ok || len(rec.PlayTracks()) == 0 {
		return q2spot.Fail(q2spot.Unavailable, "Not downloaded")
	}
	if n < 1 || n > len(rec.PlayTracks()) {
		return q2spot.Fail(q2spot.Unavailable, "No such track")
	}
	book := playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)
	if a.streamM4BTooLong(rec, book) {
		return q2spot.Fail(q2spot.Unavailable, "Too long to play on the Q2 — split it into parts")
	}
	if err := a.player.Play(book, n-1, time.Now()); err != nil {
		return q2spot.Fail(q2spot.Unavailable, cutMsg(err.Error()))
	}
	msg := "Playing from track " + strconv.Itoa(n)
	if note := streamNote(book); note != "" {
		msg += " · " + note
	}
	return q2spot.Reply{Message: cutMsg(msg)}
}

// playingPage is Now Playing's ⋯ while one of the app's queues plays: the place, then the
// book's actions — Download or Remove by the card's state, Chapters, Mark as Finished. The op
// arrives with no arguments; the session knows the book.
func (a *app) playingPage() q2spot.Reply {
	id, title, at, length, ok := a.player.Current()
	if !ok {
		return q2spot.Reply{Message: "Nothing playing from Audiobookshelf"}
	}
	var rows []q2spot.Row
	pct := 0
	if length > 0 {
		pct = int(at/length*100 + 0.5)
	}
	rows = append(rows, info(cutRow(title), fmt.Sprintf("Bookshelf · %d%%", pct)))
	if rec, recOK := a.playRecord(id); recOK {
		if a.engine.HasFiles(id) {
			rows = append(rows, actCtx("dremove", "Remove", "From the card — press twice", id))
		} else {
			rows = append(rows, actCtx("syncadd", "Download", "To the card's Audiobooks", id))
		}
		if rec.CardSingleFile() {
			rows = append(rows, info("Chapters", "The firmware reads them from the file"))
		} else {
			rows = append(rows, list("dtracks", "Chapters", plural(len(rec.PlayTracks()), "track"), id))
		}
	} else {
		// The book's facts never arrived (signed out since the queue went out): the
		// chapters are the server's when it can answer.
		rows = append(rows, list("chapters", "Chapters", "", id))
		rows = append(rows, actCtx("syncadd", "Download", "To the card's Audiobooks", id))
	}
	rows = append(rows, actCtx("dmark", "Mark as Finished", "On the server too", id+" 1"))
	return q2spot.Reply{Rows: rows}
}

// bookPlayRows is a book page's play rows: Continue at the newest record's place when the book
// is under way, Play when it is not. note names what streams, when anything does.
func bookPlayRows(a *app, rec library.BookRecord, at float64, has bool, id string) []q2spot.Row {
	note := ""
	if len(rec.PlayTracks()) > 0 {
		note = streamNote(playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL))
	}
	var rows []q2spot.Row
	if has {
		sub := "At " + clock(at)
		if note != "" {
			sub += " · " + note
		}
		rows = append(rows, actCtx("dcontinue", "Continue", sub, id),
			actCtx("dplay", "Play from start", "", id))
	} else {
		sub := ""
		if note != "" {
			sub = note
		}
		rows = append(rows, actCtx("dplay", "Play", sub, id))
	}
	return rows
}
