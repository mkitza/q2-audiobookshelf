package main

// The sections' tests: a fake server with a small library (four books, one series of two, one
// podcast in progress, real JPEG covers), the app driven through the device socket the way the
// firmware would, and the wire watched for the queries and the covers.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2spot"
)

// browseFke is a stand-in server with fixtures for the sections. covers counts the cover asks by
// path; items counts the items asks' full query, last one first order in the map.
type browseFke struct {
	srv    *httptest.Server
	covers map[string]int
	Items  map[string]int // query -> asks, the Library/Series/Auth pages

	mu     stdsync.Mutex
	slow   map[string]int  // "/s/item/..." file → milliseconds to hold the answer
	served []string        // the track files handed out, in order
	marks  map[string]bool // PATCHed isFinished, per item

	secondLib  bool              // serve two book libraries (lib_b and lib_c)
	seriesBody string            // when set, the /series response instead of the default
	extraItems map[string]string // item id → expanded JSON, overrides item()
	libAsked   map[string]int    // library id → items asks
	progress   []string          // progress writes: "PATCH <id> <time>" or "BATCH <n>"
	batches    int               // batch flushes
}

func newBrowseFke(t *testing.T) *browseFke {
	t.Helper()
	f := &browseFke{covers: map[string]int{}, Items: map[string]int{},
		slow: map[string]int{}, marks: map[string]bool{}, libAsked: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/login":
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-1"}}`))
		case p == "/api/authorize":
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me"}}`))
		case p == "/status":
			fmt.Fprint(w, `{"app":"audiobookshelf","serverVersion":"2.38.0","isInit":true}`)
		case p == "/api/me/progress/batch/update":
			var updates []json.RawMessage
			json.NewDecoder(r.Body).Decode(&updates)
			f.mu.Lock()
			f.batches++
			f.progress = append(f.progress, "BATCH "+strconv.Itoa(len(updates)))
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(p, "/api/me/progress/"):
			id := strings.TrimPrefix(p, "/api/me/progress/")
			f.mu.Lock()
			f.marks[id] = r.Method == "PATCH"
			if r.Method == "PATCH" {
				var body struct {
					CurrentTime float64 `json:"currentTime"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				f.progress = append(f.progress, "PATCH "+id+" "+strconv.FormatFloat(body.CurrentTime, 'f', -1, 64))
			}
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(p, "/s/item/"):
			f.serveTrack(w, strings.TrimPrefix(p, "/s/item/"))
		case p == "/api/libraries":
			if f.secondLib {
				fmt.Fprint(w, `{"libraries":[{"id":"lib_b","name":"Audiobooks","mediaType":"book"},`+
					`{"id":"lib_c","name":"Audiobooks DE","mediaType":"book"},`+
					`{"id":"lib_p","name":"Podcasts","mediaType":"podcast"}]}`)
			} else {
				fmt.Fprint(w, `{"libraries":[{"id":"lib_b","name":"Audiobooks","mediaType":"book"}]}`)
			}
		case p == "/api/me/items-in-progress":
			w.Write([]byte(`[{` +
				`"libraryItem":{"id":"li_1","mediaType":"book","media":{"metadata":{` +
				`"title":"A Deepness in the Sky","authorName":"Vernor Vinge"},"duration":3600}},` +
				`"currentTime":11565,"progress":0.4325},` +
				`{"libraryItem":{"id":"li_9","mediaType":"podcast","media":{"metadata":` +
				`{"title":"Some Show"}}},"currentTime":30,"progress":0.1}]}`))
		case strings.HasSuffix(p, "/items"):
			f.mu.Lock()
			f.Items[r.URL.RawQuery]++
			if i := strings.Index(p, "/api/libraries/"); i == 0 {
				if j := strings.Index(p[len("/api/libraries/"):], "/items"); j > 0 {
					f.libAsked[p[len("/api/libraries/"):len("/api/libraries/")+j]]++
				}
			}
			f.mu.Unlock()
			f.items(w, r.URL.Query().Get("page"))
		case strings.HasSuffix(p, "/series"):
			f.series(w, r.URL.Query().Get("page"))
		case p == "/api/libraries/lib_b/authors":
			// sent unsorted: the app sorts
			fmt.Fprint(w, `{"authors":[{"id":"aut_3","name":"Cixin Liu","numBooks":1},`+
				`{"id":"aut_1","name":"Alice North","numBooks":2},`+
				`{"id":"aut_2","name":"Becky Chambers","numBooks":1}]}`)
		case strings.HasSuffix(p, "/search"):
			f.search(w, r.URL.Query().Get("q"))
		case strings.HasPrefix(p, "/api/items/") && strings.HasSuffix(p, "/cover"):
			f.mu.Lock()
			f.covers[p]++
			f.mu.Unlock()
			if strings.Contains(p, "li_4") { // li_4's cover fails: the row stays plain
				w.WriteHeader(http.StatusNotFound)
				return
			}
			jpegRow(w)
		case strings.HasPrefix(p, "/api/authors/") && strings.HasSuffix(p, "/image"):
			f.mu.Lock()
			f.covers[p]++
			f.mu.Unlock()
			jpegRow(w)
		case strings.HasPrefix(p, "/api/series/") && strings.HasSuffix(p, "/image"):
			f.mu.Lock()
			f.covers[p]++
			f.mu.Unlock()
			jpegRow(w)
		case strings.HasPrefix(p, "/api/items/"):
			f.item(w, strings.TrimPrefix(p, "/api/items/"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// jpegRow is one tiny coloured JPEG, as a server's 64 px cover would be.
func jpegRow(w http.ResponseWriter) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 90, G: 60, B: 140, A: 255})
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	jpeg.Encode(w, img, nil)
}

// items is the library's items, page by query: page 0 two plain books and a fold, page 1 one
// plain book, later pages empty.
func (f *browseFke) items(w http.ResponseWriter, page string) {
	w.Header().Set("Content-Type", "application/json")
	switch page {
	case "", "0":
		fmt.Fprint(w, `{"results":[`+
			`{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"A Fire Upon the Deep",`+
			`"authorName":"Vernor Vinge"},"duration":36000,"size":300000000}},`+
			`{"id":"li_2","mediaType":"book","media":{"metadata":{"title":"Borges and Me",`+
			`"authorName":"Alice North"},"duration":18000,"size":150000000}},`+
			`{"id":"li_3","mediaType":"book","collapsedSeries":{"id":"ser_1","name":"Expanse",`+
			`"numBooks":3}}]}`)
	case "1":
		fmt.Fprint(w, `{"results":[{"id":"li_4","mediaType":"book",`+
			`"media":{"metadata":{"title":"Contact","authorName":"Cixin Liu"},`+
			`"duration":20000,"size":200000000}}]}`)
	default:
		fmt.Fprint(w, `{"results":[]}`)
	}
}

// series is the library's series: page 0 Expanse with its two books, later pages empty.
func (f *browseFke) series(w http.ResponseWriter, page string) {
	w.Header().Set("Content-Type", "application/json")
	if f.seriesBody != "" {
		if page != "0" && page != "" {
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		fmt.Fprint(w, f.seriesBody)
		return
	}
	if page != "0" && page != "" {
		fmt.Fprint(w, `{"results":[]}`)
		return
	}
	fmt.Fprint(w, `{"results":[{"id":"ser_1","name":"Expanse","numBooks":2,"totalDuration":`+
		`54000,"books":[`+
		`{"id":"li_5","mediaType":"book","media":{"metadata":{"title":"Leviathan Wakes",`+
		`"authorName":"James Corey"},"duration":27000}},`+
		`{"id":"li_6","mediaType":"book","media":{"metadata":{"title":"Caliban's War",`+
		`"authorName":"James Corey"},"duration":27000}}]}]}`)
}

// search answers the term's books, one with a matchKey, then a series.
func (f *browseFke) search(w http.ResponseWriter, q string) {
	w.Header().Set("Content-Type", "application/json")
	if q != "fire" {
		fmt.Fprint(w, `{"book":[],"series":[]}`)
		return
	}
	fmt.Fprint(w, `{"book":[{"libraryItem":{"id":"li_1","mediaType":"book","media":{`+
		`"metadata":{"title":"A Fire Upon the Deep","authorName":"Vernor Vinge"},`+
		`"duration":36000}},"matchKey":"title"},`+
		`{"libraryItem":{"id":"li_7","mediaType":"book","media":{"metadata":{`+
		`"title":"The Fireman","authorName":"Joe Hill"},"duration":40000}},`+
		`"matchKey":"authors"}],"series":[{"series":{"id":"ser_1","name":"Expanse"},`+
		`"matchKey":"series"}]}`)
}

// serveTrack is one track file's bytes, a deterministic pattern, with an optional hold per file
// (the slow map) so a test can catch the queue mid-track. The engine checks the size only.
func (f *browseFke) serveTrack(w http.ResponseWriter, file string) {
	key := "/" + file
	f.mu.Lock()
	f.served = append(f.served, key)
	slow := f.slow[key]
	f.mu.Unlock()
	if slow > 0 {
		time.Sleep(time.Duration(slow) * time.Millisecond)
	}
	// the size the manifest promises for this file
	size := int64(300000)
	if strings.Contains(file, "t2") {
		size = 310000
	}
	buf := make([]byte, 64<<10)
	for i := range buf {
		buf[i] = byte(i % 251)
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	for left := size; left > 0; {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return
		}
		left -= n
	}
}

// servedTracks is the track files handed out so far, in order.
func (f *browseFke) servedTracks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.served...)
}

// item is one item expanded, with the user's progress and the chapters li_1 and li_2 carry.
func (f *browseFke) item(w http.ResponseWriter, id string) {
	w.Header().Set("Content-Type", "application/json")
	if body, ok := f.extraItems[id]; ok {
		fmt.Fprint(w, body)
		return
	}
	switch id {
	case "li_5", "li_6":
		f.downloadable(w, id)
	case "li_1":
		fmt.Fprint(w, `{"id":"li_1","mediaType":"book","media":{"duration":36000,"size":`+
			`300000000,"metadata":{"title":"A Fire Upon the Deep","subtitle":"A novel",`+
			`"authors":[{"id":"aut_1","name":"Vernor Vinge"}],`+
			`"narrators":[{"name":"Peter Ganim"}],`+
			`"series":[{"name":"Zones of Thought","sequence":"1","id":"ser_2"}],`+
			`"publishedYear":"1992","publisher":"Tor",`+
			`"description":"Deep space. A story of two civilizations."},`+
			`"chapters":[`+
			`{"id":0,"start":0,"end":1800,"title":"Mrs. Ospa"},`+
			`{"id":1,"start":1800,"end":3600,"title":"The Blight"}]},`+
			`"userMediaProgress":{"currentTime":11565,"progress":0.4325,"duration":36000}}`)
	case "li_2":
		var chs []string
		for i := 0; i < 55; i++ {
			chs = append(chs, fmt.Sprintf(`{"id":%d,"start":%d,"end":%d,"title":"Chapter %d"}`,
				i, i*300, (i+1)*300, i+1))
		}
		fmt.Fprint(w, `{"id":"li_2","mediaType":"book","media":{"duration":16500,"metadata":`+
			`{"title":"Borges and Me"},"chapters":[`+strings.Join(chs, ",")+`]}}`)
	case "li_8":
		f.downloadable(w, id)
	case "li_9":
		// Two tracks and two chapters that line up (chapter 2 sits at track 2's offset),
		// for the chapter press's queue start.
		fmt.Fprint(w, `{"id":"li_9","mediaType":"book","media":{"duration":600,`+
			`"metadata":{"title":"The Chemist","authorName":"Stephen White"},`+
			`"tracks":[`+
			`{"index":1,"duration":300,"startOffset":0,"title":"Part One",`+
			`"contentUrl":"/s/item/li_9/t1.mp3",`+
			`"metadata":{"filename":"t1.mp3","ext":".mp3","size":300000}},`+
			`{"index":2,"duration":300,"startOffset":300,"title":"Part Two",`+
			`"contentUrl":"/s/item/li_9/t2.mp3",`+
			`"metadata":{"filename":"t2.mp3","ext":".mp3","size":310000}}],`+
			`"audioFiles":[`+
			`{"index":1,"filename":"t1.mp3","ext":".mp3","size":300000,"codec":"mp3",`+
			`"mimeType":"audio/mpeg"},`+
			`{"index":2,"filename":"t2.mp3","ext":".mp3","size":310000,"codec":"mp3",`+
			`"mimeType":"audio/mpeg"}],`+
			`"chapters":[`+
			`{"id":0,"start":0,"end":300,"title":"Part One"},`+
			`{"id":1,"start":300,"end":600,"title":"Part Two"}]}}`)
	default:
		fmt.Fprint(w, `{"id":"`+id+`","mediaType":"book","media":{"metadata":{`+
			`"title":"A book"},"chapters":[]}}`)
	}
}

// li_8 is the downloadable book: two small mp3 tracks with their sizes and urls, the shape a
// real manifest carries (audioFiles naming each track's codec).
func (f *browseFke) downloadable(w http.ResponseWriter, id string) {
	fmt.Fprint(w, `{"id":"`+id+`","mediaType":"book","updatedAt":1733500000000,`+
		`"media":{"duration":600,"size":610000,"metadata":{`+
		`"title":"Small Gods","authorName":"Terry Pratchett"},`+
		`"tracks":[`+
		`{"index":1,"duration":300,"startOffset":0,"title":"Track 1",`+
		`"contentUrl":"/s/item/`+id+`/t1.mp3",`+
		`"metadata":{"filename":"t1.mp3","ext":".mp3","size":300000}},`+
		`{"index":2,"duration":300,"startOffset":300,"title":"Track 2",`+
		`"contentUrl":"/s/item/`+id+`/t2.mp3",`+
		`"metadata":{"filename":"t2.mp3","ext":".mp3","size":310000}}],`+
		`"audioFiles":[`+
		`{"index":1,"filename":"t1.mp3","ext":".mp3","size":300000,"codec":"mp3",`+
		`"mimeType":"audio/mpeg"},`+
		`{"index":2,"filename":"t2.mp3","ext":".mp3","size":310000,"codec":"mp3",`+
		`"mimeType":"audio/mpeg"}]}}`)
}

// signedApp is an app with credentials on the card pointing at fke, checked against it, so the
// sections serve at once.
func signedApp(t *testing.T, fke *browseFke) *app {
	t.Helper()
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: fke.srv.URL,
		Token: "jwt-1", Username: "me", UserID: "usr_9", LibraryID: "lib_b",
		LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	return a
}

// artPath is a row cover's file, as the firmware would look for it.
func artPath(a *app, uri, context string) string {
	return a.art.File(library.Key(uri, context))
}

func artHave(t *testing.T, a *app, uri, context string) bool {
	t.Helper()
	b, err := os.ReadFile(artPath(a, uri, context))
	if err != nil {
		return false
	}
	cfg, err := jpeg.Decode(strings.NewReader(string(b)))
	if err != nil {
		return false
	}
	return cfg.Bounds().Max.X == 64
}

// TestSectionsReply is task 3.1: the signed-in root is an ordinary wheel-selected list menu
// naming the sections, each opening its page; a section's page leads with a search row.
func TestSectionsReply(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	r := a.device(q2spot.Request{ID: "1", Op: "menu"})
	if r.Message != "" || len(r.Rows) != 7 {
		t.Fatalf("root must be a plain list menu, not section tabs: %+v", r)
	}
	for i, want := range []string{"Continue", "Library", "Series", "Authors", "Downloaded", "Downloads", "Settings"} {
		row := r.Rows[i]
		if row.Kind != "list" || row.URI != "menu" || row.Title != want ||
			row.Context != strings.ToLower(want) {
			t.Errorf("section %d: %+v", i, row)
		}
	}
	// a section's page leads with the search row (here Continue's, the fake's one book)
	c := a.device(q2spot.Request{ID: "2", Op: "menu", Args: []string{"continue"}})
	if len(c.Rows) < 2 || c.Rows[0].Kind != "search" {
		t.Fatalf("continue page: %+v", c)
	}
	if c.Rows[1].Kind != "list" || c.Rows[1].URI != "book" {
		t.Errorf("continue rows: %+v", c.Rows[1])
	}
}

// TestContinuePodcasts is task 3.4: the podcast in progress never becomes a row, and the book's
// detail is `Author · 43% · at 3:12:45`.
func TestContinuePodcasts(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	c := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"continue"}})
	// the search row, then the one book
	if len(c.Rows) != 2 {
		t.Fatalf("rows: %+v", c.Rows)
	}
	row := c.Rows[1]
	if row.Title != "A Deepness in the Sky" {
		t.Errorf("title %q", row.Title)
	}
	if !strings.Contains(row.Subtitle, "Vernor Vinge · 43% · at 3:12:45") {
		t.Errorf("subtitle %q", row.Subtitle)
	}
	if row.Context != "li_1" {
		t.Errorf("context %q", row.Context)
	}
}

// TestLibraryQuery is task 3.2: the default view sorts by addedAt desc; a sort and a filter
// choice change the wire, and a changed view drops the page cache.
func TestLibraryQuery(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"library"}})
	asked := ""
	for q := range fke.Items {
		asked = q
	}
	for _, want := range []string{"sort=media.addedAt", "desc=1", "collapseseries=1", "page=0",
		"minified=1", "limit=50"} {
		if !strings.Contains(asked, want) {
			t.Errorf("query %q lacks %q", asked, want)
		}
	}
	// sort by title
	a.device(q2spot.Request{ID: "2", Op: "libsortset", Args: []string{"title"}})
	a.device(q2spot.Request{ID: "3", Op: "menu", Args: []string{"library"}})
	asked = ""
	for q := range fke.Items {
		if strings.Contains(q, "sort=media.metadata.title") {
			asked = q
		}
	}
	if asked == "" || !strings.Contains(asked, "page=0") {
		t.Errorf("no title-sorted page ask: %q", asked)
	}
	// filter to finished, still title-sorted
	a.device(q2spot.Request{ID: "4", Op: "libfilterset",
		Args: []string{"progress." + b64("finished")}})
	delete(fke.Items, asked)
	a.device(q2spot.Request{ID: "5", Op: "menu", Args: []string{"library"}})
	asked = ""
	for q := range fke.Items {
		if strings.Contains(q, "filter=progress.") {
			asked = q
		}
	}
	for _, want := range []string{"sort=media.metadata.title",
		"filter=progress." + urlQueryEscape(b64("finished"))} {
		if !strings.Contains(asked, want) {
			t.Errorf("query %q lacks %q", asked, want)
		}
	}
}

var stdB64 = base64.StdEncoding

func b64(s string) string { return stdB64.EncodeToString([]byte(s)) }

// urlQueryEscape is what the wire carries: url.Values.Encode escapes the base64's = and +.
func urlQueryEscape(s string) string { return url.QueryEscape(s) }

// TestLibraryPaging is task 3.2: a full page carries the pages cursor, a short one doesn't, More…
// past ten pages says the v1 stop, and the fold is a series row.
func TestLibraryPaging(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	p0 := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"library"}})
	// search, sort, filter, three rows
	if len(p0.Rows) != 6 {
		t.Fatalf("page 0: %+v", p0.Rows)
	}
	// the fold: a series row with the series' name, its own cover source
	fold := p0.Rows[5]
	if fold.URI != "seriesbooks" || fold.Context != "ser_1" ||
		!strings.Contains(fold.Title, "Expanse") {
		t.Errorf("fold row: %+v", fold)
	}
	// page 1: the last book, no pages cursor
	p1 := a.device(q2spot.Request{ID: "2", Op: "menu", Args: []string{"library", "1"}})
	if p1.Message != "" || p1.Cursor != "" {
		t.Errorf("page 1 carries a cursor: %+v", p1)
	}
	if len(p1.Rows) != 1 || p1.Rows[0].Context != "li_4" {
		t.Fatalf("page 1 rows: %+v", p1.Rows)
	}
	// past the v1 cap: the words, no cursor
	cap := a.device(q2spot.Request{ID: "3", Op: "menu", Args: []string{"library", "10"}})
	if len(cap.Rows) != 1 || !strings.Contains(cap.Rows[0].Title, "500") {
		t.Fatalf("cap page: %+v", cap)
	}
}

// TestLibrarySortFilterRows is task 3.2's row shapes: the sort page marks the choice now standing,
// and the Filter row's subtitle names the filter.
func TestLibrarySortFilterRows(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	sp := a.device(q2spot.Request{ID: "1", Op: "libsort"})
	if len(sp.Rows) != 3 || sp.Message != "refresh" {
		t.Fatalf("sort page: %+v", sp)
	}
	if sp.Rows[0].Subtitle != "Now" {
		t.Errorf("default mark: %+v", sp.Rows[0])
	}
	r := a.device(q2spot.Request{ID: "2", Op: "libsortset", Args: []string{"year"}})
	if !strings.Contains(r.Message, "year") {
		t.Errorf("sort toast: %q", r.Message)
	}
	sp = a.device(q2spot.Request{ID: "3", Op: "libsort"})
	if sp.Rows[0].Subtitle != "" || sp.Rows[2].Subtitle != "Now" {
		t.Errorf("marks after the change: %+v", sp.Rows)
	}
	fp := a.device(q2spot.Request{ID: "4", Op: "libfilter"})
	if len(fp.Rows) != 4 || fp.Rows[0].Subtitle != "Now" {
		t.Fatalf("filter page: %+v", fp)
	}
	// the Library's Filter row names the standing filter
	lib := a.device(q2spot.Request{ID: "5", Op: "menu", Args: []string{"library"}})
	if lib.Rows[2].Title != "Filter" || lib.Rows[2].Subtitle != "All" {
		t.Errorf("filter row: %+v", lib.Rows[2])
	}
}

// TestSeriesSection is task 3.3: the series list, its detail line, the books in the server's
// order, and the fold's cover from the series image.
func TestSeriesSection(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	sp := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"series"}})
	if len(sp.Rows) != 2 || sp.Rows[0].Kind != "search" {
		t.Fatalf("series page: %+v", sp)
	}
	row := sp.Rows[1]
	if row.URI != "seriesbooks" || row.Context != "ser_1" ||
		!strings.Contains(row.Subtitle, "2 books") {
		t.Fatalf("series row: %+v", row)
	}
	// the books, in the server's order
	bp := a.device(q2spot.Request{ID: "2", Op: "seriesbooks", Args: []string{"ser_1"}})
	if len(bp.Rows) != 2 || bp.Rows[0].Title != "Leviathan Wakes" ||
		bp.Rows[1].Title != "Caliban's War" {
		t.Fatalf("series books: %+v", bp.Rows)
	}
	// the fold's cover came from the series image, the series row's key
	if !artHave(t, a, "seriesbooks", "ser_1") {
		t.Error("no series cover file")
	}
}

// TestAuthorsSection is task 3.3's second half: name-sorted, windowed with page rows, an author's
// press asking the author-filtered items.
func TestAuthorsSection(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	ap := a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"authors"}})
	// search row, then the three sorted authors
	if len(ap.Rows) != 4 || ap.Rows[1].Title != "Alice North" ||
		ap.Rows[2].Title != "Becky Chambers" || ap.Rows[3].Title != "Cixin Liu" {
		t.Fatalf("authors page: %+v", ap.Rows)
	}
	if !strings.Contains(ap.Rows[1].Subtitle, "2 books") {
		t.Errorf("author subtitle %q", ap.Rows[1].Subtitle)
	}
	// the author's press: the author-filtered items, newest first
	ab := a.device(q2spot.Request{ID: "2", Op: "authorbooks", Args: []string{"aut_1"}})
	if len(ab.Rows) == 0 {
		t.Fatal("no author books")
	}
	q := ""
	for k := range fke.Items {
		if strings.Contains(k, "filter=authors.") {
			q = k
		}
	}
	if !strings.Contains(q, urlQueryEscape(b64("aut_1"))) {
		t.Errorf("author filter missing: %q", q)
	}
	// the author's portrait was fetched under the row's key
	if !artHave(t, a, "authorbooks", "aut_1") {
		t.Error("no author image file")
	}
	// a windowed list: seed more authors than one window holds
	// (the fake's three stay put; the window math is checked with the chapters' page rows below,
	// and here only that no page rows appear for a short list)
	for _, row := range ap.Rows {
		if row.Kind == "page" {
			t.Errorf("page row on a short list: %+v", row)
		}
	}
}

// TestBookPage is task 4.1: one item fetch draws the metadata, the progress, the links and the
// chapters' row.
func TestBookPage(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	bp := a.device(q2spot.Request{ID: "1", Op: "book", Args: []string{"li_1"}})
	joined := ""
	for _, row := range bp.Rows {
		joined += row.Title + " | " + row.Subtitle + "\n"
	}
	for _, want := range []string{"A novel", "by Vernor Vinge", "Read by Peter",
		"Zones of Thought", "Book 1", "More by Vernor", "43% — at 3:12:45",
		"Chapters", "2 chapters", "1992", "Tor"} {
		if !strings.Contains(joined, want) {
			t.Errorf("book page lacks %q:\n%s", want, joined)
		}
	}
	// the chapter list, numbered, at its start
	cp := a.device(q2spot.Request{ID: "2", Op: "chapters", Args: []string{"li_1"}})
	if len(cp.Rows) != 2 || !strings.Contains(cp.Rows[0].Title, "01 · Mrs. Ospa") ||
		cp.Rows[0].Subtitle != "0:00:00" || cp.Rows[1].Subtitle != "0:30:00" {
		t.Fatalf("chapters: %+v", cp.Rows)
	}
	// a long chapter list is windowed with page rows
	cp = a.device(q2spot.Request{ID: "3", Op: "chapters", Args: []string{"li_2"}})
	if len(cp.Rows) != 49 { // 48 chapters + Next page
		t.Fatalf("chapters window: %d rows", len(cp.Rows))
	}
	if last := cp.Rows[48]; last.Kind != "page" || last.URI != "next" || last.Context != "48" {
		t.Errorf("next row: %+v", last)
	}
	cp = a.device(q2spot.Request{ID: "4", Op: "chapters", Args: []string{"li_2", "48"}})
	if len(cp.Rows) != 8 || cp.Rows[7].Kind != "page" || cp.Rows[7].URI != "prev" {
		t.Fatalf("chapters tail: %+v", cp.Rows)
	}
	if !strings.Contains(cp.Rows[0].Title, "49 · Chapter 49") {
		t.Errorf("tail's first chapter: %+v", cp.Rows[0])
	}
}

// TestSearchSection is task 4.2: books with what matched, series after, the box refilled with the
// term, and the unreachable server's words.
func TestSearchSection(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	sp := a.device(q2spot.Request{ID: "1", Op: "search", Args: []string{"fire"}})
	if len(sp.Rows) != 4 || sp.Rows[0].Kind != "search" {
		t.Fatalf("search page: %+v", sp.Rows)
	}
	if sp.Rows[0].Position != "fire" {
		t.Errorf("prefill %q", sp.Rows[0].Position)
	}
	if sp.Rows[1].Title != "A Fire Upon the Deep" ||
		!strings.Contains(sp.Rows[1].Subtitle, "matched title") {
		t.Errorf("book row: %+v", sp.Rows[1])
	}
	if sp.Rows[2].Title != "The Fireman" ||
		!strings.Contains(sp.Rows[2].Subtitle, "matched author") {
		t.Errorf("book row: %+v", sp.Rows[2])
	}
	if sp.Rows[3].URI != "seriesbooks" || sp.Rows[3].Title != "Expanse" {
		t.Errorf("series row: %+v", sp.Rows[3])
	}
	// nothing found
	sp = a.device(q2spot.Request{ID: "2", Op: "search", Args: []string{"zzz"}})
	if len(sp.Rows) != 2 || !strings.Contains(sp.Rows[1].Title, "Nothing found") {
		t.Fatalf("empty search: %+v", sp)
	}
	// the server gone: the term stays in the box, the words say why
	fke.srv.Close()
	sp = a.device(q2spot.Request{ID: "3", Op: "search", Args: []string{"fire"}})
	if len(sp.Rows) != 2 || sp.Rows[0].Position != "fire" ||
		!strings.Contains(sp.Rows[1].Title, "unreachable") {
		t.Fatalf("offline search: %+v", sp)
	}
}

// TestCoversOnRows is task 3.6: covers land in the art cache under the rows' keys before the reply
// comes, a failed cover leaves the row plain and is not asked for again.
func TestCoversOnRows(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)
	// Continue's book cover
	a.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"continue"}})
	if !artHave(t, a, "book", "li_1") {
		t.Fatal("no cover for the in-progress book")
	}
	// the Library's books and the fold's series cover
	a.device(q2spot.Request{ID: "2", Op: "menu", Args: []string{"library"}})
	if !artHave(t, a, "book", "li_1") || !artHave(t, a, "book", "li_2") {
		t.Error("no covers for the library's books")
	}
	if !artHave(t, a, "seriesbooks", "ser_1") {
		t.Error("no cover for the fold")
	}
	// a failed cover: no file, no second ask (li_4's cover answers 404)
	a2 := signedApp(t, fke)
	a2.device(q2spot.Request{ID: "1", Op: "menu", Args: []string{"library", "1"}})
	a2.device(q2spot.Request{ID: "2", Op: "menu", Args: []string{"library", "1"}})
	if _, err := os.Stat(artPath(a2, "book", "li_4")); err == nil {
		t.Error("a failed cover has a file")
	}
	if got := fke.covers["/api/items/li_4/cover"]; got != 1 {
		t.Errorf("the failed cover was asked %d times, want once", got)
	}
}
