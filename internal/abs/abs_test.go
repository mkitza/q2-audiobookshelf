package abs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const agent = "q2-audiobookshelf/0.2.0 (test)"

// server is a fake Audiobookshelf: handler sees every request; the client points at it.
func server(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s
}

func client(t *testing.T, s *httptest.Server) *Client {
	t.Helper()
	c, err := New(s.URL, "tok-123", agent, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestHeadersOnEveryRequest asserts the Authorization header and the User-Agent on API requests
// of every shape (task 1.1), and that the token is nowhere but the header.
func TestHeadersOnEveryRequest(t *testing.T) {
	var seen []string
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		if got := r.Header.Get("Authorization"); got != "Bearer tok-123" {
			t.Errorf("%s: Authorization %q", r.URL.Path, got)
		}
		if got := r.Header.Get("User-Agent"); got != agent {
			t.Errorf("%s: User-Agent %q", r.URL.Path, got)
		}
		if r.URL.RawQuery != "" && strings.Contains(r.URL.RawQuery, "token") {
			t.Errorf("%s: the token leaked into the query: %s", r.URL.Path, r.URL.RawQuery)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/login"):
			w.Write([]byte(`{"user":{"id":"usr_1","username":"me","token":"jwt"}}`))
		case strings.HasSuffix(r.URL.Path, "/libraries"):
			w.Write([]byte(`{"libraries":[{"id":"lib_1","name":"Books","mediaType":"book"}]}`))
		case strings.Contains(r.URL.Path, "/items"):
			w.Write([]byte(`{"results":[]}`))
		default:
			w.Write([]byte(`{}`))
		}
	})
	c := client(t, s)
	ctx := context.Background()
	if _, err := c.Libraries(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Items(ctx, "lib_1", ItemsQuery{Sort: SortTitle, Collapse: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Item(ctx, "li_1"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"/api/libraries", "/api/libraries/lib_1/items", "/api/items/li_1"} {
		if i >= len(seen) || seen[i] != want {
			t.Fatalf("request %d was %q, want %q (all: %q)", i, seen[i], want, seen)
		}
	}
}

// TestNew checks the address rules: http and https both accepted, the rest refused, a path
// prefix kept.
func TestNew(t *testing.T) {
	for _, addr := range []string{"https://abs.example.com", "http://192.168.1.10:13378",
		" https://abs.example.com/ ", "https://host.example/abs/"} {
		if _, err := New(addr, "t", agent, time.Second); err != nil {
			t.Errorf("New(%q): %v", addr, err)
		}
	}
	for _, addr := range []string{"ftp://x", "", "https://"} {
		if _, err := New(addr, "t", agent, time.Second); err == nil {
			t.Errorf("New(%q) was accepted", addr)
		}
	}
	// scheme-less addresses are http: the T9 box makes typing a scheme a chore, and a home server
	// is nearly always plain http
	c, _ := New("10.0.0.5:13378", "t", agent, time.Second)
	if c == nil || !c.Plain() || c.base != "http://10.0.0.5:13378" {
		t.Errorf("scheme-less: %+v", c)
	}
	c, _ = New("abs.example.com", "t", agent, time.Second)
	if c == nil || !c.Plain() || c.base != "http://abs.example.com" {
		t.Errorf("bare host: %+v", c)
	}
	c, _ = New("host.example/abs", "t", agent, time.Second)
	if c == nil || c.base != "http://host.example/abs" {
		t.Errorf("bare host and path: %+v", c)
	}
	c, _ = New("https://host.example/abs/", "t", agent, time.Second)
	if c.base != "https://host.example/abs" {
		t.Errorf("base %q", c.base)
	}
	if c.Plain() {
		t.Errorf("Plain on https")
	}
	if c, _ := New("http://host.example", "t", agent, time.Second); !c.Plain() {
		t.Errorf("Plain on http")
	}
}

func TestMediaURL(t *testing.T) {
	c, _ := New("https://abs.example.com", "a b/c", agent, time.Second)
	got := c.MediaURL("/s/item/li_1/track 01.mp3")
	if got != "https://abs.example.com/s/item/li_1/track%2001.mp3?token=a+b%2Fc" {
		t.Errorf("MediaURL = %q", got)
	}
}

// TestLogin covers ok, wrong credentials, and the rate-limit rule: one retry after the wait, then
// stop (task 1.2).
func TestLogin(t *testing.T) {
	old := loginRetryWait
	loginRetryWait = time.Millisecond
	t.Cleanup(func() { loginRetryWait = old })
	limited := 0

	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Username, Password string }
		json.NewDecoder(r.Body).Decode(&body)
		switch body.Password {
		case "good":
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-1"}}`))
		case "bad":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"Invalid user"}`))
		case "limited":
			limited++
			if limited == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-2"}}`))
		default:
			w.WriteHeader(http.StatusTooManyRequests)
		}
	})
	ctx := context.Background()
	if _, err := Login(ctx, s.URL, "me", "good", agent, time.Second); err != nil {
		t.Fatalf("good login: %v", err)
	}
	_, err := Login(ctx, s.URL, "me", "bad", agent, time.Second)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("bad login: %v", err)
	}
	lr, err := Login(ctx, s.URL, "me", "limited", agent, time.Second)
	if err != nil {
		t.Fatalf("rate-limited login: %v", err)
	}
	if lr.User.Token != "jwt-2" {
		t.Fatalf("token %q", lr.User.Token)
	}
	// always limited: two requests, then stop
	count := 0
	s2 := server(t, func(w http.ResponseWriter, r *http.Request) { count++; w.WriteHeader(http.StatusTooManyRequests) })
	if _, err := Login(ctx, s2.URL, "me", "x", agent, time.Second); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("always-limited: %v", err)
	}
	if count != 2 {
		t.Fatalf("the rate-limited login tried %d times, want 2", count)
	}
}

// TestLoginNoToken refuses a login whose reply carries no token.
func TestLoginNoToken(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"user":{}}`)) })
	if _, err := Login(context.Background(), s.URL, "u", "p", agent, time.Second); !errors.Is(err, ErrAuth) {
		t.Fatalf("err %v", err)
	}
}

// TestAuthorizeFallback is the JWT-era servers (2.26+): /api/authorize is gone (a plain 404) and
// the token's user comes from /api/me instead, the same fields. A server that still has
// /api/authorize answers from it.
func TestAuthorizeFallback(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/authorize":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("Cannot GET /api/authorize"))
		case "/api/me":
			w.Write([]byte(`{"id":"usr_9","username":"anja","permissions":{"download":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c, _ := New(s.URL, "jwt-1", agent, time.Second)
	ar, err := c.Authorize(context.Background())
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if ar.User.ID != "usr_9" || ar.User.Username != "anja" {
		t.Fatalf("the fallback's user %+v", ar.User)
	}

	s2 := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/authorize" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"user":{"id":"usr_1","username":"markus"}}`))
	})
	c2, _ := New(s2.URL, "jwt-1", agent, time.Second)
	ar, err = c2.Authorize(context.Background())
	if err != nil {
		t.Fatalf("old endpoint: %v", err)
	}
	if ar.User.ID != "usr_1" || ar.User.Username != "markus" {
		t.Fatalf("the old endpoint's user %+v", ar.User)
	}
}

// TestDecodeIgnoresUnknownFields feeds fixtures carrying extra and renamed fields and checks the
// app reads what it knows (task 1.3).
func TestDecodeIgnoresUnknownFields(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/items"):
			w.Write([]byte(`{"results":[
				{"id":"li_1","mediaType":"book","ino":"999","libraryId":"lib_1","path":"/x",
				 "media":{"id":"m1","metadata":{"title":"Wizard's First Rule","authorName":"Terry Goodkind",
				 "extra":{"a":1},"cover":"nope"},"duration":36000.5,"size":123456789,"tracks":[{"junk":true}]},
				 "userMediaProgress":null,"oldField":"gone"},
				{"id":"li_2","mediaType":"book","collapsedSeries":{"id":"ser_1","name":"Sword of Truth","numBooks":9,"zzz":1},
				 "media":{"metadata":{"title":"Book 1","authorName":"Terry Goodkind"}}}]}`))
		case strings.HasSuffix(r.URL.Path, "/series"):
			w.Write([]byte(`{"results":[{"id":"ser_1","name":"Sword of Truth","books":[{"id":"li_1","mediaType":"book"}],
			 "totalDuration":123456.7,"whatever":[1,2]}],"total":1,"page":0,"alien":{"deep":[true]}}`))
		default:
			w.Write([]byte(`{}`))
		}
	})
	c := client(t, s)
	ctx := context.Background()
	items, err := c.Items(ctx, "lib_1", ItemsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("%d items", len(items))
	}
	i := items[0]
	if i.Title() != "Wizard's First Rule" || len(i.Authors()) != 1 || i.Authors()[0] != "Terry Goodkind" {
		t.Errorf("item 1: %q %q", i.Title(), i.Authors())
	}
	if i.Media.Duration != 36000.5 || i.Media.Size != 123456789 {
		t.Errorf("item 1 media: %v %v", i.Media.Duration, i.Media.Size)
	}
	if items[1].Collapsed == nil || items[1].Collapsed.Name != "Sword of Truth" || items[1].Collapsed.NumBooks != 9 {
		t.Errorf("collapsed series: %+v", items[1].Collapsed)
	}
	if items[1].Title() != "Sword of Truth" {
		t.Errorf("folded title %q", items[1].Title())
	}
	sl, err := c.Series(ctx, "lib_1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(sl.Results) != 1 || sl.Results[0].Name != "Sword of Truth" || len(sl.Results[0].Books) != 1 {
		t.Errorf("series: %+v", sl)
	}
}

// TestItemQueries asserts the query each ask puts on the wire (task 1.3): paging, sorts, the
// progress filter's Base64-then-URL encoding, collapseseries, minified=1.
func TestItemQueries(t *testing.T) {
	var last string
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.RawQuery
		w.Write([]byte(`{"results":[]}`))
	})
	c := client(t, s)
	ctx := context.Background()
	// The asks one by one, each asserted, since url.Values.Encode sorts keys:
	check := func(q ItemsQuery, want string) {
		t.Helper()
		if _, err := c.Items(ctx, "lib_1", q); err != nil {
			t.Fatal(err)
		}
		if last != want {
			t.Errorf("query %q, want %q", last, want)
		}
	}
	check(ItemsQuery{}, "desc=1&limit=50&minified=1&page=0&sort=media.addedAt")
	check(ItemsQuery{Sort: SortTitle, Page: 3}, "limit=50&minified=1&page=3&sort=media.metadata.title")
	check(ItemsQuery{Sort: SortYear}, "desc=1&limit=50&minified=1&page=0&sort=media.metadata.publishedYear")
	check(ItemsQuery{Filter: ProgressFilter("in-progress")},
		"desc=1&filter=progress.aW4tcHJvZ3Jlc3M%3D&limit=50&minified=1&page=0&sort=media.addedAt")
	if got := ProgressFilter("finished"); got != "progress."+base64.StdEncoding.EncodeToString([]byte("finished")) {
		t.Errorf("ProgressFilter(finished) = %q", got)
	}
	check(ItemsQuery{Filter: AuthorFilter("auth_1")},
		"desc=1&filter=authors.YXV0aF8x&limit=50&minified=1&page=0&sort=media.addedAt")
}

// TestSeriesAuthorsSearchItem asserts each endpoint's shape and query (task 1.3).
func TestSeriesAuthorsSearchItem(t *testing.T) {
	var last string
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.RawQuery
		switch {
		case strings.HasSuffix(r.URL.Path, "/authors"):
			w.Write([]byte(`{"authors":[{"id":"auth_1","name":"Terry Goodkind","numBooks":12,"imagePath":"/x"}]}`))
		case strings.Contains(r.URL.Path, "/search"):
			if r.URL.Query().Get("minified") != "1" {
				t.Errorf("search without minified=1: %s", last)
			}
			w.Write([]byte(`{"book":[{"libraryItem":{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Stone"}}},
			 "matchKey":"author"}],"series":[{"series":{"id":"ser_2","name":"Sword"},"matchKey":"name"}],"tags":[],"narrators":[]}`))
		case strings.Contains(r.URL.Path, "/api/items/"):
			w.Write([]byte(`{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Stone","authors":[{"id":"auth_1","name":"Terry Goodkind"}],
			 "narrators":["Sam"],"series":[{"name":"Sword","sequence":"1"}],"publisher":"Tor","publishedYear":"1994",
			 "description":"A book."},"chapters":[{"id":0,"start":0,"end":120.5,"title":"Ch 1"}],"size":9},
			 "userMediaProgress":{"duration":36000,"currentTime":1111.5,"progress":0.43,"isFinished":false}}`))
		}
	})
	c := client(t, s)
	ctx := context.Background()
	ars, err := c.Authors(ctx, "lib_1")
	if err != nil || len(ars) != 1 || ars[0].NumBooks != 12 {
		t.Fatalf("authors: %v %v", ars, err)
	}
	sr, err := c.Search(ctx, "lib_1", "sword")
	if err != nil || len(sr.Books) != 1 || sr.Books[0].Item.Title() != "Stone" || sr.Books[0].MatchKey != "author" {
		t.Fatalf("search books: %+v %v", sr, err)
	}
	if len(sr.Series) != 1 || sr.Series[0].Series.ID != "ser_2" || sr.Series[0].Series.Name != "Sword" {
		t.Fatalf("search series: %+v", sr.Series)
	}
	it, err := c.Item(ctx, "li_1")
	if err != nil {
		t.Fatal(err)
	}
	if it.Media.Metadata.PublishedYear != "1994" || it.Media.Metadata.Publisher != "Tor" {
		t.Errorf("detail: %+v", it.Media.Metadata)
	}
	if len(it.Media.Chapters) != 1 || it.Media.Chapters[0].Title != "Ch 1" {
		t.Errorf("chapters: %+v", it.Media.Chapters)
	}
	if it.Progress == nil || it.Progress.Progress != 0.43 || it.Progress.CurrentTime != 1111.5 {
		t.Errorf("progress: %+v", it.Progress)
	}
	if len(it.Media.Metadata.Authors.People) != 1 || it.Media.Metadata.Authors.People[0].ID != "auth_1" {
		t.Errorf("authors: %+v", it.Media.Metadata.Authors)
	}
	if it.Media.Metadata.Narrators.Names()[0] != "Sam" {
		t.Errorf("narrators: %+v", it.Media.Metadata.Narrators)
	}
}

// TestItemsInProgress covers both shapes the server may send: a wrapper with libraryItem, and a
// bare item carrying its progress. A podcast in the reply is skipped (task 1.3).
func TestItemsInProgress(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"libraryItem":{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Stone"}}},
			 "currentTime":1111.5,"progress":0.43},
			{"id":"li_2","mediaType":"podcast","media":{"metadata":{"title":"Pod"}}},
			{"id":"li_3","mediaType":"book","media":{"metadata":{"title":"Stone 2"}},
			 "userMediaProgress":{"currentTime":60,"progress":0.1}}]`))
	})
	c := client(t, s)
	ips, err := c.ItemsInProgress(context.Background(), 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 2 {
		t.Fatalf("%d in progress: %+v", len(ips), ips)
	}
	if ips[0].Item.ID != "li_1" || ips[0].At != 1111.5 || ips[0].Pct != 0.43 {
		t.Errorf("entry 1: %+v", ips[0])
	}
	if ips[1].Item.ID != "li_3" || ips[1].At != 60 || ips[1].Pct != 0.1 {
		t.Errorf("entry 2: %+v", ips[1])
	}
}

// TestItemsInProgressLibraryItems is the 2.26-and-later shape (found live on server 2.38): the
// endpoint wraps bare items in {"libraryItems":…} with no position on them, and the positions
// come from /api/me/progress joined by the item id. A podcast drops out; an item the progress
// list has no row for keeps a zero position; progress rows for absent items are ignored.
func TestItemsInProgressLibraryItems(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me/items-in-progress":
			w.Write([]byte(`{"libraryItems":[
				{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Stone"}}},
				{"id":"li_2","mediaType":"podcast","media":{"metadata":{"title":"Pod"}}},
				{"id":"li_3","mediaType":"book","media":{"metadata":{"title":"Stone 2"}}}]}`))
		case "/api/me/progress":
			w.Write([]byte(`{"mediaProgress":[
				{"libraryItemId":"li_1","currentTime":15623.7,"progress":0.21},
				{"libraryItemId":"li_3","currentTime":0,"progress":0},
				{"libraryItemId":"li_9","currentTime":5,"progress":0.01}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := client(t, s)
	ips, err := c.ItemsInProgress(context.Background(), 25)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 2 {
		t.Fatalf("%d in progress: %+v", len(ips), ips)
	}
	if ips[0].Item.ID != "li_1" || ips[0].At != 15623.7 || ips[0].Pct != 0.21 {
		t.Errorf("entry 1: %+v", ips[0])
	}
	if ips[1].Item.ID != "li_3" || ips[1].At != 0 || ips[1].Pct != 0 {
		t.Errorf("entry 2: %+v", ips[1])
	}
}

// TestCover asserts the cover ask (64 px, format=jpeg — never WebP) and its bytes; a 404 is
// ErrNotFound, so the row stays plain (task 1.4).
func TestCover(t *testing.T) {
	var last string
	jpeg := []byte("\xff\xd8\xff\xe0fakejpeg")
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.RawQuery
		if strings.Contains(r.URL.Path, "/nope/cover") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(jpeg)
	})
	c := client(t, s)
	got, err := c.Cover(context.Background(), "li_1")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(jpeg) {
		t.Errorf("cover bytes")
	}
	for _, want := range []string{"format=jpeg", "width=64", "height=64"} {
		if !strings.Contains(last, want) {
			t.Errorf("cover query %q lacks %q", last, want)
		}
	}
	if _, err := c.Cover(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: %v", err)
	}
}

// TestOffline is a connection refused: ErrOffline with the reason kept.
func TestOffline(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := s.URL
	s.Close() // the port is closed now
	c, err := New(url, "t", agent, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Libraries(context.Background())
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(err.Error(), "connect") {
		t.Errorf("no reason in %q", err.Error())
	}
}

// TestTrackStreamIgnoresAPITimeout: the media client has no whole-transfer deadline, so a
// stream that trickles on for longer than the API's timeout still completes — that deadline
// would cut exactly the big tracks a slow link needs minutes for. The stall guard is awake but
// patient: the gaps between the chunks sit well under it.
func TestTrackStreamIgnoresAPITimeout(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 10; i++ {
			w.Write([]byte("0123456789"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	c, err := New(s.URL, "tok-123", agent, 500*time.Millisecond) // the API's timeout, short
	if err != nil {
		t.Fatal(err)
	}
	c.idle = 400 * time.Millisecond // the stall guard awake but patient
	body, status, err := c.TrackStream(context.Background(), "/s/item/li_1/t1.mp3", 0)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer body.Close()
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	all, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(all) != 100 {
		t.Fatalf("got %d bytes, want 100", len(all))
	}
}

// TestTrackStreamStallCut: a server that stops sending is cut by the stall guard — the read
// ends with the context's error instead of hanging on the radio's socket all day.
func TestTrackStreamStallCut(t *testing.T) {
	release := make(chan struct{})
	defer close(release) // lets the handler goroutine finish whenever the cut lands
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("01234567"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-release // the stall: nothing more is ever sent
	})
	c, err := New(s.URL, "tok-123", agent, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.idle = 300 * time.Millisecond
	body, _, err := c.TrackStream(context.Background(), "/s/item/li_1/t1.mp3", 0)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer body.Close()
	buf := make([]byte, 16)
	n, err := body.Read(buf)
	if err != nil || n != 8 {
		t.Fatalf("first read: %d, %v", n, err)
	}
	start := time.Now()
	_, err = body.Read(buf)
	if err == nil {
		t.Fatal("the stalled read never ended")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the stall's error: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the stall took %v to cut", time.Since(start))
	}
}

// TestTrackStreamCallerCancel: the caller's context still ends the stream, stall guard or not.
func TestTrackStreamCallerCancel(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // the server holds the body open until the client hangs up
	})
	c, err := New(s.URL, "tok-123", agent, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	body, _, err := c.TrackStream(ctx, "/s/item/li_1/t1.mp3", 0)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer body.Close()
	cancel()
	buf := make([]byte, 16)
	if _, err := body.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("read after cancel: %v", err)
	}
}

// TestSetProgressPlainOK: Audiobookshelf 2.38 answers PATCH /api/me/progress/:id with
// 200 text/plain "OK" instead of the progress JSON. That is a delivered write with no stamp.
func TestSetProgressPlainOK(t *testing.T) {
	var got string
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/api/me/progress/li_1" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		var body map[string]float64
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("body: %v", err)
		}
		got = fmt.Sprintf("%.0f/%.0f/%.2f", body["duration"], body["currentTime"], body["progress"])
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("OK"))
	})
	c := client(t, s)
	stamp, err := c.SetProgress(context.Background(), "li_1", 3000, 1500, 0.5)
	if err != nil {
		t.Fatalf("plain OK: %v", err)
	}
	if stamp != 0 {
		t.Errorf("stamp %d, want 0", stamp)
	}
	if got != "3000/1500/0.50" {
		t.Errorf("body %q", got)
	}
}

// TestSetProgressJSON keeps the older server shape working: the reply's lastUpdate is returned.
func TestSetProgressJSON(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"lastUpdate":1700000000123,"currentTime":1500}`))
	})
	c := client(t, s)
	stamp, err := c.SetProgress(context.Background(), "li_1", 3000, 1500, 0.5)
	if err != nil {
		t.Fatalf("JSON reply: %v", err)
	}
	if stamp != 1700000000123 {
		t.Errorf("stamp %d", stamp)
	}
}

// TestSetProgressUnreadable: a 200 answer that is neither OK nor the progress JSON is an error,
// so the caller parks the position as pending rather than mistaking it for delivery.
func TestSetProgressUnreadable(t *testing.T) {
	s := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("nope"))
	})
	c := client(t, s)
	if _, err := c.SetProgress(context.Background(), "li_1", 3000, 1500, 0.5); err == nil {
		t.Fatal("unreadable reply was taken as delivered")
	}
}
