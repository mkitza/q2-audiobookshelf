package main

// The settings-polish tests: the Settings section and its rows, sign-out, the library picker,
// the signed-in phone page, About, the Sync Progress switch (zero traffic while Off, local
// record kept, flush when On), auto-download with the guard rails, the log and Details pages.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sync"
)

// rowTitled finds a row by its title, for the rows whose URI is empty (info rows) or an op.
func rowTitled(r q2spot.Reply, title string) (q2spot.Row, bool) {
	for _, row := range r.Rows {
		if row.Title == title {
			return row, true
		}
	}
	return q2spot.Row{}, false
}

// seedTracks writes a downloaded record and its card files under card/Audiobooks/<title>. With
// removeLast the last track's file is absent (Details' "not on card" case).
func seedTracks(t *testing.T, dir, card string, rec library.BookRecord, tracks []library.Track, removeLast bool) library.BookRecord {
	t.Helper()
	rec.Tracks = tracks
	rec.Folder = filepath.Join(card, "Audiobooks", rec.Title)
	if err := os.MkdirAll(rec.Folder, 0o755); err != nil {
		t.Fatal(err)
	}
	rec.Files = nil
	for i, tr := range tracks {
		path := sync.TrackPath(rec.Folder, tr, len(tracks))
		if removeLast && i == len(tracks)-1 {
			continue
		}
		if err := os.WriteFile(path, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec.Files = append(rec.Files, path)
	}
	if rec.FetchedAt.IsZero() {
		rec.FetchedAt = time.Now()
	}
	if err := library.MutateBooks(dir, func(b library.Books) { b[rec.ID] = &rec }); err != nil {
		t.Fatal(err)
	}
	return rec
}

// seedDownloaded is one downloaded book on the card: one mp3 track, the record in books.json.
func seedDownloaded(t *testing.T, dir, card, id, title, series string, size, updated int64) library.BookRecord {
	t.Helper()
	rec := library.BookRecord{ID: id, Title: title, Author: "Test Author", Series: series,
		Duration: 600, Size: size, Updated: updated}
	tr := library.Track{Index: 1, Title: "Chapter One", Filename: "01 - Chapter One.mp3",
		Ext: ".mp3", Size: size, Codec: "mp3", Duration: 600}
	return seedTracks(t, dir, card, rec, []library.Track{tr}, false)
}

func (f *browseFke) askedLib(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.libAsked[id]
}

func (f *browseFke) progressWrites() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.progress...)
}

func (f *browseFke) batchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.batches
}

// TestSettingsSection is tasks 1.1 and 1.4: the Settings rows, the Library row's condition,
// About's figures against the records, and Manage from Your Phone's QR page and signed-in page.
func TestSettingsSection(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	// two downloaded books: About's space is their records' sizes summed
	seedDownloaded(t, a.opts.dir, a.opts.card, "li_dl1", "Book One", "", 2<<20, 0)
	seedDownloaded(t, a.opts.dir, a.opts.card, "li_dl2", "Book Two", "", 3<<20, 0)

	r := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"settings"}})
	acct, ok := rowTitled(r, "Account")
	if !ok || !strings.HasPrefix(acct.Subtitle, "me · ") {
		t.Fatalf("account row: %+v", r.Rows)
	}
	if row, ok := rowTitled(r, "Sign Out"); !ok || row.Kind != "action" || row.URI != "signout" {
		t.Errorf("sign out row: %+v", row)
	}
	if _, ok := rowBy(r, "librarypick"); ok {
		t.Errorf("single-library server showed the Library row: %s", rowsText(r))
	}
	if row, ok := rowTitled(r, "Sync Progress"); !ok || row.Subtitle != "On" || row.URI != "togsync" {
		t.Errorf("sync row: %+v", row)
	}
	if row, ok := rowTitled(r, "New Books Auto-Download"); !ok || row.Subtitle != "Off" || row.URI != "togauto" {
		t.Errorf("auto row: %+v", row)
	}
	if row, ok := rowTitled(r, "Manage from Your Phone"); !ok || row.URI != "manage" {
		t.Errorf("manage row: %+v", row)
	}
	if row, ok := rowTitled(r, "About"); !ok || row.URI != "about" {
		t.Errorf("about row: %+v", row)
	}
	if _, ok := rowTitled(r, "Log"); !ok {
		t.Errorf("no Log row: %s", rowsText(r))
	}

	// About: app version, server version from /status, card space from the records
	ab := a.device(q2spot.Request{ID: "2", Op: "about"})
	joined := rowsText(ab)
	for _, want := range []string{version, "Audiobookshelf 2.38.0", "5 MB · 2 books"} {
		if !strings.Contains(joined, want) {
			t.Errorf("about lacks %q:\n%s", want, joined)
		}
	}

	// Manage from Your Phone: even after sitting on Settings past the page-left gap, the press
	// resets the menu clock so its own refresh does not stop the page it just opened.
	a.mu.Lock()
	a.lastMenu = time.Now().Add(-qrLeftAfter - time.Second)
	a.mu.Unlock()
	m := a.device(q2spot.Request{ID: "3", Op: "manage"})
	if m.Message == "" || !a.signin.active() {
		t.Fatalf("manage press: %+v active=%v", m, a.signin.active())
	}
	kv := stateKeys(t, a)
	if len(kv["pin"]) != 6 || kv["note"] != "Scan to manage" || kv["qr"] == "" || kv["qrsize"] == "" {
		t.Fatalf("manage state keys: %v", kv)
	}
	sp := a.device(q2spot.Request{ID: "4", Op: "menu", Args: []string{"settings"}})
	if sp.Message != "refresh" || !a.signin.active() {
		t.Errorf("settings page with the phone page open: %+v active=%v", sp, a.signin.active())
	}
	if row, ok := rowTitled(sp, "Manage from Your Phone"); !ok || row.Kind != "remote" {
		t.Errorf("manage row while open: %+v", row)
	}
	// queue one book so the phone page's queue has something to show
	a.device(q2spot.Request{ID: "5", Op: "syncadd", Args: []string{"li_8"}})
	_, page := get(t, "http://"+pageAddr(t, a)+"/")
	if !strings.Contains(page, "Manage Audiobookshelf") {
		t.Errorf("manage page did not render the signed-in management page: %.80s", page)
	}
	a.signin.mu.Lock()
	key := a.signin.key
	a.signin.mu.Unlock()
	req, _ := http.NewRequest("GET", "http://"+pageAddr(t, a)+"/api/state", nil)
	req.Header.Set("Cookie", signinCookie+"="+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var st manageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("state json: %v", err)
	}
	resp.Body.Close()
	if st.Account != "me" || st.ServerVersion != "2.38.0" || !st.Sync || st.AutoDownload {
		t.Errorf("manage snapshot: %+v", st)
	}
	if len(st.Queue) != 1 || st.Queue[0].Title != "Small Gods" {
		t.Errorf("manage queue: %+v", st.Queue)
	}
	// the page's toggles and sign-out hit the same state as the Q2 rows
	code, body := post(t, "http://"+pageAddr(t, a)+"/api/setting",
		signinCookie+"="+key, `{"name":"sync","on":false}`)
	if code != 200 || !strings.Contains(body, `"sync":false`) || a.syncOn() {
		t.Errorf("manage sync toggle: %d %s syncOn=%v", code, body, a.syncOn())
	}
	code, body = post(t, "http://"+pageAddr(t, a)+"/api/signout", signinCookie+"="+key, `{}`)
	if code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Errorf("manage sign out: %d %s", code, body)
	}
	waitFor(t, func() bool { return !a.signin.active() }, "the manage page did not close after sign-out")
	if a.store.SignedIn() {
		t.Error("still signed in after the manage page signed out")
	}
}

// TestSignOut is task 1.2: the two presses, pending writes flushed while the server answers,
// credentials gone, downloads and their records intact, and the next start signed out.
func TestSignOut(t *testing.T) {
	fke := newBrowseFke(t)
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: fke.srv.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	// a pending position waiting on the card before the app started
	if err := os.WriteFile(filepath.Join(dir, "progress.json"), []byte(
		`{"positions":{"li_9":{"trackIndex":1,"bookTime":100,"length":600,"pending":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	seedDownloaded(t, dir, a.opts.card, "li_dl", "Kept Book", "", 1<<20, 0)
	// leave the signed-in phone page open across the sign-out
	if m := a.device(q2spot.Request{ID: "0", Op: "manage"}); !a.signin.active() {
		t.Fatalf("phone page did not open: %+v", m)
	}

	r := a.device(q2spot.Request{ID: "1", Op: "signout"})
	if r.Message != "Press again to sign out" {
		t.Fatalf("first press: %q", r.Message)
	}
	if !a.store.SignedIn() {
		t.Fatal("one press signed out")
	}
	r = a.device(q2spot.Request{ID: "2", Op: "signout"})
	if r.Message != "Signed out" {
		t.Fatalf("second press: %q", r.Message)
	}
	if a.store.SignedIn() {
		t.Fatal("still signed in")
	}
	if a.signin.active() || stateKeys(t, a)["pin"] != "" {
		t.Errorf("the phone page outlived the sign-out: active=%v keys=%v", a.signin.active(), stateKeys(t, a))
	}
	if _, err := library.LoadCredentials(dir); err == nil {
		t.Error("credentials stayed on the card")
	}
	if n := fke.batchCount(); n != 1 {
		t.Errorf("pending flush made %d batches, want 1", n)
	}
	if n := a.player.PendingCount(); n != 0 {
		t.Errorf("%d pending positions left after sign-out", n)
	}
	// downloads and their records stay (the signed-out root is the sign-in page, so the
	// Downloaded page is checked directly and again after signing back in)
	if rec, ok := a.engine.Record("li_dl"); !ok || rec.Title != "Kept Book" {
		t.Errorf("record lost on sign-out: %+v %v", rec, ok)
	}
	if dp := a.downloadedPage(); !strings.Contains(rowsText(dp), "Kept Book") {
		t.Errorf("Downloaded lost the book: %s", rowsText(dp))
	}
	// the signed-out root is the sign-in page; a new start on the same card is too
	root := a.device(q2spot.Request{ID: "4", Op: "menu"})
	if len(root.Rows) == 0 || root.Rows[0].URI != "signin" {
		t.Fatalf("signed-out root: %+v", root.Rows)
	}
	a2 := testApp(t, dir)
	a2.store.Check(context.Background())
	if a2.store.SignedIn() {
		t.Error("the next start was still signed in")
	}
	if root := a2.device(q2spot.Request{ID: "5", Op: "menu"}); len(root.Rows) == 0 || root.Rows[0].URI != "signin" {
		t.Errorf("restart root: %+v", root.Rows)
	}
	// signing back in on the same card finds the download still listed
	if err := a2.store.SignIn(context.Background(), fke.srv.URL, "me", "pw"); err != nil {
		t.Fatalf("sign back in: %v", err)
	}
	dp := a2.device(q2spot.Request{ID: "6", Op: "menu", Args: []string{"downloaded"}})
	if !strings.Contains(rowsText(dp), "Kept Book") {
		t.Errorf("Downloaded after signing back in: %s", rowsText(dp))
	}
}

// TestSignOutUnreachableDropsPending: when the server cannot be reached, the pending flags are
// dropped with a log note rather than going to whoever signs in next; the local positions stay.
func TestSignOutUnreachableDropsPending(t *testing.T) {
	fke := newBrowseFke(t)
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: fke.srv.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "progress.json"), []byte(
		`{"positions":{"li_9":{"trackIndex":0,"bookTime":50,"length":600,"pending":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	fke.srv.Close() // the server is gone before the sign-out
	a.device(q2spot.Request{ID: "1", Op: "signout"})
	r := a.device(q2spot.Request{ID: "2", Op: "signout"})
	if r.Message != "Signed out" {
		t.Fatalf("sign-out with the server down: %q", r.Message)
	}
	if a.player.PendingCount() != 0 {
		t.Error("pending flags survived an unreachable sign-out")
	}
	if pos, ok := a.player.Position("li_9"); !ok || pos.BookTime != 50 || pos.Pending {
		t.Errorf("local position after unreachable sign-out: %+v %v", pos, ok)
	}
	if _, err := library.LoadCredentials(dir); err == nil {
		t.Error("credentials stayed")
	}
}

// TestLibraryPicker is task 1.3: the Library row appears only on a multi-library server, the
// picker lists the book libraries (not the podcast one), a switch stores credentials and refetches
// at once, and the choice survives a restart.
func TestLibraryPicker(t *testing.T) {
	fke := newBrowseFke(t)
	fke.secondLib = true
	a := signedApp(t, fke)

	sp := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"settings"}})
	libRow, ok := rowBy(sp, "librarypick")
	if !ok || libRow.Title != "Library" || libRow.Subtitle != "Audiobooks" {
		t.Fatalf("Library row: %+v\n%s", libRow, rowsText(sp))
	}
	pick := a.device(q2spot.Request{ID: "2", Op: "librarypick"})
	if len(pick.Rows) != 2 {
		t.Fatalf("picker rows: %s", rowsText(pick))
	}
	cur, ok1 := rowBy(pick, "libset")
	if !ok1 || cur.Context != "lib_b" || cur.Subtitle != "Current library" {
		t.Errorf("current library row: %+v", cur)
	}
	var other q2spot.Row
	for _, row := range pick.Rows {
		if row.Context == "lib_c" {
			other = row
		}
	}
	if other.Title != "Audiobooks DE" || other.Subtitle != "" {
		t.Errorf("other library row: %+v", other)
	}
	// browsing asks the current library
	a.device(q2spot.Request{ID: "3", Op: "menu", Args: []string{"library"}})
	if fke.askedLib("lib_b") == 0 {
		t.Fatal("no items ask for lib_b")
	}
	// switch: credentials updated, browse asks the new library at once
	r := a.device(q2spot.Request{ID: "4", Op: "libset", Args: []string{"lib_c"}})
	if r.Message != "Library: Audiobooks DE" {
		t.Fatalf("switch toast: %q", r.Message)
	}
	creds, err := library.LoadCredentials(a.opts.dir)
	if err != nil || creds.LibraryID != "lib_c" || creds.LibraryName != "Audiobooks DE" {
		t.Fatalf("credentials after switch: %+v %v", creds, err)
	}
	before := fke.askedLib("lib_c")
	a.device(q2spot.Request{ID: "5", Op: "menu", Args: []string{"library"}})
	if fke.askedLib("lib_c") <= before {
		t.Error("browsing did not refetch from the new library")
	}
	// a library the server does not list as a book library is refused
	r = a.device(q2spot.Request{ID: "6", Op: "libset", Args: []string{"lib_p"}})
	if !strings.Contains(r.Message, "no such book library") {
		t.Errorf("podcast library accepted: %q", r.Message)
	}
	// the choice survives a restart
	a2 := testApp(t, a.opts.dir)
	a2.store.Check(context.Background())
	if c := a2.store.Creds(); c.LibraryID != "lib_c" || c.LibraryName != "Audiobooks DE" {
		t.Errorf("restart credentials: %+v", c)
	}
}

// TestSyncToggle is task 2.1: Off sends no PATCH and no batch, the local record keeps advancing,
// downloads still work, and turning On flushes from the kept record.
func TestSyncToggle(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	if !a.syncOn() || loadSettings(a.opts.dir).SyncOff {
		t.Fatal("Sync Progress must default On")
	}
	r := a.device(q2spot.Request{ID: "1", Op: "togsync"})
	if r.Message != "Sync Progress Off" || a.syncOn() {
		t.Fatalf("toggle Off: %q syncOn=%v", r.Message, a.syncOn())
	}
	if !loadSettings(a.opts.dir).SyncOff {
		t.Error("sync_off not persisted")
	}

	// listen with Sync Progress Off: the firmware reports a paused position
	if m := a.device(q2spot.Request{ID: "2", Op: "dplay", Args: []string{"li_9"}}); !strings.HasPrefix(m.Message, "Playing") {
		t.Fatalf("play toast: %q", m.Message)
	}
	seq := playSeq(t)
	if err := os.WriteFile(nowPath, []byte(seq+"\t0\tpaused\t100\t300"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.player.Poll()
	if got := fke.progressWrites(); len(got) != 0 {
		t.Fatalf("traffic while Sync Progress Off: %v", got)
	}
	pos, ok := a.player.Position("li_9")
	if !ok || pos.BookTime != 100 || !pos.Pending {
		t.Fatalf("local record while Off: %+v %v", pos, ok)
	}
	if b, err := os.ReadFile(filepath.Join(a.opts.dir, "progress.json")); err != nil || !strings.Contains(string(b), `"pending":true`) {
		t.Errorf("progress.json kept no pending record: %s %v", b, err)
	}

	// downloads continue unaffected
	if r := a.device(q2spot.Request{ID: "3", Op: "syncadd", Args: []string{"li_8"}}); !strings.Contains(r.Message, "Added to Sync") {
		t.Fatalf("add while Off: %q", r.Message)
	}
	if r := a.device(q2spot.Request{ID: "4", Op: "syncstart"}); r.Message != "Downloading" {
		t.Fatalf("start while Off: %q", r.Message)
	}
	uiWait(t, 5*time.Second, func() bool {
		s := a.engine.Snapshot()
		return !s.Running && len(s.Books) == 1 && s.Books[0].Phase == sync.PhaseDone
	})
	if len(fke.servedTracks()) < 2 {
		t.Fatalf("downloads did not run while Off: %v", fke.servedTracks())
	}
	if got := fke.progressWrites(); len(got) != 0 {
		t.Fatalf("traffic during a download while Off: %v", got)
	}
	// a manual Mark as Finished while Off changes the local record only, no server write
	if r := a.device(q2spot.Request{ID: "40", Op: "dmark", Args: []string{"li_8 1"}}); !strings.Contains(r.Message, "Sync Progress is Off") {
		t.Fatalf("mark while Off: %q", r.Message)
	}
	if rec, ok := a.engine.Record("li_8"); !ok || !rec.Finished {
		t.Errorf("local finished flag not set while Off: %+v %v", rec, ok)
	}
	if got := fke.progressWrites(); len(got) != 0 {
		t.Fatalf("a Mark as Finished reached the server while Off: %v", got)
	}

	// On again: the parked record goes in one batch, nothing invented
	r = a.device(q2spot.Request{ID: "5", Op: "togsync"})
	if r.Message != "Sync Progress On" || !a.syncOn() {
		t.Fatalf("toggle On: %q syncOn=%v", r.Message, a.syncOn())
	}
	waitFor(t, func() bool { return a.player.PendingCount() == 0 && fke.batchCount() == 1 },
		"the pending position was not flushed when Sync Progress turned On")
	if got := fke.progressWrites(); len(got) != 1 || !strings.HasPrefix(got[0], "BATCH 1") {
		t.Errorf("flush writes: %v", got)
	}
	pos, ok = a.player.Position("li_9")
	if !ok || pos.BookTime != 100 || pos.Pending {
		t.Errorf("record after flush: %+v %v", pos, ok)
	}
}

// oneTrackItem is an expanded single-track book for the guard-rail fixtures.
func oneTrackItem(id, title string, dur float64, ext, codec string, size int64) string {
	return fmt.Sprintf(`{"id":%q,"mediaType":"book","updatedAt":1733500000000,"media":{"duration":%f,`+
		`"size":%d,"metadata":{"title":%q,"authorName":"Test"},"tracks":[`+
		`{"index":1,"duration":%f,"startOffset":0,"title":"One",`+
		`"contentUrl":"/s/item/%s/t1%s","mimeType":"audio/mpeg",`+
		`"metadata":{"filename":"t1%s","ext":%q,"size":%d}}],"audioFiles":[`+
		`{"index":1,"filename":"t1%s","ext":%q,"size":%d,"codec":%q,"mimeType":"audio/mpeg"}]}}`,
		id, dur, size, title, dur, id, ext, ext, ext, size, ext, ext, size, codec)
}

// TestAutoDownload is task 2.2: Off does nothing; On adds new books in followed series through
// the engine, and the guard rails (free space, codec, M4B length) skip a book instead of forcing it.
func TestAutoDownload(t *testing.T) {
	fke := newBrowseFke(t)
	fke.seriesBody = `{"results":[` +
		`{"id":"ser_1","name":"Expanse","numBooks":2,"totalDuration":54000,"books":[` +
		`{"id":"li_5","mediaType":"book","media":{"metadata":{"title":"Leviathan Wakes","authorName":"James Corey"}}},` +
		`{"id":"li_6","mediaType":"book","media":{"metadata":{"title":"Caliban's War","authorName":"James Corey"}}}]},` +
		`{"id":"ser_g","name":"Guarded","numBooks":4,"totalDuration":4000,"books":[` +
		`{"id":"g_big","mediaType":"book","media":{"metadata":{"title":"Too Big"}}},` +
		`{"id":"g_ogg","mediaType":"book","media":{"metadata":{"title":"Ogg Book"}}},` +
		`{"id":"g_long","mediaType":"book","media":{"metadata":{"title":"Very Long M4B"}}},` +
		`{"id":"g_warn","mediaType":"book","media":{"metadata":{"title":"Long M4B"}}}]}]}`
	fke.extraItems = map[string]string{
		"g_ogg":  oneTrackItem("g_ogg", "Ogg Book", 600, ".ogg", "ogg", 1000),
		"g_long": oneTrackItem("g_long", "Very Long M4B", 25*3600, ".m4b", "m4b", 1000),
		"g_warn": oneTrackItem("g_warn", "Long M4B", 16*3600, ".m4b", "m4b", 1000),
		"g_big": `{"id":"g_big","mediaType":"book","updatedAt":1733500000000,"media":{"duration":600,` +
			`"size":4194304,"metadata":{"title":"Too Big","authorName":"Test"},"tracks":[` +
			`{"index":1,"duration":300,"startOffset":0,"title":"One","contentUrl":"/s/item/g_big/t1.mp3",` +
			`"mimeType":"audio/mpeg","metadata":{"filename":"t1.mp3","ext":".mp3","size":2097152}},` +
			`{"index":2,"duration":300,"startOffset":300,"title":"Two","contentUrl":"/s/item/g_big/t2.mp3",` +
			`"mimeType":"audio/mpeg","metadata":{"filename":"t2.mp3","ext":".mp3","size":2097152}}],` +
			`"audioFiles":[` +
			`{"index":1,"filename":"t1.mp3","ext":".mp3","size":2097152,"codec":"mp3","mimeType":"audio/mpeg"},` +
			`{"index":2,"filename":"t2.mp3","ext":".mp3","size":2097152,"codec":"mp3","mimeType":"audio/mpeg"}]}}`,
	}
	a := signedApp(t, fke)
	// the user has one book from each followed series on the card
	seedDownloaded(t, a.opts.dir, a.opts.card, "li_5", "Leviathan Wakes", "Expanse", 1<<20, 0)
	seedDownloaded(t, a.opts.dir, a.opts.card, "g_seed", "Series Starter", "Guarded", 1<<20, 0)
	// room for the normal books (610 KB + 1 MB margin) but not for the 4 MB one
	a.engine.Free = func(string) int64 { return 3 << 20 }

	// default Off: the check does nothing
	a.autoDownloadCheck()
	if len(a.engine.Set()) != 0 {
		t.Fatalf("auto-download added while Off: %v", a.engine.Set())
	}
	// On: checks at once
	r := a.device(q2spot.Request{ID: "1", Op: "togauto"})
	if r.Message != "New Books Auto-Download On" || !loadSettings(a.opts.dir).AutoDownload {
		t.Fatalf("toggle On: %q settings=%+v", r.Message, loadSettings(a.opts.dir))
	}
	waitFor(t, func() bool {
		set := a.engine.Set()
		return contains(set, "li_6") && contains(set, "g_warn")
	}, "auto-download did not queue the new books")
	// g_warn is last in the guarded series: everything before it has been tried
	set := a.engine.Set()
	if len(set) != 2 || !contains(set, "li_6") || !contains(set, "g_warn") {
		t.Fatalf("sync set after auto-download: %v (want li_6 and g_warn only)", set)
	}
	// the queue was not running: auto-added books wait for the next Start
	if a.engine.Busy() {
		t.Error("auto-download started the queue by itself")
	}
	// a book the user takes out of the queue is not added back by the next check
	if r := a.device(q2spot.Request{ID: "2", Op: "synccancel", Args: []string{"li_6"}}); r.Message != "Removed from Sync" {
		t.Fatalf("cancel: %q", r.Message)
	}
	a.autoDownloadCheck()
	if contains(a.engine.Set(), "li_6") {
		t.Errorf("auto-download re-added the cancelled book: %v", a.engine.Set())
	}
	// g_big was refused only for space: after room frees up the next check adds it
	a.engine.Free = func(string) int64 { return 10 << 20 }
	a.autoDownloadCheck()
	if !contains(a.engine.Set(), "g_big") {
		t.Errorf("space refusal was not retried after freeing room: %v", a.engine.Set())
	}
	if contains(a.engine.Set(), "g_ogg") || contains(a.engine.Set(), "g_long") {
		t.Errorf("permanently refused books were queued: %v", a.engine.Set())
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestAutoDownloadPermission: an account without download permission adds nothing.
func TestAutoDownloadPermission(t *testing.T) {
	fke := newBrowseFke(t)
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: fke.srv.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks", NoDownload: true}); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	seedDownloaded(t, dir, a.opts.card, "li_5", "Leviathan Wakes", "Expanse", 1<<20, 0)
	a.changeSetting(func(s *settings) { s.AutoDownload = true })
	a.autoDownloadCheck()
	if set := a.engine.Set(); len(set) != 0 {
		t.Fatalf("auto-download queued without permission: %v", set)
	}
}

// TestAutoDownloadOnStart: the check runs at app start when the toggle is On in config.json.
func TestAutoDownloadOnStart(t *testing.T) {
	fke := newBrowseFke(t)
	card := t.TempDir()
	oldCard := q2.Card
	q2.Card = card
	t.Cleanup(func() { q2.Card = oldCard })
	dir := filepath.Join(card, ".audiobookshelf")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := library.SaveCredentials(dir, library.Credentials{Server: fke.srv.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	saveSettings(dir, settings{IdleMinutes: 15, AutoDownload: true})
	seedDownloaded(t, dir, card, "li_5", "Leviathan Wakes", "Expanse", 1<<20, 0)

	socks, err := os.MkdirTemp("/tmp", "q2abs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socks) })
	oldOut, oldFlags := log.Writer(), log.Flags()
	t.Cleanup(func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) })
	a, err := start(options{dir: dir, card: card, statusFile: filepath.Join(socks, "state"),
		browse: filepath.Join(socks, "b.sock"), control: filepath.Join(socks, "c.sock")})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.run(); close(done) }()
	t.Cleanup(func() { a.shutdown(); <-done })
	uiWait(t, 5*time.Second, func() bool { return contains(a.engine.Set(), "li_6") })
	if a.engine.Busy() {
		t.Error("a start-time auto-add started the queue without a Start")
	}
}

// TestLogPage is task 3.1's log half: newest first, timestamp in the subtitle, windowed pages.
func TestLogPage(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	var b strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "2026/12/22 12:00:%02d op item%d\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(a.opts.dir, "log.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	r := a.device(q2spot.Request{ID: "1", Op: "log"})
	if len(r.Rows) != 25 { // 24 lines + Older
		t.Fatalf("log page rows: %d\n%s", len(r.Rows), rowsText(r))
	}
	if r.Rows[0].Title != "op item29" || r.Rows[0].Subtitle != "2026/12/22 12:00:29" {
		t.Errorf("newest line: %+v", r.Rows[0])
	}
	last := r.Rows[len(r.Rows)-1]
	if last.Kind != "page" || last.URI != "next" || last.Context != "24" {
		t.Errorf("older row: %+v", last)
	}
	older := a.device(q2spot.Request{ID: "2", Op: "log", Args: []string{"24"}})
	if len(older.Rows) != 7 || older.Rows[0].Title != "op item5" {
		t.Fatalf("older page: %s", rowsText(older))
	}
	prev := older.Rows[len(older.Rows)-1]
	if prev.Kind != "page" || prev.URI != "prev" || prev.Context != "0" {
		t.Errorf("newer row: %+v", prev)
	}
}

// TestDetailsPage is task 3.1's Details half: a downloaded book's record, state, server update
// time, paths and missing files; and a book with no record, from the server.
func TestDetailsPage(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	rec := library.BookRecord{ID: "li_det", Title: "Small Book", Author: "Test Author",
		Updated: 1733500000000, Duration: 600, Size: 2 << 20}
	tracks := []library.Track{
		{Index: 1, Title: "Chapter One", Filename: "01.mp3", Ext: ".mp3", Size: 1 << 20, Codec: "mp3", Duration: 300},
		{Index: 2, Title: "Chapter Two", Filename: "02.mp3", Ext: ".mp3", Size: 1 << 20, Codec: "mp3", Duration: 300},
	}
	seedTracks(t, a.opts.dir, a.opts.card, rec, tracks, true) // the second track is absent

	r := a.device(q2spot.Request{ID: "1", Op: "details", Args: []string{"li_det"}})
	joined := rowsText(r)
	upd := time.UnixMilli(1733500000000).UTC().Format("2006-01-02 15:04 UTC")
	for _, want := range []string{"Small Book", "1 of 2 tracks on the card",
		"Server updated | " + upd, "Folder | ", "01 · Chapter One", "02 · Chapter Two", "not on card"} {
		if !strings.Contains(joined, want) {
			t.Errorf("details lacks %q:\n%s", want, joined)
		}
	}
	// a book with no local record falls back to the server's facts
	r = a.device(q2spot.Request{ID: "2", Op: "details", Args: []string{"li_9"}})
	joined = rowsText(r)
	for _, want := range []string{"The Chemist", "Not downloaded", "No record", "Tracks", "2 tracks"} {
		if !strings.Contains(joined, want) {
			t.Errorf("server details lacks %q:\n%s", want, joined)
		}
	}
}
