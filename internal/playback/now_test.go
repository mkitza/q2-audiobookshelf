package playback

// The .now reader's tests: the wire the firmware writes and every malformed shape the plan
// names — CRLF, short lines, garbage — plus the ends of the mapping.

import (
	"strings"
	"testing"
)

// good is a report the firmware would write mid-book: playing track 3 at second 615.
const good = "1700000000000-2\t2\tplaying\t615\t599"

func TestParseNowGood(t *testing.T) {
	n, ok := ParseNow([]byte(good))
	if !ok {
		t.Fatal("a good line failed")
	}
	if n.Seq != "1700000000000-2" || n.N != 2 || n.State != "playing" ||
		n.Sec != 615 || n.Length != 599 {
		t.Errorf("parsed %+v", n)
	}
}

func TestParseNowCRLF(t *testing.T) {
	n, ok := ParseNow([]byte(good + "\r\n"))
	if !ok || n.Seq != "1700000000000-2" {
		t.Errorf("CRLF: %+v ok %v", n, ok)
	}
}

func TestParseNowNoNewline(t *testing.T) {
	// The firmware writes whole; a cut tail still parses to its line.
	n, ok := ParseNow([]byte(good))
	if !ok {
		t.Fatal("no-newline failed")
	}
	_ = n
}

func TestParseNowGarbage(t *testing.T) {
	for _, s := range []string{
		"",                       // empty
		"\n",                     // a bare newline
		"not a line at all",      // no tabs
		"a\tb\tc\td\te\tf",       // six fields
		"\t2\tplaying\t615\t599", // no seq
		"seq\t-1\tplaying\t1\t2", // negative n
		"seq\tx\tplaying\t1\t2",  // n not a number
		"seq\t2\twhat\t1\t2",     // no such state
		"seq\t2\tplaying\tx\t2",  // sec not a number
		"seq\t2\tplaying\t-3\t2", // negative sec
		"seq\t2\tplaying\t615",   // short
	} {
		if _, ok := ParseNow([]byte(s)); ok {
			t.Errorf("garbage %q parsed", s)
		}
	}
}

func TestParseNowSeqCap(t *testing.T) {
	// The firmware's seq buffer holds 23 bytes; a longer one is refused whole.
	if _, ok := ParseNow([]byte(strings.Repeat("x", 24) + "\t2\tplaying\t1\t2")); ok {
		t.Error("a 24-byte seq parsed")
	}
	if _, ok := ParseNow([]byte(strings.Repeat("x", 23) + "\t2\tplaying\t1\t2")); !ok {
		t.Error("a 23-byte seq failed")
	}
}

func TestNowSame(t *testing.T) {
	a, _ := ParseNow([]byte(good))
	b, _ := ParseNow([]byte(good))
	if !a.same(b) {
		t.Fatal("equal reports differ")
	}
	b.Sec = 616
	if a.same(b) {
		t.Fatal("a second's difference reads as the same")
	}
}
