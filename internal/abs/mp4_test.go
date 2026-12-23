package abs

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// mp4box builds one ISO-BMFF box from payloads.
func mp4box(typ string, payload ...[]byte) []byte {
	n := 8
	for _, p := range payload {
		n += len(p)
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[:4], uint32(n))
	copy(b[4:8], typ)
	for _, p := range payload {
		b = append(b, p...)
	}
	return b
}

// stsz is a sample-size table with count entries: version/flags, uniform size 0, count.
func stsz(count uint32) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b[8:12], count)
	return mp4box("stsz", b)
}

func TestMP4Samples(t *testing.T) {
	// ftyp, a moov nested like a real M4B (trak > mdia > minf > stbl > stsz), then mdat.
	moov := mp4box("moov", mp4box("trak", mp4box("mdia", mp4box("minf",
		mp4box("stbl", stsz(3150955))))))
	body := append(append(mp4box("ftyp", []byte("M4B \x00\x00\x00\x00")), moov...),
		mp4box("mdat", make([]byte, 1000))...)
	var requests int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Range") == "" {
			w.WriteHeader(http.StatusOK)
			w.Write(body)
			return
		}
		http.ServeContent(w, r, "book.m4b", time.Time{}, bytes.NewReader(body))
	}))
	defer s.Close()
	c, err := New(s.URL, "tok", agent, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	n, err := c.MP4Samples(context.Background(), "/s/item/li_1/file/1")
	if err != nil {
		t.Fatalf("MP4Samples: %v", err)
	}
	if n != 3150955 {
		t.Fatalf("samples %d, want 3150955", n)
	}
	if requests == 0 || requests > 20 {
		t.Errorf("%d Range requests: the walk should read headers only", requests)
	}
}

// TestMP4Samples64BitBox: size 1 carries a 64-bit size; a size 0 box runs to the end.
func TestMP4Samples64BitBox(t *testing.T) {
	inner := stsz(42)
	b := make([]byte, 16)
	binary.BigEndian.PutUint32(b[:4], 1)
	copy(b[4:8], "moov")
	binary.BigEndian.PutUint64(b[8:16], uint64(16+len(inner)))
	body := append(b, inner...)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "book.m4b", time.Time{}, bytes.NewReader(body))
	}))
	defer s.Close()
	c, _ := New(s.URL, "tok", agent, 5*time.Second)
	n, err := c.MP4Samples(context.Background(), "/s/item/li_1/file/1")
	if err != nil || n != 42 {
		t.Fatalf("samples %d, %v", n, err)
	}
}
