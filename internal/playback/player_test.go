package playback

// The player's tests: a scripted listen against a fake server (the PATCH policy's exact
// count), the finished detection, the offline pending store and its one-batch flush, the
// Continue branches, and the revive of a queue the firmware kept playing.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
)

// fakeServer is the Audiobookshelf the tests play against: progress reads, position writes
// (each answered with the server's own stamp), the batch flush, and a switch to make the
// writes fail (the offline spell).
type fakeServer struct {
	t  *testing.T
	mu sync.Mutex
	*httptest.Server
	patches    []float64 // the currentTime each position PATCH carried
	finished   []string  // the ids MarkFinished was called for
	batches    int       // the whole-queue flushes
	failWrites bool
	lastUpdate int64
	// holdBatch, when set, holds the batch handler mid-flight: the serialization test's gate.
	holdBatch chan struct{}
	holding   bool
	// progress is what GET /api/me/progress/:id answers: nil = 404 (never started).
	progress map[string]abs.ServerProgress
}

// isHolding is whether the batch handler is parked on its gate.
func (f *fakeServer) isHolding() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holding
}

func newFake(t *testing.T) *fakeServer {
	f := &fakeServer{t: t, lastUpdate: 1700000000000, progress: map[string]abs.ServerProgress{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me/progress/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/me/progress/")
		f.mu.Lock()
		p, ok := f.progress[id]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("PATCH /api/me/progress/batch/update", func(w http.ResponseWriter, r *http.Request) {
		var updates []abs.ProgressUpdate
		json.NewDecoder(r.Body).Decode(&updates)
		if len(updates) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.holding = f.holdBatch != nil
		hold := f.holdBatch
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		f.mu.Lock()
		f.batches++
		for _, u := range updates {
			f.progress[u.LibraryItemID] = abs.ServerProgress{Duration: u.Duration,
				CurrentTime: u.CurrentTime, Progress: u.Progress, IsFinished: u.IsFinished,
				LastUpdate: f.nextStamp()}
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("PATCH /api/me/progress/", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Duration    float64 `json:"duration"`
			CurrentTime float64 `json:"currentTime"`
			Progress    float64 `json:"progress"`
			IsFinished  bool    `json:"isFinished"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		id := strings.TrimPrefix(r.URL.Path, "/api/me/progress/")
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failWrites {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if body.IsFinished {
			f.finished = append(f.finished, id)
		} else {
			f.patches = append(f.patches, body.CurrentTime)
		}
		p := f.progress[id]
		p.Duration, p.CurrentTime, p.Progress, p.IsFinished =
			body.Duration, body.CurrentTime, body.Progress, body.IsFinished
		p.LastUpdate = f.nextStamp()
		f.progress[id] = p
		json.NewEncoder(w).Encode(p)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

// nextStamp hands out the server's own times, strictly increasing.
func (f *fakeServer) nextStamp() int64 {
	f.lastUpdate += 100
	return f.lastUpdate
}

func (f *fakeServer) patchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.patches)
}

func (f *fakeServer) patchTimes() []float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]float64{}, f.patches...)
}

// client builds the abs client the player writes through.
func (f *fakeServer) client() *abs.Client {
	c, err := abs.New(f.Server.URL, "jwt-token-for-tests", "q2-test", 5*time.Second)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// threeTrackBook is the book the scripts listen to: 3 tracks of 1000 s, 3000 s whole.
func threeTrackBook() Book {
	b := Book{ID: "li_book", Title: "Small Gods", Author: "Terry Pratchett", Duration: 3000,
		Offsets: []float64{0, 1000, 2000}}
	for i := 0; i < 3; i++ {
		b.Tracks = append(b.Tracks, Line{Path: RelayAddr(46111, "li_book", i),
			Title: "Chapter", Album: "Small Gods", Seconds: 1000})
	}
	return b
}

// newPlayer is a player wired to the fake, its clock driven by the test: advance the
// returned step to move time, the closure reads it.
func newPlayer(t *testing.T, dir string, f *fakeServer) (*Player, *time.Time) {
	now := time.UnixMilli(1700000000000)
	p := New(SideFromBase(filepath.Join(dir, "q2-test")), dir)
	if f != nil {
		c := f.client()
		p.Client = func() *abs.Client { return c }
	}
	p.nowFunc = func() time.Time { return now }
	t.Cleanup(func() { p.nowFunc = time.Now })
	return p, &now
}

// playSeq reads the queue's sequence the .play file names — the way the firmware's own
// report will carry it.
func playSeq(t *testing.T, p *Player) string {
	t.Helper()
	b, err := os.ReadFile(p.Side.PlayPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))[0]
}

// step drives one .now report through the player at the clock's current time.
func step(t *testing.T, p *Player, seq string, n int, state string, sec, length float64) {
	t.Helper()
	line := fmt.Sprintf("%s\t%d\t%s\t%v\t%v", seq, n, state, sec, length)
	if err := os.WriteFile(p.Side.NowPath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	p.nowRaw = "" // a fresh file content: the change test always passes
	p.Poll()
}

// TestScriptedListen is the PATCH policy's count (task 4.1): the start of a listen writes at
// once, the throttle holds the playing steps to one a minute, a pause and a track change
// write exactly, and a stop writes and ends the session.
func TestScriptedListen(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	p, now := newPlayer(t, dir, f)
	book := threeTrackBook()
	if err := p.Play(book, 0, p.clock()); err != nil {
		t.Fatal(err)
	}
	s := playSeq(t, p)

	// The first playing report: the session's own start, written at once.
	step(t, p, s, 0, "playing", 0, 1000)
	// Thirty seconds on, inside the throttle window: no write.
	*now = now.Add(30 * time.Second)
	step(t, p, s, 0, "playing", 30, 1000)
	// A minute on: the throttle's one write.
	*now = now.Add(70 * time.Second)
	step(t, p, s, 0, "playing", 70, 1000)
	// A pause: exact, whatever the throttle says.
	*now = now.Add(10 * time.Second)
	step(t, p, s, 0, "paused", 80, 1000)
	// Resumed, inside the window: nothing.
	*now = now.Add(5 * time.Second)
	step(t, p, s, 0, "playing", 80, 1000)
	// A track change: written.
	*now = now.Add(5 * time.Second)
	step(t, p, s, 1, "playing", 0, 1000)
	// The stop: written, and the session ends — a further report does nothing.
	*now = now.Add(5 * time.Second)
	step(t, p, s, 1, "stopped", 10, 1000)
	*now = now.Add(2 * time.Second)
	step(t, p, s, 1, "playing", 500, 1000)

	got := f.patchTimes()
	want := []float64{0, 70, 80, 1000, 1010}
	if len(got) != len(want) {
		t.Fatalf("%d patches, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("patch %d: currentTime %v, want %v", i, got[i], want[i])
		}
	}
	// The local record holds the stop's position, delivered (not pending).
	if b, _ := p.Position("li_book"); b.Pending || b.BookTime != 1010 {
		t.Errorf("record %+v", b)
	}
}

// TestFinishedDetection is the last track's end (task 3.3): within 30 s of the book's end the
// server is told isFinished once, and not again.
func TestFinishedDetection(t *testing.T) {
	f := newFake(t)
	p, _ := newPlayer(t, t.TempDir(), f)
	book := threeTrackBook()
	p.Play(book, 2, p.clock())
	s := playSeq(t, p)
	// The last track at second 995 of itself: book time 2995, inside the 30 s window.
	step(t, p, s, 2, "playing", 995, 1000)
	if len(f.finished) != 1 || f.finished[0] != "li_book" {
		t.Fatalf("finished %v", f.finished)
	}
	// Another report at the end: not sent again.
	step(t, p, s, 2, "paused", 999, 1000)
	if len(f.finished) != 1 {
		t.Errorf("finished sent %d times", len(f.finished))
	}
}

// TestOfflinePendingFlush is the offline spell (task 4.2): writes park, the network returns,
// one batch delivers them all.
func TestOfflinePendingFlush(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.failWrites = true
	f.mu.Unlock()
	p, _ := newPlayer(t, t.TempDir(), f)
	book := threeTrackBook()
	p.Play(book, 0, p.clock())
	step(t, p, playSeq(t, p), 0, "paused", 500, 1000)
	if p.PendingCount() != 1 {
		t.Fatalf("%d pending", p.PendingCount())
	}
	// A second book parks too.
	book2 := threeTrackBook()
	book2.ID = "li_book2"
	p.Play(book2, 0, p.clock())
	step(t, p, playSeq(t, p), 0, "paused", 1500, 1000)
	if p.PendingCount() != 2 {
		t.Fatalf("%d pending", p.PendingCount())
	}
	// The network returns: one flush, one batch request, nothing pending.
	f.mu.Lock()
	f.failWrites = false
	f.mu.Unlock()
	p.FlushPending(context.Background())
	if f.batches != 1 {
		t.Fatalf("%d batch calls", f.batches)
	}
	if p.PendingCount() != 0 {
		t.Fatalf("%d pending after the flush", p.PendingCount())
	}
	// The delivered positions no longer wait; the batch answers no stamps, so the record
	// carries none — Continue takes the server's word for them.
	b, _ := p.Position("li_book")
	if b.Pending || b.Stamped || b.UpdatedAt != 0 {
		t.Errorf("delivered record %+v", b)
	}
}

// TestContinueBranches is the newest-record rule (task 4.3), each branch with its fixture.
func TestContinueBranches(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	p, _ := newPlayer(t, dir, f)

	// The server knows a newer position: it wins.
	f.mu.Lock()
	f.progress["li_svr"] = abs.ServerProgress{CurrentTime: 2500, LastUpdate: 1700000000100}
	f.mu.Unlock()
	if at, src := p.Continue("li_svr"); at != 2500 || src != "server" {
		t.Errorf("server-only: %v %s", at, src)
	}

	// A pending local write wins whatever the stamps say — the unset-clock rule.
	p.parkLocked("li_pen", 1, 1800, 3000, false)
	p.mu.Lock()
	b := p.recs.Positions["li_pen"]
	b.UpdatedAt = 100
	p.recs.Positions["li_pen"] = b
	p.mu.Unlock()
	if at, src := p.Continue("li_pen"); at != 1800 || src != "local" {
		t.Errorf("pending: %v %s", at, src)
	}

	// A delivered local record with the server's own stamp, older than the server's: the
	// server wins.
	p.mu.Lock()
	p.deliveredLocked("li_old", 1, 100, 3000, 1700000000000)
	p.mu.Unlock()
	f.mu.Lock()
	f.progress["li_old"] = abs.ServerProgress{CurrentTime: 2000, LastUpdate: 1700000000500}
	f.mu.Unlock()
	if at, src := p.Continue("li_old"); at != 2000 || src != "server" {
		t.Errorf("server newer: %v %s", at, src)
	}

	// A delivered local record with the server's own stamp, newer than the server's (the
	// last sync failed silently): local wins, and the next PATCH carries it.
	p.mu.Lock()
	p.deliveredLocked("li_new", 2, 2800, 3000, 1700000000900)
	p.mu.Unlock()
	f.mu.Lock()
	f.progress["li_new"] = abs.ServerProgress{CurrentTime: 2700, LastUpdate: 1700000000800}
	f.mu.Unlock()
	if at, src := p.Continue("li_new"); at != 2800 || src != "local" {
		t.Errorf("local newer: %v %s", at, src)
	}

	// A delivered local record with no comparable stamp (the batch's bare 200): the
	// server's word wins even though the numbers look local-newer — the local one cannot
	// claim to be a server stamp.
	p.mu.Lock()
	p.deliveredPlainLocked("li_plain", 2, 2800, 3000)
	p.mu.Unlock()
	f.mu.Lock()
	f.progress["li_plain"] = abs.ServerProgress{CurrentTime: 2700, LastUpdate: 1700000000800}
	f.mu.Unlock()
	if at, src := p.Continue("li_plain"); at != 2700 || src != "server" {
		t.Errorf("unstamped: %v %s", at, src)
	}

	// Neither knows anything: the book's start.
	if at, src := p.Continue("li_none"); at != 0 || src != "none" {
		t.Errorf("none: %v %s", at, src)
	}
}

// TestStaleReportEndsNothing is the replaced-queue race: book B is queued before the poll
// reads book A's last report — that report must end nothing, and B's sync keeps running.
func TestStaleReportEndsNothing(t *testing.T) {
	f := newFake(t)
	p, _ := newPlayer(t, t.TempDir(), f)
	bookA := threeTrackBook()
	bookB := threeTrackBook()
	bookB.ID = "li_b"
	p.Play(bookA, 0, p.clock())
	seqA := playSeq(t, p)
	p.Play(bookB, 0, p.clock())
	seqB := playSeq(t, p)

	// A's report, unread when B was queued: a replaced queue's report ends nothing.
	step(t, p, seqA, 0, "paused", 123, 1000)
	// B's own report writes, and the session is alive after it.
	step(t, p, seqB, 0, "paused", 200, 1000)
	if b, _ := p.Position("li_b"); b.BookTime != 200 {
		t.Fatalf("li_b recorded %v", b.BookTime)
	}
	before := f.patchCount()
	step(t, p, seqB, 1, "paused", 10, 1000)
	if f.patchCount() == before {
		t.Error("B's session died with A's stale report")
	}
}

// TestFlushSerializesWithListen is the batch race: a newer report cannot land while the
// batch flies — it waits, and its own write carries the newest position after the batch.
func TestFlushSerializesWithListen(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.failWrites = true
	f.mu.Unlock()
	p, _ := newPlayer(t, t.TempDir(), f)
	p.Play(threeTrackBook(), 0, p.clock())
	step(t, p, playSeq(t, p), 0, "paused", 500, 1000) // parks pending at 500
	if p.PendingCount() != 1 {
		t.Fatalf("%d pending", p.PendingCount())
	}
	// The network returns; the batch is held mid-flight.
	f.mu.Lock()
	f.failWrites = false
	f.holdBatch = make(chan struct{})
	f.mu.Unlock()
	batchDone := make(chan struct{})
	go func() { defer close(batchDone); p.FlushPending(context.Background()) }()
	deadline := time.Now().Add(2 * time.Second)
	for !f.isHolding() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !f.isHolding() {
		t.Fatal("the batch never started")
	}
	// A newer report arrives while the batch flies: it cannot land.
	reportDone := make(chan struct{})
	go func() {
		defer close(reportDone)
		step(t, p, playSeq(t, p), 0, "playing", 700, 1000)
	}()
	select {
	case <-reportDone:
		t.Fatal("a report landed during the batch")
	case <-time.After(50 * time.Millisecond):
	}
	close(f.holdBatch)
	<-batchDone
	<-reportDone
	// The server keeps the newest position: the report's own write followed the batch.
	if got := f.progress["li_book"].CurrentTime; got != 700 {
		t.Errorf("server time %v, want 700", got)
	}
}

// TestFinishedOfflineFlush is the finished mark that waited: a book ends with the server
// unreachable, the finished flag parks with the position, and the batch carries it.
func TestFinishedOfflineFlush(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.failWrites = true
	f.mu.Unlock()
	p, _ := newPlayer(t, t.TempDir(), f)
	p.Play(threeTrackBook(), 2, p.clock())
	step(t, p, playSeq(t, p), 2, "playing", 995, 1000)
	if b, _ := p.Position("li_book"); !b.Pending || !b.Finished {
		t.Fatalf("the parked record %+v", b)
	}
	f.mu.Lock()
	f.failWrites = false
	f.mu.Unlock()
	p.FlushPending(context.Background())
	if f.batches != 1 {
		t.Fatalf("%d batch calls", f.batches)
	}
	if !f.progress["li_book"].IsFinished {
		t.Error("the batch did not carry the finished mark")
	}
	if b, _ := p.Position("li_book"); b.Pending || b.Finished {
		t.Errorf("the flushed record %+v", b)
	}
}

// TestRevive is the addon_wake case: the app restarts while its stream plays, adopts the
// queue from the files the firmware kept, and the next report writes again.
func TestRevive(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	p, _ := newPlayer(t, dir, f)
	p.Record = func(itemID string) (library.BookRecord, bool) {
		return library.BookRecord{ID: "li_book", Title: "Small Gods",
			Author: "Terry Pratchett", Duration: 3000,
			Tracks: []library.Track{
				{Index: 0, StartOffset: 0, Duration: 1000, Title: "Chapter 1",
					ContentURL: "/s/item/li_book/t0.mp3"},
				{Index: 1, StartOffset: 1000, Duration: 1000, Title: "Chapter 2",
					ContentURL: "/s/item/li_book/t1.mp3"},
			}}, true
	}
	p.RelayURL = func(itemID string, index int) string { return RelayAddr(46111, itemID, index) }

	// The firmware's side of the wake: the queue and the report survive in /tmp.
	seq := "1700000000123-4"
	os.WriteFile(p.Side.URLsPath, []byte("#Q2URLS/1\tstart=1\tnow=1\n"+
		RelayAddr(46111, "li_book", 0)+"\tChapter 1\tTerry Pratchett\tSmall Gods\t\t1000\n"+
		RelayAddr(46111, "li_book", 1)+"\tChapter 2\tTerry Pratchett\tSmall Gods\t\t1000\n"), 0o644)
	os.WriteFile(p.Side.PlayPath, []byte(seq+" "+p.Side.URLsPath+"\n"), 0o644)

	p.Revive()
	// The session is adopted: the next report with the same seq writes to the server.
	step(t, p, seq, 1, "paused", 250, 1000)
	if f.patchCount() != 1 {
		t.Fatalf("%d patches after the revive", f.patchCount())
	}
	// Book time: track 1's offset plus the seconds in it.
	if got := f.patchTimes(); len(got) == 1 && got[0] != 1250 {
		t.Errorf("currentTime %v, want 1250", got[0])
	}
}

// TestScriptedListenPlainOK: a server that answers the position PATCH with plain "OK" (2.38)
// is a delivered write — no pending park, no repeated write errors, and the record carries no
// comparable stamp so Continue takes the server's own word.
func TestScriptedListenPlainOK(t *testing.T) {
	var patches int
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/me/progress/", func(w http.ResponseWriter, r *http.Request) {
		patches++
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("OK"))
	})
	mux.HandleFunc("GET /api/me/progress/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, err := abs.New(srv.URL, "tok", "q2-test", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := New(SideFromBase(filepath.Join(dir, "q2-test")), dir)
	p.Client = func() *abs.Client { return c }
	now := time.UnixMilli(1700000000000)
	p.nowFunc = func() time.Time { return now }
	if err := p.Play(threeTrackBook(), 2, now); err != nil {
		t.Fatal(err)
	}
	step(t, p, playSeq(t, p), 2, "playing", 2010, 1000)
	if patches != 1 {
		t.Fatalf("%d PATCHes, want 1", patches)
	}
	b, ok := p.Position("li_book")
	if !ok || b.Pending || b.Stamped || b.UpdatedAt != 0 || b.BookTime != 4010 {
		t.Fatalf("delivered record %+v ok=%v", b, ok)
	}
}

// TestPlayAtSeeksInsideTrack is the resume fix: the queue starts at the resume track, but the
// firmware would start it at 0; the app sends the player capability a seek to the seconds within
// the track as soon as the queue's own report says it plays, and does not record the pre-seek 0.
func TestPlayAtSeeksInsideTrack(t *testing.T) {
	f := newFake(t)
	p, now := newPlayer(t, t.TempDir(), f)
	book := threeTrackBook()
	// Book time 1250 is track 1 (offset 1000), 250 s in.
	if err := p.PlayAt(book, 1250, p.clock()); err != nil {
		t.Fatal(err)
	}
	seq := playSeq(t, p)
	urls, err := os.ReadFile(p.Side.URLsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(urls), "#Q2URLS/1\tstart=1\tnow=1\n") {
		t.Fatalf("header %q", strings.SplitN(string(urls), "\n", 2)[0])
	}
	// The firmware's first report is track 1 at 0: before the seek lands, nothing may overwrite
	// the resume position with it.
	step(t, p, seq, 1, "playing", 0, 1000)
	if got := f.patchTimes(); len(got) != 0 {
		t.Fatalf("pre-seek report wrote %v", got)
	}
	req, err := os.ReadFile(p.Side.PlayerPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(req), "\n"), "\n")
	if len(lines) != 2 || lines[1] != "seek 250000" {
		t.Fatalf("player request %q", req)
	}
	if n := len(lines[0]); n < 1 || n > 23 || strings.IndexFunc(lines[0], func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
	}) >= 0 {
		t.Fatalf("player request seq %q", lines[0])
	}
	// The seek landed: the next report is the target, and the write carries the book time.
	*now = now.Add(time.Second)
	step(t, p, seq, 1, "playing", 250, 1000)
	if got := f.patchTimes(); len(got) != 1 || got[0] != 1250 {
		t.Fatalf("patch after seek %v, want [1250]", got)
	}
	if b, _ := p.Position("li_book"); b.BookTime != 1250 || b.Pending {
		t.Errorf("record %+v", b)
	}
}

// TestPlayAtSingleFileM4B is the long single-file case: the queue has one line (start=0), and
// the resume hour is the seek target inside that file.
func TestPlayAtSingleFileM4B(t *testing.T) {
	f := newFake(t)
	p, _ := newPlayer(t, t.TempDir(), f)
	book := Book{ID: "li_m4b", Title: "A Little Hatred", Author: "Joe Abercrombie",
		Duration: 72000, Offsets: []float64{0},
		Tracks: []Line{{Path: RelayAddr(46111, "li_m4b", 0), Title: "A Little Hatred",
			Album: "A Little Hatred", Seconds: 72000}}}
	if err := p.PlayAt(book, 3600.5, p.clock()); err != nil {
		t.Fatal(err)
	}
	seq := playSeq(t, p)
	urls, _ := os.ReadFile(p.Side.URLsPath)
	if !strings.HasPrefix(string(urls), "#Q2URLS/1\tstart=0\tnow=1\n") {
		t.Fatalf("header %q", strings.SplitN(string(urls), "\n", 2)[0])
	}
	step(t, p, seq, 0, "playing", 0, 72000)
	req, err := os.ReadFile(p.Side.PlayerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(req), "\nseek 3600500\n") {
		t.Fatalf("player request %q", req)
	}
}

// TestPlayAtSeekRetriesNewSeqAndGivesUp: a seek the player does not honour is retried with a
// fresh request seq (the firmware ignores a seq .player.done already answers), and after the
// give-up window the pre-seek report is recorded as the session's truth.
func TestPlayAtSeekRetriesNewSeqAndGivesUp(t *testing.T) {
	f := newFake(t)
	p, now := newPlayer(t, t.TempDir(), f)
	if err := p.PlayAt(threeTrackBook(), 1250, p.clock()); err != nil {
		t.Fatal(err)
	}
	seq := playSeq(t, p)
	firstSeq := func() string {
		b, err := os.ReadFile(p.Side.PlayerPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.SplitN(string(b), "\n", 2)[0]
	}
	step(t, p, seq, 1, "playing", 0, 1000)
	s1 := firstSeq()
	*now = now.Add(5 * time.Second)
	step(t, p, seq, 1, "playing", 5, 1000)
	s2 := firstSeq()
	if s1 == s2 {
		t.Fatalf("retry reused request seq %q", s1)
	}
	// Ten seconds after the first try (past the give-up): the next report is not blocked and
	// carries the real pre-seek position, track 1 at 10 s = book time 1010.
	*now = now.Add(5 * time.Second)
	step(t, p, seq, 1, "playing", 10, 1000)
	if got := f.patchTimes(); len(got) != 1 || got[0] != 1010 {
		t.Fatalf("patch after give-up %v, want [1010]", got)
	}
	if p.sess.seek != nil {
		t.Fatal("the seek is still pending after the give-up")
	}
}

// TestPlayFromStartDoesNotSeek: a plain play writes no player request.
func TestPlayFromStartDoesNotSeek(t *testing.T) {
	f := newFake(t)
	p, _ := newPlayer(t, t.TempDir(), f)
	if err := p.Play(threeTrackBook(), 0, p.clock()); err != nil {
		t.Fatal(err)
	}
	step(t, p, playSeq(t, p), 0, "playing", 0, 1000)
	if _, err := os.Stat(p.Side.PlayerPath); !os.IsNotExist(err) {
		t.Fatalf("a play from the start wrote a player request: %v", err)
	}
}
