package playback

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
)

// patchEvery is the server-write throttle while playing: at most one position PATCH a window,
// the track-change and pause/stop writes excepted.
const patchEvery = time.Minute

// finishedWindow is how close to a book's end the last track must reach before the app marks
// it finished on its own — the same "played through" window the firmware's resume ring uses.
const finishedWindow = 30.0

// pendingCap is how many books may wait for the network at once; over it, the oldest stamp
// yields. One pending entry per book, latest wins.
const pendingCap = 64

// saveEvery is how often the parked position reaches the card while it plays: every change
// report would write progress.json every few seconds, and the card's wear is the app's own
// budget. The memory always has the newest; the disk trails it half a minute at most.
const saveEvery = 30 * time.Second

// writeTimeout bounds one server ask from the poll loop.
const writeTimeout = 10 * time.Second

// Resume seeking inside the starting track, through the firmware's player capability (q2app
// player=1): the URL queue's header only picks the track, so a book resumed mid-track (a
// single-file M4B at any hour, or a multi-file book's current track) would start at 0 without
// it. Shorter offsets stay at the track's start; a report this close to the target is the
// seek landed; a seek that does not land within seekGiveUp stops blocking progress writes.
const (
	seekMin    = 3.0
	seekSlack  = 2.0
	seekRetry  = 2 * time.Second
	seekGiveUp = 8 * time.Second
)

// seekReq is one pending intra-track seek, written to the firmware's /tmp/q2-<id>.player once
// the queue's own .now report says it is playing. Each write gets a fresh seq (1 to 23
// [0-9A-Za-z] bytes): the firmware ignores a request whose seq .player.done already answers.
// tried is when the request was last written; first is when the seek was first tried, for the
// give-up.
type seekReq struct {
	track int
	sec   float64
	seq   string
	tried time.Time
	first time.Time
}

// session is one of the app's queues playing: the sequence, the book it mapped to, and where
// the listener stood as of the last report.
type session struct {
	seq    string
	book   Book
	lastN  int
	lastAt float64 // book time as of the last report
	state  string
	wrote  time.Time // the last server write, the throttle's mark
	fin    bool      // the automatic isFinished was sent
	seek   *seekReq  // a resume's intra-track seek, until it lands
}

// Player ties the pieces together: it writes queues on a play intent, reads the .now reports,
// keeps progress.json, and writes positions to the server. All of it survives a signed-out
// spell — positions record locally and go pending, and the next flush delivers them.
type Player struct {
	Side Side
	Dir  string // the app dir: progress.json lives here
	Log  func(string, ...any)

	// Record answers with the book's record (books.json); a play and a revive need its
	// tracks. The cmd side's closure fetches and caches the manifest for a book the app
	// never queued before.
	Record func(itemID string) (library.BookRecord, bool)
	// ByPath answers the book whose record holds a card path — a wholly local queue's
	// revive has no relay line to name its item.
	ByPath func(path string) (library.BookRecord, bool)
	// Client is the live store client, nil when signed out.
	Client func() *abs.Client
	// SyncOn is whether Sync Progress is On (Settings' toggle): Off parks positions locally
	// and never reaches the server — no PATCH, no batch. nil means On.
	SyncOn func() bool
	// RelayURL names a track's relay line: http://127.0.0.1:<port>/s/<itemId>/<index>.
	RelayURL func(itemID string, index int) string
	// CoverURL names a book's relay cover line: http://127.0.0.1:<port>/cover/<itemId>.
	CoverURL func(itemID string) string

	mu      sync.Mutex
	nowRaw  string   // the .now content as last read — the change test
	sess    *session // nil while nothing of ours plays
	seqN    int      // queues issued this run: the seq's n, same-millisecond bursts apart
	askN    int      // player-request sequences issued this run
	past    []string // seqs this run replaced: their late reports end nothing
	recs    Records
	savedAt time.Time // progress.json's last write, the playing-save throttle's mark
	nowFunc func() time.Time
}

// New builds the player and reads progress.json.
func New(side Side, dir string) *Player {
	return &Player{Side: side, Dir: dir, recs: LoadRecords(dir), nowFunc: time.Now}
}

func (p *Player) plog(format string, args ...any) {
	if p.Log != nil {
		p.Log(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

func (p *Player) clock() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

// RelayAddr is a track's relay line the way the queue carries it.
func RelayAddr(port int, itemID string, index int) string {
	return "http://127.0.0.1:" + itoa(port) + "/s/" + itemID + "/" + itoa(index)
}

// CoverAddr is a book's cover relay line the way the queue carries it.
func CoverAddr(port int, itemID string) string {
	return "http://127.0.0.1:" + itoa(port) + "/cover/" + itemID
}

// pastCap is how many replaced sequences the player remembers: enough for a burst of presses
// whose last reports are still unread.
const pastCap = 8

// Play writes the queue for one play intent and opens the session. start is the 0-based track
// to begin at — Book.StartAt's answer for a book time — and playback starts at its first second.
// Nothing is returned but an error: the toast's wording is the caller's.
func (p *Player) Play(book Book, start int, now time.Time) error {
	if len(book.Tracks) == 0 {
		return errors.New("the book has no audio tracks")
	}
	at := 0.0
	if start >= 0 && start < len(book.Offsets) {
		at = book.Offsets[start]
	}
	return p.play(book, start, 0, at, now)
}

// PlayAt is Play from a book time inside the starting track: the queue begins at the track that
// contains t and, when the firmware's player capability is there, seeks to the seconds inside
// it once the queue plays — the single-file M4B and mid-track Continue case.
func (p *Player) PlayAt(book Book, bookTime float64, now time.Time) error {
	if len(book.Tracks) == 0 {
		return errors.New("the book has no audio tracks")
	}
	start, off := book.TrackAt(bookTime)
	at := off
	if start < len(book.Offsets) {
		at = book.Offsets[start] + off
	}
	return p.play(book, start, off, at, now)
}

func (p *Player) play(book Book, start int, off, at float64, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seqN++
	q := Queue{Seq: NewSeq(now, p.seqN), Book: book, Start: start}
	if err := q.Write(p.Side); err != nil {
		return err
	}
	// A new queue ends the old session's bookkeeping; its position, if any, is already
	// written. The old sequence is remembered: the firmware's report for it may still be
	// unread, and it must end nothing — the new queue is already playing.
	if p.sess != nil {
		p.past = append(p.past, p.sess.seq)
		if n := len(p.past); n > pastCap {
			p.past = p.past[n-pastCap:]
		}
	}
	s := &session{seq: q.Seq, book: book, lastN: start, state: "playing", lastAt: at}
	if off >= seekMin {
		s.seek = &seekReq{track: start, sec: off}
	}
	p.sess = s
	p.plog("playback: %s queued from track %d", book.Title, start+1)
	if s.seek != nil {
		p.plog("playback: %s resumes at %.0f s into track %d", book.Title, off, start+1)
	}
	return nil
}

// writeSeek writes one player-capability request whole: a new seq on the first line, then the
// seek command in milliseconds. The firmware reads /tmp/q2-<id>.player while the app runs and
// answers in .player.done; a seq of 1 to 23 [0-9A-Za-z] bytes stays valid across requests.
func (p *Player) writeSeek(req *seekReq) error {
	p.askN++
	ts := p.clock().UnixNano()
	if ts < 0 {
		ts = -ts
	}
	req.seq = strconv.FormatInt(ts, 10) + strconv.Itoa(p.askN)
	if len(req.seq) > 23 {
		req.seq = req.seq[len(req.seq)-23:]
	}
	ms := int64(math.Round(req.sec * 1000))
	body := fmt.Sprintf("%s\nseek %d\n", req.seq, ms)
	return writeFile(p.Side.PlayerPath, []byte(body))
}

// Revive re-adopts a queue that still plays after the app's own end — the addon_wake case:
// the firmware restarted the app for a stream whose queue is still stock's, and a local queue
// the firmware took as seen (a reboot mid-book) whose position sync should resume. It reads
// the .play line's sequence and the .urls lines, names the book from a relay line's item id
// or, for a wholly local queue, from the record that holds its first card path, and adopts
// the session. It writes nothing: re-publishing the queue could restart it.
func (p *Player) Revive() {
	play, err := os.ReadFile(p.Side.PlayPath)
	if err != nil {
		return
	}
	seq, urlsPath, ok := strings.Cut(strings.TrimRight(string(play), "\n"), " ")
	if !ok || seq == "" || len(seq) > 23 || urlsPath != p.Side.URLsPath {
		return
	}
	b, err := os.ReadFile(p.Side.URLsPath)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "#Q2URLS/1") {
		return
	}
	var rec library.BookRecord
	found := false
	for _, l := range lines[1:] {
		path, _, isLine := strings.Cut(l, "\t")
		if !isLine {
			continue
		}
		if strings.HasPrefix(path, "http://127.0.0.1:") {
			if _, rest, ok2 := strings.Cut(path, "/s/"); ok2 {
				if id, _, ok3 := strings.Cut(rest, "/"); ok3 && id != "" && p.Record != nil {
					rec, found = p.Record(id)
					break
				}
			}
			continue
		}
		if p.ByPath != nil {
			if r, ok2 := p.ByPath(path); ok2 {
				rec, found = r, true
				break
			}
		}
	}
	if !found {
		return
	}
	book := RecordFrom(rec, p.RelayURL, p.CoverURL)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess != nil && p.sess.seq == seq {
		return
	}
	p.sess = &session{seq: seq, book: book, lastN: 0, state: "playing"}
	if nb, err := os.ReadFile(p.Side.NowPath); err == nil {
		if n, ok := ParseNow(nb); ok && n.Seq == seq {
			p.sess.lastN = n.N
			_, p.sess.lastAt = book.BookTime(n.N, n.Sec)
		}
	}
	p.plog("playback: adopted queue %s (%s)", seq, book.Title)
}

// Poll reads the .now file and acts on a change. The firmware writes it only on change, so a
// read that parses to the last content is a no-op. Call it from the app's own ticker.
func (p *Player) Poll() {
	b, err := os.ReadFile(p.Side.NowPath)
	if err != nil {
		return // nothing playing, or gone with the app's own stop
	}
	n, ok := ParseNow(b)
	if !ok {
		return
	}
	p.mu.Lock()
	raw, old := string(b), p.nowRaw
	p.nowRaw = raw
	p.mu.Unlock()
	if raw == old {
		return
	}
	p.handle(n)
}

// handle is one changed report. A line with our seq is ours; a replaced one is ignored — its
// queue was ours, and the newer one is already playing; a foreign one ends the session —
// another app's queue, or a report outliving our memory.
func (p *Player) handle(n Now) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess == nil || n.Seq != p.sess.seq {
		if p.sess != nil && n.Seq != p.sess.seq {
			for _, s := range p.past {
				if s == n.Seq {
					return // a replaced queue's late report: the newer queue stands
				}
			}
			p.plog("playback: queue %s is not ours, the session ends", n.Seq)
			p.sess = nil
		}
		return
	}
	if req := p.sess.seek; req != nil {
		switch {
		case n.N != req.track, n.State == "stopped":
			p.sess.seek = nil // skipped away or stopped before the seek: nothing to land
		case n.State == "playing" || n.State == "paused":
			if math.Abs(n.Sec-req.sec) <= seekSlack {
				p.sess.seek = nil // the seek landed (or the player was already there)
			} else {
				now := p.clock()
				if req.first.IsZero() {
					req.first = now
				}
				if req.tried.IsZero() || now.Sub(req.tried) >= seekRetry {
					req.tried = now
					if err := p.writeSeek(req); err != nil {
						p.plog("playback: seek: %v", err)
					}
				}
				if now.Sub(req.first) < seekGiveUp {
					return // the pre-seek report: don't record the track's 0 over the resume
				}
				p.plog("playback: seek to %.0f s did not land; carrying on", req.sec)
				p.sess.seek = nil
			}
		}
	}
	track, at := p.sess.book.BookTime(n.N, n.Sec)
	switch {
	case n.State == "stopped":
		p.sess.lastN, p.sess.lastAt, p.sess.state = track, at, n.State
		p.write(false)
		p.sess = nil
		p.plog("playback: stopped at track %d", track+1)
	case n.N != p.sess.lastN:
		// The track moved: auto-advance, Next or Previous. The position is the new track's
		// start — the old one's end is this report's start.
		p.sess.lastN, p.sess.lastAt, p.sess.state = track, at, n.State
		p.write(false)
	case n.State == "paused":
		p.sess.lastN, p.sess.lastAt, p.sess.state = track, at, n.State
		p.write(false)
	default: // playing
		p.sess.lastAt, p.sess.state = at, n.State
		if p.sess.book.Duration > finishedWindow &&
			track == len(p.sess.book.Tracks)-1 &&
			at >= p.sess.book.Duration-finishedWindow && !p.sess.fin {
			// The last track ran to its end: the book is finished, no press needed.
			p.write(true)
		} else if p.clock().Sub(p.sess.wrote) >= patchEvery {
			p.write(false)
		} else {
			// Inside the throttle window: the position is recorded and parked, so a cut
			// before the next PATCH still flushes it. The card write trails — every report
			// is a card write, and the disk having the position half a minute stale is
			// the budget.
			p.parkLocked(p.sess.book.ID, track, at, p.sess.book.Duration, false)
			if p.clock().Sub(p.savedAt) >= saveEvery {
				p.saveLocked()
			}
		}
	}
}

// write sends the position to the server and records it, pending when the server cannot hear.
// finished marks the book done instead. The caller holds the lock.
func (p *Player) write(finished bool) {
	if p.sess == nil {
		return
	}
	s := p.sess
	id := s.book.ID
	track, at := s.lastN, s.lastAt
	fracOf := frac(at, s.book.Duration)
	if p.SyncOn != nil && !p.SyncOn() {
		// Sync Progress Off: the local record keeps the place (so Continue works and nothing
		// is lost), and nothing goes to the server until the toggle is On again.
		p.parkLocked(id, track, at, s.book.Duration, finished)
		p.saveLocked()
		return
	}
	c := p.client()
	if c == nil {
		p.parkLocked(id, track, at, s.book.Duration, finished)
		p.saveLocked()
		return
	}
	// The ask holds the lock: a batch or a press that would race this write waits for it,
	// so the server never hears an older position after a newer one.
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	var stamp int64
	var err error
	if finished {
		err = c.MarkFinished(ctx, id, true)
		if err == nil {
			s.fin = true
			// The end was delivered, but a finished mark answers no stamp of its own —
			// the record is delivered with no comparable time, and nothing waits.
			p.deliveredPlainLocked(id, track, at, s.book.Duration)
			p.plog("playback: %s reached its end, marked finished", s.book.Title)
		}
	} else {
		stamp, err = c.SetProgress(ctx, id, s.book.Duration, at, fracOf)
		if err == nil {
			if stamp > 0 {
				// The server's own stamp answers: the record carries it, never an invention.
				p.deliveredLocked(id, track, at, s.book.Duration, stamp)
			} else {
				// A plain "OK" (servers up to 2.38) carries no stamp: delivered, nothing comparable.
				p.deliveredPlainLocked(id, track, at, s.book.Duration)
			}
		}
	}
	if err != nil {
		p.plog("playback: write: %v", err)
		p.parkLocked(id, track, at, s.book.Duration, finished)
	} else {
		s.wrote = p.clock()
	}
	p.saveLocked()
}

// parkLocked records one book's position as waiting for the server — the app's clock stamps
// it, Finished says a finished mark waits with it, and the pending cap yields the oldest.
// The caller holds the lock.
func (p *Player) parkLocked(id string, track int, at, dur float64, finished bool) {
	if p.recs.Positions == nil {
		p.recs.Positions = map[string]Pos{}
	}
	// Count the books waiting; over the cap, the oldest stamp yields.
	n := 0
	var oldest string
	var oldestAt int64
	for id2, b := range p.recs.Positions {
		if !b.Pending || id2 == id {
			continue
		}
		n++
		if oldest == "" || b.UpdatedAt < oldestAt {
			oldest, oldestAt = id2, b.UpdatedAt
		}
	}
	if n >= pendingCap && oldest != "" {
		b := p.recs.Positions[oldest]
		b.Pending = false
		p.recs.Positions[oldest] = b
	}
	p.recs.Positions[id] = Pos{TrackIndex: track, BookTime: at, Length: dur,
		UpdatedAt: p.clock().UnixMilli(), Pending: true, Finished: finished}
}

// deliveredLocked records a position the server accepted and stamped: its lastUpdate is the
// record's own, comparable by time. The caller holds the lock.
func (p *Player) deliveredLocked(id string, track int, at, dur float64, serverStamp int64) {
	if p.recs.Positions == nil {
		p.recs.Positions = map[string]Pos{}
	}
	p.recs.Positions[id] = Pos{TrackIndex: track, BookTime: at, Length: dur,
		UpdatedAt: serverStamp, Stamped: true}
}

// deliveredPlainLocked records a delivery the server answered without a stamp (the finished
// mark): delivered, but with no comparable time — Continue prefers the server's word for it.
// The caller holds the lock.
func (p *Player) deliveredPlainLocked(id string, track int, at, dur float64) {
	if p.recs.Positions == nil {
		p.recs.Positions = map[string]Pos{}
	}
	p.recs.Positions[id] = Pos{TrackIndex: track, BookTime: at, Length: dur}
}

// saveLocked writes progress.json whole. The caller holds the lock.
func (p *Player) saveLocked() {
	p.savedAt = p.clock()
	if err := p.recs.save(p.Dir); err != nil {
		p.plog("playback: progress.json: %v", err)
	}
}

// client returns the live store client, nil when signed out.
func (p *Player) client() *abs.Client {
	if p.Client == nil {
		return nil
	}
	return p.Client()
}

// Position is one book's recorded position, for Continue and the playing page.
func (p *Player) Position(id string) (Pos, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.recs.Positions[id]
	return b, ok
}

// Current is the queue of ours that plays: the book's id and title, and the place — book time
// as of the last report and the book's length — the playing page shows. ok is false when
// nothing of ours plays (nothing queued, or the session ended with a stop).
func (p *Player) Current() (id, title string, at, length float64, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess == nil {
		return "", "", 0, 0, false
	}
	return p.sess.book.ID, p.sess.book.Title, p.sess.lastAt, p.sess.book.Duration, true
}

// PendingCount is how many books wait to reach the server.
func (p *Player) PendingCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, b := range p.recs.Positions {
		if b.Pending {
			n++
		}
	}
	return n
}

// DropPending clears every pending flag without sending anything: sign-out's unreachable case,
// so the next sign-in never inherits the previous user's unflushed positions. The local
// positions themselves stay.
func (p *Player) DropPending() {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := false
	for id, b := range p.recs.Positions {
		if b.Pending || b.Finished {
			b.Pending, b.Finished = false, false
			p.recs.Positions[id] = b
			changed = true
		}
	}
	if changed {
		p.saveLocked()
	}
}

// FlushPending delivers every pending position in one batch ask, latest per book winning,
// with a finished mark riding on the book that earned one. It runs at start-up and hourly.
// The lock is held through the ask: a report or a press that lands while the batch flies
// would otherwise have the batch answer after it, and the older position would win — so the
// ask serializes, and the newest position is the one the server keeps. Books that still fail
// stay pending.
func (p *Player) FlushPending(ctx context.Context) {
	if p.SyncOn != nil && !p.SyncOn() {
		return // Sync Progress Off: the pending positions wait for the toggle
	}
	c := p.client()
	if c == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var updates []abs.ProgressUpdate
	var ids []string
	for id, b := range p.recs.Positions {
		if !b.Pending {
			continue
		}
		updates = append(updates, abs.ProgressUpdate{LibraryItemID: id,
			Duration: b.Length, CurrentTime: b.BookTime, Progress: frac(b.BookTime, b.Length),
			IsFinished: b.Finished})
		ids = append(ids, id)
	}
	if len(updates) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := c.BatchProgress(cctx, updates); err != nil {
		p.plog("playback: batch flush: %v", err)
		return
	}
	for _, id := range ids {
		// Delivered, but the batch answers no stamps: the record has no comparable time,
		// and the next comparison takes the server's word.
		b := p.recs.Positions[id]
		b.Pending = false
		b.Finished = false
		b.Stamped = false
		b.UpdatedAt = 0
		p.recs.Positions[id] = b
	}
	p.saveLocked()
	p.plog("playback: flushed %d pending positions", len(ids))
}

// Continue picks where a book's queue starts: the server's position against the local record,
// the newest winning. A pending local write is newest by construction — the user listened here
// since the last delivered write — whatever its stamp says; that is the unset-clock rule. The
// reply is the book time for Book.StartAt, and where it came from, for a row's wording.
func (p *Player) Continue(id string) (float64, string) {
	local, ok := p.Position(id)
	var server *abs.ServerProgress
	if c := p.client(); c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		sp, err := c.GetProgress(ctx, id)
		cancel()
		if err == nil {
			server = &sp
		}
	}
	switch {
	case ok && local.Pending:
		return local.BookTime, "local"
	case server == nil && !ok:
		return 0, "none"
	case server == nil:
		return local.BookTime, "local"
	case !ok:
		return server.CurrentTime, "server"
	case !local.Stamped:
		// The local record was delivered without a stamp of the server's own (the batch,
		// the finished mark): its time is not comparable, and the server spoke last.
		return server.CurrentTime, "server"
	case server.LastUpdate > local.UpdatedAt:
		return server.CurrentTime, "server"
	default:
		return local.BookTime, "local"
	}
}

// frac is a book time's share of its length, clamped the way the server clamps it.
func frac(at, dur float64) float64 {
	if dur <= 0 {
		return 0
	}
	f := at / dur
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

// itoa is strconv.Itoa for the relay line.
func itoa(n int) string { return strconv.Itoa(n) }
