package library

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRecordsRoundTrip saves and loads books.json and sync.json, and recovers from a corrupt
// file (task 1.1): records are a cache, a corrupt one is the default, never a crash.
func TestRecordsRoundTrip(t *testing.T) {
	dir := t.TempDir()

	if b := LoadBooks(dir); len(b) != 0 {
		t.Fatalf("empty dir: %d records", len(b))
	}
	if s := LoadSync(dir); len(s) != 0 {
		t.Fatalf("empty dir: %d sync entries", len(s))
	}

	now := time.Now()
	rec := &BookRecord{ID: "li_1", Title: "Wizards First Rule", Author: "Terry Goodkind",
		Series: "Sword of Truth", Sequence: "1", Duration: 33857.4, Size: 480378881,
		Updated: 1650568404099, FetchedAt: now,
		Tracks: []Track{
			{Index: 1, Duration: 6004.7, Title: "… 01.mp3", Filename: "WFR 01.mp3", Ext: ".mp3",
				Size: 48037888, Codec: "mp3", ContentURL: "/s/item/li_1/WFR 01.mp3"},
			{Index: 2, StartOffset: 6004.7, Duration: 5996.2, Title: "… 02.mp3",
				Filename: "WFR 02.mp3", Ext: ".mp3", Size: 47974144, Codec: "mp3",
				ContentURL: "/s/item/li_1/WFR 02.mp3"},
		},
		Folder: "/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule",
		Files:  []string{"/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule/01 - Prologue.mp3"},
	}
	books := Books{"li_1": rec, "li_2": {ID: "li_2", Title: "Second", Tracks: []Track{
		{Index: 1, Ext: ".m4b", Size: 9, Codec: "aac", ContentURL: "/s/item/li_2/one.m4b"}}}}
	if err := SaveBooks(dir, books); err != nil {
		t.Fatal(err)
	}
	got := LoadBooks(dir)
	if len(got) != 2 || got["li_1"].Title != "Wizards First Rule" || got["li_1"].Size != rec.Size {
		t.Fatalf("books round trip: %+v", got["li_1"])
	}
	if len(got["li_1"].Tracks) != 2 || got["li_1"].Tracks[1].StartOffset != 6004.7 {
		t.Fatalf("tracks round trip: %+v", got["li_1"].Tracks)
	}
	if got["li_1"].FetchedAt.Unix() != now.Unix() {
		t.Errorf("fetchedAt: %v", got["li_1"].FetchedAt)
	}
	if !got["li_2"].SingleFile() || got["li_1"].SingleFile() {
		t.Errorf("SingleFile: li_2 %v, li_1 %v", got["li_2"].SingleFile(), got["li_1"].SingleFile())
	}

	sync := []SyncEntry{{ItemID: "li_2", RequestedAt: now}, {ItemID: "li_1", RequestedAt: now}}
	if err := SaveSync(dir, sync); err != nil {
		t.Fatal(err)
	}
	gots := LoadSync(dir)
	if len(gots) != 2 || gots[0].ItemID != "li_2" || gots[1].ItemID != "li_1" {
		t.Fatalf("sync round trip: %+v", gots)
	}

	// a corrupt file is the default, and saving again heals it
	for _, name := range []string{"books.json", "sync.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{bad"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if b := LoadBooks(dir); len(b) != 0 {
		t.Fatalf("corrupt books.json: %d records", len(b))
	}
	if s := LoadSync(dir); len(s) != 0 {
		t.Fatalf("corrupt sync.json: %d entries", len(s))
	}
	if err := SaveBooks(dir, books); err != nil {
		t.Fatal(err)
	}
	if b := LoadBooks(dir); len(b) != 2 {
		t.Fatalf("after the heal: %d records", len(b))
	}
	// a nil set saves as an empty one, so a stale file never lingers
	if err := SaveSync(dir, nil); err != nil {
		t.Fatal(err)
	}
	if s := LoadSync(dir); len(s) != 0 {
		t.Fatalf("nil sync saved: %d entries", len(s))
	}
}
