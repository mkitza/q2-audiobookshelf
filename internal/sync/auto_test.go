package sync

import (
	"context"
	"strings"
	"testing"
)

// TestAddAutoGuardRails is the auto-download engine half: a normal book joins the set, an
// already-queued book is a quiet no, and the codec, M4B-length and free-space guard rails skip
// a book with a reason rather than forcing it in.
func TestAddAutoGuardRails(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"ok": {title: "Normal Book", author: "A", tracks: []trackSpec{
			{size: 3000, codec: "mp3", ext: ".mp3"},
		}},
		"ogg": {title: "Ogg Book", author: "A", tracks: []trackSpec{
			{size: 3000, codec: "ogg", ext: ".ogg"},
		}},
		"long": {title: "Very Long", author: "A", dur: 25 * 3600, tracks: []trackSpec{
			{size: 3000, codec: "m4b", ext: ".m4b"},
		}},
		"warn": {title: "Long", author: "A", dur: 16 * 3600, tracks: []trackSpec{
			{size: 3000, codec: "m4b", ext: ".m4b"},
		}},
		"big": {title: "Big", author: "A", tracks: []trackSpec{
			{size: 2 << 20, codec: "mp3", ext: ".mp3"},
			{size: 2 << 20, codec: "mp3", ext: ".mp3"},
		}},
	}}
	e, _, _, _ := openEngine(t, f)
	ctx := context.Background()

	if ok, note, _ := e.AddAuto(ctx, "ok", 0); !ok || note != "" {
		t.Fatalf("normal book: added=%v note=%q", ok, note)
	}
	if ok, note, _ := e.AddAuto(ctx, "ok", 0); ok || note != "" {
		t.Fatalf("already queued book: added=%v note=%q", ok, note)
	}
	if ok, note, _ := e.AddAuto(ctx, "ogg", 0); ok || !strings.Contains(note, "no playable") {
		t.Errorf("ogg book: added=%v note=%q", ok, note)
	}
	if ok, note, _ := e.AddAuto(ctx, "long", 0); ok || !strings.Contains(note, "24") {
		t.Errorf("25 h M4B: added=%v note=%q", ok, note)
	}
	if ok, note, _ := e.AddAuto(ctx, "warn", 0); !ok || !strings.Contains(note, "15") {
		t.Errorf("16 h M4B: added=%v note=%q", ok, note)
	}
	e.Free = func(string) int64 { return 1 << 20 } // big needs 4 MB + the 1 MB margin
	if ok, note, _ := e.AddAuto(ctx, "big", 0); ok || !strings.Contains(note, "free space") {
		t.Errorf("over free space: added=%v note=%q", ok, note)
	}
	set := e.Set()
	if len(set) != 2 || set[0] != "ok" || set[1] != "warn" {
		t.Fatalf("sync set: %v", set)
	}
}

// TestAddAutoReservedSpace: the pass's reservation counts against the free space, so several
// books that each fit alone cannot all be queued past the card's room.
func TestAddAutoReservedSpace(t *testing.T) {
	f := &fke{books: map[string]bookSpec{
		"a": {title: "A", author: "X", tracks: []trackSpec{{size: 2 << 20, codec: "mp3", ext: ".mp3"}}},
		"b": {title: "B", author: "X", tracks: []trackSpec{{size: 2 << 20, codec: "mp3", ext: ".mp3"}}},
	}}
	e, _, _, _ := openEngine(t, f)
	e.Free = func(string) int64 { return 4 << 20 } // 3 MB needed per book (with the 1 MB margin)
	ctx := context.Background()
	ok, note, need := e.AddAuto(ctx, "a", 0)
	if !ok || note != "" || need != 2<<20 {
		t.Fatalf("first book: ok=%v note=%q need=%d", ok, note, need)
	}
	if ok, note, _ := e.AddAuto(ctx, "b", need); ok || !strings.Contains(note, "free space") {
		t.Fatalf("second book past the reservation: ok=%v note=%q", ok, note)
	}
	if set := e.Set(); len(set) != 1 || set[0] != "a" {
		t.Fatalf("sync set: %v", set)
	}
}
