package playback

// The queue's tests: the exact .urls content a play intent writes (the wire the firmware
// reads), the .play line that names it, and the card-path rule the local lines live by.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/sync"
)

func testBook() Book {
	return Book{ID: "li_1", Title: "Wizards First Rule", Author: "Terry Goodkind",
		Duration: 1200,
		Tracks: []Line{
			{Path: "/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule/01 - Prologue.mp3",
				Title: "Prologue", Artist: "Terry Goodkind", Album: "Wizards First Rule", Seconds: 601},
			{Path: "http://127.0.0.1:46111/s/li_1/1",
				Title: "Chapter 1", Artist: "Terry Goodkind", Album: "Wizards First Rule", Seconds: 599},
		},
		Offsets: []float64{0, 601}}
}

// TestQueuePlayFromStart is the spec's first scenario: start=0, one line per track in book
// order, the header carrying now=1 and the queue's own nothing else.
func TestQueuePlayFromStart(t *testing.T) {
	dir := t.TempDir()
	side := SideFromBase(filepath.Join(dir, "q2-test"))
	q := Queue{Seq: NewSeq(time.UnixMilli(1700000000000), 0), Book: testBook()}
	if err := q.Write(side); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(side.URLsPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "#Q2URLS/1\tstart=0\tnow=1\n" +
		"/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule/01 - Prologue.mp3\t" +
		"Prologue\tTerry Goodkind\tWizards First Rule\t\t601\n" +
		"http://127.0.0.1:46111/s/li_1/1\t" +
		"Chapter 1\tTerry Goodkind\tWizards First Rule\t\t599\n"
	if string(b) != want {
		t.Errorf("queue content:\n got %q\nwant %q", b, want)
	}
	play, err := os.ReadFile(side.PlayPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(play); got != "1700000000000-0 "+side.URLsPath+"\n" {
		t.Errorf(".play line %q", got)
	}
	// The wire's own limits: no field holds a tab, every line sits well under the card's
	// 1024-byte path rule.
	for i, l := range strings.Split(string(b), "\n") {
		if len(l) >= 1024 {
			t.Errorf("line %d is %d bytes", i, len(l))
		}
	}
}

// TestQueueContinueAtFour is the resume intent: the queue starts at the track containing the
// book time, start counting from 0 (the firmware's own index into the songs kept).
func TestQueueContinueAtFour(t *testing.T) {
	b := Book{ID: "li_2", Title: "Small Gods", Author: "Terry Pratchett", Duration: 6000,
		Offsets: []float64{0, 1000, 2000, 3000, 4000, 5000}}
	for i := 0; i < 6; i++ {
		b.Tracks = append(b.Tracks, Line{
			Path: RelayAddr(46111, "li_2", i), Title: "Track", Album: "Small Gods",
			Seconds: 1000})
	}
	start := b.StartAt(4180)
	if start != 4 {
		t.Fatalf("book time 4180 starts at track %d, want 4", start+1)
	}
	q := Queue{Seq: "1700000000001-5", Book: b, Start: start}
	path := filepath.Join(t.TempDir(), "urls")
	if err := q.writeURLs(path); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(first), "#Q2URLS/1\tstart=4\tnow=1\n") {
		t.Errorf("header %q", strings.SplitN(string(first), "\n", 2)[0])
	}
	// Seven lines: the header and one per track, in book order.
	if got := strings.Count(string(first), "\n"); got != 7 {
		t.Errorf("%d lines", got)
	}
}

// TestQueueRecordPaths plays a downloaded record the way the engine wrote it: a track's line
// is its card path when the file is on the card — matched by the engine's own naming, not by
// Files' order — and the relay URL for the rest. The card's own truth is injected: the two
// paths the record lists exist, the third does not.
func TestQueueRecordPaths(t *testing.T) {
	folder := "/mnt/mmc/Audiobooks/Terry Pratchett/Small Gods"
	tracks := []library.Track{
		{Index: 0, StartOffset: 0, Duration: 1000, Title: "Prologue", Filename: "t0.mp3",
			Ext: ".mp3", Size: 500, Codec: "mp3", ContentURL: "/s/item/li_3/t0.mp3"},
		{Index: 1, StartOffset: 1000, Duration: 1000, Title: "Chapter 1", Filename: "t1.mp3",
			Ext: ".mp3", Size: 500, Codec: "mp3", ContentURL: "/s/item/li_3/t1.mp3"},
		{Index: 2, StartOffset: 2000, Duration: 1000, Title: "Chapter 2", Filename: "t2.mp3",
			Ext: ".mp3", Size: 500, Codec: "mp3", ContentURL: "/s/item/li_3/t2.mp3"},
	}
	rec := library.BookRecord{ID: "li_3", Title: "Small Gods", Author: "Terry Pratchett",
		Duration: 3000, Folder: folder, Tracks: tracks,
		Files: []string{
			// The files landed out of order — track 1 finished first, a resume's doing.
			sync.TrackPath(folder, tracks[1], 3),
			sync.TrackPath(folder, tracks[0], 3),
		},
	}
	// The card's truth: track 0 and track 1's files exist (whatever the record's order),
	// track 2's does not — deleted over USB, say.
	there := map[string]bool{
		sync.TrackPath(folder, tracks[0], 3): true,
		sync.TrackPath(folder, tracks[1], 3): true,
	}
	oldExists := fileExists
	fileExists = func(path string) bool { return there[path] }
	t.Cleanup(func() { fileExists = oldExists })
	book := RecordFrom(rec, func(itemID string, index int) string {
		return RelayAddr(46111, itemID, index)
	}, nil)
	for i, want := range []bool{true, true, false} {
		local := !strings.HasPrefix(book.Tracks[i].Path, "http://")
		if local != want {
			t.Errorf("track %d: local %v, want %v (path %q)", i, local, want, book.Tracks[i].Path)
		}
	}
	if book.Tracks[0].Path != sync.TrackPath(folder, tracks[0], 3) {
		t.Errorf("track 0's path %q is not its own file", book.Tracks[0].Path)
	}
	if book.Tracks[2].Path != RelayAddr(46111, "li_3", 2) {
		t.Errorf("track 2's relay line %q", book.Tracks[2].Path)
	}
}

// TestQueueCleanField is a title that would eat a field: tabs and newlines become spaces, so
// the firmware's tab-wise read keeps every field where the app put it.
func TestQueueCleanField(t *testing.T) {
	b := testBook()
	b.Tracks[0].Title = "Prologue\t(the\r\nlong one)"
	q := Queue{Seq: "1-0", Book: b, Start: 0}
	path := filepath.Join(t.TempDir(), "urls")
	if err := q.writeURLs(path); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	lines := strings.Split(string(first), "\n")
	// Line 1 is track 0's: its title field is the cleaned one, and the whole line holds
	// neither a bare tab-in-title nor a stray newline mid-line.
	want := "Prologue (the  long one)"
	if f := strings.Split(lines[1], "\t"); f[1] != want {
		t.Errorf("title field %q, want %q", f[1], want)
	}
}

// TestQueueSingleFilePath is the M4B book: its one file sits under the book title (the
// engine's BookFilePath), not the numbered track name — a queue that streamed a downloaded
// single-file book would break it offline.
func TestQueueSingleFilePath(t *testing.T) {
	folder := "/mnt/mmc/Audiobooks/Andy Weir/Project Hail Mary"
	tr := library.Track{Index: 1, StartOffset: 0, Duration: 36000, Title: "Project Hail Mary",
		Filename: "phm.m4b", Ext: ".m4b", Size: 900, Codec: "aac",
		ContentURL: "/s/item/li_4/phm.m4b"}
	rec := library.BookRecord{ID: "li_4", Title: "Project Hail Mary", Author: "Andy Weir",
		Duration: 36000, Folder: folder, Tracks: []library.Track{tr},
		Files: []string{sync.BookFilePath(folder, "Project Hail Mary", ".m4b")}}
	oldExists := fileExists
	fileExists = func(path string) bool { return path == sync.BookFilePath(folder, "Project Hail Mary", ".m4b") }
	t.Cleanup(func() { fileExists = oldExists })
	book := RecordFrom(rec, func(itemID string, index int) string {
		return RelayAddr(46111, itemID, index)
	}, nil)
	if book.Tracks[0].Path != sync.BookFilePath(folder, "Project Hail Mary", ".m4b") {
		t.Errorf("single-file line %q", book.Tracks[0].Path)
	}
	// And the file gone from the card streams after all.
	fileExists = func(string) bool { return false }
	book = RecordFrom(rec, func(itemID string, index int) string {
		return RelayAddr(46111, itemID, index)
	}, nil)
	if book.Tracks[0].Path != RelayAddr(46111, "li_4", 1) {
		t.Errorf("deleted single-file line %q", book.Tracks[0].Path)
	}
}

// TestStartAtBounds is the mapping's ends: a book time at 0, past the end, and one inside the
// track that holds a boundary second.
func TestStartAtBounds(t *testing.T) {
	b := Book{Offsets: []float64{0, 1000, 2000}}
	if b.StartAt(0) != 0 || b.StartAt(999.9) != 0 || b.StartAt(1000) != 1 ||
		b.StartAt(2500) != 2 || b.StartAt(99999) != 2 {
		t.Fatal("StartAt lost a boundary")
	}
}

// TestBookTimeBoundaries is the reverse mapping (task 3.2): a report at second 0 of a track,
// at an exact offset, one second before a boundary, and past the last track's end — each
// lands on the book time the position record carries.
func TestBookTimeBoundaries(t *testing.T) {
	b := Book{Duration: 3000, Offsets: []float64{0, 1000, 2000}}
	for _, tc := range []struct {
		n      int
		sec    float64
		track  int
		bookAt float64
	}{
		{0, 0, 0, 0},         // the queue's first second
		{0, 999.9, 0, 999.9}, // one second before the boundary
		{1, 0, 1, 1000},      // the exact offset: the track's start is its offset
		{2, 0.5, 2, 2000.5},  // the track containing a boundary second
		{2, 999, 2, 2999},    // the last track's end
		{7, 12, 2, 2012},     // a foreign n clamps to the book's ends
		{-1, 12, 0, 12},
	} {
		track, at := b.BookTime(tc.n, tc.sec)
		if track != tc.track || at != tc.bookAt {
			t.Errorf("BookTime(%d, %v) = (%d, %v), want (%d, %v)", tc.n, tc.sec,
				track, at, tc.track, tc.bookAt)
		}
	}
}

// TestQueueCoverAndTrackAt covers the queue's cover field (the relay cover URL the firmware's
// cover thread curls) and the book-time split Continue uses for an intra-track seek.
func TestQueueCoverAndTrackAt(t *testing.T) {
	rec := library.BookRecord{ID: "li_7", Title: "Small Gods", Author: "Terry Pratchett",
		Duration: 3000,
		Tracks: []library.Track{
			{Index: 0, Duration: 1000, Title: "Prologue", ContentURL: "/s/item/li_7/t0.mp3"},
			{Index: 1, StartOffset: 1000, Duration: 1000, Title: "Chapter 1",
				ContentURL: "/s/item/li_7/t1.mp3"},
			{Index: 2, StartOffset: 2000, Duration: 1000, Title: "Chapter 2",
				ContentURL: "/s/item/li_7/t2.mp3"},
		}}
	oldExists := fileExists
	fileExists = func(string) bool { return false }
	t.Cleanup(func() { fileExists = oldExists })
	book := RecordFrom(rec, func(itemID string, index int) string {
		return RelayAddr(46111, itemID, index)
	}, func(itemID string) string { return CoverAddr(46111, itemID) })
	if len(book.Tracks) != 3 || book.Tracks[0].Cover != CoverAddr(46111, "li_7") ||
		book.Tracks[2].Cover != CoverAddr(46111, "li_7") {
		t.Fatalf("covers %+v", book.Tracks)
	}
	if strings.Contains(book.Tracks[0].Cover, "token") {
		t.Fatal("cover URL carries a token")
	}
	q := Queue{Seq: "1-0", Book: book, Start: 1}
	path := filepath.Join(t.TempDir(), "urls")
	if err := q.writeURLs(path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Split(strings.Split(string(b), "\n")[1], "\t")
	if len(f) < 6 || f[4] != CoverAddr(46111, "li_7") {
		t.Errorf("line's cover field %q (fields %q)", f[4:min(5, len(f))], f)
	}
	for _, tc := range []struct {
		t     float64
		track int
		off   float64
	}{
		{0, 0, 0}, {999.5, 0, 999.5}, {1000, 1, 0}, {1800, 1, 800}, {2500, 2, 500}, {-5, 0, 0},
	} {
		track, off := book.TrackAt(tc.t)
		if track != tc.track || off != tc.off {
			t.Errorf("TrackAt(%v) = (%d, %v), want (%d, %v)", tc.t, track, off, tc.track, tc.off)
		}
	}
}
