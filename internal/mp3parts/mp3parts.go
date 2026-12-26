// Package mp3parts plans the MP3 parts of a single-file M4B/M4A book. The Q2's player indexes
// every sample of an MP4 file before it plays; long books exhaust its memory, and MP3 is the
// format the firmware handles most reliably. Parts follow the server's chapters where they are
// usable, split overlong chapters, and fall back to fixed-length parts for books without chapters.
package mp3parts

import (
	"math"
	"sort"
	"strings"

	"q2-audiobookshelf/internal/abs"
)

const (
	// MaxSeconds is the longest part aimed for. Chapter metadata is sometimes a single
	// whole-book chapter (hours long), so no part may exceed this.
	MaxSeconds = 10 * 60
	// BytesPerSecond is 64 kbps in bytes, the MP3 encoder's default bitrate.
	BytesPerSecond = 64000 / 8
	// HeaderOverhead is the ID3/frame overhead allowance in a part's size estimate.
	HeaderOverhead = 2048
)

// Part is one derived MP3 file: a time range of the original M4B/M4A.
type Part struct {
	Index    int     `json:"index"` // 1-based; also the sidecar URL's part number
	Start    float64 `json:"start"` // seconds into the source
	Duration float64 `json:"duration"`
	Title    string  `json:"title"`
	Bytes    int64   `json:"bytes"` // expected MP3 size; the encoder's exact file may be a few bytes larger
}

// EstimateBytes is the expected CBR file size for a duration.
func EstimateBytes(duration float64) int64 {
	if duration <= 0 {
		return 0
	}
	return int64(math.Ceil(duration*BytesPerSecond)) + HeaderOverhead
}

// Plan returns the MP3 parts covering the whole book, in order. duration is the book's length
// in seconds; chapters are the server's (possibly empty or unreliable) chapter list.
func Plan(duration float64, chapters []abs.Chapter) []Part {
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 {
		return nil
	}
	type chapter struct {
		start, end float64
		title      string
	}
	var chs []chapter
	for _, c := range chapters {
		s, e := c.Start, c.End
		if math.IsNaN(s) || math.IsNaN(e) || e <= s || e <= 0 || s >= duration {
			continue
		}
		if s < 0 {
			s = 0
		}
		if e > duration {
			e = duration
		}
		chs = append(chs, chapter{start: s, end: e, title: strings.TrimSpace(c.Title)})
	}
	sort.Slice(chs, func(i, j int) bool {
		if chs[i].start != chs[j].start {
			return chs[i].start < chs[j].start
		}
		return chs[i].end < chs[j].end
	})

	// Fixed-length parts when there are no usable chapters.
	if len(chs) == 0 {
		n := int(math.Ceil(duration / MaxSeconds))
		if n < 1 {
			n = 1
		}
		out := make([]Part, 0, n)
		for i := 0; i < n; i++ {
			start := duration * float64(i) / float64(n)
			end := duration * float64(i+1) / float64(n)
			out = append(out, Part{Index: i + 1, Start: start, Duration: end - start,
				Title: "Part " + itoa(i+1), Bytes: EstimateBytes(end - start)})
		}
		return out
	}

	// Boundary partition: every chapter start/end is a boundary, so gaps and overlaps still
	// produce one continuous cover of the book.
	bounds := []float64{0, duration}
	for _, c := range chs {
		if c.start > 0 && c.start < duration {
			bounds = append(bounds, c.start)
		}
		if c.end > 0 && c.end < duration {
			bounds = append(bounds, c.end)
		}
	}
	sort.Float64s(bounds)
	uniq := bounds[:0]
	for _, b := range bounds {
		if len(uniq) == 0 || b-uniq[len(uniq)-1] > 0.001 {
			uniq = append(uniq, b)
		}
	}
	// The partition must end at the book's exact duration.
	if uniq[len(uniq)-1] < duration {
		uniq = append(uniq, duration)
	} else {
		uniq[len(uniq)-1] = duration
	}

	var out []Part
	for i := 0; i+1 < len(uniq); i++ {
		a, b := uniq[i], uniq[i+1]
		if b-a <= 0.001 {
			continue
		}
		mid := (a + b) / 2
		title := ""
		for _, c := range chs {
			if c.start <= mid && mid < c.end {
				title = c.title
				break
			}
		}
		if title == "" {
			title = "Part " + itoa(len(out)+1)
		}
		n := int(math.Ceil((b - a) / MaxSeconds))
		if n < 1 {
			n = 1
		}
		for j := 0; j < n; j++ {
			start := a + (b-a)*float64(j)/float64(n)
			end := a + (b-a)*float64(j+1)/float64(n)
			t := title
			if n > 1 {
				t = title + " (" + itoa(j+1) + "/" + itoa(n) + ")"
			}
			out = append(out, Part{Index: len(out) + 1, Start: start, Duration: end - start,
				Title: t, Bytes: EstimateBytes(end - start)})
		}
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	if n < 0 {
		return "-" + itoa(-n)
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
