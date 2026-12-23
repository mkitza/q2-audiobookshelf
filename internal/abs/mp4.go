package abs

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// MP4Samples counts the audio frames in an MP4-family track (M4B/M4A/MP4) by reading only its
// box headers over HTTP Range — the same walk q2-pod's mp4_index_bytes makes on a card file.
// The firmware's player indexes every sample before it plays, and for a relay URL (a stream)
// its local-file memory guard never sees the path: the app asks this so it can make that check
// itself before handing a long book to the player.
func (c *Client) MP4Samples(ctx context.Context, rel string) (uint64, error) {
	// A one-byte read answers the total size in Content-Range.
	_, total, err := c.readRange(ctx, rel, 0, 0)
	if err != nil {
		return 0, err
	}
	return c.mp4SamplesIn(ctx, rel, 0, total, 0)
}

// readRange fetches [start, end] inclusive of a track's bytes and returns the file's total size
// from Content-Range. The response body is cut at the ask even if a server ignores Range and
// answers 200 with the whole file.
func (c *Client) readRange(ctx context.Context, rel string, start, end int64) ([]byte, int64, error) {
	if start < 0 || end < start {
		return nil, 0, fmt.Errorf("bad byte range %d-%d", start, end)
	}
	resp, err := c.StreamRange(ctx, rel, fmt.Sprintf("bytes=%d-%d", start, end))
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	want := end - start + 1
	b, err := io.ReadAll(io.LimitReader(resp.Body, want))
	if err != nil {
		return nil, 0, err
	}
	var total int64 = -1
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		// bytes 0-99/1174908696
		if i := strings.LastIndexByte(cr, '/'); i >= 0 {
			if n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil {
				total = n
			}
		}
	}
	if total < 0 {
		if resp.StatusCode == http.StatusOK && resp.ContentLength >= 0 {
			total = resp.ContentLength
		} else if resp.StatusCode == http.StatusOK {
			// no length: read the whole answer is too much; the caller cannot bound boxes
			return nil, 0, fmt.Errorf("the server gave no track length")
		}
	}
	if total < 0 {
		return nil, 0, fmt.Errorf("the server's Content-Range didn't parse: %q", resp.Header.Get("Content-Range"))
	}
	if resp.StatusCode == http.StatusOK && start > 0 {
		return nil, 0, fmt.Errorf("the server ignored the Range header")
	}
	if int64(len(b)) < want && start+int64(len(b)) < total {
		return nil, 0, io.ErrUnexpectedEOF
	}
	return b, total, nil
}

// mp4Box is one ISO-BMFF box header: its type, the offset of its payload and its end offset.
type mp4Box struct {
	typ          string
	payload, end int64
}

// readBox reads one box header at offset at inside [0,total). A size of 0 runs to the end; a
// size of 1 is followed by a 64-bit size.
func (c *Client) readBox(ctx context.Context, rel string, at, total int64) (mp4Box, error) {
	if total-at < 8 {
		return mp4Box{}, io.ErrUnexpectedEOF
	}
	n := int64(16)
	if total-at < n {
		n = total - at
	}
	b, _, err := c.readRange(ctx, rel, at, at+n-1)
	if err != nil {
		return mp4Box{}, err
	}
	if len(b) < 8 {
		return mp4Box{}, io.ErrUnexpectedEOF
	}
	size := int64(binary.BigEndian.Uint32(b[:4]))
	typ := string(b[4:8])
	head := int64(8)
	if size == 1 {
		if len(b) < 16 {
			return mp4Box{}, io.ErrUnexpectedEOF
		}
		usize := binary.BigEndian.Uint64(b[8:16])
		if usize > uint64(total-at) || usize < 16 {
			return mp4Box{}, fmt.Errorf("bad %s box size %d", typ, usize)
		}
		size = int64(usize)
		head = 16
	} else if size == 0 {
		size = total - at
	}
	if size < head || size > total-at {
		return mp4Box{}, fmt.Errorf("bad %s box size %d at %d", typ, size, at)
	}
	return mp4Box{typ: typ, payload: at + head, end: at + size}, nil
}

// mp4SamplesIn walks the boxes in [start,end), descending into the five metadata containers and
// counting the sample tables stsz/stz2 — the firmware's mp4_samples, over Range reads.
func (c *Client) mp4SamplesIn(ctx context.Context, rel string, start, end int64, depth int) (uint64, error) {
	var n uint64
	for at := start; end-at >= 8; {
		b, err := c.readBox(ctx, rel, at, end)
		if err != nil {
			return 0, err
		}
		switch {
		case depth < 5 && (b.typ == "moov" || b.typ == "trak" || b.typ == "mdia" ||
			b.typ == "minf" || b.typ == "stbl"):
			got, err := c.mp4SamplesIn(ctx, rel, b.payload, b.end, depth+1)
			if err != nil {
				return 0, err
			}
			n += got
		case b.typ == "stsz" || b.typ == "stz2":
			if b.end-b.payload >= 12 {
				h, _, err := c.readRange(ctx, rel, b.payload, b.payload+11)
				if err != nil {
					return 0, err
				}
				if len(h) < 12 {
					return 0, io.ErrUnexpectedEOF
				}
				// version/flags (4), sample size (4) or field size (1)+pad (3), sample count (4)
				n += uint64(binary.BigEndian.Uint32(h[8:12]))
			}
		}
		at = b.end
	}
	return n, nil
}
