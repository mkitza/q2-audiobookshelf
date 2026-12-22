package sync

import (
	"path/filepath"
	"strings"
	"testing"

	"q2-audiobookshelf/internal/library"
)

// TestSanitize is task 3.1's sanitizer: the banned map to ·, control bytes dropped, trims, the
// whole-character byte cut — and what must survive untouched (percent signs, format-specifier
// looking strings).
func TestSanitize(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"a/b:c?d*e\"f<g>h|i", "a·b·c·d·e·f·g·h·i"}, // the banned seven
		{"50% off", "50% off"},                      // percent signs are legal
		{"%s and %d", "%s and %d"},                  // format-specifier-looking text passes through
		{"plain name", "plain name"},
		{"  spaced  ", "spaced"},     // trimmed
		{"tab\tsep", "tabsep"},       // a tab is a control byte: dropped
		{"bell\x07name", "bellname"}, // control bytes dropped
		{"del\x7fname", "delname"},   // DEL dropped
		{"dot.", "dot"},              // a trailing dot trims (exFAT dislikes one)
		{"", ""},
	}
	for _, c := range cases {
		if got := Sanitize(c.in, nameMax); got != c.want {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// the 60-byte cut on a whole-character boundary: no half a CJK glyph
	long := strings.Repeat("印", 40) // 120 bytes of three-byte runes
	got := Sanitize(long, nameMax)
	if len(got) != 60 || len([]rune(got)) != 20 {
		t.Errorf("CJK cut: %d bytes, %d runes", len(got), len([]rune(got)))
	}
	if strings.Repeat("印", 20) != got {
		t.Error("the cut split a character")
	}
	// a cut that would split a three-byte rune lands on the whole one before it
	mix := strings.Repeat("a", 59) + "印"
	got = Sanitize(mix, nameMax)
	if got != strings.Repeat("a", 59) {
		t.Errorf("mixed cut: %q (%d bytes)", got, len(got))
	}
}

// TestTrackName is the NN - title layout: the index zero-padded to the track count's width, the
// title fallbacks, and the name's own byte budget.
func TestTrackName(t *testing.T) {
	mk := func(index int, title, filename, ext string) library.Track {
		return library.Track{Index: index, Title: title, Filename: filename, Ext: ext}
	}
	// width from the count: 3 tracks pad to 2, 120 to 3
	if got := TrackName(mk(1, "Track 1", "", ".mp3"), 3, nameMax); got != "01 - Track 1.mp3" {
		t.Errorf("3 tracks: %q", got)
	}
	if got := TrackName(mk(1, "Track 1", "", ".mp3"), 120, nameMax); got != "001 - Track 1.mp3" {
		t.Errorf("120 tracks: %q", got)
	}
	if got := TrackName(mk(12, "Track 12", "", ".mp3"), 120, nameMax); got != "012 - Track 12.mp3" {
		t.Errorf("012: %q", got)
	}
	// the title fallbacks: the server often sends the file's name as the title
	if got := TrackName(mk(2, "… 02.mp3", "WFR 02.mp3", ".mp3"), 46, nameMax); got != "02 - … 02.mp3" {
		t.Errorf("filename-ish title: %q", got)
	}
	if got := TrackName(mk(3, "", "Chapter Three.mp3", ".mp3"), 46, nameMax); got != "03 - Chapter Three.mp3" {
		t.Errorf("filename fallback: %q", got)
	}
	if got := TrackName(mk(4, "", "", ".mp3"), 46, nameMax); got != "04 - Chapter 4.mp3" {
		t.Errorf("Chapter N fallback: %q", got)
	}
	// the banned map reaches the title, and the budget cuts it whole
	if got := TrackName(mk(1, "a:b", "", ".mp3"), 9, nameMax); got != "01 - a·b.mp3" {
		t.Errorf("banned in title: %q", got)
	}
	long := strings.Repeat("印", 40)
	got := TrackName(mk(1, long, "", ".mp3"), 9, nameMax)
	if !strings.HasPrefix(got, "01 - ") || len([]rune(strings.TrimSuffix(strings.TrimSuffix(got, ".mp3"), "01 - "))) > 30 {
		t.Errorf("long title cut: %q", got)
	}
}

// TestPaths is the layout's path rules: the book folder, the track paths within the 1020-byte
// rule, and the single-file M4B's name.
func TestPaths(t *testing.T) {
	card := "/mnt/mmc"
	folder := BookFolder(card, "Terry Goodkind", "Wizards First Rule")
	want := "/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule"
	if folder != want {
		t.Errorf("folder: %q", folder)
	}
	t1 := library.Track{Index: 1, Title: "Prologue", Ext: ".mp3"}
	if got := TrackPath(folder, t1, 46); got != filepath.Join(want, "01 - Prologue.mp3") {
		t.Errorf("track path: %q", got)
	}
	// a very long author and title keep every path within the rule
	longAuthor := strings.Repeat("印", 60)
	longTitle := strings.Repeat("字", 60)
	f2 := BookFolder(card, longAuthor, longTitle)
	t2 := library.Track{Index: 2, Title: longTitle, Ext: ".mp3"}
	p := TrackPath(f2, t2, 9)
	if len(p) > pathMax {
		t.Errorf("path is %d bytes", len(p))
	}
	if !strings.HasPrefix(p, card+"/Audiobooks/") || !strings.HasSuffix(p, ".mp3") {
		t.Errorf("path shape: %q", p)
	}
	// the single-file M4B: the book's title, the same path rule
	m4b := BookFilePath(f2, longTitle, ".m4b")
	if len(m4b) > pathMax || !strings.HasSuffix(m4b, ".m4b") {
		t.Errorf("m4b path: %q (%d bytes)", m4b, len(m4b))
	}
}
