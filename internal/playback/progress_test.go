package playback

// The record's tests: progress.json's load/save round trip and the pending cap.

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := New(SideFromBase(filepath.Join(dir, "q2-t")), dir)
	p.parkLocked("li_1", 2, 7815, 36000, false)
	p.saveLocked()
	if b, _ := p.Position("li_1"); b.BookTime != 7815 {
		t.Fatal("the record did not take")
	}
	// A fresh player reads the same file.
	p2 := New(SideFromBase(filepath.Join(dir, "q2-t")), dir)
	b, ok := p2.Position("li_1")
	if !ok || !b.Pending || b.TrackIndex != 2 || b.UpdatedAt == 0 {
		t.Errorf("reloaded %+v ok %v", b, ok)
	}
}

func TestPendingCap(t *testing.T) {
	dir := t.TempDir()
	p := New(SideFromBase(filepath.Join(dir, "q2-t")), dir)
	// A clock that moves a millisecond a park, so the stamps order the eviction.
	ms := int64(1700000000000)
	p.nowFunc = func() time.Time { ms++; return time.UnixMilli(ms) }
	// 64 books pending: the cap's edge.
	for i := 0; i < pendingCap; i++ {
		p.parkLocked(itoa(i), 0, 1, 2, false)
	}
	if p.PendingCount() != pendingCap {
		t.Fatalf("%d pending", p.PendingCount())
	}
	// One more: the oldest stamp yields, and the count holds.
	p.parkLocked("new", 0, 1, 2, false)
	if p.PendingCount() != pendingCap {
		t.Fatalf("the cap did not hold: %d", p.PendingCount())
	}
	if b, _ := p.Position("0"); b.Pending {
		t.Error("the oldest pending entry did not yield")
	}
	if b, _ := p.Position("new"); !b.Pending {
		t.Error("the newest entry was not kept")
	}
}
