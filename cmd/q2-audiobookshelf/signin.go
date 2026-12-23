package main

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/qr"
)

//go:embed signin.html
var signinHTML []byte

//go:embed manage.html
var manageHTML []byte

const (
	signinCookie   = "q2abs"
	signinTimeout  = 10 * time.Minute
	pinTries       = 10
	pinLock        = time.Minute
	signinTimedOut = "Sign-in timed out"
	signinConns    = 16 // open connections the sign-in page takes at once
	signinPort     = 8080
)

// listenTCP listens on port, or on the next nine when one is taken.
func listenTCP(port int) (net.Listener, int) {
	for p := port; p < port+10; p++ {
		if l, err := net.Listen("tcp4", fmt.Sprintf(":%d", p)); err == nil {
			return l, l.Addr().(*net.TCPAddr).Port
		}
	}
	return nil, 0
}

// signin is the phone page for entering the Audiobookshelf sign-in. It listens only between start
// and stop — a success, the timeout, or the Q2 leaving the QR page (the signed-out menu's refresh
// coming back after a gap) — behind a one-time key (in the QR code) or the PIN shown on the Q2,
// kept in an HttpOnly SameSite=Strict cookie. POSTs need X-Q2: 1. The app itself performs the
// login (the store's), so the server URL handling, TLS rules and error words are the app's,
// whoever types them. The same page machinery, in manage mode, is Settings' Manage from Your
// Phone: signed in, it shows the account, the library picker, the sync queue and the toggles.
// Structured after q2-subsonic's sign-in page (github.com/andsuor/q2-subsonic).
type signin struct {
	a *app

	tick      time.Duration // how often the deadline is checked; a test shortens it
	ip        func() string // the Q2's LAN address; nil is q2.LocalIP, a test pins it
	storeCall func(server, token, user, password string) error
	// storeCall is the sign-in itself, for tests; nil is the store's, the token winning when set.

	mu       sync.Mutex
	ln       net.Listener
	srv      *http.Server
	done     chan struct{}
	key, pin string
	deadline time.Time
	fails    int
	lockout  time.Time
	ok       bool
	msg      string
	manage   bool              // the signed-in management page (Settings' Manage from Your Phone)
	shown    map[string]string // the QR page's keys as start wrote them
}

func (s *signin) active() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.ln != nil }

// result is how the last sign-in attempt ended: the words for the Q2's sign-in row's subtitle.
func (s *signin) result() string { s.mu.Lock(); defer s.mu.Unlock(); return s.msg }

// keys are this page's state-file keys, merged into the app's write. The map is copied: the
// status loop iterates it while a failed sign-in writes the note — sharing the live map would
// be a concurrent map read and write, which ends the process.
func (s *signin) keys() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.shown))
	for k, v := range s.shown {
		out[k] = v
	}
	return out
}

// start opens the sign-in page and writes the QR code and PIN to the state file. It does nothing
// while already open; the key and PIN are new each time, so a scan of an earlier page's code signs
// in to nothing.
func (s *signin) start(port int) { s.startMode(port, false) }

// startManage opens the signed-in management page: the same key + PIN protection and lifetime,
// showing the account, the library picker, the sync queue and the two toggles.
func (s *signin) startManage(port int) { s.startMode(port, true) }

func (s *signin) startMode(port int, manage bool) {
	s.mu.Lock()
	if s.ln != nil {
		s.mu.Unlock()
		return
	}
	ln, p := listenTCP(port)
	if ln == nil {
		s.ok, s.msg = false, "Couldn't open the sign-in page"
		s.mu.Unlock()
		s.a.writeState()
		return
	}
	s.ln, s.done, s.manage = ln, make(chan struct{}), manage
	s.key, s.pin = q2.Key(16), q2.PIN(6)
	s.deadline = time.Now().Add(signinTimeout)
	s.fails, s.lockout, s.ok, s.msg = 0, time.Time{}, false, ""
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("POST /api/pin", s.pinAuth)
	if manage {
		mux.HandleFunc("GET /api/state", s.manageState)
		mux.HandleFunc("POST /api/signout", s.manageSignOut)
		mux.HandleFunc("POST /api/library", s.manageLibrary)
		mux.HandleFunc("POST /api/setting", s.manageSetting)
	} else {
		mux.HandleFunc("POST /api/signin", s.signin)
	}
	// Any LAN host can reach the page: bound the request sizes, the times and the open
	// connections, so none can pin the Q2's memory or file descriptors.
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10}
	s.srv = srv
	go func() {
		if err := srv.Serve(capListener{ln, make(chan struct{}, signinConns)}); err != nil && err != http.ErrServerClosed {
			log.Printf("sign-in page: %v", err)
			s.mu.Lock()
			s.ln, s.srv = nil, nil
			s.ok, s.msg = false, "The sign-in page stopped"
			s.mu.Unlock()
			s.a.writeState()
		}
	}()
	go s.watch(s.done)

	note := "Scan with your phone"
	if manage {
		note = "Scan to manage"
	}
	kv := map[string]string{"pin": s.pin, "note": note}
	addr := s.ip
	if addr == nil {
		addr = q2.LocalIP
	}
	if ip := addr(); ip == "" {
		kv["addr"], kv["qr"], kv["qrsize"], kv["note"] = "", "", "0", "Connect the Q2 to Wi-Fi"
	} else {
		kv["addr"] = fmt.Sprintf("%s:%d", ip, p)
		if c, err := qr.Encode([]byte(fmt.Sprintf("http://%s:%d/?k=%s", ip, p, s.key))); err == nil {
			kv["qr"], kv["qrsize"] = c.Hex(), fmt.Sprint(c.Size)
		}
	}
	s.shown = kv
	s.mu.Unlock()
	s.a.writeState()
}

// watch ends the sign-in when its ten minutes are up.
func (s *signin) watch(done chan struct{}) {
	d := s.tick
	if d == 0 {
		d = time.Second
	}
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			s.mu.Lock()
			late := !time.Now().Before(s.deadline)
			s.mu.Unlock()
			if late {
				s.mu.Lock()
				if s.ln != nil {
					s.ok, s.msg = false, signinTimedOut
				}
				s.mu.Unlock()
				s.stop()
				return
			}
		}
	}
}

// stop closes the page and settles the keys it wrote. After a success or the timeout the Q2 may
// still show the QR page, which draws its note beside the code (addon.c's qr_refresh re-reads the
// file): keep the code and address, drop the PIN, and say what happened. Left any other way — the
// user backed out of the QR page — the keys go entirely.
func (s *signin) stop() {
	if srv := s.detach(); srv != nil {
		shutdownPage(srv)
	}
}

// stopAsync detaches the page synchronously — no listener is active and the keys are gone the
// moment it returns — and closes the socket in the background: for a caller inside the page's
// own handler (the manage page's Sign Out), where a synchronous Shutdown would wait for the
// reply that has not been sent yet.
func (s *signin) stopAsync() {
	if srv := s.detach(); srv != nil {
		go shutdownPage(srv)
	}
}

// detach clears the page's bookkeeping and returns the server to close, or nil when nothing was
// listening. The page's keys leave the state file before it returns.
func (s *signin) detach() *http.Server {
	s.mu.Lock()
	if s.ln == nil {
		s.mu.Unlock()
		return nil
	}
	srv := s.srv
	manage := s.manage
	s.ln, s.srv = nil, nil
	close(s.done)
	var kv map[string]string
	if !manage && (s.ok || s.msg == signinTimedOut) {
		kv = map[string]string{"addr": s.shown["addr"], "qr": s.shown["qr"], "qrsize": s.shown["qrsize"],
			"note": s.msg + " · Press Return"}
	}
	s.shown = kv
	s.mu.Unlock()
	s.a.writeState()
	return srv
}

func shutdownPage(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if srv.Shutdown(ctx) != nil {
		srv.Close()
	}
}

// guess checks got against secret, counting a miss towards the lockout (ten wrong ones in a row
// lock every guess for a minute).
func (s *signin) guess(secret, got string) (ok, locked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Before(s.lockout) {
		return false, true
	}
	if got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1 {
		s.fails = 0
		return true, false
	}
	if s.fails++; s.fails >= pinTries {
		s.fails, s.lockout = 0, now.Add(pinLock)
	}
	return false, false
}

func (s *signin) authed(r *http.Request) bool {
	c, err := r.Cookie(signinCookie)
	s.mu.Lock()
	defer s.mu.Unlock()
	return err == nil && s.key != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.key)) == 1
}

func (s *signin) setCookie(w http.ResponseWriter) {
	s.mu.Lock()
	v := s.key
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: signinCookie, Value: v, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
}

func replyJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, code int, msg string) {
	replyJSON(w, code, map[string]string{"error": msg})
}

// index serves the page. A visit through the QR code's ?k= link checks the key (counting misses
// towards the lockout) and is authed from then on by the cookie; a visit without it asks for the
// PIN first, the same page with the sign-in forms hidden.
func (s *signin) index(w http.ResponseWriter, r *http.Request) {
	code := http.StatusOK
	if k := r.URL.Query().Get("k"); k != "" {
		s.mu.Lock()
		key := s.key
		s.mu.Unlock()
		if ok, locked := s.guess(key, k); ok {
			s.a.touch()
			s.setCookie(w)
			http.Redirect(w, r, "/", http.StatusFound)
			return
		} else if locked {
			code = http.StatusTooManyRequests
		}
	}
	s.mu.Lock()
	page, manage := signinHTML, s.manage
	s.mu.Unlock()
	if manage {
		page = manageHTML
	}
	if !s.authed(r) {
		page = []byte(strings.Replace(string(page), `data-auth="1"`, `data-auth="0"`, 1))
		if code == http.StatusOK {
			code = http.StatusUnauthorized
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(code)
	w.Write(page)
}

// pinAuth takes the PIN shown on the Q2's QR page.
func (s *signin) pinAuth(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Q2") != "1" {
		refuse(w, http.StatusForbidden, "bad request")
		return
	}
	var body struct{ PIN string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body)
	s.mu.Lock()
	pin := s.pin
	s.mu.Unlock()
	ok, locked := s.guess(pin, strings.ReplaceAll(strings.TrimSpace(body.PIN), " ", ""))
	switch {
	case locked:
		refuse(w, http.StatusTooManyRequests, "Too many tries. Wait a minute.")
	case !ok:
		refuse(w, http.StatusForbidden, "That is not the PIN on the Q2's screen.")
	default:
		s.a.touch()
		s.setCookie(w)
		replyJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// signin takes the sign-in itself: an API token (the safer default) or a username and password.
// The app performs the login server-side; the token never crosses the page again.
func (s *signin) signin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Q2") != "1" {
		refuse(w, http.StatusForbidden, "bad request")
		return
	}
	if !s.authed(r) {
		refuse(w, http.StatusUnauthorized, "Sign-in was restarted on the Q2. Open Sign In from Your Phone again and scan the new code.")
		return
	}
	var body struct{ Server, Token, User, Password string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body) != nil {
		refuse(w, http.StatusBadRequest, "bad body")
		return
	}
	host := "the server" // never the raw address, which may hold user:password@
	if u, err := url.Parse(body.Server); err == nil && u.Host != "" {
		host = u.Host
	}
	call := s.storeCall
	if call == nil {
		call = func(server, token, user, password string) error {
			ctx, cancel := context.WithTimeout(context.Background(), s.a.store.Timeout*3)
			defer cancel()
			if token != "" {
				return s.a.store.SignInWithToken(ctx, server, token)
			}
			return s.a.store.SignIn(ctx, server, user, password)
		}
	}
	err := call(body.Server, body.Token, body.User, body.Password)
	if err != nil {
		msg := signinError(err, body.Token != "")
		s.mu.Lock()
		if s.ln != nil && s.shown != nil { // the QR page says it too, keeping the code and PIN for another try
			s.shown["note"] = msg
			s.mu.Unlock()
			s.a.writeState()
		} else {
			s.mu.Unlock()
		}
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "message": msg})
		return
	}
	msg := "Signed in to " + host
	s.mu.Lock()
	s.ok, s.msg = true, msg
	s.mu.Unlock()
	s.a.notePlainHTTP() // the sections root says once when the server was http
	go s.stop()
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// capListener closes connections past its channel's size at once.
type capListener struct {
	net.Listener
	sem chan struct{}
}

func (l capListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.sem <- struct{}{}:
			return &capConn{Conn: c, sem: l.sem}, nil
		default:
			c.Close()
		}
	}
}

type capConn struct {
	net.Conn
	sem  chan struct{}
	once sync.Once
}

func (c *capConn) Close() error {
	c.once.Do(func() { <-c.sem })
	return c.Conn.Close()
}
