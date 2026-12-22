// absfake is a stand-in Audiobookshelf server for checking the app on the emulator (or a laptop),
// where no real server is at hand. It serves the endpoints the app reads (api.audiobookshelf.org,
// as PLAN §3 distills them) with a small library of fixtures: six books, one of them a folded
// series, one in progress, one finished; one series of three; two authors; chapters; search; and
// 64 px JPEG covers drawn on the spot, a different colour each.
//
//	go run ./contrib/emulator/absfake -addr :8099
//
// From the emulator's point of view the host running it is 10.0.2.2, so the app signs in to
// http://10.0.2.2:8099 (or pre-seeded credentials do). Every request is logged on one line, so
// the emulator's work is readable from the host.
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// media is a book's media object, closed.
func media(id, title, author, series, seq string, dur float64, size int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"metadata":{"title":%q,"subtitle":"The %s Tapes","authorName":%q,`, title, title, author)
	fmt.Fprintf(&b, `"authors":[{"id":"auth_%s","name":%q}],"narrators":[{"name":"Sam Dillon"}],`, id, author)
	if series != "" {
		fmt.Fprintf(&b, `"series":[{"id":%q,"name":%q,"sequence":%q}],`, series, seriesName(series), seq)
	}
	fmt.Fprintf(&b, `"publisher":"Riverside","publishedYear":"1994","description":"A long story, read well."},`)
	fmt.Fprintf(&b, `"coverPath":"/metadata/items/%s/cover.jpg","numTracks":12,"size":%d,"duration":%v}`, id, size, dur)
	return b.String()
}

// item is a minified library item, closed. extra goes inside, before the close (progress).
func item(id, title, author, series, seq string, dur float64, size int64, extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"id":%q,"mediaType":"book","libraryId":"lib1","path":"/books/%s","media":%s%s}`,
		id, id, media(id, title, author, series, seq, dur, size), extra)
}

func seriesName(id string) string {
	if id == "ser_1" {
		return "Sword of Truth"
	}
	return "The Long Earth"
}

// books are the library's six, one a folded series, the first in progress.
func books() []string {
	return []string{
		item("li_1", "Wizard's First Rule", "Terry Goodkind", "ser_1", "1", 36000, 1<<30, ""),
		item("li_2", "Stone of Tears", "Terry Goodkind", "ser_1", "2", 39600, 1<<30, ""),
		`{"id":"li_3","mediaType":"book","collapsedSeries":{"id":"ser_2","name":"The Long Earth","numBooks":3},` +
			`"media":` + media("li_3", "The Long Earth", "Terry Pratchett", "", "", 25200, 1<<29) + `}`,
		item("li_4", "The Name of the Wind", "Patrick Rothfuss", "", "", 64800, 2<<30, ""),
		item("li_5", "A Wizard of Earthsea", "Ursula K. Le Guin", "", "", 25200, 1<<29, ""),
		item("li_6", "The Hobbit", "J. R. R. Tolkien", "", "", 32400, 1<<30, ""),
	}
}

func join(parts []string) string { return strings.Join(parts, ",") }

// progress is the user's place in Wizard's First Rule: 43% in, 3:25:45 listened.
func progress() string {
	return `{"duration":36000,"currentTime":12345.5,"progress":0.43,"isFinished":false}`
}

func chapters(dur float64, n int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		start := dur / float64(n) * float64(i)
		fmt.Fprintf(&b, `{"id":%d,"start":%v,"end":%v,"title":"Chapter %d — The Road"}`, i, start, dur/float64(n)*float64(i+1), i+1)
	}
	b.WriteString("]")
	return b.String()
}

// expandedItem is the detail page's item: the media gains its chapters, tracks and audioFiles,
// the item the progress.
func expandedItem() string {
	m := strings.Replace(media("li_1", "Wizard's First Rule", "Terry Goodkind", "ser_1", "1", 36000, 1<<30),
		`"duration":36000}`, `"duration":36000,"chapters":`+chapters(36000, 12)+`}`, 1)
	tr, af := tracksIn("li_1", 36000, nTracks(36000))
	m = m[:strings.LastIndex(m, "}")] + `,"tracks":[` + tr + `],"audioFiles":[` + af + `]}`
	return `{"id":"li_1","mediaType":"book","libraryId":"lib1","path":"/books/li_1","media":` +
		m + `,"userMediaProgress":` + progress() + `}`
}

// expandedItemFor is any other book's detail page: its minified shape with chapters, tracks and
// audioFiles inserted.
func expandedItemFor(id string) string {
	dur := 32400.0
	var it string
	for _, cand := range books() {
		if strings.Contains(cand, `"`+id+`"`) {
			it = cand
			break
		}
	}
	if it == "" {
		it = `{"id":"` + id + `","mediaType":"book","media":` +
			media(id, "A Book", "An Author", "", "", dur, 1<<30) + `}`
	}
	tr, af := tracksIn(id, dur, nTracks(dur))
	it = strings.Replace(it, `}}`, `,"chapters":`+chapters(dur, 8)+
		`,"tracks":[`+tr+`],"audioFiles":[`+af+`]}}`, 1)
	return it
}

func cover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/items/"), "/cover")
	id = strings.TrimSuffix(strings.TrimPrefix(id, "/api/authors/"), "/image")
	hue := 0
	for _, c := range id {
		hue += int(c)
	}
	// the size the asker wants: rows take 64, the downloader's cover.jpg takes 400
	px := 64
	if n, err := strconv.Atoi(r.URL.Query().Get("width")); err == nil && n > 0 && n <= 1000 {
		px = n
	}
	im := image.NewRGBA(image.Rect(0, 0, px, px))
	for y := 0; y < px; y++ {
		for x := 0; x < px; x++ {
			im.Set(x, y, color.RGBA{uint8(hue * 7 % 255), uint8(y * 255 / px), uint8(x * 255 / px), 0xff})
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	jpeg.Encode(w, im, nil)
}

// The download side: every book carries tracks of trackSize bytes, served as a deterministic
// pattern that honours Range, so a resume lands byte-for-byte where the cut left off.

var trackSize = flag.Int("tracksize", 2<<20, "bytes per served track")

// slowms holds each 64 KB chunk for a moment: a rate limit, so a track takes long enough for a
// pause to catch it mid-flight (12 ms ≈ 5 MB/s).
var slowms = flag.Int("slowms", 0, "milliseconds to hold each 64 KB chunk")

// tracksIn is a book's track list and its audioFiles, the manifest's download half. n tracks of
// *trackSize bytes each; the content urls go to /s/item/<id>/t<i>.mp3.
func tracksIn(id string, dur float64, n int) (string, string) {
	var tr, af strings.Builder
	for i := 1; i <= n; i++ {
		if i > 1 {
			tr.WriteString(",")
			af.WriteString(",")
		}
		name := fmt.Sprintf("t%d.mp3", i)
		fmt.Fprintf(&tr, `{"index":%d,"duration":%v,"startOffset":%v,"title":"Track %d",`+
			`"contentUrl":"/s/item/%s/%s","metadata":{"filename":%q,"ext":".mp3","size":%d}}`,
			i, dur/float64(n), dur/float64(n)*float64(i-1), i, id, name, name, *trackSize)
		fmt.Fprintf(&af, `{"index":%d,"filename":%q,"ext":".mp3","size":%d,"codec":"mp3",`+
			`"mimeType":"audio/mpeg"}`, i, name, *trackSize)
	}
	return tr.String(), af.String()
}

// nTracks is how many tracks a book of this duration carries (4 for most books here).
func nTracks(dur float64) int {
	if dur >= 60000 {
		return 8
	}
	return 4
}

// serveTrack answers /s/item/<id>/<file> with the deterministic pattern, honouring Range the way
// the engine's resume needs: a `bytes=N-` head answers 206 with the bytes from N on.
func serveTrack(w http.ResponseWriter, r *http.Request, path string) {
	if h := r.Header.Get("Range"); h != "" {
		log.Printf("  range %s", h) // the resume's evidence
	}
	size := int64(*trackSize)
	// the file's own index makes each track's pattern distinct
	seed := 0
	for _, c := range path {
		seed = seed*10 + int(c-'0')
	}
	buf := make([]byte, 64<<10)
	pattern := func(i int64) byte {
		return byte((i*7 + int64(seed)*13) % 251)
	}
	off := int64(0)
	if h := r.Header.Get("Range"); h != "" {
		var start int64
		if _, err := fmt.Sscanf(h, "bytes=%d-", &start); err == nil && start >= 0 && start < size {
			off = start
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, size-1, size))
		w.WriteHeader(http.StatusPartialContent)
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Accept-Ranges", "bytes")
	for left := size - off; left > 0; {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		for i := int64(0); i < n; i++ {
			buf[i] = pattern(off + i)
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return // the reader hung up mid-track, as a pause or a kill causes
		}
		left -= n
		off += n
		if *slowms > 0 {
			time.Sleep(time.Duration(*slowms) * time.Millisecond)
		}
	}
}

func main() {
	addr := flag.String("addr", ":8099", "the address to serve on")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		log.Printf("%s %s", r.Method, p+r.URL.RawQuery)
		switch {
		case p == "/login" && r.Method == "POST":
			fmt.Fprint(w, `{"user":{"id":"usr_9","username":"listener","token":"fake-token-for-the-emulator"}}`)
		case p == "/api/authorize":
			fmt.Fprint(w, `{"user":{"id":"usr_9","username":"listener"}}`)
		case p == "/api/me":
			fmt.Fprint(w, `{"id":"usr_9","username":"listener",`+
				`"permissions":{"download":true,"update":false,"delete":false}}`)
		case strings.HasPrefix(p, "/api/me/progress/"):
			log.Printf("  mark %s finished=%v", strings.TrimPrefix(p, "/api/me/progress/"),
				r.Method == "PATCH")
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(p, "/s/item/"):
			serveTrack(w, r, strings.TrimPrefix(p, "/s/item/"))
		case p == "/api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"lib1","name":"Audiobooks","mediaType":"book"},`+
				`{"id":"lib2","name":"Podcasts","mediaType":"podcast"}]}`)
		case p == "/api/libraries/lib1/items":
			fmt.Fprintf(w, `{"results":[%s],"total":6,"page":0}`, join(books()))
		case p == "/api/libraries/lib1/series":
			fmt.Fprint(w, `{"results":[`+
				`{"id":"ser_1","name":"Sword of Truth","numBooks":2,"totalDuration":75600,`+
				`"books":[`+join(books()[:2])+`]},`+
				`{"id":"ser_2","name":"The Long Earth","numBooks":1,"totalDuration":25200,`+
				`"books":[`+books()[2]+`]}],"total":2,"page":0,"numPages":1}`)
		case p == "/api/libraries/lib1/authors":
			fmt.Fprint(w, `{"authors":[{"id":"auth_Good","name":"Terry Goodkind","numBooks":2},`+
				`{"id":"auth_Roth","name":"Patrick Rothfuss","numBooks":1},`+
				`{"id":"auth_LeGu","name":"Ursula K. Le Guin","numBooks":1}]}`)
		case p == "/api/libraries/lib1/search":
			fmt.Fprint(w, `{"book":[{"libraryItem":`+books()[0]+`,"matchKey":"title"}],`+
				`"series":[{"series":{"id":"ser_1","name":"Sword of Truth","totalDuration":75600},"matchKey":"name"}],`+
				`"tags":[],"narrators":[]}`)
		case strings.HasSuffix(p, "/cover") || strings.HasSuffix(p, "/image"):
			cover(w, r)
		case p == "/api/items/li_1":
			fmt.Fprint(w, expandedItem())
		case strings.HasPrefix(p, "/api/items/"):
			id := strings.TrimPrefix(p, "/api/items/")
			fmt.Fprint(w, expandedItemFor(id))
		case p == "/api/me/items-in-progress":
			fmt.Fprint(w, `[{"libraryItem":`+books()[0]+`,"currentTime":12345.5,"progress":0.43},`+
				`{"libraryItem":{"id":"li_9","mediaType":"podcast","libraryId":"lib2",`+
				`"media":{"metadata":{"title":"Some Podcast","authorName":"Nobody"},`+
				`"duration":1800}},"currentTime":60,"progress":0.5}]`)
		default:
			log.Printf("  (unhandled)")
			http.NotFound(w, r)
		}
	})
	log.Printf("absfake on %s — a small Audiobookshelf for the emulator", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}
