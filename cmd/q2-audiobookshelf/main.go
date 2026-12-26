// q2-audiobookshelf is a Q2 Pod card app (contrib/shanlingq2/README): audiobooks from an
// Audiobookshelf server on the Shanling Q2. It runs from the card's .audiobookshelf folder (copied
// to /tmp first, so the card is never kept busy) and draws the Q2's page over Q2SPOT/1.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	stdsync "sync"
	"syscall"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/playback"
	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/relay"
	"q2-audiobookshelf/internal/sync"
)

const version = "q2-v0.6.0"

// The store's HTTP timeout. A Q2SPOT reply is due within the firmware's 15 s (q2spot.Timeout), so
// one server ask fits comfortably and a list's whole reply is fetched pages ahead where needed.
const httpTimeout = 8 * time.Second

// settings is .audiobookshelf/config.json: the idle rule, the relay's port, and the two
// Settings toggles. The file a 0.1 install wrote stays readable by what follows.
type settings struct {
	IdleMinutes  int  `json:"idle_minutes"`            // stop by itself after this long unused (0: never)
	RelayPort    int  `json:"relay_port,omitempty"`    // the stream relay's port, picked free at the first run
	SyncOff      bool `json:"sync_off,omitempty"`      // Sync Progress Off: no position write-backs
	AutoDownload bool `json:"auto_download,omitempty"` // New Books Auto-Download On (default Off)
}

type options struct {
	dir, card, statusFile, browse, control string
}

type app struct {
	opts   options
	state  *q2.State
	store  *library.Store
	signin *signin
	art    *library.Art
	engine *sync.Engine
	relay  *relay.Relay
	player *playback.Player

	mu                                           stdsync.Mutex
	set                                          settings
	used                                         time.Time                     // the Q2's page or the phone page, last
	lastMenu                                     time.Time                     // the root's last fetch, for the QR-page-left gap
	draftServer, draftUser, draftPass, draftNote string                        // the Type It Here draft
	lastQuery                                    string                        // the search box's last term, its next prefill
	httpNote                                     bool                          // signed in over http: the sections' once banner
	rmArm                                        map[string]time.Time          // a Remove row's first presses
	autoMu                                       stdsync.Mutex                 // one auto-download check at a time
	autoMuted, autoRefused, autoLogged           map[string]bool               // auto-download's per-run memory
	playRecs                                     map[string]library.BookRecord // track facts for books never downloaded
	quit                                         chan struct{}
	once                                         stdsync.Once
}

func main() {
	var o options
	flag.StringVar(&o.dir, "dir", "/mnt/mmc/.audiobookshelf", "the app's folder on the card")
	flag.StringVar(&o.card, "card", "/mnt/mmc", "the card's mount point")
	flag.StringVar(&o.statusFile, "status-file", "/tmp/q2-audiobookshelf.state", "the status file Q2 Pod reads")
	flag.StringVar(&o.browse, "browse-socket", "/tmp/q2-audiobookshelf.browse.sock", "Q2SPOT/1 for the Q2's page")
	flag.StringVar(&o.control, "control-socket", "/tmp/q2-audiobookshelf.sock", "datagrams: q quits")
	flag.Parse()
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(48 << 20)
	// q2.Card stays the Q2's mount point (/mnt/mmc), whatever -card says: its writes check that the
	// card is mounted there, which a folder given for a run on a computer never is.
	a, err := start(o)
	if err != nil {
		log.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() { <-sig; a.shutdown() }()
	a.run()
	os.Exit(0)
}

// loadSettings reads config.json; the defaults stand in for a file that isn't there yet.
func loadSettings(dir string) settings {
	s := settings{IdleMinutes: 15}
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.IdleMinutes < 0 {
		s.IdleMinutes = 0
	}
	return s
}

func start(o options) (*app, error) {
	if err := os.MkdirAll(o.dir, 0o755); err != nil {
		return nil, err
	}
	// The log is the app's own file on the card (the plan's .audiobookshelf/log.txt, as
	// q2-subsonic keeps), not /tmp: the Logger opens and closes it around each write, so the
	// card is busy only for that, and the file is there for the user who looks over USB.
	log.SetFlags(log.LstdFlags | log.LUTC)
	log.SetOutput(&q2.Logger{Path: filepath.Join(o.dir, "log.txt"), Max: 256 << 10})
	// Turned on counts as used: the idle clock starts at the start.
	a := &app{opts: o, state: &q2.State{Path: o.statusFile}, used: time.Now(),
		rmArm: map[string]time.Time{}, quit: make(chan struct{})}
	a.set = loadSettings(o.dir)
	a.signin = &signin{a: a}
	store, err := library.Open(o.dir, agent(), httpTimeout)
	if err != nil {
		return nil, err
	}
	a.store = store
	a.engine = sync.New(store, o.dir, q2.Card)
	a.wirePlayback(o)
	if a.art, err = library.NewArt("/tmp/q2-audiobookshelf.art", 1<<20); err != nil {
		log.Printf("art cache: %v", err)
	}
	go func() {
		if err := q2spot.Serve(o.browse, a.device); err != nil {
			log.Printf("browse socket: %v", err)
		}
	}()
	if _, err := q2.Control(o.control, func(cmd []byte) {
		if len(cmd) > 0 && cmd[0] == 'q' {
			a.shutdown()
		}
	}); err != nil {
		log.Printf("control socket: %v", err)
	}
	a.writeState()
	log.Printf("%s started, idle %d min", version, a.set.IdleMinutes)
	// The stored token is checked in the background while the page already serves (the spec's
	// start-up authorization): a 401 signs out at the next look at the menu. A queue the last
	// run left (a Wi-Fi drop or a USB pull stopped the app) resumes from its partials — the
	// wifi=1 lifecycle is the engine's own restart. A queue the firmware kept playing re-adopts
	// its session (the addon_wake restart, a reboot mid-book), and the positions that waited
	// for the network go to the server in one batch.
	go func() {
		a.store.Check(context.Background())
		a.player.Revive()
		a.player.FlushPending(context.Background())
		if a.store.SignedIn() && len(a.engine.Set()) > 0 {
			if err := a.engine.Start(); err != nil {
				log.Printf("queue: %v", err)
			}
		}
		// Auto-download runs after the resume decision: a book it adds waits for the next
		// Start unless a queue is already running.
		a.autoDownloadCheck()
	}()
	// The hourly flush: a position that parked while the network was down tries again even if
	// the user never opens the app again — this run just sits in the pocket playing a book.
	go func() {
		h := time.NewTicker(time.Hour)
		defer h.Stop()
		for {
			select {
			case <-a.quit:
				return
			case <-h.C:
				a.player.FlushPending(context.Background())
				a.autoDownloadCheck()
			}
		}
	}()
	return a, nil
}

// wirePlayback builds the relay and the player, the two halves of streaming: the relay serves
// the player's not-downloaded tracks from 127.0.0.1 with the token attached server-side, the
// player writes queues and turns the firmware's reports into progress. The relay's port is the
// settings' when it is free, else a freshly picked one — kept, so the queues to come stay
// valid. Everything here degrades: a relay that would not listen leaves downloaded books
// playing and streams failing with the player's own error, never the app.
func (a *app) wirePlayback(o options) {
	a.relay = relay.New(a.set.RelayPort, a.relayLookup, a.relayFetch, a.relayCover)
	err := a.relay.Listen()
	if err != nil && a.set.RelayPort != 0 {
		// The kept port is taken (another app's, a stale socket): pick a free one.
		a.relay = relay.New(0, a.relayLookup, a.relayFetch, a.relayCover)
		err = a.relay.Listen()
	}
	if err != nil {
		log.Printf("relay: %v", err)
		a.relay = nil
	} else {
		if a.relay.Port() != a.set.RelayPort {
			a.set.RelayPort = a.relay.Port()
			saveSettings(o.dir, a.set)
		}
		go func() {
			if err := a.relay.Serve(); err != nil {
				log.Printf("relay: %v", err)
			}
		}()
	}
	side := playback.SideFromBase("/tmp/q2-audiobookshelf")
	a.player = playback.New(side, o.dir)
	a.player.Log = log.Printf
	a.player.Client = func() *abs.Client {
		if a.store.SignedIn() {
			return a.store.Client()
		}
		return nil
	}
	a.player.Record = a.playRecord
	a.player.ByPath = a.engine.RecordByPath
	a.player.SyncOn = a.syncOn
	a.player.RelayURL = func(itemID string, index int) string {
		return playback.RelayAddr(a.relayPort(), itemID, index)
	}
	a.player.CoverURL = func(itemID string) string {
		if port := a.relayPort(); port > 0 {
			return playback.CoverAddr(port, itemID)
		}
		return ""
	}
}

// syncOn is Sync Progress's On/Off: the player's write switch (Off = no PATCH, no batch).
func (a *app) syncOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.set.SyncOff
}

// autoDownloadOn is New Books Auto-Download's On/Off (default Off).
func (a *app) autoDownloadOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.set.AutoDownload
}

// changeSetting applies fn to the settings and writes config.json; it returns the new file's
// contents as stored.
func (a *app) changeSetting(fn func(*settings)) settings {
	a.mu.Lock()
	fn(&a.set)
	s := a.set
	a.mu.Unlock()
	saveSettings(a.opts.dir, s)
	return s
}

// relayPort is the relay's port, 0 when it never listened — a queue written then streams
// nothing (the player's own error), and no line pretends otherwise.
func (a *app) relayPort() int {
	if a.relay == nil {
		return 0
	}
	return a.relay.Port()
}

// relayFetch opens one track's bytes from the server: the live client — a sign-out or a
// sign-in between asks is honored — or the signed-out word when there is none. Sidecar part
// URLs are routed with the Authorization header, Abs media with its ?token= route.
func (a *app) relayFetch(ctx context.Context, rel, rangeHdr string) (*http.Response, error) {
	return a.store.StreamRange(ctx, rel, rangeHdr)
}

// relayCover fetches one book's cover for the player's cover thread: 400 px JPEG (the firmware
// scales it to 320), the same cover the download engine puts on the card.
func (a *app) relayCover(ctx context.Context, itemID string) ([]byte, error) {
	c := a.store.Client()
	if c == nil {
		return nil, abs.ErrAuth
	}
	return c.CoverSize(ctx, itemID, 400)
}

// relayLookup names a queue address's track: the record's content URL for that track index.
// A book never queued before fetches its manifest here — the first relay ask of a stream-only
// book may pay one fetch.
func (a *app) relayLookup(itemID string, index int) (string, bool) {
	rec, ok := a.playRecord(itemID)
	if !ok {
		return "", false
	}
	for _, t := range rec.PlayTracks() {
		if t.Index == index && t.ContentURL != "" {
			return t.ContentURL, true
		}
	}
	return "", false
}

// playRecord is the book's record for playing: books.json when the app knows the book, the
// server's manifest otherwise — a book never downloaded still plays (all its tracks stream),
// and the record it needs lives in a small memory cache, not books.json: it is no download
// plan, only track facts for the queue and the relay.
func (a *app) playRecord(id string) (library.BookRecord, bool) {
	if rec, ok := a.engine.Record(id); ok && len(rec.Tracks) > 0 {
		a.enableMP3IfAvailable(&rec, true)
		return rec, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	it, err := a.store.Book(ctx, id)
	if err != nil {
		a.mu.Lock()
		rec, ok := a.playRecs[id]
		a.mu.Unlock()
		return rec, ok
	}
	return a.playRecordItem(it)
}

// enableMP3IfAvailable switches a single-file M4B/M4A record with no local source file to MP3
// parts when the sidecar is reachable. Existing downloaded M4B files stay where they are; new
// playback and downloads use MP3 parts. persist updates books.json for an engine record; the
// in-memory playRecs cache is always updated so relay lookups see the same tracks.
func (a *app) enableMP3IfAvailable(rec *library.BookRecord, persist bool) {
	if rec == nil || rec.MP3Mode() || !rec.SingleFile() || rec.Duration <= 0 || len(rec.Files) > 0 {
		return
	}
	// The health answer is cached briefly, so a missing sidecar does not delay every page.
	if !a.store.MP3Available(context.Background()) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	parts, err := a.store.SidecarParts(ctx, rec.ID)
	cancel()
	if err != nil || !rec.EnableMP3WithPlan(parts) {
		return
	}
	if persist {
		if err := library.MutateBooks(a.opts.dir, func(books library.Books) {
			if r := books[rec.ID]; r != nil && !r.MP3Mode() {
				r.MP3, r.Parts = true, rec.Parts
			}
		}); err != nil {
			log.Printf("books.json: %v", err)
		}
	}
	a.mu.Lock()
	if a.playRecs != nil {
		if old, ok := a.playRecs[rec.ID]; ok && !old.MP3Mode() {
			old.MP3, old.Parts = true, rec.Parts
			a.playRecs[rec.ID] = old
		}
	}
	a.mu.Unlock()
}

// playRecordItem is playRecord from an item already in hand — a page's fetch serves both the
// page and the play.
func (a *app) playRecordItem(it abs.Item) (library.BookRecord, bool) {
	if rec, ok := a.engine.Record(it.ID); ok && len(rec.Tracks) > 0 {
		a.enableMP3IfAvailable(&rec, true)
		return rec, true
	}
	a.mu.Lock()
	rec, ok := a.playRecs[it.ID]
	a.mu.Unlock()
	if ok {
		a.enableMP3IfAvailable(&rec, false)
		return rec, true
	}
	r := library.RecordFromItem(it)
	a.mu.Lock()
	if a.playRecs == nil {
		a.playRecs = map[string]library.BookRecord{}
	}
	a.playRecs[r.ID] = r
	a.mu.Unlock()
	a.enableMP3IfAvailable(&r, false)
	return r, true
}

// saveSettings writes config.json whole (temp + rename), the card's own write rule.
func saveSettings(dir string, s settings) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "config.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, "config.json"))
	}
}

func (a *app) shutdown() {
	a.once.Do(func() {
		if a.engine != nil {
			a.engine.Stop() // the partial stands; the next start resumes from it
		}
		close(a.quit)
	})
}

// agent is the HTTP User-Agent every server request carries.
func agent() string { return "q2-audiobookshelf/" + strings.TrimPrefix(version, "q2-v") }

// touch notes a use: the Q2's page, the phone page. Any socket activity resets the idle clock.
func (a *app) touch() {
	a.mu.Lock()
	a.used = time.Now()
	a.mu.Unlock()
}

// idleExit is the idle decision, apart for the loop that applies it: used longer ago than the
// setting allows, with nothing that standby would break still running.
func idleExit(used, now time.Time, idleMinutes int, working bool) bool {
	if idleMinutes <= 0 || working {
		return false
	}
	return now.Sub(used) > time.Duration(idleMinutes)*time.Minute
}

// working is whether something runs that standby would break: the phone sign-in page listening,
// a download in flight (a paused or drained queue is no work), or a relay stream the player is
// reading — standby would cut the very book the user is listening to.
func (a *app) working() bool {
	return a.signin.active() || a.engine.Busy() || (a.relay != nil && a.relay.Active() > 0)
}

// run writes the status file every second, polls the firmware's now-playing reports, and stops
// by itself once unused for IdleMinutes with nothing that would be broken.
func (a *app) run() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	// The player's report is polled faster than the status file: a resume's seek request must
	// go out as soon as the queue's own report says it plays, not a second or more later.
	fast := time.NewTicker(250 * time.Millisecond)
	defer fast.Stop()
	for {
		select {
		case <-a.quit:
			a.state.Remove()
			os.Remove(a.opts.browse)
			os.Remove(a.opts.control)
			log.Printf("stopped")
			return
		case <-fast.C:
			a.player.Poll()
		case <-t.C:
			a.writeState()
			a.player.Poll()
			a.mu.Lock()
			used := a.used
			a.mu.Unlock()
			if idleExit(used, time.Now(), a.set.IdleMinutes, a.working()) {
				log.Printf("idle: stopping")
				a.shutdown()
			}
		}
	}
}

// writeState is what Q2 Pod reads: hold (standby off while the sign-in page listens, a download
// runs, or a relay stream the player is reading), wifi_hold (Smart Wi-Fi keeps the radio up for
// the same work; 2.0.0's caps word wifihold), the version, and, while the phone page is open,
// its QR page's fields (addr, pin, note, qr, qrsize). The firmware reads the first 1536 bytes,
// which a 29-module code's 232 hex digits fit well inside.
func (a *app) writeState() {
	kv := map[string]string{"hold": "0", "version": version}
	if a.working() {
		kv["hold"] = "1"
		// A wifi=1 app follows the link but does not hold it: without this ask Smart Wi-Fi turns
		// the radio off about five minutes after its last use — mid-download with nothing playing.
		// The ask only keeps a link that is up; it never turns one on. Firmware without the caps
		// word ignores the key's absence (1.9.x never wrote a caps file at all).
		if q2.HasCap("wifihold") {
			kv["wifi_hold"] = "1"
		}
	}
	for k, v := range a.signin.keys() {
		kv[k] = v
	}
	a.state.Write(kv)
}

// hostOnly is a URL as the log may name it: the host alone. Audiobookshelf media URLs carry the
// token as ?token=, and a token (150–400 bytes) must never reach a file the user can hand around.
func hostOnly(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(url)"
	}
	return u.Host
}
