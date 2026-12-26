package main

// A streamed single-file M4B's memory guard. q2-pod's player checks a local .m4b/.m4a's sample
// index against MemAvailable before it opens it (mp4_start_fits), but that check reads the card
// path, so a relay URL (a streamed track) bypasses it. FFmpeg's mov demuxer still indexes every
// sample of the stream before it plays; a 20-hour book is ~3 million samples (~88 MB), and the
// Q2's 128 MB runs out — the player stalls at 0:00 and the whole device stops answering. The app
// makes the same check over HTTP Range before it writes such a book's queue, so a too-long
// single-file M4B gets the firmware's own "Too long to play" message instead of a freeze.

import (
	"context"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/playback"
	"q2-audiobookshelf/internal/sync"
)

const (
	// FFmpeg's cost per sample: a 24-byte AVIndexEntry plus a 4-byte stsz size entry (q2-pod's
	// chapters.h). The firmware's local-file estimate uses 16 B; the real allocation is 28 B.
	streamM4BSampleBytes = 28
	// The room the Q2 needs for everything besides the index while the book starts.
	streamM4BSpareKB = 16 * 1024
	// The guard's own time budget: a few tiny Range reads must not delay the Q2SPOT reply past
	// the firmware's 15 s, and a server that cannot answer falls through to the play attempt.
	streamM4BCheckIn = 5 * time.Second
)

// memAvailableKB is the Q2's MemAvailable, the same figure q2-pod reads. A test substitutes it.
var memAvailableKB = readMemAvailableKB

func readMemAvailableKB() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(line, "MemAvailable:"))
		if len(f) == 0 {
			return -1
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return -1
		}
		return n
	}
	return -1
}

// m4bIndexTooLong is the memory comparison: samples at FFmpeg's cost plus the spare must fit
// MemAvailable. Zero samples or an unknown figure never refuses (the firmware plays as stock).
func m4bIndexTooLong(samples uint64, availKB int64) bool {
	if samples == 0 || availKB <= 0 {
		return false
	}
	needKB := int64(samples)*streamM4BSampleBytes/1024 + streamM4BSpareKB
	return needKB > availKB
}

// streamM4BTooLong reports whether a book about to play would be a single-file M4B streamed
// over the relay whose sample index will not fit the Q2's memory. Over 15 hours is refused
// outright: that is the app's download warning line, and on the device a streamed book near it
// has no firmware check to stop it, even when MemAvailable still reads high before the player
// allocates. Under it, the actual sample count decides.
func (a *app) streamM4BTooLong(rec library.BookRecord, book playback.Book) bool {
	if !rec.CardSingleFile() || streamNote(book) == "" {
		return false
	}
	if rec.Duration > sync.M4BWarnHours*3600 {
		log.Printf("playback: %s: single-file M4B %.1f h over %d h — not streaming",
			rec.ID, rec.Duration/3600, sync.M4BWarnHours)
		return true
	}
	c := a.store.Client()
	if c == nil || len(rec.Tracks) == 0 || rec.Tracks[0].ContentURL == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), streamM4BCheckIn)
	defer cancel()
	samples, err := c.MP4Samples(ctx, rec.Tracks[0].ContentURL)
	if err != nil {
		log.Printf("playback: %s: M4B index check: %v", rec.ID, err)
		return false
	}
	if samples == 0 {
		return false
	}
	avail := memAvailableKB()
	needKB := int64(samples)*streamM4BSampleBytes/1024 + streamM4BSpareKB
	log.Printf("playback: %s: M4B index %d samples, need %d KB, available %d KB",
		rec.ID, samples, needKB, avail)
	if m4bIndexTooLong(samples, avail) {
		log.Printf("playback: %s: too long for the Q2's memory — not streaming", rec.ID)
		return true
	}
	return false
}
