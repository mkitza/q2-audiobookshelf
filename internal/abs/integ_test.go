package abs

// The integration tests, run against a real Audiobookshelf server: the unit tests' fakes model
// the shapes the docs and the emulator showed, and a deployed server can answer differently —
// 2.38 dropped /api/authorize and wrapped items-in-progress, both found on hardware. A run
// against the real one is the check.
//
// Hermetic by default — go test ./... skips these — and enabled with
//
//	Q2ABS_INTEG=http://anna:28086 Q2ABS_TOKEN=<api key> go test -run Integ ./internal/abs/ -v
//
// Read-only on purpose: a shared home server's listening state is not a test bench, so nothing
// here signs out, marks finished or writes progress. The token comes from the environment and
// is never printed; failures name endpoints, not credentials.

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// integClient builds the app's client for the environment's server, or skips when none is set.
func integClient(t *testing.T) *Client {
	t.Helper()
	base, token := os.Getenv("Q2ABS_INTEG"), os.Getenv("Q2ABS_TOKEN")
	if base == "" {
		t.Skip("Q2ABS_INTEG not set: no real server to test against")
	}
	if token == "" {
		t.Fatal("Q2ABS_INTEG is set but Q2ABS_TOKEN is empty")
	}
	c, err := New(base, token, "q2-audiobookshelf-integ", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// integBook finds the environment server's first book library, "" when it has none.
func integBook(t *testing.T, c *Client) string {
	t.Helper()
	libs, err := c.Libraries(context.Background())
	if err != nil {
		t.Fatalf("libraries: %v", err)
	}
	for _, l := range libs {
		if l.MediaType == "book" {
			return l.ID
		}
	}
	return ""
}

// TestIntegSignIn signs in the way the app does: the token validated and its user named, the
// download permission read. On a 2.26-and-later server /api/authorize is gone and the fallback
// walks /api/me; both users' worth of fields must arrive.
func TestIntegSignIn(t *testing.T) {
	c := integClient(t)
	ctx := context.Background()
	ar, err := c.Authorize(ctx)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if ar.User.ID == "" || ar.User.Username == "" {
		t.Fatalf("authorize named no user: %+v", ar.User)
	}
	t.Logf("signed in as %s", ar.User.Username)
	me, err := c.Me(ctx)
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	if me.ID != ar.User.ID {
		t.Errorf("/api/me user %q doesn't match the token's %q", me.ID, ar.User.ID)
	}
	if me.Perms.Download != nil && !*me.Perms.Download {
		t.Log("note: the key's user may not download; downloads would be refused")
	}
}

// TestIntegLibrary walks the read paths the app's pages use, asserting shapes rather than
// data — whatever the libraries hold, an item is named, a position is a share, a page is a
// page. The in-progress list gets the closest look, for it is where the server's shapes have
// already drifted twice.
func TestIntegLibrary(t *testing.T) {
	c := integClient(t)
	ctx := context.Background()
	lib := integBook(t, c)
	if lib == "" {
		t.Skip("the server has no book library")
	}

	items, err := c.Items(ctx, lib, ItemsQuery{Sort: SortAdded})
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	if len(items) == 0 {
		t.Skip("the library is empty")
	}
	for _, it := range items {
		if it.ID == "" || it.Title() == "" {
			t.Fatalf("an unnamed item: %+v", it)
		}
	}
	t.Logf("items page 0: %d", len(items))

	ips, err := c.ItemsInProgress(ctx, 10)
	if err != nil {
		t.Fatalf("items-in-progress: %v", err)
	}
	for _, ip := range ips {
		if ip.Item.ID == "" || ip.Item.Title() == "" {
			t.Fatalf("an unnamed in-progress item: %+v", ip.Item)
		}
		if ip.Pct < 0 || ip.Pct > 1 {
			t.Errorf("%s: progress %.3f out of range", ip.Item.ID, ip.Pct)
		}
		if ip.Pct > 0 && ip.At == 0 {
			t.Errorf("%s: a %.0f%% row with no position", ip.Item.ID, ip.Pct*100)
		}
	}
	if len(ips) > 0 {
		t.Logf("in progress: %s at %.0f%%", ips[0].Item.Title(), ips[0].Pct*100)
	}

	if _, err := c.Series(ctx, lib, 0); err != nil {
		t.Fatalf("series: %v", err)
	}
	if _, err := c.Authors(ctx, lib); err != nil {
		t.Fatalf("authors: %v", err)
	}
	q := firstWord(items[0].Title())
	if _, err := c.Search(ctx, lib, q); err != nil {
		t.Fatalf("search %q: %v", q, err)
	}
}

// TestIntegTrackRange fetches the first kilobyte of a book's first track the way the download
// engine does — an expanded item, a contentUrl, a Range GET — and then the resume ask from one
// byte on. The server's file auth is the ?token= query alone here, so an API key must be
// accepted in it; a 401 would mean downloads can't run on this server.
func TestIntegTrackRange(t *testing.T) {
	c := integClient(t)
	ctx := context.Background()
	lib := integBook(t, c)
	if lib == "" {
		t.Skip("the server has no book library")
	}
	items, err := c.Items(ctx, lib, ItemsQuery{Sort: SortAdded})
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	if len(items) == 0 {
		t.Skip("the library is empty")
	}
	item, err := c.Item(ctx, items[0].ID)
	if err != nil {
		t.Fatalf("item: %v", err)
	}
	var rel string
	for _, tr := range item.Media.Tracks {
		if tr.ContentURL != "" {
			rel = tr.ContentURL
			break
		}
	}
	if rel == "" {
		t.Skipf("%s holds no audio tracks", item.Title())
	}

	r, code, err := c.TrackStream(ctx, rel, 0)
	if err != nil {
		t.Fatalf("track from 0: %v", err)
	}
	head := make([]byte, 1024)
	n, _ := io.ReadFull(r, head)
	r.Close()
	if n != 1024 {
		t.Fatalf("track head: %d bytes", n)
	}
	if code != http.StatusOK && code != http.StatusPartialContent {
		t.Errorf("track from 0 answered %d", code)
	}
	t.Logf("%s: %d bytes at %d", item.Title(), n, code)

	r, code, err = c.TrackStream(ctx, rel, 1)
	if err != nil {
		t.Fatalf("track from 1: %v", err)
	}
	b := make([]byte, 512)
	n, _ = io.ReadFull(r, b)
	r.Close()
	if n != 512 {
		t.Fatalf("track resume: %d bytes", n)
	}
	if code != http.StatusPartialContent {
		t.Errorf("track from 1 answered %d, want 206", code)
	}
}

// firstWord is a title's first word, a search term any library will answer to.
func firstWord(s string) string {
	if w, _, ok := strings.Cut(s, " "); ok && w != "" {
		return w
	}
	return s
}
