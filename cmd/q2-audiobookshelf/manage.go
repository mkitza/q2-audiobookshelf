package main

// The signed-in phone page — Settings' Manage from Your Phone: the same key- and PIN-protected
// page as sign-in, showing the account, the library picker, the sync queue and the two toggles.
// Its JSON API is what the page's fetch calls hit; every POST needs X-Q2: 1 and the cookie.

import (
	"context"
	"encoding/json"
	"net/http"
)

// manageGuard enforces the page's protection: the cookie (or the key link that set it), and for
// POSTs the X-Q2 header the sign-in page also demands.
func (s *signin) manageGuard(w http.ResponseWriter, r *http.Request, post bool) bool {
	if post && r.Header.Get("X-Q2") != "1" {
		refuse(w, http.StatusForbidden, "bad request")
		return false
	}
	if !s.authed(r) {
		refuse(w, http.StatusUnauthorized, "The page was restarted on the Q2. Open Manage from Your Phone again and scan the new code.")
		return false
	}
	return true
}

type manageLibrary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Current bool   `json:"current"`
}

type manageBook struct {
	Title  string `json:"title"`
	Author string `json:"author"`
	Phase  string `json:"phase"`
	Note   string `json:"note,omitempty"`
	Pct    int    `json:"pct"`
	Have   int64  `json:"have"`
	Total  int64  `json:"total"`
}

type managePlaying struct {
	Title  string  `json:"title"`
	At     float64 `json:"at"`
	Length float64 `json:"length"`
}

type manageSnapshot struct {
	Account       string          `json:"account"`
	Server        string          `json:"server"`
	ServerVersion string          `json:"serverVersion,omitempty"`
	LibraryID     string          `json:"libraryId"`
	LibraryName   string          `json:"libraryName"`
	Libraries     []manageLibrary `json:"libraries"`
	Sync          bool            `json:"sync"`
	AutoDownload  bool            `json:"autoDownload"`
	Pending       int             `json:"pending"`
	Running       bool            `json:"running"`
	Queue         []manageBook    `json:"queue"`
	Playing       *managePlaying  `json:"playing,omitempty"`
}

// manageSnapshotOf gathers what the phone page shows: the account from credentials, the library
// list and server version best-effort (the page still loads when the server is unreachable), the
// queue from the engine's local snapshot.
func (s *signin) manageSnapshot() manageSnapshot {
	a := s.a
	creds := a.store.Creds()
	out := manageSnapshot{
		Account: creds.Username, Server: hostOnly(creds.Server),
		LibraryID: creds.LibraryID, LibraryName: creds.LibraryName,
		Sync: a.syncOn(), AutoDownload: a.autoDownloadOn(),
		Libraries: []manageLibrary{},
	}
	if a.player != nil {
		out.Pending = a.player.PendingCount()
		if id, title, at, length, ok := a.player.Current(); ok && id != "" {
			out.Playing = &managePlaying{Title: title, At: at, Length: length}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.store.Timeout)
	defer cancel()
	if libs, err := a.store.BookLibraries(ctx); err == nil {
		for _, l := range libs {
			out.Libraries = append(out.Libraries, manageLibrary{ID: l.ID, Name: l.Name,
				Current: l.ID == creds.LibraryID})
		}
	}
	if v, err := a.store.ServerVersion(ctx); err == nil {
		out.ServerVersion = v
	}
	snap := a.engine.Snapshot()
	out.Running = snap.Running
	for _, b := range snap.Books {
		out.Queue = append(out.Queue, manageBook{Title: b.Title, Author: b.Author,
			Phase: b.Phase, Note: b.Note, Pct: b.Pct, Have: b.Have, Total: b.Total})
	}
	return out
}

func (s *signin) manageState(w http.ResponseWriter, r *http.Request) {
	if !s.manageGuard(w, r, false) {
		return
	}
	s.a.touch()
	replyJSON(w, http.StatusOK, s.manageSnapshot())
}

// manageSignOut is the page's Sign Out button: the same confirmation as the Q2's row minus the
// second press (the page has its own confirm), then the page closes.
func (s *signin) manageSignOut(w http.ResponseWriter, r *http.Request) {
	if !s.manageGuard(w, r, true) {
		return
	}
	s.a.touch()
	msg := s.a.signOutNow()
	replyJSON(w, http.StatusOK, map[string]any{"ok": msg == "Signed out", "message": msg})
}

func (s *signin) manageLibrary(w http.ResponseWriter, r *http.Request) {
	if !s.manageGuard(w, r, true) {
		return
	}
	var body struct{ ID string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil || body.ID == "" {
		refuse(w, http.StatusBadRequest, "bad body")
		return
	}
	s.a.touch()
	ctx, cancel := context.WithTimeout(context.Background(), s.a.store.Timeout)
	defer cancel()
	lib, err := s.a.store.SetLibrary(ctx, body.ID)
	if err != nil {
		replyJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Library: " + lib.Name,
		"library": manageLibrary{ID: lib.ID, Name: lib.Name, Current: true}})
}

func (s *signin) manageSetting(w http.ResponseWriter, r *http.Request) {
	if !s.manageGuard(w, r, true) {
		return
	}
	var body struct {
		Name string `json:"name"`
		On   bool   `json:"on"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil {
		refuse(w, http.StatusBadRequest, "bad body")
		return
	}
	s.a.touch()
	switch body.Name {
	case "sync":
		s.a.setSync(body.On)
	case "autodownload":
		s.a.setAuto(body.On)
	default:
		refuse(w, http.StatusBadRequest, "no such setting")
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "sync": s.a.syncOn(),
		"autoDownload": s.a.autoDownloadOn()})
}
