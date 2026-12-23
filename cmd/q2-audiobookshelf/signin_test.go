package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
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

// fakeABS is a stand-in Audiobookshelf server: mode "ok" signs in, "401" refuses everything with
// 401, "limited" answers 429 first and then ok, "down" answers 500.
type fakeABS struct {
	srv    *httptest.Server
	mode   string
	logins int
}

func newFakeABS(t *testing.T) *fakeABS {
	t.Helper()
	f := &fakeABS{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == "POST":
			f.logins++
			var body struct{ Username, Password string }
			json.NewDecoder(r.Body).Decode(&body)
			switch f.mode {
			case "401":
				w.WriteHeader(http.StatusUnauthorized)
			case "down":
				w.WriteHeader(500)
			case "limited":
				if f.logins == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-1"}}`))
			default:
				if body.Username == "" || body.Password != "pw" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-1"}}`))
			}
		case r.URL.Path == "/api/authorize":
			if f.mode == "401" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if f.mode == "down" {
				w.WriteHeader(500)
				return
			}
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me"}}`))
		case r.URL.Path == "/api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"lib_b","name":"Audiobooks","mediaType":"book"}]}`)
		default:
			fmt.Fprint(w, `{"results":[]}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// testApp builds the app by hand: real store and sign-in, no run loop, a temp card, the state
// file in a temp path, the sign-in page on any free port. The firmware's caps file is faked with
// the words a current Q2 Pod writes, so the pages are the modern firmware's (field rows, sort
// row, windowed lists); a test of the older-firmware paths moves CapsFile itself.
func testApp(t *testing.T, dir string) *app {
	t.Helper()
	socks, err := os.MkdirTemp("/tmp", "q2abs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socks) })
	caps := filepath.Join(socks, "caps")
	if err := os.WriteFile(caps, []byte(
		"sections art window sort field fieldtext pages"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldCaps := q2.CapsFile
	q2.CapsFile = caps
	t.Cleanup(func() { q2.CapsFile = oldCaps })
	a := &app{opts: options{dir: dir, card: dir, statusFile: filepath.Join(socks, "state")},
		state: &q2.State{Path: filepath.Join(socks, "state")}, used: time.Now(),
		rmArm: map[string]time.Time{}, quit: make(chan struct{})}
	a.signin = &signin{a: a, tick: 10 * time.Millisecond,
		ip: func() string { return "192.168.7.9" }}
	if a.store, err = library.Open(dir, agent(), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	a.engine = sync.New(a.store, dir, dir)
	if a.art, err = library.NewArt(filepath.Join(socks, "art"), 1<<20); err != nil {
		t.Fatal(err)
	}
	a.wirePlayback(a.opts)
	t.Cleanup(func() {
		if a.relay != nil {
			a.relay.Close()
		}
	})
	return a
}

// stateKeys reads the status file as the firmware would.
func stateKeys(t *testing.T, a *app) map[string]string {
	t.Helper()
	b, err := os.ReadFile(a.opts.statusFile)
	if err != nil {
		t.Fatal(err)
	}
	kv := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			kv[k] = v
		}
	}
	return kv
}

// waitFor runs fn until it is true or the deadline passes (stops happen on other goroutines).
func waitFor(t *testing.T, fn func() bool, msg string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func post(t *testing.T, url, cookie string, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Q2", "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	// no redirect following: the key visit's 302 and its Set-Cookie are the interesting part
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// TestPhonePageOpenAndServe is task 2.1's heart: the press starts the page and writes the QR
// page's keys (hold=1, addr, pin, qr, qrsize), the row turns remote, and the page answers.
func TestPhonePageOpenAndServe(t *testing.T) {
	a := testApp(t, t.TempDir())
	fake := newFakeABS(t)

	// signed out: the row is the action
	m := a.device(q2spot.Request{ID: "1", Op: "menu"})
	if m.Rows[0].Kind != "action" || m.Rows[0].URI != "signin" {
		t.Fatalf("row 0: %+v", m.Rows[0])
	}
	if m.Message != "refresh" {
		t.Fatalf("signed-out menu must stay live, message %q", m.Message)
	}

	// the press: the page opens, the state file carries the QR page's fields
	r := a.device(q2spot.Request{ID: "2", Op: "signin"})
	if r.Message == "" {
		t.Fatal("no toast")
	}
	if !a.signin.active() {
		t.Fatal("the sign-in page is not listening")
	}
	kv := stateKeys(t, a)
	if kv["hold"] != "1" {
		t.Errorf("hold %q", kv["hold"])
	}
	if kv["pin"] == "" || len(kv["pin"]) != 6 {
		t.Errorf("pin %q", kv["pin"])
	}
	if !strings.HasPrefix(kv["addr"], "192.168.7.9:") {
		t.Errorf("addr %q", kv["addr"])
	}
	if kv["qr"] == "" || kv["qrsize"] == "" {
		t.Errorf("qr %q size %q", kv["qr"], kv["qrsize"])
	}
	if !strings.Contains(kv["note"], "Scan") {
		t.Errorf("note %q", kv["note"])
	}

	// the row is the QR page's now
	m = a.device(q2spot.Request{ID: "3", Op: "menu"})
	if m.Rows[0].Kind != "remote" {
		t.Fatalf("row 0 after press: %+v", m.Rows[0])
	}

	// a visit through the QR code's link is authed by the key; the page answers HTML
	resp, body := get(t, "http://"+pageAddr(t, a)+"/?k="+a.signin.key)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("key visit: %d %s", resp.StatusCode, body)
	}
	var cookie string
	for _, c := range resp.Cookies() {
		if c.Name == signinCookie {
			cookie = c.Name + "=" + c.Value
		}
	}
	if cookie == "" {
		t.Fatal("no cookie from the key visit")
	}
	_, page := get(t, "http://"+pageAddr(t, a)+"/")
	if !strings.Contains(page, "data-auth=\"1\"") {
		t.Fatal("the authed page is not served")
	}
	if !strings.Contains(page, "API token") {
		t.Fatal("the token field is missing (the spec offers it first)")
	}

	// an unauthed visit asks for the PIN: the forms hidden, the PIN form shown
	resp, page = get(t, "http://"+pageAddr(t, a)+"/")
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(page, `data-auth="0"`) {
		t.Fatalf("unauthed visit: %d", resp.StatusCode)
	}

	// the sign-in itself: the app relays to the server
	code, body := post(t, "http://"+pageAddr(t, a)+"/api/signin", cookie,
		fmt.Sprintf(`{"Server":%q,"User":"me","Password":"pw"}`, fake.srv.URL))
	if code != 200 {
		t.Fatalf("signin POST: %d %s", code, body)
	}
	var out struct {
		OK      bool
		Message string
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("body %s", body)
	}
	if !out.OK || !strings.Contains(out.Message, "Signed in to") {
		t.Fatalf("result %+v", out)
	}
	waitFor(t, func() bool { return !a.signin.active() }, "the page stayed open after success")
	if !a.store.SignedIn() {
		t.Fatal("the store did not sign in")
	}
	creds, err := library.LoadCredentials(a.opts.dir)
	if err != nil || creds.Token != "jwt-1" || creds.LibraryID != "lib_b" {
		t.Fatalf("credentials %+v %v", creds, err)
	}
	// the QR page's last words keep the code but drop the PIN
	waitFor(t, func() bool {
		kv = stateKeys(t, a)
		return kv["pin"] == "" && kv["note"] != ""
	}, "the state file kept the PIN after the sign-in")
	if !strings.Contains(kv["note"], "Press Return") {
		t.Errorf("note %q", kv["note"])
	}
	// the signed-in root: the wheel-selected menu, with the http banner (the fake server is http)
	m = a.device(q2spot.Request{ID: "4", Op: "menu"})
	if m.Message != "" || len(m.Rows) != 8 || m.Rows[3].Title != "Authors" ||
		m.Rows[7].Title != "Signed in over unencrypted http" {
		t.Fatalf("signed-in root: %+v", m)
	}
	// the banner is the once: the next ask, a section opening, has it gone
	m = a.device(q2spot.Request{ID: "5", Op: "menu", Args: []string{"library"}})
	m = a.device(q2spot.Request{ID: "6", Op: "menu"})
	if len(m.Rows) != 7 {
		t.Fatalf("the banner stayed: %+v", m)
	}
}

// pageAddr is how the test reaches the sign-in page: the loopback, at the port the state file
// names (the file's addr carries the Q2's Wi-Fi address, which a test's fake one is not).
func pageAddr(t *testing.T, a *app) string {
	t.Helper()
	kv := stateKeys(t, a)
	_, port, ok := strings.Cut(kv["addr"], ":")
	if !ok {
		t.Fatal("no addr in the state file")
	}
	return "127.0.0.1:" + port
}

// TestPINAuth is the typed-address path: a wrong PIN is refused, the right one sets the cookie.
func TestPINAuth(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.device(q2spot.Request{ID: "1", Op: "signin"})
	code, body := post(t, "http://"+pageAddr(t, a)+"/api/pin", "", `{"PIN":"000000"}`)
	if code != http.StatusForbidden {
		t.Fatalf("wrong PIN: %d %s", code, body)
	}
	code, body = post(t, "http://"+pageAddr(t, a)+"/api/pin", "", fmt.Sprintf(`{"PIN":%q}`, a.signin.pin))
	if code != 200 {
		t.Fatalf("right PIN: %d %s", code, body)
	}
	var out struct{ OK bool }
	json.Unmarshal([]byte(body), &out)
	if !out.OK {
		t.Fatalf("body %s", body)
	}
	// a spaced PIN, as the Q2 shows it ("548 001"), is the same PIN
	a2 := testApp(t, t.TempDir())
	a2.device(q2spot.Request{ID: "1", Op: "signin"})
	spaced := strings.Join(strings.Split(a2.signin.pin, ""), " ")
	if code, _ := post(t, "http://"+pageAddr(t, a2)+"/api/pin", "",
		fmt.Sprintf(`{"PIN":%q}`, spaced)); code != 200 {
		t.Fatalf("spaced PIN: %d", code)
	}
}

// TestQRPageLeftStopsPage is the "served only while the QR page is open" half (task 2.1): the
// first menu request after a gap longer than qrLeftAfter stops the page and closes the port.
func TestQRPageLeftStopsPage(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.device(q2spot.Request{ID: "1", Op: "signin"})
	addr := pageAddr(t, a)
	if !a.signin.active() {
		t.Fatal("not listening")
	}
	// the QR page was open: the menu's refresh paused, so the gap since the last one is long
	a.mu.Lock()
	a.lastMenu = time.Now().Add(-qrLeftAfter - time.Second)
	a.mu.Unlock()
	a.device(q2spot.Request{ID: "2", Op: "menu"})
	waitFor(t, func() bool { return !a.signin.active() }, "the page stayed open after the QR page was left")
	kv := stateKeys(t, a)
	if kv["pin"] != "" || kv["qr"] != "" {
		t.Fatalf("the QR page's keys stayed: %v", kv)
	}
	if kv["hold"] == "1" {
		t.Fatal("hold stayed 1")
	}
	// the port answers nothing
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		c.Close()
		t.Fatal("the port still accepts")
	}
}

// TestSigninTimesOut is the ten-minute rule.
func TestSigninTimesOut(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.device(q2spot.Request{ID: "1", Op: "signin"})
	a.signin.mu.Lock()
	a.signin.deadline = time.Now().Add(-time.Second) // the ten minutes are gone
	a.signin.mu.Unlock()
	waitFor(t, func() bool { return !a.signin.active() }, "the page outlived its deadline")
	waitFor(t, func() bool {
		kv := stateKeys(t, a)
		return strings.Contains(kv["note"], signinTimedOut)
	}, "the timeout said nothing on the QR page")
}

// TestTypeItHere is the on-device path (task 2.3): three field presses and Sign In, no phone page.
func TestTypeItHere(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	fake := newFakeABS(t)

	a.device(q2spot.Request{ID: "1", Op: "fldserver", Args: []string{fake.srv.URL}})
	a.device(q2spot.Request{ID: "2", Op: "flduser", Args: []string{"me"}})
	a.device(q2spot.Request{ID: "3", Op: "fldpass", Args: []string{"pw"}})
	// the fields prefill what was typed (the firmware shows it when the box reopens)
	if m := a.device(q2spot.Request{ID: "4", Op: "menu"}); !strings.Contains(m.Rows[1].Position, fake.srv.URL) {
		t.Fatalf("server prefill: %+v", m.Rows[1])
	}

	// incomplete: the words say what is missing, nothing is sent (the reply is the row's toast;
	// the level is asked again at once, and the re-asked page carries the words as a subtitle)
	a2 := testApp(t, t.TempDir())
	a2.device(q2spot.Request{ID: "1", Op: "fldserver", Args: []string{fake.srv.URL}})
	a2.device(q2spot.Request{ID: "2", Op: "flduser", Args: []string{"me"}})
	r := a2.device(q2spot.Request{ID: "3", Op: "signinhere"})
	if !strings.Contains(r.Message, "Type the") {
		t.Fatalf("incomplete press: %+v", r)
	}
	if fake.logins != 0 {
		t.Fatal("an incomplete press reached the server")
	}

	// complete: the sign-in happens, the reply is the toast and the re-ask draws the sections
	r = a.device(q2spot.Request{ID: "4", Op: "signinhere"})
	if !strings.Contains(r.Message, "Signed in") {
		t.Fatalf("successful sign-in reply: %+v", r)
	}
	if !a.store.SignedIn() {
		t.Fatal("not signed in")
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials")); err != nil {
		t.Fatalf("credentials: %v", err)
	}
	// the draft's password is gone, the rest stays
	a.mu.Lock()
	pass := a.draftPass
	a.mu.Unlock()
	if pass != "" {
		t.Fatal("the draft kept the password after success")
	}
}

// TestWrongPasswordKeepsDraft is the spec's retry-without-losing-what-was-typed.
func TestWrongPasswordKeepsDraft(t *testing.T) {
	a := testApp(t, t.TempDir())
	fake := newFakeABS(t)
	a.device(q2spot.Request{ID: "1", Op: "fldserver", Args: []string{fake.srv.URL}})
	a.device(q2spot.Request{ID: "2", Op: "flduser", Args: []string{"me"}})
	a.device(q2spot.Request{ID: "3", Op: "fldpass", Args: []string{"wrong"}})
	r := a.device(q2spot.Request{ID: "4", Op: "signinhere"})
	if !strings.Contains(r.Message, "refused") {
		t.Fatalf("the error words are missing: %+v", r)
	}
	// the re-asked page keeps the words on the Sign In row
	found := false
	for _, row := range a.device(q2spot.Request{ID: "5", Op: "menu"}).Rows {
		if row.Kind == "action" && row.URI == "signinhere" &&
			strings.Contains(row.Subtitle, "refused") {
			found = true
		}
	}
	if !found {
		t.Fatal("the re-asked page lost the words")
	}
	a.mu.Lock()
	server, user, pass := a.draftServer, a.draftUser, a.draftPass
	a.mu.Unlock()
	if server != fake.srv.URL || user != "me" || pass != "wrong" {
		t.Fatalf("the draft was lost: %q %q", server, user)
	}
	if a.store.SignedIn() {
		t.Fatal("signed in after a refusal")
	}
}

// TestTokenViaPhone is the token path (task 2.2's other half): the token never touches a field row.
func TestTokenViaPhone(t *testing.T) {
	a := testApp(t, t.TempDir())
	fake := newFakeABS(t)
	a.device(q2spot.Request{ID: "1", Op: "signin"})
	resp, _ := get(t, "http://"+pageAddr(t, a)+"/?k="+a.signin.key)
	var cookie string
	for _, c := range resp.Cookies() {
		if c.Name == signinCookie {
			cookie = c.Name + "=" + c.Value
		}
	}
	code, body := post(t, "http://"+pageAddr(t, a)+"/api/signin", cookie,
		fmt.Sprintf(`{"Server":%q,"Token":"a-fine-token"}`, fake.srv.URL))
	if code != 200 {
		t.Fatalf("token signin: %d %s", code, body)
	}
	var out struct{ OK bool }
	json.Unmarshal([]byte(body), &out)
	if !out.OK {
		t.Fatalf("body %s", body)
	}
	creds, err := library.LoadCredentials(a.opts.dir)
	if err != nil || creds.Token != "a-fine-token" {
		t.Fatalf("credentials %+v %v", creds, err)
	}
}

// TestAuthorizeAtStart is task 2.5: a dead token returns to the sign-in page with its words; an
// unreachable server leaves the app up and says so.
func TestAuthorizeAtStart(t *testing.T) {
	fake := newFakeABS(t)
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: fake.srv.URL,
		Token: "dead", LibraryID: "lib_b", LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	fake.mode = "401"
	a := testApp(t, dir)
	a.store.Check(context.Background())
	if !strings.Contains(a.device(q2spot.Request{ID: "1", Op: "menu"}).Rows[0].Subtitle, "Signed out: log in again") {
		t.Fatal("the signed-out words are missing")
	}
	// the dead sign-in's address prefills the retry
	r := a.device(q2spot.Request{ID: "2", Op: "menu"})
	if !strings.Contains(r.Rows[1].Position, fake.srv.URL) {
		t.Fatalf("server prefill: %+v", r.Rows[1])
	}
	// the credentials file stayed, so nothing of the library choice is lost
	if _, err := library.LoadCredentials(dir); err != nil {
		t.Fatalf("credentials were discarded: %v", err)
	}

	// unreachable: the sections still come, the state says why
	fake.srv.Close()
	a2 := testApp(t, t.TempDir())
	if err := library.SaveCredentials(a2.opts.dir, library.Credentials{Server: fake.srv.URL,
		Token: "t", LibraryID: "lib_b"}); err != nil {
		t.Fatal(err)
	}
	// point the store's client at the closed server by re-opening it from the file
	a2.store, _ = library.Open(a2.opts.dir, agent(), time.Second)
	a2.store.Check(context.Background())
	state, reason := a2.store.State()
	if state != library.StateUnreach || reason == "" {
		t.Fatalf("state %q reason %q", state, reason)
	}
}

// TestPlainWarningRow is the plain-http warning where the address is typed: a scheme-less or
// http:// server warns on the sign-in page, https says nothing.
func TestPlainWarningRow(t *testing.T) {
	a := testApp(t, t.TempDir())
	if warns(a.device(q2spot.Request{ID: "1", Op: "menu"})) {
		t.Fatal("a warning with nothing typed")
	}
	a.device(q2spot.Request{ID: "2", Op: "fldserver", Args: []string{"10.0.0.5:13378"}})
	if !warns(a.device(q2spot.Request{ID: "3", Op: "menu"})) {
		t.Fatal("no warning for a scheme-less address")
	}
	a.device(q2spot.Request{ID: "4", Op: "fldserver", Args: []string{"https://abs.example.com"}})
	if warns(a.device(q2spot.Request{ID: "5", Op: "menu"})) {
		t.Fatal("a warning for https")
	}
}

// warns is whether the sign-in page carries the plain-http row.
func warns(r q2spot.Reply) bool {
	for _, row := range r.Rows {
		if row.Title == "This address is plain http" {
			return true
		}
	}
	return false
}

// TestOpLogRedactsPassword: the ops are logged with their arguments, but the password field's
// text must never reach the log — a copied card or a read log would carry a reused password.
func TestOpLogRedactsPassword(t *testing.T) {
	a := testApp(t, t.TempDir())
	oldFlags, oldOut := log.Flags(), log.Writer()
	log.SetFlags(0)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) })

	if m := a.device(q2spot.Request{ID: "1", Op: "fldpass", Args: []string{"hunter2s3cret"}}); m.Message == "" {
		t.Fatal("the field op went nowhere")
	}
	if m := a.device(q2spot.Request{ID: "2", Op: "caps"}); len(m.Rows) == 0 {
		t.Fatal("caps went nowhere")
	}
	if strings.Contains(buf.String(), "hunter2s3cret") {
		t.Fatalf("the password reached the log:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "op fldpass ***") || !strings.Contains(buf.String(), "op caps") {
		t.Fatalf("the log's shape:\n%s", buf.String())
	}
}

// TestKeysSnapshotIsACopy: the state keys are read by the status loop while a failed sign-in
// writes the note — the reader must hold a copy, not the live map (a concurrent map walk and
// write ends the process). Run under -race, this catches the shared-map version.
func TestKeysSnapshotIsACopy(t *testing.T) {
	a := testApp(t, t.TempDir())
	s := a.signin
	s.mu.Lock()
	s.shown = map[string]string{"qr": "x", "pin": "1234"}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() { // the sign-in failure's write, as the HTTP handler does it
		defer close(done)
		for i := 0; i < 400; i++ {
			s.mu.Lock()
			s.shown["note"] = "the server refused"
			s.mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}()
	for i := 0; i < 400; i++ {
		ks := s.keys()
		for range ks { // the status loop's walk, unsynchronized by design
		}
	}
	<-done
}
