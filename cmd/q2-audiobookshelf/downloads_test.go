package main

// The Downloads and Downloaded sections' tests: a real download through the app's engine against
// the fake's track bytes, the pages driven the way the firmware drives them (a hold Play/Pause
// arrives as the row's Position with the row's context), and the toasts the spec names.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sync"
)

// uiWait polls until ok or the deadline, for the engine's own goroutines to move.
func uiWait(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the engine")
}

// rowsText flattens a reply's rows the way a test's wants read.
func rowsText(r q2spot.Reply) string {
	var sb strings.Builder
	for _, row := range r.Rows {
		sb.WriteString("[" + row.Kind + "] " + row.Title + " | " + row.Subtitle +
			" | op=" + row.URI + " ctx=" + row.Context + " pos=" + row.Position + "\n")
	}
	return sb.String()
}

func rowBy(r q2spot.Reply, op string) (q2spot.Row, bool) {
	for _, row := range r.Rows {
		if row.URI == op {
			return row, true
		}
	}
	return q2spot.Row{}, false
}

// TestDownloadsFlow is tasks 5.2–5.5 in one book's life: queued from a hold, started, paused
// mid-track, resumed to done, read from the record, marked, deleted by hand, and re-queued.
func TestDownloadsFlow(t *testing.T) {
	fke := newBrowseFke(t)
	fke.mu.Lock()
	fke.slow["/li_8/t1.mp3"] = 300 // the first track holds: the pause catches it in flight
	fke.mu.Unlock()
	a := signedApp(t, fke)

	// 5.4: the hold Play/Pause toggle's toasts
	if m := a.device(q2spot.Request{ID: "1", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Added to Sync · 2 tracks" {
		t.Fatalf("add toast: %q", m.Message)
	}
	if m := a.device(q2spot.Request{ID: "2", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Removed from Sync" {
		t.Fatalf("remove toast: %q", m.Message)
	}
	if m := a.device(q2spot.Request{ID: "3", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Added to Sync · 2 tracks" {
		t.Fatalf("re-add toast: %q", m.Message)
	}

	// 5.2: the stopped queue previews the plan and offers Start
	d := a.device(q2spot.Request{ID: "4", Op: "menu", Args: []string{"downloads"}})
	if d.Message == "refresh" {
		t.Fatalf("a stopped queue must not refresh: %+v", d)
	}
	progress, ok := rowBy(d, "")
	if !ok || progress.Kind != "progress" || progress.Title != "Small Gods" ||
		progress.Position != "0" {
		t.Fatalf("preview row: %+v", d.Rows)
	}
	start, ok := rowBy(d, "syncstart")
	if !ok || !strings.Contains(start.Subtitle, "596 KB") {
		t.Fatalf("start row: %+v", start)
	}
	if _, ok := rowBy(d, "synccancel"); !ok {
		t.Fatalf("no per-book Cancel: %s", rowsText(d))
	}
	if _, ok := rowBy(d, "syncstop"); !ok {
		t.Fatalf("no Cancel all: %s", rowsText(d))
	}

	// start: the queue goes, one track at a time
	if m := a.device(q2spot.Request{ID: "5", Op: "syncstart"}); m.Message != "Downloading" {
		t.Fatalf("start toast: %q", m.Message)
	}
	uiWait(t, 5*time.Second, func() bool { return len(fke.servedTracks()) >= 1 })
	if m := a.device(q2spot.Request{ID: "6", Op: "menu", Args: []string{"downloads"}}); m.Message != "refresh" {
		t.Fatalf("a running queue must refresh: %+v", m)
	}
	active := a.device(q2spot.Request{ID: "7", Op: "menu", Args: []string{"downloads"}})
	pause, ok := rowBy(active, "syncpause")
	if !ok || pause.Context != "li_8" || pause.Title != "Pause" {
		t.Fatalf("no Pause beside the live row: %s", rowsText(active))
	}
	if live, _ := rowBy(active, ""); live.Subtitle == "" ||
		!strings.Contains(live.Subtitle, "of 596 KB") {
		t.Fatalf("live row text: %+v", live)
	}

	// 5.2: the pause lands between tracks — the in-flight one finishes, no second starts
	if m := a.device(q2spot.Request{ID: "8", Op: "syncpause", Args: []string{"li_8"}}); m.Message != "Paused" {
		t.Fatalf("pause toast: %q", m.Message)
	}
	uiWait(t, 5*time.Second, func() bool { return !a.engine.Snapshot().Running })
	if n := len(fke.servedTracks()); n != 1 {
		t.Fatalf("%d tracks served while paused", n)
	}
	held := a.device(q2spot.Request{ID: "9", Op: "menu", Args: []string{"downloads"}})
	resume, ok := rowBy(held, "syncresume")
	if !ok || resume.Context != "li_8" {
		t.Fatalf("no Resume beside the held row: %s", rowsText(held))
	}

	// resume: the book finishes, the queue ends by itself
	if m := a.device(q2spot.Request{ID: "10", Op: "syncresume", Args: []string{"li_8"}}); m.Message != "Resumed" {
		t.Fatalf("resume toast: %q", m.Message)
	}
	uiWait(t, 5*time.Second, func() bool {
		b := a.engine.Snapshot().Books
		return len(b) == 1 && b[0].Phase == sync.PhaseDone
	})
	if n := len(fke.servedTracks()); n != 2 {
		t.Fatalf("after resume: %d tracks served", n)
	}

	// the card holds the book where the spec's layout puts it, and the record knows it
	folder := filepath.Join(a.opts.card, "Audiobooks", "Terry Pratchett", "Small Gods")
	for _, f := range []string{"01 - Track 1.mp3", "02 - Track 2.mp3", "cover.jpg"} {
		if _, err := os.Stat(filepath.Join(folder, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}

	// the queue's after-shape: the done book with no work left
	done := a.device(q2spot.Request{ID: "11", Op: "menu", Args: []string{"downloads"}})
	if doneRow, ok := rowBy(done, ""); !ok || doneRow.Subtitle != "Downloaded" {
		t.Fatalf("done row: %s", rowsText(done))
	}
	if _, ok := rowBy(done, "syncstart"); ok {
		t.Fatalf("a Start over a finished book: %s", rowsText(done))
	}
	// a hold on the done book toggles it out of the set (the spec's Toggle-off), and a further
	// hold, the book whole on the card but unqueued, is refused until its page removes it
	if m := a.device(q2spot.Request{ID: "12", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Removed from Sync" {
		t.Fatalf("toggle-off toast: %q", m.Message)
	}
	if m := a.device(q2spot.Request{ID: "13", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Already downloaded · Remove first" {
		t.Fatalf("double-add toast: %q", m.Message)
	}

	// 5.4: the book page grew the Download/Remove rows
	bp := a.device(q2spot.Request{ID: "15", Op: "book", Args: []string{"li_8"}})
	if dl, ok := rowBy(bp, "dremove"); !ok || !strings.Contains(dl.Subtitle, "press twice") {
		t.Fatalf("no Remove row on the book page: %s", rowsText(bp))
	}

	// 5.3: the Downloaded section and the downloaded book's page, from the record
	dl := a.device(q2spot.Request{ID: "15", Op: "menu", Args: []string{"downloaded"}})
	if len(dl.Rows) != 1 || dl.Rows[0].URI != "dbook" || dl.Rows[0].Context != "li_8" ||
		dl.Rows[0].Position != "syncadd" {
		t.Fatalf("downloaded rows: %+v", dl.Rows)
	}
	db := a.device(q2spot.Request{ID: "16", Op: "dbook", Args: []string{"li_8"}})
	joined := rowsText(db)
	for _, want := range []string{"Continue", "Play from start", "Remove",
		"Chapters", "Re-download", "Lives in Audiobooks/Terry Pratchett/Small Gods"} {
		if !strings.Contains(joined, want) {
			t.Errorf("dbook page lacks %q:\n%s", want, joined)
		}
	}
	dt := a.device(q2spot.Request{ID: "17", Op: "dtracks", Args: []string{"li_8"}})
	if len(dt.Rows) != 2 || !strings.Contains(dt.Rows[0].Title, "01 · Track 1") ||
		!strings.Contains(dt.Rows[1].Title, "02 · Track 2") {
		t.Fatalf("dtracks rows: %+v", dt.Rows)
	}

	// the Mark row lives on the page now (and the flag rides in the row's context)
	db2 := a.device(q2spot.Request{ID: "17b", Op: "dbook", Args: []string{"li_8"}})
	mr, ok := rowBy(db2, "dmark")
	if !ok || mr.Context != "li_8 1" || mr.Title != "Mark finished" {
		t.Fatalf("no Mark row on the downloaded book's page: %s", rowsText(db2))
	}
	if m := a.device(q2spot.Request{ID: "18", Op: "dmark", Args: []string{"li_8 1"}}); m.Message != "Marked finished" {
		t.Fatalf("mark toast: %q", m.Message)
	}
	if !fke.marks["li_8"] {
		t.Error("the server never saw the mark")
	}
	if db := a.device(q2spot.Request{ID: "19", Op: "dbook", Args: []string{"li_8"}}); !strings.Contains(rowsText(db), "Finished") {
		t.Error("the marked book's page does not say Finished")
	}
	db3 := a.device(q2spot.Request{ID: "19b", Op: "dbook", Args: []string{"li_8"}})
	if mr2, ok := rowBy(db3, "dmark"); !ok || mr2.Context != "li_8 0" {
		t.Fatalf("the marked book's Mark row does not flip: %s", rowsText(db3))
	}
	if m := a.device(q2spot.Request{ID: "20", Op: "dmark", Args: []string{"li_8 0"}}); m.Message != "Marked not finished" {
		t.Fatalf("unmark toast: %q", m.Message)
	}

	// 5.5: a folder deleted by hand over USB drops out when Downloaded opens
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	dl = a.device(q2spot.Request{ID: "21", Op: "menu", Args: []string{"downloaded"}})
	if len(dl.Rows) != 1 || dl.Rows[0].Title != "Nothing downloaded yet" {
		t.Fatalf("the hand-deleted book stayed: %+v", dl.Rows)
	}
	if rec, _ := a.engine.Record("li_8"); rec.Folder != "" {
		t.Fatalf("the hand-deleted book kept its record: %+v", rec)
	}

	// the book page's Re-download row queues the book again; the per-book Cancel takes it out
	if m := a.device(q2spot.Request{ID: "22", Op: "dredownload", Args: []string{"li_8"}}); m.Message != "Queued to download again" {
		t.Fatalf("re-download toast: %q", m.Message)
	}
	if m := a.device(q2spot.Request{ID: "23", Op: "synccancel", Args: []string{"li_8"}}); m.Message != "Removed from Sync" {
		t.Fatalf("cancel toast: %q", m.Message)
	}
	if d := a.device(q2spot.Request{ID: "24", Op: "menu", Args: []string{"downloads"}}); d.Rows[0].Title != "Nothing queued" {
		t.Fatalf("the emptied queue: %s", rowsText(d))
	}
}

// TestWifiHold is the Smart Wi-Fi ask (Q2 Pod 2.0.0+, caps word wifihold): a busy app's status
// file holds the radio (wifi_hold=1), so a download with nothing playing keeps the link a 1.9.x
// app never needed to hold. The ask is absent when idle, and on firmware without the caps word.
func TestWifiHold(t *testing.T) {
	fke := newBrowseFke(t)
	fke.mu.Lock()
	fke.slow["/li_8/t1.mp3"] = 300 // the first track holds the queue in flight
	fke.mu.Unlock()
	a := signedApp(t, fke)
	setCaps := func(words string) {
		if err := os.WriteFile(q2.CapsFile, []byte(words), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setCaps("sections art window sort field fieldtext pages wifihold")
	a.device(q2spot.Request{ID: "1", Op: "syncadd", Args: []string{"li_8"}})
	a.device(q2spot.Request{ID: "2", Op: "syncstart"})
	uiWait(t, 5*time.Second, func() bool { return a.engine.Busy() })

	a.writeState()
	kv := stateKeys(t, a)
	if kv["hold"] != "1" || kv["wifi_hold"] != "1" {
		t.Errorf("busy on a wifihold firmware: hold=%q wifi_hold=%q", kv["hold"], kv["wifi_hold"])
	}

	setCaps("sections art window sort field fieldtext pages") // pre-2.0 firmware: no such word
	a.writeState()
	kv = stateKeys(t, a)
	if kv["hold"] != "1" || kv["wifi_hold"] != "" {
		t.Errorf("busy on older firmware: hold=%q wifi_hold=%q", kv["hold"], kv["wifi_hold"])
	}

	a.device(q2spot.Request{ID: "3", Op: "syncstop"})
	uiWait(t, 5*time.Second, func() bool { return !a.engine.Busy() })
	a.writeState()
	if kv = stateKeys(t, a); kv["wifi_hold"] != "" || kv["hold"] != "0" {
		t.Errorf("idle again: hold=%q wifi_hold=%q", kv["hold"], kv["wifi_hold"])
	}
}

// TestDownloadsStartTooBig is the plan's room check on the Start row: a book the card cannot
// hold gets the needs-free row instead of a Start.
func TestDownloadsStartTooBig(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	// the fake card's root: the engine's statvfs sees the test's own disk, so the room check
	// needs a book bigger than any disk — impossible; instead the free-space function is the
	// engine's field, and a test drives it directly.
	a.engine.Free = func(string) int64 { return 1000 }
	if m := a.device(q2spot.Request{ID: "1", Op: "syncadd", Args: []string{"li_8"}}); m.Message != "Added to Sync · 2 tracks" {
		t.Fatalf("add toast: %q", m.Message)
	}
	d := a.device(q2spot.Request{ID: "2", Op: "menu", Args: []string{"downloads"}})
	if _, ok := rowBy(d, "syncstart"); ok {
		t.Fatalf("a Start with no room: %s", rowsText(d))
	}
	if !strings.Contains(rowsText(d), "The card needs 596 KB free") {
		t.Fatalf("no needs-free row: %s", rowsText(d))
	}
}

// TestDownloadsRemovePressTwice is the Remove row's arm: the first press asks, the second inside
// the window removes, and the Downloaded section drops the book at once.
func TestDownloadsRemovePressTwice(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	a.device(q2spot.Request{ID: "1", Op: "syncadd", Args: []string{"li_8"}})
	a.device(q2spot.Request{ID: "2", Op: "syncstart"})
	uiWait(t, 5*time.Second, func() bool {
		b := a.engine.Snapshot().Books
		return len(b) == 1 && b[0].Phase == sync.PhaseDone
	})
	if m := a.device(q2spot.Request{ID: "3", Op: "dremove", Args: []string{"li_8"}}); m.Message != "Press again to remove" {
		t.Fatalf("first press: %q", m.Message)
	}
	if _, err := os.Stat(filepath.Join(a.opts.card, "Audiobooks", "Terry Pratchett",
		"Small Gods", "01 - Track 1.mp3")); err != nil {
		t.Fatalf("the first press removed: %v", err)
	}
	if m := a.device(q2spot.Request{ID: "4", Op: "dremove", Args: []string{"li_8"}}); m.Message != "Removed Small Gods" {
		t.Fatalf("second press: %q", m.Message)
	}
	if _, err := os.Stat(filepath.Join(a.opts.card, "Audiobooks", "Terry Pratchett",
		"Small Gods")); !os.IsNotExist(err) {
		t.Fatal("the folder survived the remove")
	}
	dl := a.device(q2spot.Request{ID: "5", Op: "menu", Args: []string{"downloaded"}})
	if len(dl.Rows) != 1 || dl.Rows[0].Title != "Nothing downloaded yet" {
		t.Fatalf("the removed book stayed: %+v", dl.Rows)
	}
}
