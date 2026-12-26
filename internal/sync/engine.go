package sync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	stdsync "sync"
	"time"

	"q2-audiobookshelf/internal/library"
)

// The download engine: the sync set, the plan and preview, and a one-track-at-a-time queue that
// downloads books in the order they were added (the plan's §9.2). The Q2SPOT handlers ask it
// questions and it answers from its own state; the runner is the only goroutine that touches the
// card's media, and every record write loads, changes and saves the whole books.json under the
// engine's lock, so no two writers race the file.

// The codecs the Q2's player handles (the plan's §12.1); anything else is refused, fail closed —
// a file the Q2 cannot decode is worse than a skipped track. ALAC rides the m4a container's aac.
var playable = map[string]bool{
	"mp3": true, "aac": true, "m4a": true, "m4b": true, "alac": true,
	"flac": true, "wav": true, "ape": true,
}

// The single-file M4B's length guard (the plan's §12.2), conservative under the firmware's
// measured refusal point (~18 h plays, ~47 h refuses): warn over 15 h, a second press over 24 h.
const (
	M4BWarnHours = 15
	M4BStopHours = 24
	// AutoNoSpace is AddAuto's note when the card has no room for the book (with reservation).
	AutoNoSpace = "not enough free space"
)

// Phase names a book's state on the Downloads page.
const (
	PhaseWaiting = "waiting"
	PhaseActive  = "active"
	PhasePaused  = "paused"
	PhaseDone    = "done"
	PhasePartial = "partial"
	PhaseFailed  = "failed"
)

// spaceMargin is the room a track's remaining bytes get over the free-space check, for the
// filesystem's own overhead.
const spaceMargin = 1 << 20

// planWindow is how long a computed plan stands before the next ask recomputes it.
const planWindow = 30 * time.Second

// BookState is one book's live state, as the Downloads page shows it.
type BookState struct {
	ID, Title, Author    string
	Phase, Note          string
	Have, Total          int64 // bytes moved, bytes to move
	Failed, Missing      int
	NotPlayable, Skipped int
}

// Engine is the app's download engine.
type Engine struct {
	store *library.Store
	dir   string             // the app's .audiobookshelf
	card  string             // the card's mount point
	Free  func(string) int64 // the card's free bytes; the statvfs stands in tests' way

	stdsync.Mutex
	set     []library.SyncEntry // the sync set, add order
	st      map[string]*BookState
	fails   map[string]int  // "<id>/<index>" → failed attempts this run
	missing map[string]bool // "<id>/<index>" → the server answered 404 this run
	skipped map[string]bool // "<id>/<index>" → the card had no room this run
	confirm map[string]bool // the over-24 h M4B's first presses, this run
	run     bool
	rate    float64 // smoothed bytes per second, the ETA's source
	gone    int     // books dropped from the set this run: gone from the server
	live    int64   // atomic: bytes moved within the queue's current track, the live row's extra

	ctx        context.Context // the current queue's context; Stop's cancel target
	cancel     context.CancelFunc
	gen        int           // which queue this is: a stale worker never tidies up after a new one
	workerDone chan struct{} // closed when the current worker goroutine has left
	wake       chan struct{}

	plan   *Plan
	planAt time.Time
}

// New builds the engine for a store and the card's folders, loading the saved sync set.
func New(store *library.Store, dir, card string) *Engine {
	e := &Engine{store: store, dir: dir, card: card, Free: statfsFree,
		st: map[string]*BookState{}, fails: map[string]int{}, missing: map[string]bool{},
		skipped: map[string]bool{}, confirm: map[string]bool{},
		wake: make(chan struct{}, 1)}
	e.set = library.LoadSync(dir)
	return e
}

// Set is the sync set's ids in add order.
func (e *Engine) Set() []string {
	e.Lock()
	defer e.Unlock()
	out := make([]string, len(e.set))
	for i, en := range e.set {
		out[i] = en.ItemID
	}
	return out
}

// CanDownload is whether the signed-in user's permissions allow downloads at all.
func (e *Engine) CanDownload() bool { return e.store.CanDownload() }

// Toggle is a hold Play/Pause on a book row: the book joins the sync set, or leaves it when it
// was there — a running download of it then stops after the current track. The returned words
// are the row's toast. The single-file M4B's length guard lives here too: over 15 h the add
// warns, over 24 h it takes a second press.
func (e *Engine) Toggle(ctx context.Context, id string) string {
	if !e.CanDownload() {
		return "Your account can't download"
	}
	rec, tracks, downloaded := e.manifestFor(ctx, id)
	e.Lock()
	defer e.Unlock()
	for i, en := range e.set {
		if en.ItemID == id {
			e.set = append(e.set[:i], e.set[i+1:]...)
			e.saveSetLocked()
			delete(e.st, id)
			delete(e.confirm, id)
			e.plan = nil
			return "Removed from Sync"
		}
	}
	if downloaded { // not queued but whole on the card: removal is the book page's row
		return "Already downloaded · Remove first"
	}
	if rec.CardSingleFile() {
		h := rec.Duration / 3600
		if h > M4BStopHours {
			if !e.confirm[id] {
				e.confirm[id] = true
				return "Over 24 hours — press again to download anyway"
			}
			// confirmed by the second press: on it goes, like any other book
		} else if h > M4BWarnHours {
			e.addLocked(id)
			return "Added — long single-file M4B, may not play"
		}
	}
	e.addLocked(id)
	delete(e.confirm, id)
	if tracks > 0 {
		return "Added to Sync · " + plural(tracks, "track")
	}
	return "Added to Sync"
}

// addLocked puts a book in the sync set; the caller holds the lock. A book the user cancelled
// and re-added starts with clean attempt state — the old run's failures must not leave it
// silently unpickable, with no Retry row anywhere to reach it by.
func (e *Engine) addLocked(id string) {
	e.set = append(e.set, library.SyncEntry{ItemID: id, RequestedAt: time.Now()})
	e.saveSetLocked()
	e.clearBookAttempts(id)
	e.plan = nil
}

// clearBookAttempts forgets a book's failed, missing and skipped tracks from this run.
func (e *Engine) clearBookAttempts(id string) {
	prefix := id + "/"
	for key := range e.fails {
		if strings.HasPrefix(key, prefix) {
			delete(e.fails, key)
		}
	}
	for key := range e.missing {
		if strings.HasPrefix(key, prefix) {
			delete(e.missing, key)
		}
	}
	for key := range e.skipped {
		if strings.HasPrefix(key, prefix) {
			delete(e.skipped, key)
		}
	}
}

// AddAuto is the auto-download check's add: a book newly found in a followed series joins the
// sync set only when the guard rails allow it — permission, at least one playable track, free
// space (reserved is the bytes the pass has already queued), and the single-file M4B's length
// stop (over 24 h refuses; over 15 h adds with a note). It never forces a refusal through:
// added is false and note says why. need is the bytes the book's tracks still need, for the
// caller's reservation. A book already queued or downloaded is a quiet false with no note.
func (e *Engine) AddAuto(ctx context.Context, id string, reserved int64) (added bool, note string, need int64) {
	if !e.CanDownload() {
		return false, "your account can't download", 0
	}
	rec, tracks, downloaded := e.manifestFor(ctx, id)
	if downloaded {
		return false, "", 0
	}
	if tracks == 0 {
		return false, "no playable tracks", 0
	}
	if rec.CardSingleFile() && rec.Duration/3600 > M4BStopHours {
		return false, "single-file M4B over " + itoa(M4BStopHours) + " hours", 0
	}
	need = e.spaceNeeded(rec)
	if e.Free(e.card) < need+reserved+spaceMargin {
		return false, AutoNoSpace, need
	}
	e.Lock()
	for _, en := range e.set {
		if en.ItemID == id {
			e.Unlock()
			return false, "", need
		}
	}
	e.addLocked(id)
	run := e.run
	e.Unlock()
	if run {
		e.wakeRun()
	}
	if rec.CardSingleFile() && rec.Duration/3600 > M4BWarnHours {
		return true, "long single-file M4B (over " + itoa(M4BWarnHours) + " hours)", need
	}
	return true, "", need
}

// spaceNeeded is the bytes a book still has to move: the playable tracks not already whole on
// the card, counting partials, without assigning a folder or saving anything.
func (e *Engine) spaceNeeded(rec library.BookRecord) int64 {
	var need int64
	tracks := rec.PlayTracks()
	for _, t := range tracks {
		if !playable[t.Codec] {
			continue
		}
		if rec.Folder != "" {
			path := TrackPath(rec.Folder, t, len(tracks))
			if rec.CardSingleFile() {
				path = BookFilePath(rec.Folder, rec.Title, t.Ext)
			}
			if st, err := os.Stat(path); err == nil && st.Size() == t.Size {
				continue
			}
		}
		have := int64(0)
		if st, err := os.Stat(e.partialPath(rec.ID, t.Index)); err == nil && st.Size() <= t.Size {
			have = st.Size()
		}
		need += t.Size - have
	}
	return need
}

// ForceAdd puts a book back in the sync set whatever its state: the Re-download row's action.
func (e *Engine) ForceAdd(ctx context.Context, id string) string {
	if !e.CanDownload() {
		return "Your account can't download"
	}
	e.Lock()
	for _, en := range e.set {
		if en.ItemID == id {
			e.Unlock()
			return "Already waiting to download"
		}
	}
	e.set = append(e.set, library.SyncEntry{ItemID: id, RequestedAt: time.Now()})
	e.saveSetLocked()
	delete(e.confirm, id)
	e.clearBookAttempts(id)
	e.plan = nil
	e.Unlock()
	e.wakeRun()
	return "Queued to download again"
}

// enableMP3 switches a single-file M4B/M4A record with no local files to the sidecar's MP3 part
// plan. The sidecar's own plan is used so both ends always agree on part boundaries; when the
// sidecar is unreachable the record stays native. persist writes MP3 and the parts to books.json.
func (e *Engine) enableMP3(ctx context.Context, rec *library.BookRecord, persist bool) bool {
	if rec == nil || rec.MP3Mode() || !rec.SingleFile() || rec.Duration <= 0 || len(rec.Files) > 0 {
		return rec != nil && rec.MP3Mode()
	}
	if !e.store.MP3Available(ctx) {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	parts, err := e.store.SidecarParts(pctx, rec.ID)
	cancel()
	if err != nil || !rec.EnableMP3WithPlan(parts) {
		return false
	}
	if persist {
		if err := library.MutateBooks(e.dir, func(books library.Books) {
			if r := books[rec.ID]; r != nil && !r.MP3Mode() {
				r.MP3, r.Parts = true, rec.Parts
			}
		}); err != nil {
			logf("books.json: %v", err)
		}
	}
	return true
}

// manifestFor fetches a book's record for a toggle's toast, best effort: a cache or nothing
// serves when the server is out of reach, and a fully-downloaded book says so instead.
func (e *Engine) manifestFor(ctx context.Context, id string) (library.BookRecord, int, bool) {
	var zero library.BookRecord
	c := e.store.Client()
	if c == nil {
		return zero, 0, false
	}
	rec, err := e.store.Manifest(ctx, id)
	if err != nil {
		if cached := library.LoadBooks(e.dir)[id]; cached != nil {
			rec = *cached
		} else {
			return zero, 0, false
		}
	}
	e.enableMP3(ctx, &rec, true)
	play := 0
	for _, t := range rec.PlayTracks() {
		if playable[t.Codec] {
			play++
		}
	}
	return rec, play, play > 0 && e.onCard(rec) == play
}

// onCard counts the record's tracks that sit on the card whole.
func (e *Engine) onCard(rec library.BookRecord) int {
	files := map[string]bool{}
	for _, f := range rec.Files {
		files[f] = true
	}
	tracks := rec.PlayTracks()
	n := 0
	for _, t := range tracks {
		path := TrackPath(rec.Folder, t, len(tracks))
		if rec.CardSingleFile() {
			path = BookFilePath(rec.Folder, rec.Title, t.Ext)
		}
		if files[path] {
			n++
		}
	}
	return n
}

// Cancel takes a book out of the sync set (the progress page's per-book Cancel): a running
// download of it stops after the current track.
func (e *Engine) Cancel(id string) {
	e.Lock()
	for i, en := range e.set {
		if en.ItemID == id {
			e.set = append(e.set[:i], e.set[i+1:]...)
			e.saveSetLocked()
			delete(e.st, id)
			e.plan = nil
			break
		}
	}
	e.Unlock()
	e.wakeRun()
}

// CancelAll empties the sync set and stops the queue: the whole-queue Cancel.
func (e *Engine) CancelAll() {
	e.Lock()
	e.set = nil
	e.st = map[string]*BookState{}
	e.fails = map[string]int{}
	e.missing = map[string]bool{}
	e.skipped = map[string]bool{}
	e.saveSetLocked()
	e.plan = nil
	run := e.run
	e.Unlock()
	if run {
		e.Stop()
	}
}

// Stop ends the queue: the app's shutdown, a Wi-Fi drop. The partial file stands; the next
// start resumes from it.
func (e *Engine) Stop() {
	e.Lock()
	cancel := e.cancel
	e.run = false
	e.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Pause holds a book: the current track finishes, no new one of that book starts. A book
// paused with nothing else left to do ends the queue.
func (e *Engine) Pause(id string) {
	e.Lock()
	if bs := e.st[id]; bs != nil && bs.Phase != PhaseDone {
		bs.Phase = PhasePaused
	}
	e.Unlock()
}

// Resume lets a paused book go on, starting the queue for it when it had ended.
func (e *Engine) Resume(id string) {
	e.Lock()
	if bs := e.st[id]; bs != nil && bs.Phase == PhasePaused {
		bs.Phase = PhaseWaiting
	}
	run := e.run
	e.Unlock()
	if !run {
		e.Start()
	} else {
		e.wakeRun()
	}
}

// Busy is whether a download is under way, so standby must wait.
func (e *Engine) Busy() bool {
	e.Lock()
	defer e.Unlock()
	return e.run
}

// RetryFailed re-arms the tracks that failed twice, went missing or were skipped for room, and
// starts the queue for them.
func (e *Engine) RetryFailed() {
	e.Lock()
	e.fails = map[string]int{}
	e.missing = map[string]bool{}
	e.skipped = map[string]bool{}
	for _, bs := range e.st {
		if bs.Phase == PhaseFailed || bs.Failed > 0 {
			bs.Phase = PhaseWaiting
		}
	}
	run := e.run
	e.Unlock()
	if !run {
		e.Start()
	}
}

// wakeRun nudges a running queue to look at a set that just changed.
func (e *Engine) wakeRun() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// saveSetLocked writes sync.json; the caller holds the lock.
func (e *Engine) saveSetLocked() {
	if err := library.SaveSync(e.dir, e.set); err != nil {
		logf("sync set: %v", err)
	}
}

// saveBooksLocked applies fn to books.json and writes it back; the caller holds the engine
// lock, the library the books.json one — neither a runner's record write nor a manifest
// refresh can lose its change in between.
func (e *Engine) saveBooksLocked(fn func(library.Books)) {
	if err := library.MutateBooks(e.dir, fn); err != nil {
		logf("books.json: %v", err)
	}
}

// Start gates the queue: the user pressed Start on the preview. Nothing downloads before it.
func (e *Engine) Start() error {
	if !e.CanDownload() {
		return errors.New("your account can't download")
	}
	if e.store.Client() == nil {
		return errors.New("the server is unreachable")
	}
	e.Lock()
	if e.run || len(e.set) == 0 {
		run := e.run
		e.Unlock()
		if run {
			return nil
		}
		return errors.New("nothing to download")
	}
	e.run = true
	e.gen++
	gen := e.gen
	old := e.workerDone
	done := make(chan struct{})
	e.workerDone = done
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx, e.cancel = ctx, cancel
	e.Unlock()
	if old != nil {
		<-old // the previous worker has left before this one may touch any shared state
	}
	go e.work(gen, ctx, cancel, done)
	return nil
}

// work is the queue: books in the order they were added, one track at a time. A paused book is
// skipped by pick; when nothing is left the queue ends, and a Resume starts it again. The
// worker owns its own context and generation: a Stop followed by a quick Start retires the old
// worker without letting it adopt the new queue's context — two downloaders would race the
// card and the state.
func (e *Engine) work(gen int, ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	defer close(done)
	defer func() {
		cancel()
		e.Lock()
		if e.gen == gen { // a newer queue owns the flag now; this one just leaves
			e.run = false
		}
		e.Unlock()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		pick, ok := e.pick(ctx)
		if !ok {
			return
		}
		e.download(ctx, pick)
	}
}

// pick is the next track to download, in set order then track order, from a fresh plan; ok is
// false when nothing is left (all done, paused, failed, skipped or taken out).
func (e *Engine) pick(ctx context.Context) (pick, bool) {
	p, err := e.Plan(ctx)
	if err != nil {
		if errors.Is(err, ErrNothing) {
			return pick{}, false
		}
		e.noteLocked("The plan failed: " + err.Error())
		return pick{}, false
	}
	e.Lock()
	defer e.Unlock()
	for _, bp := range p.Books {
		if e.notInSet(bp.ID) {
			continue
		}
		if bs := e.st[bp.ID]; bs != nil && bs.Phase == PhasePaused {
			continue
		}
		for _, tp := range bp.Tracks {
			if e.fails[bp.ID+"/"+itoa(tp.Track.Index)] >= 2 {
				continue
			}
			if e.missing[bp.ID+"/"+itoa(tp.Track.Index)] {
				continue
			}
			if e.skipped[bp.ID+"/"+itoa(tp.Track.Index)] {
				continue
			}
			// a track whose partial is whole (a rename that never happened) is picked too:
			// fetchTrack finishes the move without another server ask
			return pick{bp: bp, track: tp}, true
		}
	}
	return pick{}, false
}

func (e *Engine) notInSet(id string) bool {
	for _, en := range e.set {
		if en.ItemID == id {
			return false
		}
	}
	return true
}

// noteLocked records the page's last words; the caller holds the lock.
func (e *Engine) noteLocked(s string) {
	for _, bs := range e.st {
		if bs.Phase == PhaseActive {
			bs.Note = s
		}
	}
}

// partialPath is an in-flight track's file.
func (e *Engine) partialPath(id string, index int) string {
	return filepath.Join(library.PartialDir(e.dir), id+"-"+strconv.Itoa(index)+".part")
}

// A pick is one track's work order.
type pick struct {
	bp    BookPlan
	track TrackPlan
}

// itoa is strconv.Itoa for the keys.
func itoa(n int) string { return strconv.Itoa(n) }

func plural(n int, one string) string {
	switch n {
	case 0:
		return "No " + one + "s"
	case 1:
		return "1 " + one
	default:
		return strconv.Itoa(n) + " " + one + "s"
	}
}
