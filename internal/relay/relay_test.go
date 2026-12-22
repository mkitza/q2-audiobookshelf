package relay

// The relay's tests: a Range ask reaches the server's route with the Bearer header the
// relay added, the answer streams intact, and no token — the queue file's, the relay URL's,
// a response's or a log line's — ever leaves with the player.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/playback"
)

const trackDataSize = 1000

// trackData is one track's bytes: a pattern the partial reads can verify byte-for-byte.
func trackData() []byte {
	b := make([]byte, trackDataSize)
	for i := range b {
		b[i] = byte('A' + i%26)
	}
	return b
}

// upstream is the Audiobookshelf the relay proxies: a static route that honours Range and
// demands the Bearer header — without it, 401, as the real server behaves.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	quires   []http.Header // the headers each ask carried
	failWith int           // when nonzero, the status every ask answers
	wantAuth string        // the Bearer the asks must carry
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{wantAuth: "Bearer secret-token"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/item/li_1/t0.mp3", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.quires = append(u.quires, r.Header.Clone())
		fail := u.failWith
		want := u.wantAuth
		u.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		data := trackData()
		if rg := r.Header.Get("Range"); rg != "" {
			// bytes=N- only: the player's whole vocabulary, passed through verbatim.
			n := strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-")
			from, err := strconv.Atoi(n)
			if err != nil || from < 0 || from >= trackDataSize {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from,
				trackDataSize-1, trackDataSize))
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.Itoa(trackDataSize-from))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[from:])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(trackDataSize))
		w.Header().Set("Accept-Ranges", "bytes")
		_, _ = w.Write(data)
	})
	u.Server = httptest.NewServer(mux)
	t.Cleanup(u.Server.Close)
	return u
}

func (u *upstream) asks() []http.Header {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]http.Header{}, u.quires...)
}

// relayOf builds the relay over the abs client, listening on a free port.
func relayOf(t *testing.T, u *upstream, lookup func(string, int) (string, bool)) *Relay {
	t.Helper()
	c, err := abs.New(u.Server.URL, "secret-token", "q2-test", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := New(0, lookup, c.StreamRange)
	if err := r.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.Serve() }()
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func knownLookup(item string, index int) (string, bool) {
	if item == "li_1" && index == 0 {
		return "/s/item/li_1/t0.mp3", true
	}
	return "", false
}

func relayGet(t *testing.T, port int, path, rangeHdr string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// TestRelayStreamsWhole is the plain ask: the whole track comes through, and the server saw
// the Bearer header the relay attached — the player's ask carried none.
func TestRelayStreamsWhole(t *testing.T) {
	u := newUpstream(t)
	r := relayOf(t, u, knownLookup)
	resp := relayGet(t, r.Port(), "/s/li_1/0", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(body, trackData()) {
		t.Fatalf("body of %d bytes is not the track", len(body))
	}
	asks := u.asks()
	if len(asks) != 1 {
		t.Fatalf("%d asks", len(asks))
	}
	if asks[0].Get("Authorization") != "Bearer secret-token" {
		t.Error("the server did not see the Bearer header")
	}
}

// TestRelayRange is the seek: the player's Range header reaches the server route verbatim,
// the 206 and its Content-Range come back, and the partial bytes are the right ones.
func TestRelayRange(t *testing.T) {
	u := newUpstream(t)
	r := relayOf(t, u, knownLookup)
	resp := relayGet(t, r.Port(), "/s/li_1/0", "bytes=100-")
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Range"); got != fmt.Sprintf("bytes 100-%d/%d",
		trackDataSize-1, trackDataSize) {
		t.Errorf("Content-Range %q", got)
	}
	body, _ := io.ReadAll(resp.Body)
	want := trackData()[100:]
	if !bytes.Equal(body, want) {
		t.Fatalf("partial body of %d bytes is not bytes 100-", len(body))
	}
	if rg := u.asks()[0].Get("Range"); rg != "bytes=100-" {
		t.Errorf("the server saw Range %q", rg)
	}
}

// TestRelayBadAddresses is the address guard: a bad index or an unknown item answers 4xx,
// the upstream never asked.
func TestRelayBadAddresses(t *testing.T) {
	u := newUpstream(t)
	r := relayOf(t, u, knownLookup)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/s/li_1/notanumber", http.StatusBadRequest},
		{"/s/li_1/-2", http.StatusBadRequest},
		{"/s/li_1", http.StatusBadRequest},
		{"/s/li_2/0", http.StatusNotFound},
		{"/s/li_1/1", http.StatusNotFound},
	} {
		resp := relayGet(t, r.Port(), tc.path, "")
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", tc.path, resp.StatusCode, tc.want)
		}
	}
	if len(u.asks()) != 0 {
		t.Error("a bad address reached the server")
	}
}

// TestRelayUpstreamErrors is the error mapping: the server's 500 becomes a 502, its 404 a
// 404 — the player sees a number, never the server's error page.
func TestRelayUpstreamErrors(t *testing.T) {
	u := newUpstream(t)
	r := relayOf(t, u, knownLookup)
	u.mu.Lock()
	u.failWith = http.StatusInternalServerError
	u.mu.Unlock()
	resp := relayGet(t, r.Port(), "/s/li_1/0", "")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("a server 500 answered %d", resp.StatusCode)
	}
}

// TestRelaySurvivesPausedPlayer is the backpressure case: the player stops reading longer
// than the stall window while the relay holds undelivered bytes — the guard must not cut the
// upstream, which is healthy; only a server that stops sending does.
func TestRelaySurvivesPausedPlayer(t *testing.T) {
	release := make(chan struct{})
	chunk := bytes.Repeat([]byte{0x51}, 4<<20) // bigger than the kernel's buffers: the copy blocks in the write
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(chunk)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-release
		_, _ = w.Write([]byte("tail"))
	}))
	t.Cleanup(up.Close)
	c, err := abs.New(up.URL, "secret-token", "q2-test", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetStreamIdle(300 * time.Millisecond)
	r := New(0, knownLookup, c.StreamRange)
	if err := r.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.Serve() }()
	t.Cleanup(func() { _ = r.Close() })

	resp := relayGet(t, r.Port(), "/s/li_1/0", "")
	// Read part of the chunk, then stop reading well past the stall window.
	head := make([]byte, 100<<10)
	if _, err := io.ReadFull(resp.Body, head); err != nil {
		t.Fatalf("the head: %v", err)
	}
	time.Sleep(700 * time.Millisecond)
	// The player resumes: the rest of the chunk, then the tail — the stream never died.
	rest := make([]byte, len(chunk)-len(head))
	if _, err := io.ReadFull(resp.Body, rest); err != nil {
		t.Fatalf("the rest: %v", err)
	}
	release <- struct{}{}
	tail := make([]byte, 4)
	// No deadline hook on a plain body: a hang would fail the test's own timeout.
	if _, err := io.ReadFull(resp.Body, tail); err != nil {
		t.Fatalf("the tail: %v", err)
	}
	if string(tail) != "tail" {
		t.Fatalf("tail %q", tail)
	}
}

// TestNoTokenAnywhere is the scan (task 2.2): while a stream is active — a relay response in
// hand and the queue file written — no token appears in the response, the queue file, the
// relay URLs, or the app's log lines.
func TestNoTokenAnywhere(t *testing.T) {
	token := "secret-token-that-must-never-leak"
	u := newUpstream(t)
	u.wantAuth = "Bearer " + token
	// The client carries exactly the token the scan hunts for.
	c, err := abs.New(u.Server.URL, token, "q2-test", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := New(0, knownLookup, c.StreamRange)
	if err := r.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.Serve() }()
	t.Cleanup(func() { _ = r.Close() })

	// The queue file, written the way a play intent writes it: one relay line, no token.
	dir := t.TempDir()
	side := playback.SideFromBase(filepath.Join(dir, "q2-test"))
	book := playback.Book{ID: "li_1", Title: "Small Gods", Author: "Terry Pratchett",
		Duration: 1000, Offsets: []float64{0}}
	book.Tracks = append(book.Tracks, playback.Line{
		Path: playback.RelayAddr(r.Port(), "li_1", 0), Title: "Chapter 1",
		Artist: "Terry Pratchett", Album: "Small Gods", Seconds: trackDataSize})
	q := playback.Queue{Seq: playback.NewSeq(time.UnixMilli(1700000000000), 1), Book: book}
	if err := q.Write(side); err != nil {
		t.Fatal(err)
	}
	queueBytes, err := os.ReadFile(side.URLsPath)
	if err != nil {
		t.Fatal(err)
	}

	// The stream, active while the scan runs.
	resp := relayGet(t, r.Port(), "/s/li_1/0", "")
	body, _ := io.ReadAll(resp.Body)

	// The log lines the app wrote along the way.
	var logs bytes.Buffer
	p := playback.New(side, dir)
	p.Log = func(format string, args ...any) {
		fmt.Fprintf(&logs, format+"\n", args...)
	}
	p.RelayURL = func(itemID string, index int) string {
		return playback.RelayAddr(r.Port(), itemID, index)
	}
	if err := p.Play(book, 0, time.UnixMilli(1700000000001)); err != nil {
		t.Fatal(err)
	}

	for name, blob := range map[string][][]byte{
		"queue file":   {queueBytes},
		"relay URL":    {[]byte(playback.RelayAddr(r.Port(), "li_1", 0))},
		"response":     {body},
		"resp headers": {[]byte(fmt.Sprint(resp.Header))},
		"log lines":    {logs.Bytes()},
	} {
		for _, b := range blob {
			if bytes.Contains(b, []byte(token)) {
				t.Errorf("the %s carries the token", name)
			}
		}
	}
	// And the response streamed whole despite the scan.
	if !bytes.Equal(body, trackData()) {
		t.Errorf("the scanned stream was not the track: %d bytes", len(body))
	}
}
