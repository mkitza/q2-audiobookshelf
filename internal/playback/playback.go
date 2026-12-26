// Package playback turns a play intent into the firmware's URL queue, reads the firmware's
// now-playing reports back, and turns them into server-side progress (PLAN §8, the specs
// playback and position-sync). The queue mixes card paths for downloaded tracks with relay
// URLs for the rest; the user never chooses a mode.
package playback

import (
	"fmt"
	"os"
	"strings"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/sync"
)

// URLsName, PlayName, NowName and PlayerName are the firmware-side files, named for the app's
// id the way the browse socket and the status file are (defaults the app's flags may override).
const (
	URLsName   = "urls"
	PlayName   = "play"
	NowName    = "now"
	PlayerName = "player"
)

// Side is the app's own view of the paths: the .urls queue it writes, the .play file that
// names it, and the .now reports it reads.
type Side struct {
	URLsPath   string
	PlayPath   string
	NowPath    string
	PlayerPath string // the player capability's request file; firmware answers .player.done
}

// SideFromBase names the files from a /tmp base such as /tmp/q2-audiobookshelf.
func SideFromBase(base string) Side {
	return Side{base + "." + URLsName, base + "." + PlayName, base + "." + NowName,
		base + "." + PlayerName}
}

// NewSeq is a queue's sequence: <unix-ms>-<n>, at most 23 bytes for the firmware's buffer, the
// .play line's first token and the .now reports' first field. The number keeps even a burst of
// play intents in order.
func NewSeq(now time.Time, n int) string {
	return fmt.Sprintf("%d-%d", now.UnixMilli(), n)
}

// Line is one queue entry: a card path or a relay URL with the fields the player shows. No
// field holds a tab or a line break — the firmware reads the file tab-wise.
type Line struct {
	Path    string // the card path, or http://127.0.0.1:<port>/s/<itemId>/<index>
	Title   string
	Artist  string
	Album   string
	Cover   string // cover URL for the firmware's cover thread (a loopback relay, no token)
	Seconds int
}

// Book is the app's view of the book to play: its tracks in book order, each resolved to a card
// path or a relay URL, with the book-time offsets the position mapping needs. The cmd side
// builds it from a record (downloaded) or the server's item (streamed) — the playback package
// speaks only book time.
type Book struct {
	ID       string
	Title    string
	Author   string
	Duration float64 // the book's whole length in seconds
	Tracks   []Line
	Offsets  []float64 // per track: the book time its first second sits at
}

// Queue is one play intent: the book, the order (the Book's), and the queue's own sequence.
type Queue struct {
	Seq   string
	Book  Book
	Start int // the 0-based line the player begins at
}

// writeURLs writes the .urls file whole (temp + rename):
//
//	#Q2URLS/1<TAB>start=<i><TAB>now=1
//	<path><TAB><title><TAB><artist><TAB><album><TAB><cover><TAB><seconds>
//
// The cover field names the app's loopback cover relay when there is one, so a streamed book's
// Now Playing shows its art (stock's cover thread curls a web URL); downloaded lines also play
// with the file's own art.
func (q Queue) writeURLs(path string) error {
	if q.Start < 0 || q.Start >= len(q.Book.Tracks) {
		return fmt.Errorf("start %d outside the queue's %d lines", q.Start, len(q.Book.Tracks))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#Q2URLS/1\tstart=%d\tnow=1\n", q.Start)
	for _, t := range q.Book.Tracks {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%d\n", t.Path, cleanField(t.Title),
			cleanField(t.Artist), cleanField(t.Album), cleanField(t.Cover), t.Seconds)
	}
	return writeFile(path, []byte(b.String()))
}

// writePlay names the queue in the .play file the firmware's stream poll follows:
// "<seq> /tmp/q2-audiobookshelf.urls", whole (temp + rename). Only the app's own file there is
// taken, and one left behind is taken as seen — so a restart doesn't replay it.
func writePlay(playPath, seq, urlsPath string) error {
	return writeFile(playPath, []byte(seq+" "+urlsPath+"\n"))
}

// Write publishes the queue: the .urls file first, the .play line that names it second — the
// firmware's poll takes a .play whose .urls is already whole.
func (q Queue) Write(s Side) error {
	if err := q.writeURLs(s.URLsPath); err != nil {
		return err
	}
	return writePlay(s.PlayPath, q.Seq, s.URLsPath)
}

// cleanField strips the tab, CR and LF a queue line cannot hold (the firmware reads the file
// tab-wise; a tab in a title would eat the next field) and trims what the cut leaves.
func cleanField(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(s))
}

// writeFile is one whole-file write, temp + rename, the way every card file the app writes is
// atomic. /tmp holds it, so no fsync is needed — a rename is atomic on the same filesystem.
func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// StartAt is the 0-based track that holds the book time t: the last one whose offset is not
// past t (a time past the book's end lands on the last track).
func (b Book) StartAt(t float64) int {
	i := 0
	for j, off := range b.Offsets {
		if off <= t {
			i = j
		} else {
			break
		}
	}
	return i
}

// TrackAt splits book time t into the 0-based track that holds it and the seconds within that
// track (0 at its start). t before the book's start lands at its first track's start.
func (b Book) TrackAt(t float64) (int, float64) {
	i := b.StartAt(t)
	if i >= len(b.Offsets) {
		return i, 0
	}
	off := t - b.Offsets[i]
	if off < 0 {
		off = 0
	}
	return i, off
}

// BookTime maps a queue line n and the seconds within it to book time: the track's offset plus
// the seconds. n outside the book clamps to its ends — the firmware's n counts kept lines, and
// the app's queues skip nothing.
func (b Book) BookTime(n int, sec float64) (int, float64) {
	if n < 0 {
		n = 0
	}
	if n >= len(b.Offsets) {
		n = len(b.Offsets) - 1
	}
	if n < 0 {
		return 0, sec
	}
	return n, b.Offsets[n] + sec
}

// fileExists is a card path's ground truth: the file sits there. The record's Files list is
// what the engine wrote last — a track deleted over USB must not queue as a card path, so the
// queue asks the card itself. Tests point it at their own truth.
var fileExists = func(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// RecordFrom converts a downloaded book's record into a Book: the tracks' card paths when the
// file is on the card (matched by the engine's own naming, not by list order — Files records
// completions, which a resume can reorder), the relay URL for the rest.
func RecordFrom(rec library.BookRecord, relayURL func(itemID string, index int) string,
	coverURL func(itemID string) string) Book {
	tracks := rec.PlayTracks()
	b := Book{ID: rec.ID, Title: rec.Title, Author: rec.Author, Duration: rec.Duration,
		Offsets: make([]float64, len(tracks))}
	cover := ""
	if coverURL != nil {
		cover = coverURL(rec.ID)
	}
	for i, t := range tracks {
		b.Offsets[i] = t.StartOffset
		line := Line{Title: t.Title, Artist: rec.Author, Album: rec.Title, Cover: cover,
			Seconds: int(t.Duration + 0.5)}
		// The engine's own name for the file: tracks are numbered (01 - …), a single-file
		// M4B sits under the book title alone; MP3-parts books are numbered MP3 files.
		p := sync.TrackPath(rec.Folder, t, len(tracks))
		if rec.CardSingleFile() {
			p = sync.BookFilePath(rec.Folder, rec.Title, t.Ext)
		}
		if rec.Folder != "" && fileExists(p) {
			line.Path = p
		} else {
			line.Path = relayURL(rec.ID, t.Index)
		}
		b.Tracks = append(b.Tracks, line)
	}
	return b
}
