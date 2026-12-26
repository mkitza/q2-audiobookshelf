package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeAbs struct {
	*httptest.Server
	mu    sync.Mutex
	items map[string]string // item ID -> expanded item JSON
	asks  int
}

func newFakeAbs(t *testing.T, items map[string]string) *fakeAbs {
	t.Helper()
	f := &fakeAbs{items: items}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/items/")
		f.mu.Lock()
		body, ok := f.items[id]
		f.asks++
		f.mu.Unlock()
		if !ok || strings.Contains(id, "/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.Server.Close)
	return f
}

func itemJSON(id, path string, duration float64, chapters string, ext string) string {
	return fmt.Sprintf(`{"id":%q,"mediaType":"book","updatedAt":123,
	 "media":{"duration":%f,"size":100,"metadata":{"title":"Book"},
	  "chapters":[%s],
	  "tracks":[{"index":1,"duration":%f,"title":"Book","contentUrl":"/s/item/%s/book%s",
	   "mimeType":"audio/mp4","metadata":{"filename":"book%s","ext":%q,"size":100}}],
	  "audioFiles":[{"index":1,"codec":"aac","mimeType":"audio/mp4",
	   "metadata":{"filename":"book%s","ext":%q,"size":100,"path":%q}}]}}`,
		id, duration, chapters, duration, id, ext, ext, ext, ext, ext, path)
}

func apiGet(t *testing.T, h http.Handler, method, path, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func testSidecar(t *testing.T, item string, encode func(ctx context.Context, out, source string, start, dur float64) error) (*Server, *fakeAbs, string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "book.m4b")
	if err := os.WriteFile(src, []byte("fake-m4b"), 0o644); err != nil {
		t.Fatal(err)
	}
	item = strings.ReplaceAll(item, "SOURCE_PATH", src)
	f := newFakeAbs(t, map[string]string{"li_1": item})
	s, err := New(Config{AbsBase: f.URL, Roots: []string{root}, CacheDir: t.TempDir(),
		Logf: func(string, ...any) {}, Encode: encode})
	if err != nil {
		t.Fatal(err)
	}
	return s, f, src
}

func TestHealthAndAuth(t *testing.T) {
	s, _, _ := testSidecar(t, itemJSON("li_1", "SOURCE_PATH", 100, "", ".m4b"), nil)
	h := s.Handler()
	if rec := apiGet(t, h, "GET", "/q2-audio/healthz", "", nil); rec.Code != 200 {
		t.Fatalf("health: %d", rec.Code)
	}
	if rec := apiGet(t, h, "GET", "/q2-audio/v1/items/li_1/parts", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth: %d", rec.Code)
	}
	if rec := apiGet(t, h, "GET", "/q2-audio/v1/items/li_1/parts", "bad", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad auth: %d", rec.Code)
	}
	if rec := apiGet(t, h, "GET", "/q2-audio/v1/items/li_9/parts", "good-token", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown item: %d", rec.Code)
	}
}

func TestPartsPlan(t *testing.T) {
	ch := `{"id":0,"start":0,"end":60,"title":"Intro"},{"id":1,"start":60,"end":1300,"title":"Long"}`
	s, _, _ := testSidecar(t, itemJSON("li_1", "SOURCE_PATH", 1300, ch, ".m4b"), nil)
	rec := apiGet(t, s.Handler(), "GET", "/q2-audio/v1/items/li_1/parts", "good-token", nil)
	if rec.Code != 200 {
		t.Fatalf("parts: %d %s", rec.Code, rec.Body)
	}
	var out PartsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Duration != 1300 || len(out.Parts) != 4 {
		t.Fatalf("plan: %+v", out)
	}
	if out.Parts[0].Title != "Intro" || out.Parts[1].Title != "Long (1/3)" {
		t.Fatalf("titles: %+v", out.Parts)
	}
	// It is the same planner the Q2 app runs.
	if out.Parts[3].Index != 4 || out.Parts[3].Start <= out.Parts[2].Start {
		t.Fatalf("order: %+v", out.Parts)
	}
}

func TestPartEncodeCacheRangeAuth(t *testing.T) {
	var encodes atomic.Int32
	enc := func(ctx context.Context, out, source string, start, dur float64) error {
		if source == "" || dur <= 0 || start < 0 {
			return fmt.Errorf("bad args")
		}
		encodes.Add(1)
		time.Sleep(20 * time.Millisecond)
		data := make([]byte, 5000)
		for i := range data {
			data[i] = byte('A' + i%26)
		}
		return os.WriteFile(out, data, 0o644)
	}
	s, f, _ := testSidecar(t, itemJSON("li_1", "SOURCE_PATH", 100,
		`{"id":0,"start":0,"end":100,"title":"Only"}`, ".m4b"), enc)
	h := s.Handler()

	// concurrent first asks run exactly one encode
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := apiGet(t, h, "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil)
			codes[i] = rec.Code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Fatalf("concurrent ask %d: %d", i, c)
		}
	}
	if n := encodes.Load(); n != 1 {
		t.Fatalf("%d encodes, want 1", n)
	}
	if f.asks == 0 {
		t.Fatal("sidecar never validated against Abs")
	}

	rec := apiGet(t, h, "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil)
	if rec.Code != 200 || rec.Body.Len() != 5000 {
		t.Fatalf("cached part: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("Content-Type %q", ct)
	}
	if enc := encodes.Load(); enc != 1 {
		t.Errorf("cache hit encoded again: %d", enc)
	}

	rec = apiGet(t, h, "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", map[string]string{"Range": "bytes=100-199"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range: %d", rec.Code)
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 100-199/5000" {
		t.Errorf("Content-Range %q", cr)
	}
	want := make([]byte, 100)
	for i := range want {
		want[i] = byte('A' + (i+100)%26)
	}
	if !bytes.Equal(rec.Body.Bytes(), want) {
		t.Error("range body differs")
	}

	head := apiGet(t, h, "HEAD", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil)
	if head.Code != 200 || head.Header().Get("Content-Length") != "5000" {
		t.Fatalf("HEAD: %d length %q", head.Code, head.Header().Get("Content-Length"))
	}

	for _, path := range []string{
		"/q2-audio/v1/items/li_1/parts/2.mp3",
		"/q2-audio/v1/items/li_1/parts/0.mp3",
		"/q2-audio/v1/items/li_1/parts/x.mp3",
		"/q2-audio/v1/items/li_1/parts/1.ogg",
	} {
		if rec := apiGet(t, h, "GET", path, "good-token", nil); rec.Code < 400 || rec.Code >= 500 {
			t.Errorf("%s: status %d", path, rec.Code)
		}
	}
}

func TestRejectsMultiFileAndOutsideRoot(t *testing.T) {
	// multi-file book
	multi := `{"id":"li_1","mediaType":"book","updatedAt":1,"media":{"duration":100,
	 "chapters":[],"tracks":[{"index":1,"duration":50,"title":"a","contentUrl":"/s/item/li_1/a.mp3",
	  "metadata":{"filename":"a.mp3","ext":".mp3","size":1}},
	 {"index":2,"duration":50,"title":"b","contentUrl":"/s/item/li_1/b.mp3",
	  "metadata":{"filename":"b.mp3","ext":".mp3","size":1}}],
	 "audioFiles":[{"index":1,"metadata":{"path":"/tmp/a.mp3"}}]}}`
	s, _, _ := testSidecar(t, multi, func(context.Context, string, string, float64, float64) error { return nil })
	if rec := apiGet(t, s.Handler(), "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("multi-file: %d", rec.Code)
	}

	// path outside allowed roots
	outside := itemJSON("li_1", "/etc/passwd", 100, "", ".m4b")
	s2, _, _ := testSidecar(t, outside, func(context.Context, string, string, float64, float64) error { return nil })
	if rec := apiGet(t, s2.Handler(), "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("outside root: %d", rec.Code)
	}
}

func TestRealFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	src := filepath.Join(root, "book.m4b")
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-t", "3", "-c:a", "aac", "-f", "mp4", "-y", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("making source: %v: %s", err, out)
	}
	item := strings.ReplaceAll(itemJSON("li_1", "SOURCE_PATH", 3,
		`{"id":0,"start":0,"end":3,"title":"Tone"}`, ".m4b"), "SOURCE_PATH", src)
	f := newFakeAbs(t, map[string]string{"li_1": item})
	s, err := New(Config{AbsBase: f.URL, Roots: []string{root}, CacheDir: t.TempDir(),
		Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	rec := apiGet(t, s.Handler(), "GET", "/q2-audio/v1/items/li_1/parts/1.mp3", "good-token", nil)
	if rec.Code != 200 {
		t.Fatalf("real encode: %d %s", rec.Code, rec.Body)
	}
	data := rec.Body.Bytes()
	if len(data) < 1000 || (data[0] != 'I' && data[0] != 0xff) {
		t.Fatalf("not an MP3: %d bytes, starts %x", len(data), data[:min(4, len(data))])
	}
	if !strings.Contains(http.DetectContentType(data[:min(512, len(data))]), "mpeg") &&
		!strings.HasPrefix(string(data), "ID3") && data[0] != 0xff {
		t.Fatalf("unexpected content type: %q", http.DetectContentType(data[:min(512, len(data))]))
	}
}

// TestEncodeConcurrencyLimit: two different parts asked at once run at most MaxEncodes encodes,
// and both still receive their own bytes.
func TestEncodeConcurrencyLimit(t *testing.T) {
	var active, peak atomic.Int32
	enc := func(ctx context.Context, out, source string, start, dur float64) error {
		n := active.Add(1)
		for {
			m := peak.Load()
			if n <= m || peak.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		active.Add(-1)
		return os.WriteFile(out, []byte(strings.Repeat(fmt.Sprintf("%.0f", start)+";", 200)), 0o644)
	}
	root := t.TempDir()
	src := filepath.Join(root, "book.m4b")
	if err := os.WriteFile(src, []byte("fake-m4b"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := strings.ReplaceAll(itemJSON("li_1", "SOURCE_PATH", 900,
		`{"id":0,"start":0,"end":300,"title":"A"},{"id":1,"start":300,"end":900,"title":"B"}`, ".m4b"),
		"SOURCE_PATH", src)
	f := newFakeAbs(t, map[string]string{"li_1": item})
	s, err := New(Config{AbsBase: f.URL, Roots: []string{root}, CacheDir: t.TempDir(),
		MaxEncodes: 1, Logf: func(string, ...any) {}, Encode: enc})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	type result struct {
		code int
		body string
	}
	out := make([]result, 2)
	var wg sync.WaitGroup
	for i, path := range []string{"/q2-audio/v1/items/li_1/parts/1.mp3",
		"/q2-audio/v1/items/li_1/parts/2.mp3"} {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			rec := apiGet(t, h, "GET", path, "good-token", nil)
			out[i] = result{rec.Code, rec.Body.String()}
		}(i, path)
	}
	wg.Wait()
	if out[0].code != 200 || out[1].code != 200 {
		t.Fatalf("codes: %+v", out)
	}
	if !strings.HasPrefix(out[0].body, "0;") || !strings.HasPrefix(out[1].body, "300;") {
		t.Fatalf("wrong part bodies: %.10q %.10q", out[0].body, out[1].body)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak concurrent encodes %d, want 1", got)
	}
}
