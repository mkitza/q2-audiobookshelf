package playback

import (
	"strconv"
	"strings"
)

// Now is one firmware report: <seq><TAB><n><TAB><state><TAB><sec><TAB><length>. The file is
// written only on change — another song, a state, a length, a position step (5 s while
// playing) — so reading it whole and comparing against the last content is the change test.
type Now struct {
	Seq    string  // the queue's own sequence; a foreign one ends the session
	N      int     // the 0-based line among the songs kept
	State  string  // playing, paused or stopped
	Sec    float64 // the seconds within the track
	Length float64 // the track's length as the player holds it
}

// ParseNow reads one .now file's content. It tolerates CRLF line endings, a line without its
// trailing newline, and garbage: any field that will not parse, or a state that is none of the
// three, makes the whole read no-change (the caller keeps its last good position). The seq
// ends at the first control byte, the firmware's 23-byte rule.
func ParseNow(b []byte) (Now, bool) {
	line := strings.TrimRight(string(b), "\r\n")
	if line == "" {
		return Now{}, false
	}
	f := strings.Split(line, "\t")
	if len(f) != 5 {
		return Now{}, false
	}
	var n Now
	n.Seq = strings.TrimRight(f[0], "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x1a")
	if n.Seq == "" || len(n.Seq) > 23 {
		return Now{}, false
	}
	ni, err := strconv.Atoi(strings.TrimSpace(f[1]))
	if err != nil || ni < 0 {
		return Now{}, false
	}
	n.N = ni
	switch strings.TrimSpace(f[2]) {
	case "playing", "paused", "stopped":
		n.State = strings.TrimSpace(f[2])
	default:
		return Now{}, false
	}
	if n.Sec, err = strconv.ParseFloat(strings.TrimSpace(f[3]), 64); err != nil || n.Sec < 0 {
		return Now{}, false
	}
	n.Length, _ = strconv.ParseFloat(strings.TrimSpace(f[4]), 64)
	if n.Length < 0 {
		n.Length = 0
	}
	return n, true
}

// same is whether two parsed reports say the same thing: the compare the poll loop uses to
// treat the file as change-driven.
func (n Now) same(o Now) bool {
	return n.Seq == o.Seq && n.N == o.N && n.State == o.State &&
		n.Sec == o.Sec && n.Length == o.Length
}
