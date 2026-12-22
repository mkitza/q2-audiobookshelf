package playback

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Pos is one book's position in progress.json: where the listener stands in book time, and
// what the server has been told. Pending is a write that could not reach the server (or has
// not yet, inside the throttle window) — it flushes in one batch at the next start or hourly,
// and Finished says a finished write waits with the position. UpdatedAt is the server's own
// lastUpdate only when Stamped says so: a delivered-with-server-stamp record can be compared
// by time, a bare-200 delivery (the batch, the finished mark) or a pending one cannot —
// Continue treats those as the server having the newer word, and pending as newest by
// construction whatever its stamp says (the unset-clock rule).
type Pos struct {
	TrackIndex int     `json:"trackIndex"`
	BookTime   float64 `json:"bookTime"`
	Length     float64 `json:"length"`
	UpdatedAt  int64   `json:"updatedAt,omitempty"` // ms; the server's lastUpdate when Stamped
	Stamped    bool    `json:"stamped,omitempty"`
	Pending    bool    `json:"pending,omitempty"`
	Finished   bool    `json:"finished,omitempty"`
}

// Records is progress.json: one entry per book the app has played.
type Records struct {
	Positions map[string]Pos `json:"positions"`
}

// LoadRecords reads progress.json; the default when the file is missing or unreadable.
func LoadRecords(dir string) Records {
	b, err := os.ReadFile(filepath.Join(dir, "progress.json"))
	if err != nil {
		return Records{Positions: map[string]Pos{}}
	}
	var out Records
	if json.Unmarshal(b, &out) != nil || out.Positions == nil {
		return Records{Positions: map[string]Pos{}}
	}
	return out
}

// save writes progress.json whole (temp + rename), the same atomic write the other records
// use. The caller holds the player's lock.
func (r Records) save(dir string) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "progress.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "progress.json"))
}
