package main

// Settings: the seventh section — the account and Sign Out, the library picker, the two toggles
// (Sync Progress, New Books Auto-Download), Manage from Your Phone, About — plus the Log and the
// per-book Details pages. The phone page's manage mode lives in manage.go.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sync"
)

// onOff is a toggle row's subtitle.
func onOff(on bool) string {
	if on {
		return "On"
	}
	return "Off"
}

// settingsPage is the Settings section: the rows the spec names, Library present only when the
// server has more than one book library. While the phone page is open it reports refresh so the
// firmware keeps asking (the same gap rule as the signed-out root stops the page when the QR
// page is left).
func (a *app) settingsPage() q2spot.Reply {
	creds := a.store.Creds()
	rows := []q2spot.Row{
		info("Account", creds.Username+" · "+hostOnly(creds.Server)),
		act("signout", "Sign Out", "Clears the sign-in, leaves downloads"),
	}
	if libs, err := a.bookLibraries(); err == nil && len(libs) > 1 {
		rows = append(rows, list("librarypick", "Library", creds.LibraryName, ""))
	}
	a.mu.Lock()
	syncOff, auto := a.set.SyncOff, a.set.AutoDownload
	a.mu.Unlock()
	rows = append(rows,
		act("togsync", "Sync Progress", onOff(!syncOff)),
		act("togauto", "New Books Auto-Download", onOff(auto)))
	manage := act("manage", "Manage from Your Phone", "Sign out, library, sync queue")
	if a.signin.active() {
		manage.Kind, manage.URI = "remote", "" // the QR page is open: pressing reopens it
	}
	rows = append(rows, manage,
		list("about", "About", "Version, server, card space", ""),
		list("log", "Log", "The app's recent log lines", "0"))
	msg := ""
	if a.signin.active() {
		msg = "refresh"
	}
	return q2spot.Reply{Message: msg, Rows: rows}
}

// bookLibraries is the server's book libraries, cached by the store; error when signed out or the
// server is unreachable.
func (a *app) bookLibraries() ([]abs.Library, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sectionIn)
	defer cancel()
	return a.store.BookLibraries(ctx)
}

// signOut is the press-twice row: the first press arms, the second signs out.
func (a *app) signOut() q2spot.Reply {
	a.mu.Lock()
	t0, ok := a.rmArm["signout"]
	fresh := ok && time.Since(t0) < rmArmWindow
	if fresh {
		delete(a.rmArm, "signout")
	} else {
		a.rmArm["signout"] = time.Now()
	}
	a.mu.Unlock()
	if !fresh {
		return q2spot.Reply{Message: "Press again to sign out"}
	}
	return q2spot.Reply{Message: cutMsg(a.signOutNow())}
}

// signOutNow clears the sign-in: pending progress writes flush first when the server answers;
// pending flags that cannot reach it are dropped with a log note (never half-sent to whoever
// signs in next). Downloads, their records and the local positions stay on the card; the
// in-memory track-fact cache goes.
func (a *app) signOutNow() string {
	syncOn := a.syncOn()
	if a.player != nil {
		if a.store.SignedIn() && syncOn {
			ctx, cancel := context.WithTimeout(context.Background(), sectionIn)
			a.player.FlushPending(ctx)
			cancel()
		}
		if n := a.player.PendingCount(); n > 0 {
			a.player.DropPending()
			why := "the server is unreachable"
			switch {
			case !syncOn:
				why = "Sync Progress is Off"
			case !a.store.SignedIn():
				why = "not signed in"
			}
			log.Printf("sign-out: %d pending progress writes dropped (%s)", n, why)
		}
	}
	// An open phone page (manage or sign-in) must not survive the sign-out: its keys go and
	// its socket closes, so the next phone press starts a fresh page instead of reusing it.
	a.signin.stopAsync()
	if a.store.SignedIn() {
		log.Printf("signed out of %s", hostOnly(a.store.Creds().Server))
	}
	if err := a.store.SignOut(); err != nil {
		log.Printf("sign-out: %v", err)
		return "Couldn't clear the sign-in"
	}
	a.mu.Lock()
	a.playRecs = nil
	a.mu.Unlock()
	return "Signed out"
}

// libraryPickPage lists the server's book libraries; the current one says so.
func (a *app) libraryPickPage() q2spot.Reply {
	libs, err := a.bookLibraries()
	if err != nil {
		return failFor(err)
	}
	if len(libs) == 0 {
		return q2spot.Reply{Rows: []q2spot.Row{info("No book libraries", "The server lists none")}}
	}
	cur := a.store.Creds().LibraryID
	var rows []q2spot.Row
	for _, l := range libs {
		sub := ""
		if l.ID == cur {
			sub = "Current library"
		}
		rows = append(rows, actCtx("libset", l.Name, sub, l.ID))
	}
	return q2spot.Reply{Rows: rows}
}

// librarySet stores the chosen library (the store saves it to credentials and drops the cached
// pages, so the browse sections read the new library at once).
func (a *app) librarySet(id string) q2spot.Reply {
	ctx, cancel := sectionCtx()
	defer cancel()
	lib, err := a.store.SetLibrary(ctx, id)
	if err != nil {
		if errors.Is(err, abs.ErrOffline) || errors.Is(err, context.DeadlineExceeded) {
			return q2spot.Reply{Message: "The server is unreachable"}
		}
		return q2spot.Reply{Message: cutMsg(err.Error())}
	}
	log.Printf("library: %s", lib.Name)
	return q2spot.Reply{Message: "Library: " + lib.Name}
}

// toggleSync flips Sync Progress and writes config.json. Turning it back On flushes the positions
// that waited: the write-back resumes from the local record.
func (a *app) toggleSync() q2spot.Reply {
	s := a.changeSetting(func(s *settings) { s.SyncOff = !s.SyncOff })
	if !s.SyncOff && a.player != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			a.player.FlushPending(ctx)
		}()
	}
	return q2spot.Reply{Message: "Sync Progress " + onOff(!s.SyncOff)}
}

// setSync is the phone page's switch and the tests' door: on = writes to the server, off = parks.
func (a *app) setSync(on bool) {
	a.changeSetting(func(s *settings) { s.SyncOff = !on })
	if on && a.player != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			a.player.FlushPending(ctx)
		}()
	}
}

// toggleAuto flips New Books Auto-Download; On checks the followed series at once.
func (a *app) toggleAuto() q2spot.Reply {
	s := a.changeSetting(func(s *settings) { s.AutoDownload = !s.AutoDownload })
	if s.AutoDownload {
		a.autoClearRefused()
		go a.autoDownloadCheck()
	}
	return q2spot.Reply{Message: "New Books Auto-Download " + onOff(s.AutoDownload)}
}

// setAuto is the phone page's switch and the tests' door.
func (a *app) setAuto(on bool) {
	a.changeSetting(func(s *settings) { s.AutoDownload = on })
	if on {
		a.autoClearRefused()
		go a.autoDownloadCheck()
	}
}

// aboutPage is the About page: the app's version, the server's own, and the card space the
// app's downloaded books take (the sum of the downloaded records' sizes).
func (a *app) aboutPage() q2spot.Reply {
	rows := []q2spot.Row{
		info("Audiobookshelf on the Q2", version),
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	if v, err := a.store.ServerVersion(ctx); err == nil && v != "" {
		rows = append(rows, info("Server", "Audiobookshelf "+v))
	} else if err != nil && (errors.Is(err, abs.ErrOffline) || errors.Is(err, context.DeadlineExceeded)) {
		rows = append(rows, info("Server", "Unreachable — version unknown"))
	} else {
		rows = append(rows, info("Server", "Version unknown"))
	}
	var used int64
	n := 0
	for _, d := range a.engine.Downloaded() {
		used += d.Rec.Size
		n++
	}
	space := humanSize(used)
	if space == "" {
		space = "0 KB"
	}
	rows = append(rows,
		info("Downloads on the card", space+" · "+plural(n, "book")),
		info("Server address", hostOnly(a.store.Creds().Server)),
	)
	return q2spot.Reply{Rows: rows}
}

// logPage shows the app's rotated log (log.txt on the card): pages of lines from the newest back,
// each line's time in the subtitle and its text in the title.
const logPageSize = 24

func (a *app) logPage(cursor string) q2spot.Reply {
	from := atoi(cursor)
	b, err := os.ReadFile(filepath.Join(a.opts.dir, "log.txt"))
	if err != nil || len(b) == 0 {
		return q2spot.Reply{Rows: []q2spot.Row{info("No log yet", "The app writes it as it runs")}}
	}
	raw := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	// newest first: offset 0 is the newest line
	var lines []string
	for i := len(raw) - 1; i >= 0 && len(lines) < 400; i-- {
		if s := strings.TrimSpace(raw[i]); s != "" {
			lines = append(lines, s)
		}
	}
	end := from + logPageSize
	if from >= len(lines) {
		from = 0
		end = min(logPageSize, len(lines))
	}
	if end > len(lines) {
		end = len(lines)
	}
	var rows []q2spot.Row
	for _, l := range lines[from:end] {
		when, text := "", l
		if len(l) > 20 && l[4] == '/' && l[7] == '/' && l[10] == ' ' {
			when, text = l[:19], strings.TrimSpace(l[19:])
		}
		rows = append(rows, info(cutRow(text), when))
	}
	if q2.HasCap("window") {
		if from > 0 {
			rows = append(rows, pageRow(false, "Newer", strconv.Itoa(max(0, from-logPageSize))))
		}
		if end < len(lines) {
			rows = append(rows, pageRow(true, "Older", strconv.Itoa(end)))
		}
	}
	return q2spot.Reply{Rows: rows}
}

// detailsPage is one book's record read-only for troubleshooting: where its state stands, the
// server's updatedAt it was fetched at, and every track's name and card path (or "not on card").
func (a *app) detailsPage(id string) q2spot.Reply {
	rec, ok := a.engine.Record(id)
	if !ok || rec.Folder == "" {
		return a.serverDetails(id)
	}
	tracks := rec.PlayTracks()
	onCard := 0
	for _, t := range tracks {
		if _, err := os.Stat(trackPathFor(rec, t)); err == nil {
			onCard++
		}
	}
	state := fmt.Sprintf("%d of %d tracks on the card", onCard, len(tracks))
	switch {
	case len(tracks) > 0 && onCard == len(tracks):
		state = "Complete"
	case onCard == 0:
		state = "No files on the card yet"
	}
	rows := []q2spot.Row{
		info(rec.Title, strings.Join(nonEmpty([]string{rec.Author, state}), " · ")),
		info("State", fmt.Sprintf("%s · %d files recorded", state, len(rec.Files))),
	}
	upd := "never"
	if rec.Updated > 0 {
		upd = time.UnixMilli(rec.Updated).UTC().Format("2006-01-02 15:04 UTC")
	}
	rows = append(rows, info("Server updated", upd))
	rows = append(rows, info("Folder", rec.Folder))
	for _, t := range tracks {
		path := trackPathFor(rec, t)
		sub := path
		if _, err := os.Stat(path); err != nil {
			sub = "not on card · " + path
		}
		rows = append(rows, info(fmtIdx(t.Index)+" · "+trackTitle(t), cutRow(sub)))
		if len(rows) >= q2spot.MaxRows-2 {
			break
		}
	}
	return q2spot.Reply{Rows: rows}
}

// serverDetails is the Details page for a book with no local record: what the server says.
func (a *app) serverDetails(id string) q2spot.Reply {
	ctx, cancel := sectionCtx()
	defer cancel()
	it, err := a.store.Book(ctx, id)
	if err != nil {
		if errors.Is(err, abs.ErrNotFound) {
			return q2spot.Reply{Rows: []q2spot.Row{
				info("No record", "The book is neither on the card nor on the server"),
			}}
		}
		return failFor(err)
	}
	upd := "never"
	if it.Updated > 0 {
		upd = time.UnixMilli(int64(it.Updated)).UTC().Format("2006-01-02 15:04 UTC")
	}
	rec, ok := a.playRecordItem(it)
	n := 0
	if ok {
		n = len(rec.PlayTracks())
	}
	return q2spot.Reply{Rows: []q2spot.Row{
		info(it.Media.Metadata.Title, "Not downloaded"),
		info("State", "No record — the book has never been downloaded"),
		info("Server updated", upd),
		info("Tracks", plural(n, "track")),
	}}
}

// trackPathFor is the card path the engine names a track with (the single-file M4B under the
// book's title, the rest numbered).
func trackPathFor(rec library.BookRecord, t library.Track) string {
	if rec.CardSingleFile() {
		return sync.BookFilePath(rec.Folder, rec.Title, t.Ext)
	}
	return sync.TrackPath(rec.Folder, t, len(rec.PlayTracks()))
}

// autoDownloadCheck is the New Books Auto-Download pass, run at start, hourly, and when the
// toggle turns On. "Followed series" are the series the user has downloaded a book from (the
// records with files on the card); every book in such a series that is neither downloaded nor
// already queued is offered to the engine's AddAuto, which applies the guard rails and skips a
// refusal with a log note. It does nothing while the toggle is Off or signed out.
func (a *app) autoDownloadCheck() {
	if !a.autoDownloadOn() {
		return
	}
	a.autoMu.Lock()
	defer a.autoMu.Unlock()
	if !a.store.SignedIn() || !a.engine.CanDownload() {
		return
	}
	followed := map[string]bool{}
	have := map[string]bool{}
	for _, d := range a.engine.Downloaded() {
		have[d.Rec.ID] = true
		if name := strings.TrimSpace(d.Rec.Series); name != "" {
			followed[strings.ToLower(name)] = true
		}
	}
	if len(followed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	series, err := a.store.AllSeries(ctx)
	if err != nil {
		log.Printf("auto-download: series: %v", err)
		return
	}
	queued := map[string]bool{}
	for _, id := range a.engine.Set() {
		queued[id] = true
	}
	added := 0
	var reserved int64
	for _, s := range series {
		if !followed[strings.ToLower(strings.TrimSpace(s.Name))] {
			continue
		}
		for _, b := range s.Books {
			if have[b.ID] || queued[b.ID] || a.autoSkipped(b.ID) {
				continue
			}
			ok, note, need := a.engine.AddAuto(ctx, b.ID, reserved)
			if ok {
				reserved += need
				queued[b.ID] = true
				added++
				log.Printf("auto-download: queued %q from %s", b.Title(), s.Name)
				if note != "" {
					log.Printf("auto-download: %s: %s", b.Title(), note)
				}
				continue
			}
			if note == "" {
				continue
			}
			if note == sync.AutoNoSpace {
				// space depends on the card and on what earlier books reserved: ask again
				// next hour, but log the same refusal only once per run
				if a.autoMarkLogged(b.ID) {
					log.Printf("auto-download: %s: %s", b.Title(), note)
				}
				continue
			}
			if a.autoMarkRefused(b.ID) {
				log.Printf("auto-download: %s: %s", b.Title(), note)
			}
		}
	}
	if added > 0 {
		log.Printf("auto-download: %d new book(s) queued", added)
	}
}

// The auto-download check's memory for this run: books the user took out of the queue or
// removed from the card (never added back until restart), books the guard rails permanently
// refused (not re-fetched or re-logged every hour), and books whose refusal was logged once.
// All are lazy under a.mu.

func (a *app) autoMute(id string) {
	a.mu.Lock()
	if a.autoMuted == nil {
		a.autoMuted = map[string]bool{}
	}
	a.autoMuted[id] = true
	a.mu.Unlock()
}

func (a *app) autoSkipped(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.autoMuted[id] || a.autoRefused[id]
}

// autoMarkLogged says whether this is the first refusal logged for the book this run. A book
// the user removed (muted) is not logged again.
func (a *app) autoMarkLogged(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.autoMuted[id] || a.autoLogged[id] {
		return false
	}
	if a.autoLogged == nil {
		a.autoLogged = map[string]bool{}
	}
	a.autoLogged[id] = true
	return true
}

// autoMarkRefused records a permanent guard-rail refusal and says whether it is new (the
// caller logs it once). A book the user removed (muted) is not logged as a refusal again.
func (a *app) autoMarkRefused(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.autoMuted[id] || a.autoRefused[id] {
		return false
	}
	if a.autoRefused == nil {
		a.autoRefused = map[string]bool{}
	}
	a.autoRefused[id] = true
	if a.autoLogged == nil {
		a.autoLogged = map[string]bool{}
	}
	a.autoLogged[id] = true
	return true
}

func (a *app) autoClearRefused() {
	a.mu.Lock()
	a.autoRefused = nil
	a.autoLogged = nil
	a.mu.Unlock()
}
