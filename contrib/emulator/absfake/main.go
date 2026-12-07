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
	"strings"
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

// expandedItem is the detail page's item: the media gains its chapters, the item the progress.
func expandedItem() string {
	m := strings.Replace(media("li_1", "Wizard's First Rule", "Terry Goodkind", "ser_1", "1", 36000, 1<<30),
		`"duration":36000}`, `"duration":36000,"chapters":`+chapters(36000, 12)+`}`, 1)
	return `{"id":"li_1","mediaType":"book","libraryId":"lib1","path":"/books/li_1","media":` +
		m + `,"userMediaProgress":` + progress() + `}`
}

// expandedItemFor is any other book's detail page: its minified shape with chapters inserted.
func expandedItemFor(id string) string {
	dur := 32400.0
	for _, it := range books() {
		if strings.Contains(it, `"`+id+`"`) {
			return strings.Replace(it, `}}`, `,"chapters":`+chapters(dur, 8)+`}}`, 1)
		}
	}
	return `{"id":"` + id + `","mediaType":"book","media":` +
		strings.TrimSuffix(media(id, "A Book", "An Author", "", "", dur, 1<<30), "}") +
		`,"chapters":` + chapters(dur, 8) + `}`
}

func cover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/items/"), "/cover")
	id = strings.TrimSuffix(strings.TrimPrefix(id, "/api/authors/"), "/image")
	hue := 0
	for _, c := range id {
		hue += int(c)
	}
	im := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			im.Set(x, y, color.RGBA{uint8(hue * 7 % 255), uint8(y * 4), uint8(x * 4), 0xff})
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	jpeg.Encode(w, im, nil)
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
