package main

// The MP3-parts integration test: a single-file M4B book served through the real sidecar HTTP
// handler (with a fake encoder), from streaming and chapter jumps to a full card download and
// offline playback. Faithful to the deployed shape: one origin routes /q2-audio/ to the sidecar
// and everything else to Audiobookshelf; the sidecar validates the caller's Bearer token.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2spot"
	"q2-audiobookshelf/internal/sidecar"
	"q2-audiobookshelf/internal/sync"
)

type proxyLogEntry struct {
	method, path, query, auth string
}

func mp3ItemJSON(id, title, sourcePath string) string {
	return fmt.Sprintf(`{"id":%q,"mediaType":"book","updatedAt":1733500000000,
 "media":{"duration":900,"size":1000,"metadata":{"title":%q,
  "authors":[{"id":"a1","name":"Test Author"}]},
  "chapters":[
   {"id":0,"start":0,"end":600,"title":"One"},
   {"id":1,"start":600,"end":900,"title":"Two"}],
  "tracks":[{"index":1,"duration":900,"startOffset":0,"title":"One",
   "contentUrl":"/s/item/%s/book.m4b","mimeType":"audio/mp4",
   "metadata":{"filename":"book.m4b","ext":".m4b","size":1000}}],
  "audioFiles":[{"index":1,"codec":"aac","mimeType":"audio/mp4",
   "metadata":{"filename":"book.m4b","ext":".m4b","size":1000,"path":%q}}]}}`,
		id, title, id, sourcePath)
}

func TestMP3PartsStreamAndDownload(t *testing.T) {
	fke := newBrowseFke(t)
	sourceDir := t.TempDir()
	sourcePath := filepath.Join(sourceDir, "book.m4b")
	if err := os.WriteFile(sourcePath, []byte("fake m4b"), 0o644); err != nil {
		t.Fatal(err)
	}
	fke.extraItems = map[string]string{
		"li_mp3": mp3ItemJSON("li_mp3", "MP3 Book", sourcePath),
	}

	part1 := bytes.Repeat([]byte("A1"), 2000) // 4000 bytes
	part2 := bytes.Repeat([]byte("B2"), 1250) // 2500 bytes

	var mu stdsync.Mutex
	var seen []proxyLogEntry
	var sc *sidecar.Server
	target, err := url.Parse(fke.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, proxyLogEntry{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")})
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/q2-audio/") {
			sc.Handler().ServeHTTP(w, r)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)

	sc, err = sidecar.New(sidecar.Config{
		AbsBase: proxy.URL, Roots: []string{sourceDir}, CacheDir: t.TempDir(),
		Logf: func(string, ...any) {},
		Encode: func(ctx context.Context, out, source string, start, dur float64) error {
			if source != sourcePath {
				return fmt.Errorf("sidecar read %q, want %q", source, sourcePath)
			}
			data := part1
			if start > 1 {
				data = part2
			}
			return os.WriteFile(out, data, 0o644)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: proxy.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	os.Remove(playerPath)

	// Play streams the two derived parts through the loopback relay, never the M4B.
	r := a.device(q2spot.Request{ID: "1", Op: "dplay", Args: []string{"li_mp3"}})
	if !strings.HasPrefix(r.Message, "Playing") {
		t.Fatalf("dplay: %+v", r)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=0\tnow=1" {
		t.Fatalf("header %q", h)
	}
	body := urlsBody(t)
	if !strings.Contains(body, "/s/li_mp3/1") || !strings.Contains(body, "/s/li_mp3/2") ||
		!strings.Contains(body, "One\t") || !strings.Contains(body, "Two\t") {
		t.Fatalf("queue is not the MP3 parts:\n%s", body)
	}
	if strings.Contains(body, "jwt-1") || strings.Contains(body, "token") || strings.Contains(body, ".m4b") {
		t.Fatalf("queue leaked a credential or the source file:\n%s", body)
	}

	// Relay whole and Range requests hit the sidecar with a Bearer header and no URL token.
	relayURL := func(path string) string {
		return fmt.Sprintf("http://127.0.0.1:%d%s", a.relay.Port(), path)
	}
	resp, err := http.Get(relayURL("/s/li_mp3/1"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, part1) {
		t.Fatalf("relay part 1: status %d, %d bytes", resp.StatusCode, len(got))
	}
	req, _ := http.NewRequest("GET", relayURL("/s/li_mp3/2"), nil)
	req.Header.Set("Range", "bytes=100-199")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, part2[100:200]) ||
		!strings.Contains(resp.Header.Get("Content-Range"), "/2500") {
		t.Fatalf("relay range: status %d len %d cr %q", resp.StatusCode, len(got), resp.Header.Get("Content-Range"))
	}

	// A chapter press jumps to the part containing the chapter (chapter 2 starts at 600 s,
	// the second part's start).
	if m := a.device(q2spot.Request{ID: "2", Op: "chapterplay", Args: []string{"li_mp3 1"}}); !strings.Contains(m.Message, "Playing from") {
		t.Fatalf("chapterplay toast: %q", m.Message)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=1\tnow=1" {
		t.Fatalf("chapterplay header %q", h)
	}
	mu.Lock()
	entries := append([]proxyLogEntry(nil), seen...)
	mu.Unlock()
	sidecarAsks := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.path, "/q2-audio/") {
			continue
		}
		if strings.Contains(e.query, "token") || strings.Contains(e.query, "jwt") {
			t.Errorf("sidecar URL carried a query credential: %s %s?%s", e.method, e.path, e.query)
		}
		if e.path == "/q2-audio/healthz" {
			continue
		}
		sidecarAsks++
		if e.auth != "Bearer jwt-1" {
			t.Errorf("sidecar ask %s %s auth %q", e.method, e.path, e.auth)
		}
	}
	if sidecarAsks == 0 {
		t.Fatal("the app never reached the sidecar")
	}

	// Continue inside the second part: book time 600 + 100 maps to queue line 1, and the
	// player request seeks 100 s into that part once the firmware reports it plays.
	os.Remove(playerPath)
	seq := playSeq(t)
	if err := os.WriteFile(nowPath, []byte(seq+"\t1\tpaused\t100\t300"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.player.Poll()
	if m := a.device(q2spot.Request{ID: "2b", Op: "dcontinue", Args: []string{"li_mp3"}}); !strings.Contains(m.Message, "Continuing at") {
		t.Fatalf("dcontinue toast: %q", m.Message)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=1\tnow=1" {
		t.Fatalf("dcontinue header %q", h)
	}
	seq = playSeq(t)
	if err := os.WriteFile(nowPath, []byte(seq+"\t1\tplaying\t0\t300"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.player.Poll()
	if req, err := os.ReadFile(playerPath); err != nil || !strings.Contains(string(req), "seek 100000") {
		t.Fatalf("continue seek request: %q %v", req, err)
	}

	// Download the parts onto the card, bypassing the native long-M4B path.
	if m := a.device(q2spot.Request{ID: "3", Op: "syncadd", Args: []string{"li_mp3"}}); !strings.Contains(m.Message, "Added to Sync · 2 tracks") {
		t.Fatalf("syncadd toast: %q", m.Message)
	}
	if m := a.device(q2spot.Request{ID: "4", Op: "syncstart"}); m.Message != "Downloading" {
		t.Fatalf("syncstart: %q", m.Message)
	}
	uiWait(t, 8*time.Second, func() bool {
		b := a.engine.Snapshot().Books
		return len(b) == 1 && b[0].Phase == sync.PhaseDone
	})
	rec, ok := a.engine.Record("li_mp3")
	if !ok || !rec.MP3Mode() || len(rec.Parts) != 2 {
		t.Fatalf("record after download: %+v", rec)
	}
	folder := filepath.Join(a.opts.card, "Audiobooks", "Test Author", "MP3 Book")
	for i, want := range []struct {
		name string
		data []byte
	}{{"01 - One.mp3", part1}, {"02 - Two.mp3", part2}} {
		path := filepath.Join(folder, want.name)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("card file %s: %v (files %v)", want.name, err, rec.Files)
		}
		if !bytes.Equal(got, want.data) {
			t.Errorf("%s content differs (part %d)", want.name, i+1)
		}
		if rec.Parts[i].Size != int64(len(want.data)) {
			t.Errorf("part %d size %d, want %d", i+1, rec.Parts[i].Size, len(want.data))
		}
	}
	if _, err := os.Stat(filepath.Join(folder, "cover.jpg")); err != nil {
		t.Errorf("cover missing: %v", err)
	}

	// Downloaded book pages talk in parts, not a single M4B.
	db := a.device(q2spot.Request{ID: "5", Op: "dbook", Args: []string{"li_mp3"}})
	if !strings.Contains(rowsText(db), "MP3 Book") || !strings.Contains(rowsText(db), "2 MP3 parts") {
		t.Fatalf("dbook page: %s", rowsText(db))
	}
	dt := a.device(q2spot.Request{ID: "6", Op: "dtracks", Args: []string{"li_mp3"}})
	if len(dt.Rows) != 2 || !strings.Contains(dt.Rows[0].Title, "One") ||
		!strings.Contains(dt.Rows[1].Title, "Two") {
		t.Fatalf("dtracks rows: %+v", dt.Rows)
	}

	// Offline playback after download: neither ABS nor the sidecar is needed or contacted.
	if err := a.store.SignOut(); err != nil {
		t.Fatal(err)
	}
	proxy.Close()
	mu.Lock()
	before := len(seen)
	mu.Unlock()
	r = a.device(q2spot.Request{ID: "7", Op: "dplay", Args: []string{"li_mp3"}})
	if !strings.HasPrefix(r.Message, "Playing") {
		t.Fatalf("offline dplay: %+v", r)
	}
	body = urlsBody(t)
	if !strings.Contains(body, filepath.Join(folder, "01 - One.mp3")) ||
		!strings.Contains(body, filepath.Join(folder, "02 - Two.mp3")) {
		t.Fatalf("offline queue is not the card files:\n%s", body)
	}
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n")[1:] {
		if path, _, _ := strings.Cut(line, "\t"); strings.Contains(path, "127.0.0.1") ||
			strings.Contains(path, "/s/") {
			t.Fatalf("offline queue line still streams: %q\n%s", path, body)
		}
	}
	mu.Lock()
	after := len(seen)
	mu.Unlock()
	if after != before {
		t.Errorf("offline play made %d network asks", after-before)
	}

	// A signed-out record still serializes its parts for the next start.
	b, err := json.Marshal(rec)
	if err != nil || !strings.Contains(string(b), `"mp3":true`) {
		t.Fatalf("record JSON: %s %v", b, err)
	}
}
