package sync

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2"
)

// The queue's workhorse: one track at a time, resumed with Range, checkpointed by the partial
// file itself (the plan's §9.3). A stop — TERM, USB storage, Wi-Fi gone — leaves the partial and
// the next run resumes from it; a rename into the Audiobooks folder happens only when the
// transfer is verified complete and size-matched.

// chunk is the checkpoint size: the partial as it stands is the checkpoint, so the bytes hit
// the card synced every chunk.
const chunk = 8 << 20

// download runs one track's work order and leaves the queue's state telling the story. ctx is
// this worker's own: a retired worker's download sees it cancelled and touches nothing.
func (e *Engine) download(ctx context.Context, p pick) {
	if ctx.Err() != nil {
		return
	}
	id := p.bp.ID
	// A sidecar part's exact MP3 length is known only once encoded; the estimate in the record
	// is a few bytes off, so ask the sidecar before checking space or writing the body.
	if abs.IsSidecarURL(p.track.Track.ContentURL) {
		hctx, hcancel := context.WithTimeout(ctx, 12*time.Minute)
		sz, err := e.store.SidecarSize(hctx, p.track.Track.ContentURL)
		hcancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			e.Lock()
			bs := e.st[id]
			if bs == nil {
				bs = &BookState{ID: id, Title: p.bp.Title, Author: p.bp.Author}
				e.st[id] = bs
			}
			key := id + "/" + itoa(p.track.Track.Index)
			e.fails[key]++
			if e.fails[key] >= 2 {
				bs.Failed++
				bs.Note = "failed twice: " + p.track.Track.Filename
			} else {
				bs.Note = "the part could not be prepared; trying again"
			}
			e.Unlock()
			e.finishState(ctx, id)
			return
		}
		if sz > 0 && sz != p.track.Track.Size {
			old := p.track.Track.Size
			p.track.Track.Size = sz
			p.bp.Total += sz - old
			idx := p.track.Track.Index
			e.Lock()
			e.saveBooksLocked(func(books library.Books) {
				if r := books[id]; r != nil {
					for i := range r.Parts {
						if r.Parts[i].Index == idx {
							r.Parts[i].Size = sz
						}
					}
				}
			})
			if bs := e.st[id]; bs != nil && bs.Total > 0 {
				bs.Total += sz - old
				bs.Have += sz - old
			}
			e.Unlock()
		}
	}
	e.Lock()
	bs := e.st[id]
	if bs == nil {
		bs = &BookState{ID: id, Title: p.bp.Title, Author: p.bp.Author}
		e.st[id] = bs
	}
	bs.Phase, bs.Note = PhaseActive, ""
	if bs.Total == 0 { // the book's own size, set once: the queue's later plans shrink
		bs.Total = p.bp.Total
		bs.Have = p.bp.Total - p.bp.Bytes
		bs.NotPlayable = p.bp.NotPlayable
	}
	for _, other := range e.st { // the last active book goes back to waiting
		if other.ID != id && other.Phase == PhaseActive {
			other.Phase = PhaseWaiting
		}
	}
	e.Unlock()
	atomic.StoreInt64(&e.live, 0)

	// the card's free space decides per track: a book that mostly fits lands what fits
	needed := p.track.Track.Size - p.track.Have + spaceMargin
	if e.Free(e.card) < needed {
		e.Lock()
		bs.Skipped++
		e.skipped[id+"/"+itoa(p.track.Track.Index)] = true
		bs.Note = "no room on the card for " + p.track.Track.Filename
		e.Unlock()
		e.finishState(ctx, id)
		return
	}

	err := e.fetchTrack(ctx, p)
	e.Lock()
	e.plan = nil // the plan's numbers changed: the next pick recomputes
	switch {
	case err == nil:
		bs.Have += p.track.Track.Size - p.track.Have
		delete(e.fails, id+"/"+itoa(p.track.Track.Index))
	case errors.Is(err, abs.ErrNotFound):
		bs.Missing++
		e.missing[id+"/"+itoa(p.track.Track.Index)] = true
		bs.Note = "the server no longer has " + p.track.Track.Filename
		delete(e.fails, id+"/"+itoa(p.track.Track.Index))
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		e.Unlock()
		return // a stop mid-track: the partial stands, nothing more to say
	default:
		key := id + "/" + itoa(p.track.Track.Index)
		e.fails[key]++
		if e.fails[key] >= 2 {
			bs.Failed++
			bs.Note = "failed twice: " + p.track.Track.Filename
		} else {
			bs.Note = "the connection dropped; trying again"
		}
	}
	e.Unlock()
	e.finishState(ctx, id)
}

// finishState re-reads the record after a track and names the book's phase; the book's cover
// lands once its tracks do.
func (e *Engine) finishState(ctx context.Context, id string) {
	e.Lock()
	rc, haveRec := library.LoadBooks(e.dir)[id]
	bs := e.st[id]
	var rec library.BookRecord
	wantCover := false
	if bs != nil && haveRec {
		rec = *rc
		play, on := 0, e.onCard(rec)
		for _, t := range rec.PlayTracks() {
			if playable[t.Codec] {
				play++
			}
		}
		phase := bs.Phase
		switch {
		case play > 0 && on >= play:
			phase = PhaseDone
		case bs.Failed > 0:
			phase = PhaseFailed
		case on > 0:
			phase = PhasePartial
		default:
			phase = PhaseWaiting
		}
		// a paused book keeps its pause while work remains, but a book that just
		// completed is done whatever the pause says — otherwise the row offers Resume forever
		if bs.Phase != PhasePaused || phase == PhaseDone {
			bs.Phase = phase
		}
		wantCover = (phase == PhaseDone || phase == PhasePartial) &&
			!hasCover(&rec) && e.store.Client() != nil
	}
	e.Unlock()
	if wantCover {
		if err := e.fetchCover(ctx, &rec); err != nil {
			logf("cover.jpg for %s: %v", rec.Title, err)
		}
	}
}

// hasCover is whether the record's files hold the folder's cover.jpg.
func hasCover(rec *library.BookRecord) bool {
	for _, f := range rec.Files {
		if filepath.Base(f) == "cover.jpg" {
			return true
		}
	}
	return false
}

// fetchCover fetches the 400 px cover and writes it beside the tracks (the plan's §9.4), for
// Cover Flow and Now Playing art read from the card itself.
func (e *Engine) fetchCover(ctx context.Context, rec *library.BookRecord) error {
	c := e.store.Client()
	if c == nil || rec.Folder == "" {
		return errors.New("no folder to write the cover into")
	}
	jpg, err := c.CoverSize(ctx, rec.ID, 400)
	if err != nil {
		return err
	}
	path := filepath.Join(rec.Folder, "cover.jpg")
	if err := q2.WriteFile(path, jpg); err != nil {
		return err
	}
	e.Lock()
	defer e.Unlock()
	e.saveBooksLocked(func(books library.Books) {
		if r := books[rec.ID]; r != nil {
			for _, f := range r.Files {
				if f == path {
					return
				}
			}
			r.Files = append(r.Files, path)
		}
	})
	return nil
}

// fetchTrack streams one track to its partial, then renames it into place. The partial's own
// length is the resume point; the write goes through q2.Append, which syncs every chunk, so a
// pulled card leaves the synced prefix valid. A finished transfer whose length differs from the
// manifest's size discards the partial and refetches from byte 0.
func (e *Engine) fetchTrack(ctx context.Context, p pick) error {
	t := p.track.Track
	if _, ok := e.Record(p.bp.ID); !ok {
		return errors.New("the book was removed") // gone mid-run: no folders, no file
	}
	target := p.bp.pathFor(t)
	partial := e.partialPath(p.bp.ID, t.Index)
	if err := os.MkdirAll(p.bp.Folder, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(partial), 0o755); err != nil {
		return err
	}
	// a partial already the whole track's size holds every byte: only the move into place is
	// left (an earlier pass died between write and rename). Finish it without another ask.
	if st, err := os.Stat(partial); err == nil && st.Size() == t.Size && t.Size > 0 {
		return e.renameRecorded(p, partial, target)
	}
	have := p.track.Have

	for attempt := 0; ; attempt++ {
		body, status, err := e.stream(ctx, t.ContentURL, have)
		if errors.Is(err, context.Canceled) {
			return err
		}
		if err != nil {
			return err
		}
		if have > 0 && status != 206 { // the server ignored the Range: start the file over
			body.Close()
			have = 0
			if attempt > 0 {
				return errors.New("the server will not resume")
			}
			continue
		}
		_, werr := e.writeBody(ctx, partial, have, body, t.Size)
		body.Close()
		if werr != nil {
			return werr
		}
		if st, err := os.Stat(partial); err != nil || st.Size() != t.Size {
			os.Remove(partial)
			return errors.New("the track's size does not match the manifest")
		}
		return e.renameRecorded(p, partial, target)
	}
}

// renameRecorded moves a finished partial into place and notes the file in the record, both
// under the engine lock: a Remove that races the rename either sees the record before the file
// (and deletes both) or after (and the record lists what landed) — never an untracked file.
func (e *Engine) renameRecorded(p pick, partial, target string) error {
	e.Lock()
	defer e.Unlock()
	if _, ok := library.LoadBooks(e.dir)[p.bp.ID]; !ok {
		os.Remove(partial) // nothing of a removed book stays behind, not even a finished partial
		return errors.New("the book was removed")
	}
	if err := os.Rename(partial, target); err != nil {
		return err
	}
	e.saveBooksLocked(func(books library.Books) {
		r := books[p.bp.ID]
		if r == nil {
			return
		}
		for _, f := range r.Files {
			if f == target {
				return
			}
		}
		r.Files = append(r.Files, target)
	})
	return nil
}

// stream opens the track's bytes from byte have, routing sidecar part URLs through the store.
func (e *Engine) stream(ctx context.Context, rel string, have int64) (io.ReadCloser, int, error) {
	if e.store.Client() == nil {
		return nil, 0, abs.ErrOffline
	}
	return e.store.TrackStream(ctx, rel, have)
}

// writeBody reads the stream onto the card in whole checkpoint chunks: the network hands out
// small reads, and an open-write-sync-close per small read would grind a real card's exFAT all
// day — the bytes stage in memory until a chunk is full, then land in one synced write. The
// live byte count moves with what is written, so a single-file book's row crawls forward too.
func (e *Engine) writeBody(ctx context.Context, partial string, from int64, body io.Reader, size int64) (int64, error) {
	buf := make([]byte, chunk)
	off := from
	moved := int64(0)
	last := time.Now()
	flush := func(n int) error {
		if err := q2.Append(partial, off, buf[:n]); err != nil {
			return err
		}
		off += int64(n)
		moved += int64(n)
		atomic.AddInt64(&e.live, int64(n))
		now := time.Now()
		if dt := now.Sub(last).Seconds(); dt > 0.2 {
			e.addRate(float64(n) / dt)
			last = now
		}
		return nil
	}
	for {
		got := 0
		for got < len(buf) {
			if ctx.Err() != nil {
				return moved, ctx.Err()
			}
			n, rerr := body.Read(buf[got:])
			got += n
			if size > 0 && off+int64(got) > size { // a lying cache: refuse the extra bytes
				return moved, errors.New("the server sent more than the manifest promises")
			}
			if rerr != nil {
				if got > 0 { // a final short piece: write what came before reporting the end
					if err := flush(got); err != nil {
						return moved, err
					}
					got = 0
				}
				if rerr == io.EOF {
					return moved, nil
				}
				return moved, rerr
			}
		}
		if err := flush(got); err != nil {
			return moved, err
		}
	}
}

// addRate folds a transfer's speed into the smoothed bytes-per-second.
func (e *Engine) addRate(bps float64) {
	e.Lock()
	switch {
	case e.rate == 0:
		e.rate = bps
	default:
		e.rate = e.rate*0.7 + bps*0.3
	}
	e.Unlock()
}
