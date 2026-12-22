// Package sync is the download engine (the plan's §9): the sync set, the plan and preview, the
// one-track-at-a-time queue, resumable track downloads into the firmware's Audiobooks layout,
// and the guard rails. It shadows the standard library's sync — this package's own locks come
// in as stdsync.
package sync

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"q2-audiobookshelf/internal/library"
)

// The card's names and layout (the plan's §9.4): /mnt/mmc/Audiobooks/<Author>/<Book Title>/
// with tracks named NN - <clean title><ext>. Series stay out of the path — the firmware's
// folder browser reads name order, and the app's UI holds the series' reading order.

const (
	// nameMax is a file name's byte cut: the firmware's utf8_mend rule, whole characters only.
	nameMax = 60
	// pathMax is the card's whole-path limit with room to spare (q2-pod's ~1020-byte rule).
	pathMax = 1020
)

// banned is what a card file name may not carry, mapped to · (the plan's §9.4).
const banned = "/:\\?*\"<>|"

// Sanitize maps the banned characters to ·, drops control bytes, trims, and cuts to limit
// bytes on a whole-character boundary — no half a CJK glyph.
func Sanitize(name string, limit int) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case strings.ContainsRune(banned, r):
			r = '·'
		}
		b.WriteRune(r)
	}
	return cutBytes(strings.Trim(b.String(), " \t."), limit)
}

// cutBytes cuts s to limit bytes, never inside a character.
func cutBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := 0
	for i, r := range s {
		sz := utf8.RuneLen(r)
		if sz < 0 {
			sz = 1
		}
		if n+sz > limit {
			return s[:i]
		}
		n += sz
	}
	return s
}

// trackTitle is a track's clean-title source: its own title (the server often sends the file's
// name for it), else the filename less extension, else "Chapter N".
func trackTitle(t library.Track) string {
	s := strings.TrimSpace(t.Title)
	if s != "" && t.Ext != "" && strings.HasSuffix(s, t.Ext) {
		s = strings.TrimSpace(s[:len(s)-len(t.Ext)])
	}
	if s == "" {
		s = strings.TrimSuffix(strings.TrimSpace(t.Filename), t.Ext)
	}
	if s == "" {
		s = "Chapter " + strconv.Itoa(t.Index)
	}
	return s
}

// TrackName is a track's card name: NN - clean title.ext, the index zero-padded to the track
// count's width (01…46, 001…120) so the firmware's name order equals book order. budget caps
// the name's bytes.
func TrackName(t library.Track, count, budget int) string {
	w := len(strconv.Itoa(count))
	if w < 2 {
		w = 2
	}
	titleBudget := budget - w - 3 - len(t.Ext) // "NN - " and the extension
	if titleBudget < 1 {
		titleBudget = 1
	}
	return pad(w-len(strconv.Itoa(t.Index))) + strconv.Itoa(t.Index) + " - " +
		Sanitize(trackTitle(t), titleBudget) + t.Ext
}

// pad is n zeros.
func pad(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("0", n)
}

// BookFolder is a book's folder under the card's Audiobooks/.
func BookFolder(card, author, title string) string {
	return filepath.Join(card, "Audiobooks", Sanitize(author, nameMax), Sanitize(title, nameMax))
}

// TrackPath is a track's whole card path, its name cut to keep the path within pathMax bytes.
func TrackPath(folder string, t library.Track, count int) string {
	budget := pathMax - len(folder) - 1
	if budget > nameMax {
		budget = nameMax
	}
	if budget < 1 {
		budget = 1
	}
	return filepath.Join(folder, TrackName(t, count, budget))
}

// BookFilePath is a single-file book's card path (<Book Title>.m4b), the same path rule.
func BookFilePath(folder, title, ext string) string {
	budget := pathMax - len(folder) - 1 - len(ext)
	if budget > nameMax {
		budget = nameMax
	}
	if budget < 1 {
		budget = 1
	}
	return filepath.Join(folder, Sanitize(title, budget)+ext)
}
