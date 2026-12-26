package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
)

// The fake server: a small Audiobookshelf whose books' manifests and track bytes the tests
// shape. Track bytes are a fixed pattern, so a resumed file is checked byte for byte.

type trackSpec struct {
	size  int64
	codec string
	ext   string
}

type fke struct {
	mu      stdsync.Mutex
	updated int64
	books   map[string]bookSpec
	dropN   map[string]int // "id/idx" → connections to cut before serving; <0: every attempt
	failN   map[string]int // "id/idx" → answers of 500 before serving
	slow    map[string]int // "id/idx" → milliseconds to hold the answer open
	trickle map[string]int // "id/idx" → milliseconds between 64 KB pieces of the body
	log     []string       // "track id/idx", in order
	active  atomic.Int32   // track answers being served right now
	maxAct  atomic.Int32   // the most ever served at once

	sidecar     map[string]*sidecarBook // item id → fake sidecar plan/parts
	sidecarLog  []string                // sidecar requests: "METHOD path" (no query/token)
	sidecarAuth []string                // Authorization header each sidecar request carried
}

type sidecarBook struct {
	duration float64
	parts    []sidecarPartSpec
}

type sidecarPartSpec struct {
	title    string
	start    float64
	duration float64
	planSize int64 // size advertised in the plan; the served bytes may differ
	data     []byte
}

type bookSpec struct {
	title, author string
	dur           float64 // the whole book's duration; the tracks' sum when 0
	tracks        []trackSpec
}

func (f *fke) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/items") && r.URL.Query().Get("minified") == "1":
			f.mu.Lock()
			defer f.mu.Unlock()
			var b strings.Builder
			b.WriteString(`{"results":[`)
			first := true
			for id, bs := range f.books {
				if !first {
					b.WriteString(",")
				}
				first = false
				fmt.Fprintf(&b, `{"id":%q,"mediaType":"book","updatedAt":%d,
				 "media":{"metadata":{"title":%q,"authorName":%q}}}`,
					id, f.updated, bs.title, bs.author)
			}
			b.WriteString(`]}`)
			fmt.Fprint(w, b.String())
		case strings.HasPrefix(p, "/api/items/") && strings.HasSuffix(p, "/cover"):
			w.Write(jpegBytes())
		case strings.HasPrefix(p, "/api/items/"):
			f.manifest(w, strings.TrimPrefix(p, "/api/items/"))
		case strings.HasPrefix(p, "/s/item/"):
			f.track(w, r, strings.TrimPrefix(p, "/s/item/"))
		case strings.HasPrefix(p, "/q2-audio/"):
			f.sidecarHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// sidecarHTTP is the fake sidecar: the same /q2-audio routes, Bearer-only auth, Range and HEAD.
func (f *fke) sidecarHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.sidecarLog = append(f.sidecarLog, r.Method+" "+r.URL.Path)
	f.sidecarAuth = append(f.sidecarAuth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if r.URL.Path == "/q2-audio/healthz" {
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if r.Header.Get("Authorization") != "Bearer jwt" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/q2-audio/v1/items/")
	id, tail, ok := strings.Cut(rest, "/")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.mu.Lock()
	book := f.sidecar[id]
	f.mu.Unlock()
	if book == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if tail == "parts" {
		type part struct {
			Index    int     `json:"index"`
			Start    float64 `json:"start"`
			Duration float64 `json:"duration"`
			Title    string  `json:"title"`
			Bytes    int64   `json:"bytes"`
		}
		var ps []part
		for i, sp := range book.parts {
			size := sp.planSize
			if size <= 0 {
				size = int64(len(sp.data))
			}
			ps = append(ps, part{Index: i + 1, Start: sp.start, Duration: sp.duration,
				Title: sp.title, Bytes: size})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"itemId": id,
			"duration": book.duration, "parts": ps})
		return
	}
	name, ok := strings.CutPrefix(tail, "parts/")
	if !ok || !strings.HasSuffix(name, ".mp3") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var n int
	if _, err := fmt.Sscanf(name, "%d.mp3", &n); err != nil || n < 1 || n > len(book.parts) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	data := book.parts[n-1].data
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == "HEAD" {
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.WriteHeader(http.StatusOK)
		return
	}
	from := 0
	if v := r.Header.Get("Range"); v != "" {
		fmt.Sscanf(v, "bytes=%d-", &from)
	}
	if from < 0 || from > len(data) {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if from > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
		w.Header().Set("Content-Length", fmt.Sprint(len(data)-from))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[from:])
		return
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (f *fke) sidecarRequests() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sidecarLog...), append([]string(nil), f.sidecarAuth...)
}

// manifest is an expanded item: the download manifest with two metadata layers (tracks,
// audioFiles), the codec coming from the audioFiles as the real server carries it.
func (f *fke) manifest(w http.ResponseWriter, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bs, ok := f.books[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	dur := bs.dur
	if dur == 0 {
		for range bs.tracks {
			dur += 100
		}
	}
	var size int64
	var tracks, files strings.Builder
	for i, t := range bs.tracks {
		idx := i + 1
		size += t.size
		name := fmt.Sprintf("t%d%s", idx, t.ext)
		if i > 0 {
			tracks.WriteString(",")
			files.WriteString(",")
		}
		fmt.Fprintf(&tracks, `{"index":%d,"duration":100,"title":"Track %d",
		 "contentUrl":"/s/item/%s/%s","mimeType":"audio/mpeg",
		 "metadata":{"filename":%q,"ext":%q,"size":%d}}`,
			idx, idx, id, name, name, t.ext, t.size)
		fmt.Fprintf(&files, `{"index":%d,"filename":%q,"ext":%q,"size":%d,"codec":%q,
		 "mimeType":"audio/mpeg"}`,
			idx, name, t.ext, t.size, t.codec)
	}
	fmt.Fprintf(w, `{"id":%q,"mediaType":"book","updatedAt":%d,
	 "media":{"duration":%f,"size":%d,
	  "metadata":{"title":%q,"authors":[{"id":"a1","name":%q}]},
	  "tracks":[%s],"audioFiles":[%s]}}`,
		id, f.updated, dur, size, bs.title, bs.author, tracks.String(), files.String())
}

// track serves one track's bytes, honoring Range, with the failure shapes the tests set.
func (f *fke) track(w http.ResponseWriter, r *http.Request, rel string) {
	// rel is "<id>/<filename>"; the filename is t<index><ext>
	rest := rel
	id := rest[:strings.Index(rest, "/")]
	name := rest[strings.Index(rest, "/")+1:]
	var idx int
	fmt.Sscanf(name, "t%d", &idx)
	key := id + "/" + fmt.Sprint(idx)

	f.mu.Lock()
	bs := f.books[id]
	if bs.title == "" || idx < 1 || idx > len(bs.tracks) {
		f.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	spec := bs.tracks[idx-1]
	if f.failN[key] > 0 {
		f.failN[key]--
		f.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	drop := f.dropN[key]
	if drop > 0 {
		f.dropN[key] = drop - 1
	}
	serve := drop != 0 // a little, then cut; a negative cuts every attempt
	slow := f.slow[key]
	f.mu.Unlock()
	f.logf("track " + key)
	// the one-downloader rule, observed: at most one track answer is being served at once
	if n := f.active.Add(1); true {
		for {
			m := f.maxAct.Load()
			if n <= m || f.maxAct.CompareAndSwap(m, n) {
				break
			}
		}
	}
	defer f.active.Add(-1)
	if slow > 0 { // a client that went away (a stop, a pause) is not kept waiting for nothing
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Duration(slow) * time.Millisecond):
		}
	}

	var from int64
	if v := r.Header.Get("Range"); v != "" {
		fmt.Sscanf(v, "bytes=%d-", &from)
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	if from > 0 {
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if serve {
		w.Write(pattern(from, 1<<16))
		panic(http.ErrAbortHandler)
	}
	if pace := f.trickle[key]; pace > 0 { // the body in 64 KB pieces, so a reader mid-body has
		// somewhere to be — and a client gone away is noticed at once
		body := pattern(from, spec.size-from)
		for len(body) > 0 {
			n := min(len(body), 64<<10)
			w.Write(body[:n])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			body = body[n:]
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Duration(pace) * time.Millisecond):
			}
		}
		return
	}
	w.Write(pattern(from, spec.size-from))
}

// pattern is the track's bytes from off: a fixed cycle, so a resumed file is checked whole.
func pattern(off, n int64) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((int(off)+i)*31 + 7)
	}
	return out
}

func (f *fke) logf(s string) {
	f.mu.Lock()
	f.log = append(f.log, s)
	f.mu.Unlock()
}

func (f *fke) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func jpegBytes() []byte {
	im := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			im.Set(x, y, color.RGBA{byte(x * 16), byte(y * 16), 0x30, 0xff})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, im, nil)
	return b.Bytes()
}

// openEngine builds an engine over the fake server, with the app dir and a fake card. Its
// cleanup stops the queue and waits for it to end, so no runner goroutine outlives the test.
func openEngine(t *testing.T, f *fke) (*Engine, *library.Store, string, string) {
	t.Helper()
	s := httptest.NewServer(f.handler())
	app := t.TempDir()
	card := t.TempDir()
	if err := library.SaveCredentials(app, library.Credentials{Server: s.URL, Token: "jwt",
		Username: "me", UserID: "usr_1", LibraryID: "lib1", LibraryName: "Books"}); err != nil {
		t.Fatal(err)
	}
	st, err := library.Open(app, "test-agent", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e := New(st, app, card)
	t.Cleanup(func() { // registered first, runs last
		e.Stop()
		deadline := time.Now().Add(5 * time.Second)
		for e.Snapshot().Running && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	})
	t.Cleanup(s.Close)
	return e, st, app, card
}

// waitFor runs fn until it is true or the time is up.
func waitFor(t *testing.T, d time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting")
}

// waitDone waits for the queue to have ended with every book done: the phase flips before the
// book's cover lands, so the queue's end is the honest signal.
func waitDone(t *testing.T, e *Engine) {
	t.Helper()
	waitFor(t, 8*time.Second, func() bool {
		snap := e.Snapshot()
		return !snap.Running && len(snap.Books) > 0
	})
	for _, b := range e.Snapshot().Books {
		if b.Phase != PhaseDone && b.Phase != PhasePartial && b.Phase != PhaseFailed {
			t.Fatalf("book %s: %s", b.ID, b.Phase)
		}
	}
}

// threeTracks is a book of three small mp3 tracks.
func threeTracks() bookSpec {
	return bookSpec{title: "Wizards First Rule", author: "Terry Goodkind", tracks: []trackSpec{
		{size: 3000, codec: "mp3", ext: ".mp3"},
		{size: 4000, codec: "mp3", ext: ".mp3"},
		{size: 5000, codec: "mp3", ext: ".mp3"},
	}}
}

// TestQueueStartAndOrder is task 2.1: nothing leaves before Start, and two books run strictly
// sequentially in add order, one track at a time.
func TestQueueStartAndOrder(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": threeTracks(),
		"li_2": {title: "Second Book", author: "Another Writer", tracks: []trackSpec{
			{size: 2000, codec: "mp3", ext: ".mp3"},
		}},
	}}
	e, _, _, _ := openEngine(t, f)
	ctx := context.Background()

	if msg := e.Toggle(ctx, "li_1"); msg != "Added to Sync · 3 tracks" {
		t.Fatalf("first toggle: %q", msg)
	}
	if msg := e.Toggle(ctx, "li_2"); msg != "Added to Sync · 1 track" {
		t.Fatalf("second toggle: %q", msg)
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d track requests left before Start", n)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	got := f.requests()
	want := []string{"track li_1/1", "track li_1/2", "track li_1/3", "track li_2/1"}
	if len(got) != len(want) {
		t.Fatalf("request log %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order: got %v, want %v", got, want)
		}
	}
	// a Start over a finished queue whose books are all on the card is a no-op
	if err := e.Start(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(f.requests()); n != len(want) {
		t.Fatalf("a restart re-downloaded: %d requests", n)
	}
}

// TestResume is task 2.2: the connection cut mid-track, the partial standing, the resume with
// Range, and the final file matching the manifest's size byte for byte.
func TestResume(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": {title: "Big Book", author: "A",
		tracks: []trackSpec{{size: 1<<21 + 777, codec: "mp3", ext: ".mp3"}}}},
		dropN: map[string]int{"li_1/1": 1}}
	e, _, _, _ := openEngine(t, f)

	if msg := e.Toggle(context.Background(), "li_1"); msg == "" {
		t.Fatal("toggle said nothing")
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	books := library.LoadBooks(e.dir)
	rec := books["li_1"]
	if rec == nil || len(rec.Files) != 2 { // the track and cover.jpg
		t.Fatalf("record: %+v", rec)
	}
	data, err := os.ReadFile(rec.Files[0])
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != 1<<21+777 {
		t.Fatalf("file is %d bytes", len(data))
	}
	if !bytes.Equal(data, pattern(0, 1<<21+777)) {
		t.Fatal("the resumed file's bytes differ from the pattern")
	}
}

// TestFailures is task 2.3's first half: a track whose connection is cut every time parks as
// failed, the book's other tracks land, and Retry failed re-arms it.
func TestFailures(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Flaky", author: "A", tracks: []trackSpec{
			{size: 1000, codec: "mp3", ext: ".mp3"},
			{size: 1100, codec: "mp3", ext: ".mp3"},
		}},
	}, dropN: map[string]int{"li_1/1": -1}}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		b := e.Snapshot().Books[0]
		return b.Phase != PhaseActive && b.Phase != PhaseWaiting
	})
	b := e.Snapshot().Books[0]
	if b.Phase != PhaseFailed || b.Failed != 1 {
		t.Fatalf("failed state: %+v", b)
	}
	if snap := e.Snapshot(); !snap.HasFailed {
		t.Fatal("the snapshot says nothing failed")
	}
	// the fake serves now, and Retry failed lands the track
	f.mu.Lock()
	delete(f.dropN, "li_1/1")
	f.mu.Unlock()
	e.RetryFailed()
	waitDone(t, e)
	if rec := library.LoadBooks(e.dir)["li_1"]; len(rec.Files) != 3 {
		t.Fatalf("after retry: %+v", rec.Files)
	}
}

// TestMissingTrack is task 2.3's second half: a 404 marks the track missing and the book
// finishes with the rest.
func TestMissingTrack(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": {title: "Gappy", author: "A",
		tracks: []trackSpec{
			{size: 1000, codec: "mp3", ext: ".mp3"},
			{size: 1100, codec: "mp3", ext: ".mp3"},
		}}}}
	e, _, _, _ := openEngine(t, f)
	if msg := e.Toggle(context.Background(), "li_1"); msg != "Added to Sync · 2 tracks" {
		t.Fatalf("toggle: %q", msg)
	}
	// repoint the second track at a file the fake does not have: the cached manifest keeps the
	// book's shape while the server's file is gone
	books := library.LoadBooks(e.dir)
	rec := books["li_1"]
	rec.Tracks[1].ContentURL = "/s/item/li_1/t9.mp3"
	books["li_1"] = rec
	if err := library.SaveBooks(e.dir, books); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return !e.Snapshot().Running })
	b := e.Snapshot().Books[0]
	if b.Missing != 1 {
		t.Fatalf("missing not counted: %+v", b)
	}
	if b.Phase != PhasePartial {
		t.Fatalf("phase: %+v", b)
	}
	if rec := library.LoadBooks(e.dir)["li_1"]; len(rec.Files) != 2 { // one track + cover
		t.Fatalf("record files: %+v", rec.Files)
	}
}

// TestFullCard is task 2.4: a track that cannot fit is skipped, the book continues with the
// rest, and the skip is on the state for the Downloads page.
func TestFullCard(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": {title: "Tight Fit", author: "A",
		tracks: []trackSpec{
			{size: 1000, codec: "mp3", ext: ".mp3"},
			{size: 1 << 20, codec: "mp3", ext: ".mp3"}, // over the faked free space
			{size: 1200, codec: "mp3", ext: ".mp3"},
		}}}}
	e, _, _, _ := openEngine(t, f)
	e.Free = func(string) int64 { return 2<<20 - 1 } // a hair under twice the margin: the 1 MB track does not fit
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return !e.Snapshot().Running })
	b := e.Snapshot().Books[0]
	if b.Skipped != 1 {
		t.Fatalf("skips: %+v", b)
	}
	if b.Phase != PhasePartial {
		t.Fatalf("phase: %+v", b)
	}
	if rec := library.LoadBooks(e.dir)["li_1"]; len(rec.Files) != 3 { // two tracks + cover
		t.Fatalf("record files: %+v", rec.Files)
	}
}

// TestLayout is task 3.2: the tree a 3-track book lands in, a single-file M4B's name, and the
// duplicate author+title getting (2).
func TestLayout(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": threeTracks(),
		"li_2": {title: "Wizards First Rule", author: "Terry Goodkind", tracks: []trackSpec{
			{size: 2000, codec: "mp3", ext: ".mp3"},
		}},
		"li_3": {title: "One Long File", author: "B", tracks: []trackSpec{
			{size: 2000, codec: "aac", ext: ".m4b"},
		}},
	}}
	e, _, _, card := openEngine(t, f)
	ctx := context.Background()
	e.Toggle(ctx, "li_1")
	e.Toggle(ctx, "li_2")
	e.Toggle(ctx, "li_3")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	base := filepath.Join(card, "Audiobooks", "Terry Goodkind", "Wizards First Rule")
	for _, name := range []string{
		"01 - Track 1.mp3", "02 - Track 2.mp3", "03 - Track 3.mp3", "cover.jpg"} {
		if _, err := os.Stat(filepath.Join(base, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	second := filepath.Join(card, "Audiobooks", "Terry Goodkind", "Wizards First Rule (2)")
	if _, err := os.Stat(filepath.Join(second, "01 - Track 1.mp3")); err != nil {
		t.Errorf("the duplicate's folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(card, "Audiobooks", "B", "One Long File", "One Long File.m4b")); err != nil {
		t.Errorf("the single-file M4B: %v", err)
	}
	books := library.LoadBooks(e.dir)
	if books["li_1"].Folder != base || books["li_2"].Folder != second {
		t.Fatalf("folders: %q and %q", books["li_1"].Folder, books["li_2"].Folder)
	}
}

// TestRemoveBook is task 3.3: the record's files go, unrelated files survive, the folders leave
// only when empty, and the record and the set entry drop.
func TestRemoveBook(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	e, _, _, card := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	base := filepath.Join(card, "Audiobooks", "Terry Goodkind", "Wizards First Rule")
	stray := filepath.Join(base, "notes.txt")
	if err := os.WriteFile(stray, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	authorStray := filepath.Join(card, "Audiobooks", "Terry Goodkind", "other.txt")
	if err := os.WriteFile(authorStray, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if msg := e.RemoveBook("li_1"); msg != "Removed Wizards First Rule" {
		t.Fatalf("remove said %q", msg)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Error("the unrelated file in the book folder did not survive")
	}
	if _, err := os.Stat(authorStray); err != nil {
		t.Error("the unrelated file in the author folder did not survive")
	}
	if _, err := os.Stat(filepath.Join(base, "01 - Track 1.mp3")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a recorded track survived the removal")
	}
	if len(library.LoadBooks(e.dir)) != 0 {
		t.Error("the record survived")
	}
	if len(e.Set()) != 0 {
		t.Error("the sync-set entry survived")
	}
	if msg := e.RemoveBook("li_none"); msg != "Not downloaded" {
		t.Fatalf("unknown: %q", msg)
	}
}

// TestCodecGate is task 4.1: the allowed tracks download, the refused ones are counted.
func TestCodecGate(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": {title: "Mixed", author: "A",
		tracks: []trackSpec{
			{size: 1000, codec: "mp3", ext: ".mp3"},
			{size: 1100, codec: "ogg", ext: ".ogg"},
			{size: 1200, codec: "mp3", ext: ".mp3"},
			{size: 1300, codec: "opus", ext: ".opus"},
		}}}}
	e, _, _, _ := openEngine(t, f)
	if msg := e.Toggle(context.Background(), "li_1"); msg != "Added to Sync · 2 tracks" {
		t.Fatalf("the toast counts the playable tracks: %q", msg)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	b := e.Snapshot().Books[0]
	if b.NotPlayable != 2 {
		t.Fatalf("not-playable: %+v", b)
	}
	books := library.LoadBooks(e.dir)
	if len(books["li_1"].Files) != 3 { // two tracks + cover
		t.Fatalf("files: %+v", books["li_1"].Files)
	}
}

// TestM4BGuard is task 4.2: over 15 h warns and adds; over 24 h takes a second press; a
// multi-file book never warns.
func TestM4BGuard(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Sixteen Hours", author: "A", dur: 16 * 3600,
			tracks: []trackSpec{{size: 2000, codec: "aac", ext: ".m4b"}}},
		"li_2": {title: "Thirty Hours", author: "A", dur: 30 * 3600,
			tracks: []trackSpec{{size: 2000, codec: "aac", ext: ".m4b"}}},
		"li_3": {title: "Thirty Hours, Files", author: "A", dur: 30 * 3600,
			tracks: []trackSpec{
				{size: 2000, codec: "aac", ext: ".m4b"},
				{size: 2100, codec: "aac", ext: ".m4b"},
				{size: 2200, codec: "aac", ext: ".m4b"},
			}},
	}}
	e, _, _, _ := openEngine(t, f)
	ctx := context.Background()

	if msg := e.Toggle(ctx, "li_1"); msg != "Added — long single-file M4B, may not play" {
		t.Fatalf("16 h: %q", msg)
	}
	if msg := e.Toggle(ctx, "li_2"); msg != "Over 24 hours — press again to download anyway" {
		t.Fatalf("30 h first press: %q", msg)
	}
	if len(e.Set()) != 1 {
		t.Fatalf("the first press added the book anyway: %v", e.Set())
	}
	if msg := e.Toggle(ctx, "li_2"); msg != "Added to Sync · 1 track" {
		t.Fatalf("30 h second press: %q", msg)
	}
	if msg := e.Toggle(ctx, "li_3"); msg != "Added to Sync · 3 tracks" {
		t.Fatalf("multi-file: %q", msg)
	}
}

// TestPermission is task 4.3: a user without the download permission selects nothing.
func TestPermission(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	e, _, app, card := openEngine(t, f)
	if err := library.SaveCredentials(app, library.Credentials{Server: "http://x",
		Token: "jwt", Username: "me", UserID: "usr_1", LibraryID: "lib1",
		LibraryName: "Books", NoDownload: true}); err != nil {
		t.Fatal(err)
	}
	st, err := library.Open(app, "test-agent", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e = New(st, app, card)
	if msg := e.Toggle(context.Background(), "li_1"); msg != "Your account can't download" {
		t.Fatalf("toggle: %q", msg)
	}
	if len(e.Set()) != 0 {
		t.Fatalf("the set took the book: %v", e.Set())
	}
	if err := e.Start(); err == nil {
		t.Fatal("Start with no permission succeeded")
	}
}

// TestHandDeleted is task 5.5's engine half: a folder deleted behind the app's back drops the
// record and the set entry when Downloaded opens.
func TestHandDeleted(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	e, _, _, card := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	if got := e.Downloaded(); len(got) != 1 {
		t.Fatalf("downloaded: %d rows", len(got))
	}
	if err := os.RemoveAll(filepath.Join(card, "Audiobooks", "Terry Goodkind")); err != nil {
		t.Fatal(err)
	}
	if got := e.Downloaded(); len(got) != 0 {
		t.Fatalf("the hand-deleted book stayed: %d rows", len(got))
	}
	if len(e.Set()) != 0 {
		t.Fatalf("the hand-deleted book's set entry stayed: %v", e.Set())
	}
}

// TestPauseResume holds a book between tracks and lets it go on (task 5.2's engine half): the
// track in flight finishes, no new one of that book starts while paused, and the queue ends
// with nothing else to do; resuming starts it again.
func TestPauseResume(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Slow", author: "A", tracks: []trackSpec{
			{size: 2000, codec: "mp3", ext: ".mp3"},
			{size: 2100, codec: "mp3", ext: ".mp3"},
			{size: 2200, codec: "mp3", ext: ".mp3"},
		}}}, slow: map[string]int{"li_1/2": 250}}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	// the second track's request is in flight: pause now, before it can finish
	waitFor(t, 5*time.Second, func() bool { return len(f.requests()) >= 2 })
	e.Pause("li_1")
	time.Sleep(400 * time.Millisecond) // the slow track had time to end; the third must not start
	if n := len(f.requests()); n != 2 {
		t.Fatalf("%d track requests while paused", n)
	}
	if b := e.Snapshot().Books[0]; b.Phase != PhasePaused {
		t.Fatalf("phase: %+v", b)
	}
	// nothing else to do: the queue ends by itself
	waitFor(t, 5*time.Second, func() bool { return !e.Snapshot().Running })
	e.Resume("li_1")
	waitDone(t, e)
	if n := len(f.requests()); n != 3 {
		t.Fatalf("after resume: %d requests", n)
	}
}

// TestPlanShapes is task 1.3: the plan over an empty book, a fully-downloaded book, and a
// partially-downloaded book.
func TestPlanShapes(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "No Tracks", author: "A", tracks: nil},
		"li_2": threeTracks(),
	}}
	e, _, _, card := openEngine(t, f)
	ctx := context.Background()

	// an empty sync set fails plainly
	if _, err := e.Plan(ctx); err == nil {
		t.Fatal("the plan over an empty set succeeded")
	}
	// an empty book plans no work and no folder
	e.set = []library.SyncEntry{{ItemID: "li_1"}}
	p, err := e.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Books) != 1 || p.Books[0].Bytes != 0 || len(p.Books[0].Tracks) != 0 {
		t.Fatalf("empty book plan: %+v", p.Books)
	}
	if p.Books[0].Folder != "" {
		t.Errorf("the empty book took a folder: %q", p.Books[0].Folder)
	}

	// a fully-downloaded book plans no bytes, and a hand-trimmed one plans only the gap
	e.set = []library.SyncEntry{{ItemID: "li_2"}}
	e.plan = nil // the set changed: the cached plan is out
	if _, err := e.Plan(ctx); err != nil {
		t.Fatal(err)
	}
	// pretend the first track landed: write its file and record it
	books := library.LoadBooks(e.dir)
	rec := books["li_2"]
	if rec == nil {
		t.Fatal("no record")
	}
	rec.Folder = BookFolder(card, rec.Author, rec.Title)
	target := TrackPath(rec.Folder, rec.Tracks[0], len(rec.Tracks))
	if err := os.MkdirAll(rec.Folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, pattern(0, rec.Tracks[0].Size), 0o644); err != nil {
		t.Fatal(err)
	}
	rec.Files = []string{target}
	books["li_2"] = rec
	if err := library.SaveBooks(e.dir, books); err != nil {
		t.Fatal(err)
	}
	e.plan = nil
	p, err = e.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bp := p.Books[0]
	if bp.OnCard != 1 || bp.Bytes != rec.Tracks[1].Size+rec.Tracks[2].Size {
		t.Fatalf("partial book plan: on=%d bytes=%d", bp.OnCard, bp.Bytes)
	}
	if len(bp.Tracks) != 2 {
		t.Fatalf("planned tracks: %d", len(bp.Tracks))
	}
	// a partial file counts toward the bytes: shorten the first track's partial
	partial := e.partialPath("li_2", 2)
	if err := os.MkdirAll(filepath.Dir(partial), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, pattern(0, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	e.plan = nil
	p, err = e.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.Books[0].Bytes != rec.Tracks[1].Size-100+rec.Tracks[2].Size {
		t.Fatalf("bytes with a partial: %d", p.Books[0].Bytes)
	}
	if p.Books[0].Tracks[0].Have != 100 {
		t.Fatalf("partial's have: %d", p.Books[0].Tracks[0].Have)
	}
}

// TestFinalizeFullPartial is the emulator-found bug: a partial already the track's whole size (an
// earlier pass died between the write and the rename) finishes into place without another ask,
// and the pick no longer mistakes it for done.
func TestFinalizeFullPartial(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	e, _, _, card := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	e.plan = nil
	if _, err := e.Plan(context.Background()); err != nil { // the record's folder, from the manifest
		t.Fatal(err)
	}
	rec := library.LoadBooks(e.dir)["li_1"]
	partial := e.partialPath("li_1", 1)
	if err := os.MkdirAll(filepath.Dir(partial), 0o755); err != nil {
		t.Fatal(err)
	}
	full := rec.Tracks[0]
	if err := os.WriteFile(partial, pattern(0, full.Size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	for _, r := range f.requests() {
		if r == "track li_1/1" {
			t.Fatal("the whole partial was fetched again")
		}
	}
	if _, err := os.Stat(filepath.Join(rec.Folder, "01 - Track 1.mp3")); err != nil {
		t.Fatalf("the partial never landed: %v", err)
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatal("the partial survived the finalize")
	}
	b := e.Snapshot().Books[0]
	if b.Phase != PhaseDone {
		t.Fatalf("phase: %+v", b)
	}
	_ = card
}

// TestCancelStopsAfterTheTrack is the toggle-off and per-book cancel's shape: the track in
// flight finishes, no new one starts, and the set drops the book.
func TestCancelStopsAfterTheTrack(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Doomed", author: "A", tracks: []trackSpec{
			{size: 2000, codec: "mp3", ext: ".mp3"},
			{size: 2100, codec: "mp3", ext: ".mp3"},
		}}}, slow: map[string]int{"li_1/1": 250}}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return len(f.requests()) >= 1 })
	e.Cancel("li_1") // mid-flight: the first track finishes, the second never starts
	waitFor(t, 5*time.Second, func() bool { return !e.Snapshot().Running })
	if n := len(f.requests()); n > 1 {
		t.Fatalf("%d track requests after the cancel", n)
	}
	if len(e.Set()) != 0 {
		t.Fatalf("the set kept the book: %v", e.Set())
	}
}

// TestCancelAll empties the set and stops the queue (the whole-queue Cancel).
func TestCancelAll(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	e.Toggle(context.Background(), "li_1") // and straight out again: the toggle's other half
	if msg := e.Toggle(context.Background(), "li_1"); msg != "Added to Sync · 3 tracks" {
		t.Fatalf("re-added: %q", msg)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	e.CancelAll()
	waitFor(t, 5*time.Second, func() bool { return !e.Snapshot().Running })
	if len(e.Set()) != 0 {
		t.Fatalf("the set kept books: %v", e.Set())
	}
	if s := library.LoadSync(e.dir); len(s) != 0 {
		t.Fatalf("sync.json kept entries: %v", s)
	}
}

// TestRestartNoDoubleWorker: Stop then a quick Start must not run two downloaders side by
// side — the retired worker has left before the new one touches anything, and the tracks still
// all land. The fake server counts the track answers served at once.
func TestRestartNoDoubleWorker(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Big Book", author: "A", tracks: []trackSpec{
			{size: 3000, codec: "mp3", ext: ".mp3"},
			{size: 4000, codec: "mp3", ext: ".mp3"},
			{size: 5000, codec: "mp3", ext: ".mp3"},
			{size: 6000, codec: "mp3", ext: ".mp3"},
		}},
	}}
	f.slow = map[string]int{"li_1/1": 250, "li_1/2": 250, "li_1/3": 250, "li_1/4": 250}
	e, _, _, _ := openEngine(t, f)
	ctx := context.Background()
	e.Toggle(ctx, "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, func() bool { return f.active.Load() > 0 })
	e.Stop()
	if err := e.Start(); err != nil { // the restart: the old worker is still leaving
		t.Fatal(err)
	}
	waitDone(t, e)
	if m := f.maxAct.Load(); m > 1 {
		t.Fatalf("%d track answers were served at once", m)
	}
	if b := e.Snapshot().Books[0]; b.Phase != PhaseDone {
		t.Fatalf("the restarted queue left the book %s", b.Phase)
	}
}

// TestRemoveCleansPartials: removing a book mid-download takes its partial with it — nothing
// of the book stays on the card, and the queue ends rather than writing for a ghost.
func TestRemoveCleansPartials(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"li_1": {title: "Slow Book", author: "A", tracks: []trackSpec{
			{size: 12 << 20, codec: "mp3", ext: ".mp3"}, // over the 8 MB checkpoint, so a partial stands mid-body
		}},
	}}
	f.trickle = map[string]int{"li_1/1": 15}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	partial := e.partialPath("li_1", 1)
	partials := filepath.Dir(partial)
	waitFor(t, 4*time.Second, func() bool {
		_, err := os.Stat(partial)
		return err == nil
	})
	if msg := e.RemoveBook("li_1"); msg == "Not downloaded" {
		t.Fatalf("remove refused a book with a partial: %q", msg)
	}
	// the runner may still be mid-write: give it a beat, then nothing of the book may remain
	waitFor(t, 4*time.Second, func() bool {
		_, err := os.Stat(partial)
		return os.IsNotExist(err)
	})
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatal("the partial survived the remove")
	}
	if files, _ := filepath.Glob(filepath.Join(partials, "li_1-*")); len(files) != 0 {
		t.Fatalf("partials left: %v", files)
	}
	if _, ok := e.Record("li_1"); ok {
		t.Fatal("the record survived the remove")
	}
	waitFor(t, 4*time.Second, func() bool { return !e.Snapshot().Running })
}

// TestReAddClearsFailures: a book cancelled after its tracks failed twice, then added again,
// must download — the old run's failures may not leave it silently unpickable.
func TestReAddClearsFailures(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": threeTracks()}}
	f.failN = map[string]int{"li_1/1": 2} // two 500s: the track fails, the book fails twice over
	e, _, _, _ := openEngine(t, f)
	ctx := context.Background()
	e.Toggle(ctx, "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, func() bool {
		b := e.Snapshot().Books
		return len(b) > 0 && b[0].Phase == PhaseFailed
	})
	e.Cancel("li_1")
	e.Toggle(ctx, "li_1") // added again: the attempts are forgotten
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
}

// TestLiveProgress: the bytes of the track in flight show in the snapshot — a single-file
// book's row must not sit at its opening percentage until the whole track is done. The track
// is over the 8 MB checkpoint, and its body trickles, so there is a mid-body moment to see.
func TestLiveProgress(t *testing.T) {
	f := &fke{books: map[string]bookSpec{"li_1": {title: "One File", author: "B",
		tracks: []trackSpec{{size: 12 << 20, codec: "mp3", ext: ".mp3"}}}}}
	f.trickle = map[string]int{"li_1/1": 8}
	e, _, _, _ := openEngine(t, f)
	e.Toggle(context.Background(), "li_1")
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, func() bool {
		b := e.Snapshot().Books[0]
		return b.Phase == PhaseActive && b.Have > 0 && b.Have < b.Total
	})
	waitDone(t, e)
	if b := e.Snapshot().Books[0]; b.Have != b.Total {
		t.Fatalf("have %d of %d at the end", b.Have, b.Total)
	}
}

// TestMP3PartsDownload: a long single-file M4B is planned and downloaded as the sidecar's MP3
// parts — no over-24h guard because the card gets MP3s — with exact part sizes resolved by HEAD,
// numbered MP3 card files, and the token only in the Authorization header.
func TestMP3PartsDownload(t *testing.T) {
	part1 := []byte(strings.Repeat("A", 3000))
	part2 := []byte(strings.Repeat("B", 4100))
	f := &fke{
		books: map[string]bookSpec{"li_long": {title: "Huge Book", author: "A", dur: 25 * 3600,
			tracks: []trackSpec{{size: 1000, codec: "aac", ext: ".m4b"}}}},
		sidecar: map[string]*sidecarBook{"li_long": {duration: 25 * 3600, parts: []sidecarPartSpec{
			{title: "Part One", start: 0, duration: 45000, planSize: 2900, data: part1},
			{title: "Part Two", start: 45000, duration: 45000, planSize: 4000, data: part2},
		}}},
	}
	e, _, app, _ := openEngine(t, f)
	ctx := context.Background()
	if msg := e.Toggle(ctx, "li_long"); msg != "Added to Sync · 2 tracks" {
		t.Fatalf("toggle toast: %q (a long M4B with MP3 parts must not warn)", msg)
	}
	rec := library.LoadBooks(app)["li_long"]
	if rec == nil || !rec.MP3Mode() || len(rec.Parts) != 2 {
		t.Fatalf("record after toggle: %+v", rec)
	}
	if rec.Parts[0].ContentURL != "/q2-audio/v1/items/li_long/parts/1.mp3" {
		t.Fatalf("part URL: %q", rec.Parts[0].ContentURL)
	}
	if rec.Parts[0].Size != 2900 {
		t.Fatalf("plan size not kept before download: %d", rec.Parts[0].Size)
	}
	plan, err := e.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Books) != 1 || len(plan.Books[0].Tracks) != 2 || plan.Books[0].SingleFile ||
		plan.Books[0].LongM4B || plan.Books[0].VeryLongM4B {
		t.Fatalf("plan: %+v", plan.Books)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	rec = library.LoadBooks(app)["li_long"]
	if rec == nil || len(rec.Parts) != 2 || len(rec.Files) != 3 { // two mp3s + cover.jpg
		t.Fatalf("record after download: %+v", rec)
	}
	if rec.Parts[0].Size != int64(len(part1)) || rec.Parts[1].Size != int64(len(part2)) {
		t.Fatalf("exact sizes not stored: %+v", rec.Parts)
	}
	for i, want := range []struct {
		name string
		data []byte
	}{{"01 - Part One.mp3", part1}, {"02 - Part Two.mp3", part2}} {
		path := filepath.Join(rec.Folder, want.name)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("card file %s: %v (files %v)", want.name, err, rec.Files)
		}
		if !bytes.Equal(got, want.data) {
			t.Errorf("%s bytes differ (part %d)", want.name, i+1)
		}
	}
	if reqs := f.requests(); len(reqs) != 0 {
		t.Errorf("original M4B track fetched instead of sidecar parts: %v", reqs)
	}
	logs, auths := f.sidecarRequests()
	if len(logs) == 0 {
		t.Fatal("sidecar was never asked")
	}
	for i, l := range logs {
		if strings.Contains(l, "token") || strings.Contains(l, "?") {
			t.Errorf("sidecar request URL carries a query: %q", l)
		}
		if strings.HasSuffix(l, "/q2-audio/healthz") {
			continue
		}
		if auths[i] != "Bearer jwt" {
			t.Errorf("sidecar request %q auth header %q", l, auths[i])
		}
	}
	hadHead := false
	for _, l := range logs {
		if strings.HasPrefix(l, "HEAD ") {
			hadHead = true
		}
	}
	if !hadHead {
		t.Error("no HEAD request to resolve exact part sizes")
	}
}
