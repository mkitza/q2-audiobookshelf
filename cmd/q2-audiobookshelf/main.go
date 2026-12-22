// q2-audiobookshelf is a Q2 Pod card app (contrib/shanlingq2/README): audiobooks from an
// Audiobookshelf server on the Shanling Q2. It runs from the card's .audiobookshelf folder (copied
// to /tmp first, so the card is never kept busy) and draws the Q2's page over Q2SPOT/1.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	stdsync "sync"
	"syscall"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sync"
)

const version = "q2-v0.2.0"

// The store's HTTP timeout. A Q2SPOT reply is due within the firmware's 15 s (q2spot.Timeout), so
// one server ask fits comfortably and a list's whole reply is fetched pages ahead where needed.
const httpTimeout = 8 * time.Second

// settings is .audiobookshelf/config.json. Later changes hold the relay's port and the settings
// rows here; the file a 0.1 install wrote stays readable by what follows.
type settings struct {
	IdleMinutes int `json:"idle_minutes"` // stop by itself after this long unused (0: never)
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

	mu                                           stdsync.Mutex
	set                                          settings
	used                                         time.Time            // the Q2's page or the phone page, last
	lastMenu                                     time.Time            // the root's last fetch, for the QR-page-left gap
	draftServer, draftUser, draftPass, draftNote string               // the Type It Here draft
	lastQuery                                    string               // the search box's last term, its next prefill
	httpNote                                     bool                 // signed in over http: the sections' once banner
	rmArm                                        map[string]time.Time // a Remove row's first presses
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
	// wifi=1 lifecycle is the engine's own restart.
	go func() {
		a.store.Check(context.Background())
		if a.store.SignedIn() && len(a.engine.Set()) > 0 {
			if err := a.engine.Start(); err != nil {
				log.Printf("queue: %v", err)
			}
		}
	}()
	return a, nil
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
// or a download in flight (a paused or drained queue is no work).
func (a *app) working() bool { return a.signin.active() || a.engine.Busy() }

// run writes the status file every second and stops by itself once unused for IdleMinutes with
// nothing that would be broken.
func (a *app) run() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-a.quit:
			a.state.Remove()
			os.Remove(a.opts.browse)
			os.Remove(a.opts.control)
			log.Printf("stopped")
			return
		case <-t.C:
			a.writeState()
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

// writeState is what Q2 Pod reads: hold (standby off while the sign-in page listens or a download
// runs), wifi_hold (Smart Wi-Fi keeps the radio up for the same work; 2.0.0's caps word wifihold),
// the version, and, while the phone page is open, its QR page's fields (addr, pin, note, qr,
// qrsize). The firmware reads the first 1536 bytes, which a 29-module code's 232 hex digits fit
// well inside.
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
