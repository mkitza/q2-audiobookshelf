package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// manifestFixture is a book whose item detail carries two tracks and an updatedAt the caller
// moves to drive the cache rule.
const manifestFixture = `{"id":"li_1","mediaType":"book","updatedAt":%d,
 "media":{"duration":100,"size":200,
  "metadata":{"title":"Wizards First Rule","authors":[{"id":"auth_1","name":"Terry Goodkind"}],
   "series":[{"name":"Sword of Truth","sequence":"1"}]},
  "tracks":[
   {"index":1,"duration":50,"title":"… 01.mp3","contentUrl":"/s/item/li_1/WFR 01.mp3",
    "mimeType":"audio/mpeg","metadata":{"filename":"WFR 01.mp3","ext":".mp3","size":100}},
   {"index":2,"duration":50,"title":"… 02.mp3","contentUrl":"/s/item/li_1/WFR 02.mp3",
    "mimeType":"audio/mpeg","metadata":{"filename":"WFR 02.mp3","ext":".mp3","size":100}}],
  "audioFiles":[
   {"index":1,"filename":"WFR 01.mp3","ext":".mp3","size":100,"codec":"mp3","mimeType":"audio/mpeg"},
   {"index":2,"filename":"WFR 02.mp3","ext":".mp3","size":100,"codec":"mp3","mimeType":"audio/mpeg"}]}}`

// TestManifestCache is the cache rule (task 1.2): within the freshness window no request;
// after it, the items list's updatedAt decides — unchanged serves the cache, changed (or an
// unknown book) fetches the expanded manifest again, and a deleted book is reported.
func TestManifestCache(t *testing.T) {
	updated := int64(1650568404099)
	expanded := 0
	minified := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/items") && r.URL.Query().Get("minified") == "1":
			minified++
			fmt.Fprintf(w, `{"results":[{"id":"li_1","mediaType":"book","updatedAt":%d,
			 "media":{"metadata":{"title":"Wizards First Rule"}}}]}`, updated)
		case strings.HasSuffix(r.URL.Path, "/items/li_1"):
			expanded++
			fmt.Fprintf(w, manifestFixture, updated)
		case strings.HasSuffix(r.URL.Path, "/items/li_gone"):
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	ctx := context.Background()

	// first ask: the walk finds the item and the expanded manifest is fetched and saved
	rec, err := st.Manifest(ctx, "li_1")
	if err != nil || len(rec.Tracks) != 2 {
		t.Fatalf("first manifest: %v %v", rec, err)
	}
	if rec.Tracks[0].Codec != "mp3" || rec.Author != "Terry Goodkind" || rec.Series != "Sword of Truth" {
		t.Fatalf("record fields: %+v", rec)
	}
	if expanded != 1 || minified != 1 {
		t.Fatalf("first ask made %d expanded / %d minified fetches", expanded, minified)
	}

	// within the freshness window: nothing fetched again, whatever the server's updatedAt does
	if rec, err = st.Manifest(ctx, "li_1"); err != nil || len(rec.Tracks) != 2 {
		t.Fatalf("fresh manifest: %v %v", rec, err)
	}
	if expanded != 1 || minified != 1 {
		t.Fatalf("a fresh record made %d expanded / %d minified fetches", expanded, minified)
	}

	// stale record, unchanged updatedAt: the walk answers, the expanded manifest stays put
	ageRecord(t, dir, "li_1")
	if _, err = st.Manifest(ctx, "li_1"); err != nil {
		t.Fatal(err)
	}
	if expanded != 1 || minified != 2 {
		t.Fatalf("re-check made %d expanded / %d minified fetches", expanded, minified)
	}

	// stale record, changed updatedAt: one expanded refetch, and the record carries the new mark
	ageRecord(t, dir, "li_1")
	updated += 1
	rec, err = st.Manifest(ctx, "li_1")
	if err != nil || rec.Updated != updated {
		t.Fatalf("changed manifest: %v %v", rec, err)
	}
	if expanded != 2 || minified != 3 {
		t.Fatalf("the changed book made %d expanded / %d minified fetches", expanded, minified)
	}

	// a book the server deleted is reported, not silently skipped forever
	if _, err = st.Manifest(ctx, "li_gone"); !errors.Is(err, ErrBookGone) {
		t.Fatalf("gone book: %v", err)
	}
}

// ageRecord writes the record's fetchedAt back beyond the freshness window.
func ageRecord(t *testing.T, dir, id string) {
	t.Helper()
	books := LoadBooks(dir)
	if books[id] == nil {
		t.Fatal("no record to age")
	}
	books[id].FetchedAt = time.Now().Add(-25 * time.Hour)
	if err := SaveBooks(dir, books); err != nil {
		t.Fatal(err)
	}
}

// TestManifestRefreshKeepsOwnership: a refresh after the book downloaded must not drop the
// card's side of the record — the folder, the files, the finished flag — or the next plan
// downloads the whole book again into a fresh ` (2)` folder.
func TestManifestRefreshKeepsOwnership(t *testing.T) {
	updated := int64(1650568404099)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/items") && r.URL.Query().Get("minified") == "1":
			updated++ // the book changed on the server: a refresh is due
			fmt.Fprintf(w, `{"results":[{"id":"li_1","mediaType":"book","updatedAt":%d,
			 "media":{"metadata":{"title":"Wizards First Rule"}}}]}`, updated)
		case strings.HasSuffix(r.URL.Path, "/items/li_1"):
			fmt.Fprintf(w, manifestFixture, updated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	ctx := context.Background()

	rec, err := st.Manifest(ctx, "li_1")
	if err != nil {
		t.Fatal(err)
	}
	// the book downloads: a folder is assigned, files are listed, it is marked finished
	rec.Folder = "/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule"
	rec.Files = []string{rec.Folder + "/01 - Track 1.mp3", rec.Folder + "/cover.jpg"}
	rec.Finished = true
	if err := MutateBooks(dir, func(all Books) { all["li_1"] = &rec }); err != nil {
		t.Fatal(err)
	}
	ageRecord(t, dir, "li_1") // the record is old now: the next ask refreshes

	rec2, err := st.Manifest(ctx, "li_1")
	if err != nil {
		t.Fatal(err)
	}
	if rec2.Folder != rec.Folder {
		t.Errorf("the refresh lost the folder: %q", rec2.Folder)
	}
	if len(rec2.Files) != 2 {
		t.Errorf("the refresh lost the files: %v", rec2.Files)
	}
	if !rec2.Finished {
		t.Error("the refresh lost the finished flag")
	}
	if len(rec2.Tracks) != 2 {
		t.Errorf("the refresh lost the tracks: %v", rec2.Tracks)
	}
}

// TestMimeOnlyManifest: a server that fills mimeType and leaves codec empty must not have its
// playable books refused — the MIME type answers for the codec.
func TestMimeOnlyManifest(t *testing.T) {
	const f = `{"id":"li_9","mediaType":"book","updatedAt":1,
 "media":{"duration":100,"size":200,
  "metadata":{"title":"Mime Only","authors":[{"id":"a","name":"A"}]},
  "tracks":[
   {"index":1,"duration":50,"title":"t1","contentUrl":"/s/item/li_9/t1.mp3",
    "mimeType":"audio/mpeg","metadata":{"filename":"t1.mp3","ext":".mp3","size":100}},
   {"index":2,"duration":50,"title":"t2","contentUrl":"/s/item/li_9/t2.m4b",
    "mimeType":"audio/x-m4b","metadata":{"filename":"t2.m4b","ext":".m4b","size":100}}],
  "audioFiles":[
   {"index":1,"filename":"t1.mp3","ext":".mp3","size":100,"codec":"","mimeType":"audio/mpeg"},
   {"index":2,"filename":"t2.m4b","ext":".m4b","size":100,"codec":"","mimeType":"audio/x-m4b"}]}}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/items/li_9") {
			fmt.Fprint(w, f)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	st := openStore(t, t.TempDir(), s, "jwt")
	rec, err := st.Manifest(context.Background(), "li_9")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Tracks) != 2 || rec.Tracks[0].Codec != "mp3" || rec.Tracks[1].Codec != "m4b" {
		t.Fatalf("codecs from MIME only: %+v", rec.Tracks)
	}
}
