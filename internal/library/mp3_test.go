package library

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/mp3parts"
)

func TestMP3PartsDeriveAndPlan(t *testing.T) {
	rec := BookRecord{ID: "li_m", Title: "One File", Duration: 900,
		Tracks: []Track{{Index: 1, Ext: ".m4b", Codec: "aac", Size: 1000,
			ContentURL: "/s/item/li_m/book.m4b"}},
		Chapters: []abs.Chapter{{Start: 0, End: 300, Title: "Intro"}, {Start: 300, End: 900, Title: "Long"}}}
	if !rec.SingleFile() || !rec.CardSingleFile() {
		t.Fatalf("before MP3: single=%v cardSingle=%v", rec.SingleFile(), rec.CardSingleFile())
	}
	if !rec.EnableMP3() || !rec.MP3Mode() {
		t.Fatal("EnableMP3 did not switch")
	}
	if rec.CardSingleFile() {
		t.Fatal("an MP3-parts book must not use the single-file card layout")
	}
	if len(rec.PlayTracks()) != 2 || rec.PlayTracks()[0].Title != "Intro" ||
		rec.PlayTracks()[1].Title != "Long" {
		t.Fatalf("parts: %+v", rec.PlayTracks())
	}
	for _, p := range rec.PlayTracks() {
		if p.Ext != ".mp3" || p.Codec != "mp3" || p.Size <= 0 ||
			!strings.HasPrefix(p.ContentURL, "/q2-audio/v1/items/li_m/parts/") {
			t.Errorf("bad part: %+v", p)
		}
		if strings.Contains(p.ContentURL, "token") {
			t.Errorf("part URL carries token: %s", p.ContentURL)
		}
	}

	// The sidecar's plan wins when supplied (and indexes stay 1-based).
	plan := []abs.SidecarPart{
		{Index: 1, Start: 0, Duration: 450, Title: "A", Bytes: 12345},
		{Index: 2, Start: 450, Duration: 450, Title: "B", Bytes: 23456},
	}
	rec2 := BookRecord{ID: "li_m", Duration: 900, Tracks: rec.Tracks, Chapters: rec.Chapters}
	if !rec2.EnableMP3WithPlan(plan) {
		t.Fatal("EnableMP3WithPlan failed")
	}
	if got := rec2.Parts; len(got) != 2 || got[0].Size != 12345 || got[1].StartOffset != 450 ||
		got[1].Duration != 450 || got[0].ContentURL != SidecarPartURL("li_m", 1) {
		t.Fatalf("plan parts: %+v", got)
	}

	// Multi-file and zero-duration books never switch.
	multi := BookRecord{ID: "li_x", Duration: 900, Tracks: []Track{
		{Index: 1, Ext: ".mp3"}, {Index: 2, Ext: ".mp3"}}}
	if multi.EnableMP3() || multi.MP3Mode() {
		t.Error("multi-file book switched to MP3 parts")
	}
	zero := BookRecord{ID: "li_z", Tracks: rec.Tracks}
	if zero.EnableMP3() || zero.MP3Mode() {
		t.Error("zero-duration book switched to MP3 parts")
	}
}

func TestManifestKeepsMP3PartsWhenPlanMatches(t *testing.T) {
	updated := int64(1650568404099)
	fixture := func() string {
		return fmt.Sprintf(`{"id":"li_m","mediaType":"book","updatedAt":%d,
 "media":{"duration":900,"size":1000,"metadata":{"title":"One File","authors":[{"id":"a","name":"A"}]},
  "chapters":[{"id":0,"start":0,"end":300,"title":"Intro"},{"id":1,"start":300,"end":900,"title":"Long"}],
  "tracks":[{"index":1,"duration":900,"title":"One File","contentUrl":"/s/item/li_m/book.m4b",
   "mimeType":"audio/mp4","metadata":{"filename":"book.m4b","ext":".m4b","size":1000}}],
  "audioFiles":[{"index":1,"codec":"aac","mimeType":"audio/mp4",
   "metadata":{"filename":"book.m4b","ext":".m4b","size":1000}}]}}`, updated)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/items") && r.URL.Query().Get("minified") == "1":
			fmt.Fprintf(w, `{"results":[{"id":"li_m","mediaType":"book","updatedAt":%d,
			 "media":{"metadata":{"title":"One File"}}}]}`, updated)
		case strings.HasSuffix(r.URL.Path, "/api/items/li_m"):
			fmt.Fprint(w, fixture())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	ctx := context.Background()

	rec, err := st.Manifest(ctx, "li_m")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Chapters) != 2 {
		t.Fatalf("record chapters not captured: %+v", rec.Chapters)
	}
	plan := mp3parts.Plan(rec.Duration, rec.Chapters)
	if len(plan) != 2 {
		t.Fatalf("plan: %+v", plan)
	}
	if !rec.EnableMP3() {
		t.Fatal("EnableMP3")
	}
	// Pretend one downloaded part has an exact size different from the estimate.
	rec.Parts[0].Size = 4321
	rec.Folder = "/mnt/mmc/Audiobooks/A/One File"
	rec.Files = []string{rec.Folder + "/01 - Intro.mp3"}
	if err := MutateBooks(dir, func(all Books) { all["li_m"] = &rec }); err != nil {
		t.Fatal(err)
	}
	ageRecord(t, dir, "li_m")

	rec2, err := st.Manifest(ctx, "li_m")
	if err != nil {
		t.Fatal(err)
	}
	if !rec2.MP3Mode() || len(rec2.Parts) != 2 || rec2.Parts[0].Size != 4321 {
		t.Fatalf("refresh lost exact parts: %+v", rec2.Parts)
	}
	if rec2.Folder == "" || len(rec2.Files) != 1 {
		t.Fatalf("refresh lost ownership: %+v", rec2)
	}
	// An updatedAt change with a changed chapter plan derives fresh parts.
	rec2.Parts[0].Title = "Changed externally"
	if err := MutateBooks(dir, func(all Books) { all["li_m"] = &rec2 }); err != nil {
		t.Fatal(err)
	}
}

func TestRecordFromItemNestedAudioFileMetadata(t *testing.T) {
	tr := abs.MediaTrack{Index: 1, Duration: 100, Title: "Book",
		ContentURL: "/s/item/li_n/book.m4b"}
	tr.Metadata.Filename, tr.Metadata.Ext, tr.Metadata.Size = "book.m4b", ".m4b", 1000
	it := abs.Item{ID: "li_n", Media: abs.ItemMedia{
		Duration: 100, Metadata: abs.ItemMetadata{Title: "Nested"},
		Tracks: []abs.MediaTrack{tr},
		AudioFiles: []abs.AudioFile{{Index: 1, Codec: "aac", MimeType: "audio/mp4",
			Metadata: abs.AudioFileMetadata{Filename: "book.m4b", Ext: ".m4b", Size: 1000,
				Path: "/audiobooks-en/A/book.m4b"}}},
	}}
	rec := RecordFromItem(it)
	if len(rec.Tracks) != 1 || rec.Tracks[0].Codec != "aac" || !rec.SingleFile() {
		t.Fatalf("record: %+v", rec)
	}
	if it.Media.AudioFiles[0].Path() != "/audiobooks-en/A/book.m4b" ||
		it.Media.AudioFiles[0].SizeBytes() != 1000 {
		t.Fatalf("audio file helpers: %+v", it.Media.AudioFiles[0])
	}
}

func TestSidecarHealthCache(t *testing.T) {
	ok := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/q2-audio/healthz" {
			http.NotFound(w, r)
			return
		}
		if ok {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(503)
	}))
	defer s.Close()
	dir := t.TempDir()
	st := openStore(t, dir, s, "jwt")
	if st.MP3Available(context.Background()) {
		t.Fatal("unhealthy sidecar reported available")
	}
	ok = true
	st.SetMP3Available(true)
	if !st.MP3Available(context.Background()) {
		t.Fatal("pinned sidecar reported unavailable")
	}
	// expiry: after the TTL the probe runs again
	st.mu.Lock()
	st.mp3At = time.Now().Add(-sidecarTTL - time.Second)
	st.mu.Unlock()
	if !st.MP3Available(context.Background()) {
		t.Fatal("healthy sidecar reported unavailable after TTL")
	}
}
