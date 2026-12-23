package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/playback"
	"q2-audiobookshelf/internal/q2spot"
)

// testM4B is a small synthetic MP4: ftyp, moov > trak > mdia > minf > stbl > stsz(count), mdat.
func testM4B(count uint32) []byte {
	box := func(typ string, payload ...[]byte) []byte {
		n := 8
		for _, p := range payload {
			n += len(p)
		}
		b := make([]byte, 8)
		binary.BigEndian.PutUint32(b[:4], uint32(n))
		copy(b[4:8], typ)
		for _, p := range payload {
			b = append(b, p...)
		}
		return b
	}
	st := make([]byte, 12)
	binary.BigEndian.PutUint32(st[8:12], count)
	moov := box("moov", box("trak", box("mdia", box("minf", box("stbl", box("stsz", st))))))
	return append(append(box("ftyp", []byte("M4B \x00\x00\x00\x00")), moov...),
		box("mdat", make([]byte, 64))...)
}

func m4bApp(t *testing.T, body []byte) *app {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "book.m4b", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	if err := library.SaveCredentials(dir, library.Credentials{Server: srv.URL, Token: "jwt-1",
		Username: "me", UserID: "usr_9", LibraryID: "lib_b", LibraryName: "Audiobooks"}); err != nil {
		t.Fatal(err)
	}
	a := testApp(t, dir)
	a.store.Check(context.Background())
	return a
}

func TestM4BIndexTooLong(t *testing.T) {
	// A Little Hatred's measured sample count: 3,150,955 frames, 88 MB of FFmpeg index.
	if !m4bIndexTooLong(3150955, 60*1024) {
		t.Error("20 h book fit in 60 MB: should be refused")
	}
	if m4bIndexTooLong(3150955, 512*1024) {
		t.Error("20 h book refused with 512 MB free")
	}
	if m4bIndexTooLong(0, 1) || m4bIndexTooLong(100, -1) {
		t.Error("unknown figures must never refuse")
	}
}

func TestStreamM4BTooLong(t *testing.T) {
	old := memAvailableKB
	defer func() { memAvailableKB = old }()
	memAvailableKB = func() int64 { return 60 * 1024 }

	a := m4bApp(t, testM4B(3150955))
	// A 20 h streamed M4B is refused even with plenty of memory: over the 15 h stream line.
	rec := library.BookRecord{ID: "li_long", Title: "A Little Hatred", Duration: 73163,
		Tracks: []library.Track{{Index: 1, Ext: ".m4b", ContentURL: "/api/items/li_long/file/1"}}}
	book := playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)
	memAvailableKB = func() int64 { return 512 * 1024 }
	if !a.streamM4BTooLong(rec, book) {
		t.Fatal("20 h streamed M4B was allowed with 512 MB free")
	}
	// Under 15 h the actual sample count decides: 3.15 M samples need ~100 MB with the spare.
	rec.Duration = 14 * 3600
	book = playback.RecordFrom(rec, a.player.RelayURL, a.player.CoverURL)
	memAvailableKB = func() int64 { return 60 * 1024 }
	if !a.streamM4BTooLong(rec, book) {
		t.Fatal("long-index streamed M4B was allowed with 60 MB free")
	}
	memAvailableKB = func() int64 { return 512 * 1024 }
	if a.streamM4BTooLong(rec, book) {
		t.Fatal("fitting streamed M4B refused with 512 MB free")
	}
	// A downloaded file plays from the card, where q2-pod's own local check governs it.
	memAvailableKB = func() int64 { return 60 * 1024 }
	localBook := book
	localBook.Tracks = []playback.Line{{Path: "/mnt/mmc/Audiobooks/A Little Hatred.m4b"}}
	if a.streamM4BTooLong(rec, localBook) {
		t.Fatal("local M4B was checked as a stream")
	}
}

// The play intent refuses a too-long stream with the firmware's own words and writes no queue.
func TestPlayRefusesLongStream(t *testing.T) {
	old := memAvailableKB
	defer func() { memAvailableKB = old }()
	memAvailableKB = func() int64 { return 60 * 1024 }
	a := m4bApp(t, testM4B(3150955))
	rec := library.BookRecord{ID: "li_m4b", Title: "A Little Hatred", Duration: 73163,
		Tracks: []library.Track{{Index: 1, Ext: ".m4b", ContentURL: "/api/items/li_m4b/file/1"}}}
	a.playRecs = map[string]library.BookRecord{rec.ID: rec}
	_ = os.Remove(urlsPath)
	r := a.device(q2spot.Request{ID: "1", Op: "dplay", Args: []string{"li_m4b"}})
	if !bytes.Contains([]byte(r.Message), []byte("Too long")) {
		t.Fatalf("dplay reply %+v", r)
	}
	if _, err := os.Stat(urlsPath); !os.IsNotExist(err) {
		t.Fatalf("a refused book wrote the queue: %v", err)
	}
}
