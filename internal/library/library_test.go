package library

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/abs"
)

func atoi(s string) (int, error) { return strconv.Atoi(s) }

// jpeg64 is a small valid JPEG, as a server's cover answer.
func jpeg64(t *testing.T) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			im.Set(x, y, color.RGBA{byte(x * 4), byte(y * 4), 0x40, 0xff})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, im, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestArtKey is the firmware's cover-file name: FNV-1a 32 over uri, a tab, context.
func TestArtKey(t *testing.T) {
	if got := Key("uri", "ctx"); got != "46847299" {
		t.Errorf("Key = %q", got)
	}
}

// TestArtGet covers a cover's whole-file write, a failure leaving the row plain and remembered,
// and the budget evicting the oldest (task 1.4).
func TestArtGet(t *testing.T) {
	dir := t.TempDir()
	a, err := NewArt(dir, 4096)
	if err != nil {
		t.Fatal(err)
	}
	jpg := jpeg64(t)
	key := Key("li_1", "art:li_1")
	if !a.Get(context.Background(), key, func() ([]byte, error) { return jpg, nil }) {
		t.Fatal("the cover fetch failed")
	}
	st, err := os.Stat(a.File(key))
	if err != nil || st.Size() == 0 {
		t.Fatalf("no file: %v", err)
	}
	if !a.Have(key) || a.Get(context.Background(), key, func() ([]byte, error) {
		t.Error("fetched again with the file in place")
		return nil, nil
	}) != true {
		t.Fatal("the second ask re-fetched")
	}
	// a failure: no file, the row plain, and not asked again
	fails := 0
	key2 := Key("li_2", "art:li_2")
	for i := 0; i < 2; i++ {
		if a.Get(context.Background(), key2, func() ([]byte, error) {
			fails++
			return nil, errors.New("the server said 404")
		}) {
			t.Fatal("a failed fetch reported a cover")
		}
	}
	if fails != 1 {
		t.Fatalf("the failed cover was asked %d times", fails)
	}
	if _, err := os.Stat(a.File(key2)); !os.IsNotExist(err) {
		t.Fatal("a failed cover left a file")
	}
	// an undecodable answer counts as no cover
	key3 := Key("li_3", "art:li_3")
	if a.Get(context.Background(), key3, func() ([]byte, error) { return []byte("not a picture"), nil }) {
		t.Fatal("an undecodable answer reported a cover")
	}
	// a 200x200 answer: the firmware takes none of it
	big := image.NewRGBA(image.Rect(0, 0, 200, 200))
	var bb bytes.Buffer
	jpeg.Encode(&bb, big, nil)
	key4 := Key("li_4", "art:li_4")
	if a.Get(context.Background(), key4, func() ([]byte, error) { return bb.Bytes(), nil }) {
		t.Fatal("an oversized cover reported a cover")
	}
	// the budget: the oldest file goes when the next would push past it
	a2, _ := NewArt(dir, 1024)
	for i := 0; i < 4; i++ {
		k := fmt.Sprintf("k%d", i)
		if !a2.Get(context.Background(), Key(k, "art:"+k), func() ([]byte, error) { return jpg, nil }) {
			t.Fatalf("cover %d failed", i)
		}
	}
	files, _ := os.ReadDir(dir)
	if len(files) > 2 {
		t.Errorf("%d files past a 1 KB budget", len(files))
	}
}

// TestCredentialsRoundTrip saves, loads and clears (task 2.4's storage half).
func TestCredentialsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadCredentials(dir); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("empty: %v", err)
	}
	c := Credentials{Server: "https://abs.example.com", Token: "jwt", Username: "me",
		UserID: "usr_1", LibraryID: "lib_1", LibraryName: "Books"}
	if err := SaveCredentials(dir, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCredentials(dir)
	if err != nil || got != c {
		t.Fatalf("got %+v, %v", got, err)
	}
	// a corrupt file is no credentials, not a crash
	if err := os.WriteFile(filepath.Join(dir, "credentials"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCredentials(dir); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("corrupt: %v", err)
	}
	if err := ClearCredentials(dir); err != nil {
		t.Fatal(err)
	}
	if err := ClearCredentials(dir); err != nil { // gone already: still fine
		t.Fatal(err)
	}
	if _, err := LoadCredentials(dir); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("cleared: %v", err)
	}
}

// openStore opens a store against a fake server with the credentials already saved.
func openStore(t *testing.T, dir string, s *httptest.Server, token string) *Store {
	t.Helper()
	if err := SaveCredentials(dir, Credentials{Server: s.URL, Token: token, Username: "me",
		UserID: "usr_1", LibraryID: "lib_1", LibraryName: "Books"}); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir, agent2, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	st.TTL = 0 // the tests set their own window
	return st
}

const agent2 = "q2-audiobookshelf/0.2.0 (test)"

// TestStoreCache is the one-minute cache (task 3.5): a second ask within the window fetches
// nothing, one after it fetches again — and a view change drops the items' cache.
func TestStoreCache(t *testing.T) {
	count := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		page := r.URL.Query().Get("page")
		fmt.Fprintf(w, `{"results":[{"id":"li_p%s_%d","mediaType":"book","media":{"metadata":{"title":"Book %s-%d"}}}]}`,
			page, count, page, count)
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	st.TTL = 50 * time.Millisecond
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		items, err := st.LibraryPage(ctx, 0)
		if err != nil || len(items) != 1 {
			t.Fatalf("ask %d: %v %v", i, items, err)
		}
	}
	if count != 1 {
		t.Fatalf("the window saw %d fetches, want 1", count)
	}
	time.Sleep(60 * time.Millisecond)
	if _, err := st.LibraryPage(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("after the window: %d fetches, want 2", count)
	}
	// a view change drops the items' cache: the next ask refetches at once
	st.SetLibraryView(abs.SortTitle, "")
	if items, err := st.LibraryPage(ctx, 0); err != nil || len(items) != 1 || items[0].ID != "li_p0_3" {
		t.Fatalf("after the view change: %v %v", items, err)
	}
	if count != 3 {
		t.Fatalf("the view change left %d fetches, want 3", count)
	}
}

// TestLibraryPages is the page shape: one server page of 50 as asked, series folded by the
// server's answer, the sort and filter on the wire.
func TestLibraryPages(t *testing.T) {
	var last string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = r.URL.RawQuery
		page, _ := atoi(r.URL.Query().Get("page"))
		n := 50
		if page == 1 {
			n = 3
		}
		fmt.Fprint(w, `{"results":[`)
		for i := 0; i < n; i++ {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"id":"li_%d_%d","mediaType":"book","media":{"metadata":{"title":"B%d"}}}`, page, i, i)
		}
		fmt.Fprint(w, `]}`)
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	ctx := context.Background()

	first, err := st.LibraryPage(ctx, 0)
	if err != nil || len(first) != 50 {
		t.Fatalf("page 0: %d items, %v", len(first), err)
	}
	if first[0].ID != "li_0_0" {
		t.Errorf("page 0 starts: %q", first[0].ID)
	}
	next, err := st.LibraryPage(ctx, 1)
	if err != nil || len(next) != 3 || next[2].ID != "li_1_2" {
		t.Fatalf("page 1: %d items, %v", len(next), err)
	}
	// the view is on the wire, and a fresh view refetches page 0
	st.SetLibraryView(abs.SortYear, abs.ProgressFilter("finished"))
	if _, err := st.LibraryPage(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sort=media.metadata.publishedYear", "desc=1", "collapseseries=1",
		"filter=progress." + urlQueryEscape(b64("finished")), "page=0", "minified=1"} {
		if !strings.Contains(last, want) {
			t.Errorf("query %q lacks %q", last, want)
		}
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// urlQueryEscape is what the wire carries: url.Values.Encode escapes the base64's = and +.
func urlQueryEscape(s string) string { return url.QueryEscape(s) }

// TestSeriesBooks finds a series' books from the cached series list.
func TestSeriesBooks(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/series") {
			fmt.Fprint(w, `{"results":[{"id":"ser_1","name":"Sword","totalDuration":100,
			 "books":[{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Book 1"}}}]}],"total":1,"page":0}`)
			return
		}
		fmt.Fprint(w, `{"results":[]}`)
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	books, err := st.SeriesBooks(context.Background(), "ser_1")
	if err != nil || len(books) != 1 || books[0].Title() != "Book 1" {
		t.Fatalf("series books: %v %v", books, err)
	}
	if _, err := st.SeriesBooks(context.Background(), "ser_none"); !errors.Is(err, abs.ErrNotFound) {
		t.Fatalf("unknown series: %v", err)
	}
}

// TestStates covers the start-up check's outcomes: ok, 401 signing out, a network error leaving
// the sections usable (task 2.5's store half). Each phase opens its own store: a 401 leaves the
// client cleared (the sign-in page is next), and Open rebuilds one from the credentials file.
func TestStates(t *testing.T) {
	mode := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "down":
			w.WriteHeader(500)
		default:
			fmt.Fprint(w, `{"user":{"id":"usr_1","username":"me"}}`)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	st := openStore(t, dir, s, "jwt")
	st.Check(ctx)
	if state, _ := st.State(); state != StateOK {
		t.Fatalf("state %q", state)
	}
	if !st.SignedIn() {
		t.Fatal("not signed in after a good check")
	}
	mode = "401"
	st.Check(ctx)
	if state, _ := st.State(); state != StateOut {
		t.Fatalf("401: state %q", state)
	}
	if st.SignedIn() {
		t.Fatal("still signed in after the token died")
	}
	// the credentials file stayed, so a re-open rebuilds the client for the next check
	mode = "down"
	st = openStore(t, dir, s, "jwt")
	st.Check(ctx)
	state, reason := st.State()
	if state != StateUnreach || reason == "" {
		t.Fatalf("down: state %q reason %q", state, reason)
	}
	if !st.SignedIn() {
		t.Fatal("an unreachable server must not sign the user out")
	}
}

// TestSignInFlow signs in with a password against the fake server: the token is stored, the first
// book library picked, and a restart reads it straight back (tasks 2.2 and 2.4).
func TestSignInFlow(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/login"):
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-new"}}`))
		case strings.HasSuffix(r.URL.Path, "/libraries"):
			fmt.Fprint(w, `{"libraries":[{"id":"lib_p","name":"Podcasts","mediaType":"podcast"},
			 {"id":"lib_b1","name":"Audiobooks","mediaType":"book"},
			 {"id":"lib_b2","name":"More Books","mediaType":"book"}]}`)
		default:
			fmt.Fprint(w, `{"user":{"id":"usr_9","username":"me"}}`)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	st, err := Open(dir, agent2, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.SignIn(ctx, s.URL, "me", "pw"); err != nil {
		t.Fatal(err)
	}
	creds := st.Creds()
	if creds.Token != "jwt-new" || creds.LibraryID != "lib_b1" || creds.LibraryName != "Audiobooks" {
		t.Fatalf("credentials: %+v", creds)
	}
	// a restart picks it up: the client is ready without asking
	st2, err := Open(dir, agent2, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !st2.SignedIn() || st2.Creds().LibraryID != "lib_b1" {
		t.Fatalf("restart: %+v", st2.Creds())
	}
	// and signing out clears it
	if err := st2.SignOut(); err != nil {
		t.Fatal(err)
	}
	if st2.SignedIn() {
		t.Fatal("still signed in after SignOut")
	}
	if _, err := LoadCredentials(dir); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("credentials stayed: %v", err)
	}
}

// TestSignInNoBookLibrary is a server whose libraries are all podcasts: a clear error.
func TestSignInNoBookLibrary(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/login"):
			w.Write([]byte(`{"user":{"id":"usr_9","username":"me","token":"jwt-new"}}`))
		default:
			fmt.Fprint(w, `{"libraries":[{"id":"lib_p","name":"Podcasts","mediaType":"podcast"}]}`)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	st, _ := Open(dir, agent2, 5*time.Second)
	err := st.SignIn(context.Background(), s.URL, "me", "pw")
	if err == nil || !strings.Contains(err.Error(), "no book library") {
		t.Fatalf("err %v", err)
	}
}
