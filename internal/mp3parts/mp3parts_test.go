package mp3parts

import (
	"math"
	"strings"
	"testing"

	"q2-audiobookshelf/internal/abs"
)

// cover checks the partition: positive parts, contiguous from 0 to duration, exact index order.
func cover(t *testing.T, parts []Part, duration float64) {
	t.Helper()
	if len(parts) == 0 {
		t.Fatal("no parts")
	}
	at := 0.0
	for i, p := range parts {
		if p.Index != i+1 {
			t.Errorf("part %d has index %d", i, p.Index)
		}
		if math.Abs(p.Start-at) > 0.002 {
			t.Errorf("part %d starts at %.3f, want %.3f", i+1, p.Start, at)
		}
		if p.Duration <= 0 || p.Duration > MaxSeconds+0.002 {
			t.Errorf("part %d duration %.3f", i+1, p.Duration)
		}
		if p.Title == "" || p.Bytes <= 0 {
			t.Errorf("part %d empty title/bytes: %+v", i+1, p)
		}
		at += p.Duration
	}
	if math.Abs(at-duration) > 0.01 {
		t.Errorf("parts cover %.3f s, book is %.3f s", at, duration)
	}
}

func TestPlanNoChapters(t *testing.T) {
	parts := Plan(3600, nil)
	if len(parts) != 6 {
		t.Fatalf("%d parts, want 6", len(parts))
	}
	cover(t, parts, 3600)
	for i, p := range parts {
		if p.Title != "Part "+itoa(i+1) {
			t.Errorf("part %d title %q", i+1, p.Title)
		}
		if math.Abs(p.Duration-600) > 0.01 {
			t.Errorf("part %d duration %.3f", i+1, p.Duration)
		}
	}
}

func TestPlanChapters(t *testing.T) {
	parts := Plan(1000, []abs.Chapter{
		{Start: 0, End: 200, Title: "Intro"},
		{Start: 200, End: 500, Title: "Chapter 1"},
		{Start: 500, End: 1000, Title: "Chapter 2"},
	})
	cover(t, parts, 1000)
	if len(parts) != 3 {
		t.Fatalf("%d parts: %+v", len(parts), parts)
	}
	for i, want := range []string{"Intro", "Chapter 1", "Chapter 2"} {
		if parts[i].Title != want {
			t.Errorf("part %d title %q, want %q", i+1, parts[i].Title, want)
		}
	}
}

func TestPlanSplitsOverlongChapter(t *testing.T) {
	// One 27-hour "chapter" must be split into MaxSeconds parts, not encoded as one file.
	parts := Plan(27*3600, []abs.Chapter{{Start: 0, End: 27 * 3600, Title: "Whole Book"}})
	cover(t, parts, 27*3600)
	if len(parts) != 162 {
		t.Fatalf("%d parts, want 162", len(parts))
	}
	if !strings.Contains(parts[0].Title, "Whole Book") || !strings.Contains(parts[0].Title, "(1/162)") {
		t.Errorf("first title %q", parts[0].Title)
	}
	if !strings.Contains(parts[161].Title, "(162/162)") {
		t.Errorf("last title %q", parts[161].Title)
	}
}

func TestPlanGapsAndBadChapters(t *testing.T) {
	// A gap before the first chapter and an overlapping/out-of-range chapter still cover the book.
	parts := Plan(1300, []abs.Chapter{
		{Start: -10, End: 100, Title: "Bad start"},
		{Start: 300, End: 700, Title: "Middle"},
		{Start: 650, End: 2000, Title: "Overlaps"},
		{Start: 10, End: 10, Title: "Empty"},
	})
	cover(t, parts, 1300)
	if len(parts) < 3 {
		t.Fatalf("expected several parts: %+v", parts)
	}
}

func TestPlanBadDuration(t *testing.T) {
	for _, d := range []float64{0, -5, math.NaN(), math.Inf(1)} {
		if parts := Plan(d, nil); parts != nil {
			t.Errorf("duration %v produced %d parts", d, len(parts))
		}
	}
}
