package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/abs"
	"q2-audiobookshelf/internal/library"
	"q2-audiobookshelf/internal/q2"
	"q2-audiobookshelf/internal/q2spot"
)

// The Q2's Audiobookshelf page (Q2SPOT/1, q2-pod's patch/addon.c, as q2-podcasts and q2-subsonic
// draw theirs). Signed out it is the sign-in page: the phone row and the Type It Here fields.
// Signed in the root is an ordinary wheel-selected list menu naming the sections (Continue,
// Library, Series, Authors, Downloaded, Downloads, Settings); pressing one opens it as op menu
// with the section's name as the argument. The sign-in page listens (a port on the LAN, hold=1) only while the QR page is open:
// the firmware sends no word when that page opens or closes, so the app starts the page when the
// phone row is pressed — the row turning into a `remote`, which opens the QR page — and stops it
// at the first menu request after a gap longer than qrLeftAfter, which is the 2 s refresh coming
// back once the QR page was left (the q2-subsonic pattern, M4).
//
// A `field` row's press opens the Q2's T9 box and sends the typed text as op <row uri>, the text
// the one argument (addon.c field_sent); the reply replaces the level's rows in place, so every
// field reply is the sign-in page again, prefilled through the rows' Position (cap fieldtext).
//
// Lists are paged with the `pages` message where the server pages them (Library, Series, an
// author's books): the firmware fetches the following pages itself, up to ten responses (500 rows),
// and shows More… at the end, whose press opens the next window as its own level. The Authors
// section pages client-side with `page` rows (the server sends its authors all at once). Covers
// are fetched before each reply (art.Ensure, a few seconds' budget), since a `pages` list is not
// counted again the way a `refresh` list is.

// qrLeftAfter is a gap in the signed-out menu's 2 s refresh that means the QR page was left.
const qrLeftAfter = 5 * time.Second

// The sign-in attempt's budget: one reply inside the firmware's 15 s (q2spot.Timeout), with room
// for the store's own 8 s ask. A rate-limited on-device sign-in therefore shows the timeout words
// rather than the retry's result — the phone page is the path that waits out a rate limit.
const signinHereIn = 12 * time.Second

// sectionIn is one section ask's own budget, the same shape: the store's asks are bounded by the
// HTTP timeout, this keeps the whole reply inside the firmware's patience.
const sectionIn = 12 * time.Second

// coverBudget is how long a list's reply waits for its rows' covers; the fetches that miss it
// keep going and their covers are on the rows the next time the list is drawn.
const coverBudget = 4 * time.Second

// libMaxPages is the v1 reach of the Library section: ten server pages, 500 books.
const libMaxPages = 10

func info(title, sub string) q2spot.Row { return q2spot.Row{Kind: "info", Title: title, Subtitle: sub} }

func act(op, title, sub string) q2spot.Row {
	return q2spot.Row{Kind: "action", URI: op, Title: title, Subtitle: sub}
}

func list(op, title, sub, ctx string) q2spot.Row {
	return q2spot.Row{Kind: "list", URI: op, Title: title, Subtitle: sub, Context: ctx}
}

// fieldRow is a Type It Here row: its press opens the T9 box, the Position the text it opens with
// (cap fieldtext).
func fieldRow(op, title, sub, prefill string) q2spot.Row {
	return q2spot.Row{Kind: "field", URI: op, Title: title, Subtitle: sub, Position: prefill}
}

// subOr is a field row's subtitle: what was typed, or the hint while it is empty.
func subOr(value, hint string) string {
	if value != "" {
		return value
	}
	return hint
}

// searchRow is a section's first row: the title bar's magnifying glass under a theme with a title
// bar, a plain row under Classic. The Position prefills the box with the last query (fieldtext).
func searchRow(prefill string) q2spot.Row {
	return q2spot.Row{Kind: "search", Title: "Search Audiobooks",
		Subtitle: "By title, author or series", Position: prefill}
}

// sortRow is the sort choice's row: the title bar's sort icon when it follows the search row
// (cap sort), a plain list row on older firmware.
func sortRow() q2spot.Row {
	if q2.HasCap("sort") {
		return q2spot.Row{Kind: "sort", URI: "libsort", Title: "Sort"}
	}
	return list("libsort", "Sort", "", "")
}

// pageRow moves a long list to another window of it (cap window; nothing on older firmware).
func pageRow(next bool, title, cursor string) q2spot.Row {
	uri := "prev"
	if next {
		uri = "next"
	}
	return q2spot.Row{Kind: "page", URI: uri, Title: title, Context: cursor}
}

// The ops the app answers, as caps tells the browser once. A hold Play/Pause on a row whose
// position is set (addon.c addon_hold) sends the row's position as the op with its context as
// the argument — the book rows carry "syncadd", so a hold toggles the sync set.
var ops = []string{"menu", "signin", "fldserver", "flduser", "fldpass", "signinhere", "search",
	"book", "chapters", "seriesbooks", "authorbooks", "libsort", "libsortset", "libfilter",
	"libfilterset", "syncadd", "syncstart", "syncpause", "syncresume", "synccancel", "syncstop",
	"syncretry", "dbook", "dtracks", "dcontinue", "dplay", "dmark", "dremove", "dredownload",
	"chapterplay", "dtrackplay", "playing", "signout", "togsync", "togauto", "librarypick",
	"libset", "manage", "about", "log", "details", "stop"}

// actCtx is an action row that carries an argument in its context.
func actCtx(op, title, sub, ctx string) q2spot.Row {
	return q2spot.Row{Kind: "action", URI: op, Title: title, Subtitle: sub, Context: ctx}
}

func (a *app) device(req q2spot.Request) q2spot.Reply {
	a.touch()
	args := req.Args
	if req.Op == "fldpass" {
		args = []string{"***"} // the password field's text never reaches the log
	}
	log.Printf("op %s %s", req.Op, strings.Join(args, " "))
	switch req.Op {
	case "caps":
		rows := make([]q2spot.Row, 0, len(ops))
		for _, op := range ops {
			rows = append(rows, q2spot.Row{Kind: "op", URI: op})
		}
		return q2spot.Reply{Message: version, Rows: rows}
	case "menu":
		return a.menu(req.Arg(0), req.Arg(1))
	case "signin":
		a.mu.Lock()
		a.lastMenu = time.Now() // pressed on the root: its toast is no gap
		a.mu.Unlock()
		a.signin.start(signinPort)
		return q2spot.Reply{Message: "Press again for the QR code"} // the row turns into the QR page's
	case "fldserver":
		return a.field(&a.draftServer, req.Arg(0))
	case "flduser":
		return a.field(&a.draftUser, req.Arg(0))
	case "fldpass":
		return a.field(&a.draftPass, req.Arg(0))
	case "signinhere":
		return a.signInHere()
	case "search":
		return a.searchPage(req.Arg(0))
	case "book":
		return a.bookPage(req.Arg(0))
	case "chapters":
		return a.chaptersPage(req.Arg(0), req.Arg(1))
	case "seriesbooks":
		return a.seriesBooksPage(req.Arg(0))
	case "authorbooks":
		return a.authorBooksPage(req.Arg(0), req.Arg(1))
	case "libsort":
		return a.libSortPage()
	case "libsortset":
		return a.libSortSet(req.Arg(0))
	case "libfilter":
		return a.libFilterPage()
	case "libfilterset":
		return a.libFilterSet(req.Arg(0))
	case "syncadd": // a held Play/Pause on a book row
		return a.syncAdd(req.Arg(0))
	case "syncstart":
		return a.syncStart()
	case "syncpause":
		return a.syncPause(req.Arg(0))
	case "syncresume":
		return a.syncResume(req.Arg(0))
	case "synccancel":
		return a.syncCancel(req.Arg(0))
	case "syncstop":
		return a.syncStop()
	case "syncretry":
		return a.syncRetry()
	case "dbook":
		return a.dbookPage(req.Arg(0))
	case "dtracks":
		return a.dtracksPage(req.Arg(0))
	case "dcontinue", "dplay":
		// dplay is from the start; dcontinue is where the newest record — the server's or
		// the local one — says the listener stands.
		return a.playIntent(req.Arg(0), req.Op == "dplay")
	case "chapterplay": // the context is "<id> <chapterIndex>": play from that chapter
		id, arg := req.Arg(0), ""
		if i := strings.LastIndex(req.Arg(0), " "); i >= 0 {
			id, arg = req.Arg(0)[:i], req.Arg(0)[i+1:]
		}
		return a.playChapter(id, arg)
	case "dtrackplay": // the context is "<id> <trackIndex>": play from that track
		id, arg := req.Arg(0), ""
		if i := strings.LastIndex(req.Arg(0), " "); i >= 0 {
			id, arg = req.Arg(0)[:i], req.Arg(0)[i+1:]
		}
		return a.playTrack(id, arg)
	case "playing": // Now Playing's ⋯ while one of the app's queues plays: no arguments
		return a.playingPage()
	case "signout":
		return a.signOut()
	case "togsync":
		return a.toggleSync()
	case "togauto":
		return a.toggleAuto()
	case "librarypick":
		return a.libraryPickPage()
	case "libset":
		return a.librarySet(req.Arg(0))
	case "manage": // the signed-in phone page (Settings' Manage from Your Phone)
		a.mu.Lock()
		a.lastMenu = time.Now() // pressed on Settings: its next refresh is no QR-page-left gap
		a.mu.Unlock()
		a.signin.startManage(signinPort)
		return q2spot.Reply{Message: "Press again for the QR code"}
	case "about":
		return a.aboutPage()
	case "log":
		return a.logPage(req.Arg(0))
	case "details":
		return a.detailsPage(req.Arg(0))
	case "dmark": // the row's context is "<id> <1|0>": one op, the flag riding with the id
		id, flag := req.Arg(0), ""
		if i := strings.LastIndex(req.Arg(0), " "); i >= 0 {
			id, flag = req.Arg(0)[:i], req.Arg(0)[i+1:]
		}
		return a.dmark(id, flag)
	case "dremove":
		return a.dremove(req.Arg(0))
	case "dredownload":
		return q2spot.Reply{Message: a.engine.ForceAdd(a.background(), req.Arg(0))}
	case "stop":
		go func() { time.Sleep(300 * time.Millisecond); a.shutdown() }() // the reply first
		return q2spot.Reply{Message: "Audiobookshelf off"}
	}
	return q2spot.Fail(q2spot.Unsupported, "Update Audiobookshelf on the card")
}

// menu is the root and, with sec set, one section's page. Signed out the root is the sign-in
// page, kept live (Message refresh) so the root turns into the sections once the phone succeeds.
// Signed in the root names the sections; a section ask that arrives after the token died says so.
func (a *app) menu(sec, cursor string) q2spot.Reply {
	now := time.Now()
	a.mu.Lock()
	gap := now.Sub(a.lastMenu)
	a.lastMenu = now
	signedIn := a.store.SignedIn()
	if sec != "" {
		a.httpNote = false // the warning banner had its once
	}
	a.mu.Unlock()
	if gap > qrLeftAfter && a.signin.active() {
		a.signin.stop() // the QR page was left: nothing listens once the user has gone
	}
	if !signedIn {
		if sec != "" {
			return q2spot.Fail(q2spot.Login, "Signed out — press Return and sign in again")
		}
		return a.signinMenu()
	}
	if sec == "" {
		return a.sections()
	}
	return a.section(sec, cursor)
}

// signinMenu is the signed-out root. The phone row's subtitle carries the last attempt's words;
// the field rows carry what was typed (or the stored server address after a dead token), and the
// Sign In row's subtitle the last on-device error — so a retry loses nothing.
func (a *app) signinMenu() q2spot.Reply {
	a.mu.Lock()
	server, user, pass, note := a.draftServer, a.draftUser, a.draftPass, a.draftNote
	a.mu.Unlock()
	passMark := ""
	if pass != "" { // the firmware never shows a password; the row says one is typed
		passMark = "***"
	}
	if server == "" {
		if c := a.store.Creds(); c.Server != "" {
			server = c.Server // the sign-in that just expired: its address is the useful prefill
		}
	}
	phone := q2spot.Row{Kind: "action", URI: "signin", Title: "Sign In from Your Phone",
		Subtitle: a.signin.result()}
	if state, _ := a.store.State(); state == library.StateOut {
		phone.Subtitle = "Signed out: log in again"
	}
	if a.signin.active() {
		phone.Kind, phone.URI = "remote", "" // the QR page is open: pressing reopens it
	}
	rows := []q2spot.Row{phone}
	if q2.HasCap("field") {
		rows = append(rows,
			fieldRow("fldserver", "Server address", subOr(server, "The server's address"), server),
			fieldRow("flduser", "Username", subOr(user, "Your username"), user),
			fieldRow("fldpass", "Password", subOr(passMark, "It stays hidden"), ""), // never a password in Position
			act("signinhere", "Sign In", subOr(note, "Type the three fields above first")),
			info("An API token is typed on your phone", "Open Sign In from Your Phone for it"))
		if typedPlain(server) {
			rows = append(rows, info("This address is plain http",
				"Fine on home Wi-Fi; prefer https or a token"))
		}
	} else { // firmware without the T9 fields: the phone page is the only way in
		rows = append(rows, info("Sign in on your phone", "The Q2's keyboard needs newer firmware"))
	}
	return q2spot.Reply{Message: "refresh", Rows: rows}
}

// field stores a typed value and re-renders the sign-in page: the reply is the level's own, taken
// in place of its rows (addon.c field_sent). The text fits the box's 64 bytes — the firmware
// refuses longer ones before sending — so no check here.
func (a *app) field(dst *string, text string) q2spot.Reply {
	a.mu.Lock()
	*dst = text
	a.draftNote = ""
	a.mu.Unlock()
	return a.signinMenu()
}

// signInHere signs in with the draft's fields. The row is an action: its reply is a toast and the
// level is asked again at once, so a failure keeps every typed value and the re-asked page carries
// the words for what went wrong (the spec's retry without losing what was typed).
func (a *app) signInHere() q2spot.Reply {
	a.mu.Lock()
	server, user, pass := a.draftServer, a.draftUser, a.draftPass
	a.mu.Unlock()
	if server == "" || user == "" || pass == "" {
		a.mu.Lock()
		a.draftNote = "Type the server address, username and password first"
		a.mu.Unlock()
		return q2spot.Reply{Message: "Type the server address, username and password first"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), signinHereIn)
	defer cancel()
	if err := a.store.SignIn(ctx, server, user, pass); err != nil {
		msg := signinError(err, false)
		log.Printf("sign-in to %s failed: %v", hostOnly(server), err)
		a.mu.Lock()
		a.draftNote = msg
		a.mu.Unlock()
		return q2spot.Reply{Message: msg}
	}
	a.mu.Lock()
	a.draftPass, a.draftNote = "", ""
	a.mu.Unlock()
	log.Printf("signed in to %s as %s", hostOnly(server), a.store.Creds().Username)
	a.notePlainHTTP()
	return q2spot.Reply{Message: "Signed in to " + hostOnly(server)} // the re-ask draws the sections
}

// sections is the signed-in root: an ordinary list menu the wheel selects from, one row per
// section, each opened as op menu with the row's context as its argument. The reply deliberately
// carries no "sections" message, so the firmware draws a list instead of swipeable tabs.
func (a *app) sections() q2spot.Reply {
	rows := []q2spot.Row{
		list("menu", "Continue", "", "continue"),
		list("menu", "Library", "", "library"),
		list("menu", "Series", "", "series"),
		list("menu", "Authors", "", "authors"),
		list("menu", "Downloaded", "", "downloaded"),
		list("menu", "Downloads", "", "downloads"),
		list("menu", "Settings", "", "settings"),
	}
	a.mu.Lock()
	note := a.httpNote
	a.mu.Unlock()
	if note {
		rows = append(rows, info("Signed in over unencrypted http",
			"Prefer https or an API token")) // the once: the first step into a section clears it
	}
	return q2spot.Reply{Rows: rows}
}

// notePlainHTTP sets the signed-in warning for a server whose address is http://.
func (a *app) notePlainHTTP() {
	if strings.HasPrefix(strings.ToLower(a.store.Creds().Server), "http:") {
		a.mu.Lock()
		a.httpNote = true
		a.mu.Unlock()
	}
}

// typedPlain is whether a typed server address would sign in over plain http: a scheme-less one
// defaults to http (abs.New), an http:// one is plain out of the box; https says nothing.
func typedPlain(server string) bool {
	s := strings.ToLower(strings.TrimSpace(server))
	switch {
	case s == "":
		return false
	case strings.Contains(s, "://"):
		return strings.HasPrefix(s, "http:")
	default:
		return true
	}
}

// section is one section's page.
func (a *app) section(sec, cursor string) q2spot.Reply {
	switch sec {
	case "continue":
		return a.continuePage()
	case "library":
		return a.libraryPage(cursor)
	case "series":
		return a.seriesPage(cursor)
	case "authors":
		return a.authorsPage(cursor)
	case "downloaded":
		return a.downloadedPage()
	case "downloads":
		return a.downloadsPage()
	case "settings":
		return a.settingsPage()
	}
	return q2spot.Fail(q2spot.Bad, "No such section")
}

// failFor turns a store failure into the level's error page: the firmware offers Retry there, so
// a temporary unreachable server comes back with a press.
func failFor(err error) q2spot.Reply {
	switch {
	case errors.Is(err, library.ErrNoCredentials):
		return q2spot.Fail(q2spot.Login, "Signed out — press Return and sign in again")
	case errors.Is(err, abs.ErrOffline):
		return q2spot.Fail(q2spot.Offline, cutMsg("The server is unreachable: "+err.Error()))
	case errors.Is(err, abs.ErrNotFound):
		return q2spot.Fail(q2spot.Unavailable, "Not on the server")
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return q2spot.Fail(q2spot.Offline, "The server didn't answer in time")
	default:
		return q2spot.Fail(q2spot.Error, cutMsg(err.Error()))
	}
}

// cutMsg fits a message in the protocol's 120 bytes.
func cutMsg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 110 {
		s = s[:107] + "…"
	}
	return s
}

// covers fetches the wanted covers (key → fetch) before the reply names their rows, within the
// budget; a fetch that misses it lands late and shows the next time the list is drawn.
func (a *app) covers(want map[string]func() ([]byte, error)) {
	if a.art == nil || len(want) == 0 {
		return
	}
	if n := a.art.Ensure(want, coverBudget); n != len(want) {
		log.Printf("covers: %d of %d landed", n, len(want))
	}
}

// addCover queues one row's cover under the firmware's key for its uri and context. Skipped with
// no art cache: the rows stay plain, and a list with no covers at all draws without the column.
func (a *app) addCover(want map[string]func() ([]byte, error), uri, context string,
	fetch func(context.Context) ([]byte, error)) {
	if a.art == nil {
		return
	}
	want[library.Key(uri, context)] = coverFetch(fetch)
}

// coverFetch is a cover's fetch on its own clock: the reply may return before it lands.
func coverFetch(fn func(ctx context.Context) ([]byte, error)) func() ([]byte, error) {
	return func() ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return fn(ctx)
	}
}

// continuePage is the user's in-progress books: title / author · percent · at h:mm:ss, covers on.
// Fetched fresh each ask (the place the user is at is the section's point).
func (a *app) continuePage() q2spot.Reply {
	ctx, cancel := sectionCtx()
	defer cancel()
	ips, err := a.store.Continue(ctx)
	if err != nil {
		return failFor(err)
	}
	want := map[string]func() ([]byte, error){}
	var rows []q2spot.Row
	rows = append(rows, searchRow(a.lastSearch()))
	for _, ip := range ips {
		if !ip.Item.IsBook() { // podcasts never become rows (the spec's exclusion)
			continue
		}
		rows = append(rows, list("book", ip.Item.Title(), continueSub(ip), ip.Item.ID))
		a.addCover(want, "book", ip.Item.ID, func(ctx context.Context) ([]byte, error) {
			return a.store.Cover(ctx, ip.Item.ID)
		})
	}
	if len(rows) == 1 {
		rows = append(rows, info("Nothing in progress", "Books you listen to appear here"))
	}
	a.covers(want)
	return q2spot.Reply{Rows: rows}
}

// continueSub is the detail line: the first author, the percent, the place, as the spec's
// `Author · 43% · at 3:12:45`.
func continueSub(ip abs.InProgress) string {
	auth := ""
	if names := ip.Item.Authors(); len(names) > 0 {
		auth = names[0]
	}
	pct := int(ip.Pct*100 + 0.5)
	return auth + " · " + strconv.Itoa(pct) + "% · at " + clock(ip.At)
}

// libraryPage is the chosen book library's items: the search and sort rows lead the first page,
// the books follow, and the `pages` cursor lets the firmware fetch the rest itself.
func (a *app) libraryPage(cursor string) q2spot.Reply {
	page := atoi(cursor)
	if page < 0 {
		page = 0
	}
	if page >= libMaxPages { // More… past 500: v1 stops here, and says so on its own page
		return q2spot.Reply{Rows: []q2spot.Row{
			info("The first 500 books are listed", "More arrives with a later build")}}
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	items, err := a.store.LibraryPage(ctx, page)
	if err != nil {
		return failFor(err)
	}
	_, filter := a.store.LibraryView()
	var rows []q2spot.Row
	if page == 0 {
		rows = append(rows, searchRow(a.lastSearch()), sortRow(),
			list("libfilter", "Filter", filterName(filter), ""))
	}
	want := map[string]func() ([]byte, error){}
	for _, it := range items {
		rows = append(rows, a.bookRow(it, want))
	}
	if len(items) == 0 && page == 0 {
		rows = append(rows, info("No books here", "The library is empty, or the filter hides them all"))
	}
	a.covers(want)
	r := q2spot.Reply{Rows: rows}
	if len(items) == abs.PageLimit() { // the list goes on: the firmware fetches the next pages
		r.Message, r.Cursor = "pages", strconv.Itoa(page+1)
	}
	return r
}

// bookRow is one Library row's book. A fold (the server's collapsed series) shows the series'
// name, opens the series' books, and takes the series' own cover — the first book's, as the
// server keeps it; a fold row has no item of its own to open. A book row's position is the
// hold-Play/Pause op: it toggles the sync set.
func (a *app) bookRow(it abs.Item, want map[string]func() ([]byte, error)) q2spot.Row {
	if c := it.Collapsed; c != nil && c.ID != "" {
		id := string(c.ID)
		r := list("seriesbooks", it.Title(), "Series · "+plural(int(c.NumBooks), "book"), id)
		a.addCover(want, r.URI, r.Context, func(ctx context.Context) ([]byte, error) {
			return a.store.SeriesCover(ctx, id)
		})
		return r
	}
	r := list("book", it.Title(), bookSub(it), it.ID)
	r.Position = "syncadd"
	a.addCover(want, r.URI, r.Context, func(ctx context.Context) ([]byte, error) {
		return a.store.Cover(ctx, it.ID)
	})
	return r
}

// bookSub is a book row's detail: author · duration · size, as the spec's row shows it.
func bookSub(it abs.Item) string {
	auth := ""
	if names := it.Authors(); len(names) > 0 {
		auth = names[0]
	}
	parts := []string{auth, humanDur(it.Media.Duration), humanSize(it.Media.Size)}
	return strings.Join(nonEmpty(parts), " · ")
}

// seriesPage is the library's series, paged like the Library.
func (a *app) seriesPage(cursor string) q2spot.Reply {
	page := atoi(cursor)
	if page < 0 {
		page = 0
	}
	if page >= libMaxPages {
		return q2spot.Reply{Rows: []q2spot.Row{
			info("The first 500 series are listed", "More arrives with a later build")}}
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	sl, err := a.store.SeriesPage(ctx, page)
	if err != nil {
		return failFor(err)
	}
	var rows []q2spot.Row
	if page == 0 {
		rows = append(rows, searchRow(a.lastSearch()))
	}
	want := map[string]func() ([]byte, error){}
	for _, sr := range sl.Results {
		name := sr.Name
		if name == "" {
			continue // a section row's uri must be set; a nameless series has nothing to show
		}
		rows = append(rows, list("seriesbooks", name, seriesSub(sr), string(sr.ID)))
		if len(sr.Books) > 0 {
			first := sr.Books[0].ID
			want[library.Key("seriesbooks", string(sr.ID))] = coverFetch(func(ctx context.Context) ([]byte, error) {
				return a.store.Cover(ctx, first)
			})
		}
	}
	if len(rows) == 1 && page == 0 {
		rows = append(rows, info("No series", "The library's books stand alone"))
	}
	a.covers(want)
	r := q2spot.Reply{Rows: rows}
	if len(sl.Results) >= abs.PageLimit() {
		r.Message, r.Cursor = "pages", strconv.Itoa(page+1)
	}
	return r
}

// seriesSub is a series row's detail: N books · total duration.
func seriesSub(sr abs.SeriesRef) string {
	return plural(int(sr.NumBooks), "book") + " · " + humanDur(sr.Duration)
}

// seriesBooksPage is one series' books in the server's order (sequence).
func (a *app) seriesBooksPage(id string) q2spot.Reply {
	ctx, cancel := sectionCtx()
	defer cancel()
	books, err := a.store.SeriesBooks(ctx, id)
	if err != nil {
		return failFor(err)
	}
	want := map[string]func() ([]byte, error){}
	var rows []q2spot.Row
	for _, it := range books {
		rows = append(rows, a.bookRow(it, want))
	}
	if len(rows) == 0 {
		rows = append(rows, info("No books in this series", "The server lists none"))
	}
	a.covers(want)
	return q2spot.Reply{Rows: rows}
}

// authorsPage is the library's authors, name-sorted, paged client-side: the server sends them all
// at once, so the windows are this app's, moved through with page rows.
const authorsPerWindow = 48 // the search row and a page row take the reply's other two

func (a *app) authorsPage(cursor string) q2spot.Reply {
	from := atoi(cursor)
	if from < 0 {
		from = 0
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	ars, err := a.store.Authors(ctx)
	if err != nil {
		return failFor(err)
	}
	var rows []q2spot.Row
	if from == 0 {
		rows = append(rows, searchRow(a.lastSearch()))
	}
	end := min(from+authorsPerWindow, len(ars))
	want := map[string]func() ([]byte, error){}
	for _, ar := range ars[from:end] {
		rows = append(rows, list("authorbooks", ar.Name, plural(ar.NumBooks, "book"), ar.ID))
		a.addCover(want, "authorbooks", ar.ID, func(ctx context.Context) ([]byte, error) {
			return a.store.AuthorImage(ctx, ar.ID)
		})
	}
	if len(rows) == 1 && from == 0 {
		rows = append(rows, info("No authors", "The library's books name none"))
	}
	if q2.HasCap("window") { // firmware without it has no page rows: the window stands alone
		if from > 0 {
			title := "Previous page"
			if prev := from - authorsPerWindow; prev > 0 {
				title += " (" + strconv.Itoa(prev/authorsPerWindow+1) + ")"
			}
			rows = append(rows, pageRow(false, title, strconv.Itoa(from-authorsPerWindow)))
		}
		if end < len(ars) {
			rows = append(rows, pageRow(true, "Next page", strconv.Itoa(end)))
		}
	}
	a.covers(want)
	return q2spot.Reply{Rows: rows}
}

// authorBooksPage is one author's books, server-paged like the Library.
func (a *app) authorBooksPage(id, cursor string) q2spot.Reply {
	page := atoi(cursor)
	if page < 0 {
		page = 0
	}
	if page >= libMaxPages {
		return q2spot.Reply{Rows: []q2spot.Row{
			info("The first 500 books are listed", "More arrives with a later build")}}
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	items, err := a.store.AuthorBooks(ctx, id, page)
	if err != nil {
		return failFor(err)
	}
	want := map[string]func() ([]byte, error){}
	var rows []q2spot.Row
	for _, it := range items {
		rows = append(rows, a.bookRow(it, want))
	}
	if len(rows) == 0 {
		rows = append(rows, info("No books by this author", "The server lists none"))
	}
	a.covers(want)
	r := q2spot.Reply{Rows: rows}
	if len(items) == abs.PageLimit() {
		r.Message, r.Cursor = "pages", strconv.Itoa(page+1)
	}
	return r
}

// libSortPage is the Library's sort choice, live so the chosen one marks itself after a press.
func (a *app) libSortPage() q2spot.Reply {
	sort, _ := a.store.LibraryView()
	mark := func(k string) string {
		if k == sort {
			return "Now"
		}
		return ""
	}
	return q2spot.Reply{Message: "refresh", Rows: []q2spot.Row{
		act("libsortset", "Recently Added", mark(abs.SortAdded)),
		act("libsortset", "By Title", mark(abs.SortTitle)),
		act("libsortset", "By Year", mark(abs.SortYear)),
	}}
}

// libSortSet takes a sort choice; the level's next ask (a live one, right after the toast) marks
// it, and Back to the Library refetches its first page in the new order.
func (a *app) libSortSet(sort string) q2spot.Reply {
	switch sort {
	case abs.SortAdded, abs.SortTitle, abs.SortYear:
	default:
		return q2spot.Fail(q2spot.Bad, "No such order")
	}
	_, filter := a.store.LibraryView()
	a.store.SetLibraryView(sort, filter)
	name := "Recently Added"
	switch sort {
	case abs.SortTitle:
		name = "By Title"
	case abs.SortYear:
		name = "By Year"
	}
	return q2spot.Reply{Message: "Sorted " + strings.ToLower(name)}
}

// libFilterPage is the Library's filter choice, live like the sort's.
func (a *app) libFilterPage() q2spot.Reply {
	_, filter := a.store.LibraryView()
	mark := func(k string) string {
		if k == filter {
			return "Now"
		}
		return ""
	}
	return q2spot.Reply{Message: "refresh", Rows: []q2spot.Row{
		act("libfilterset", "All", mark("")),
		act("libfilterset", "In Progress", mark(abs.ProgressFilter(abs.FilterInProgress))),
		act("libfilterset", "Finished", mark(abs.ProgressFilter(abs.FilterFinished))),
		act("libfilterset", "Not Started", mark(abs.ProgressFilter(abs.FilterNotStarted))),
	}}
}

// libFilterSet takes a filter choice; the level's next ask marks it, and Back to the Library
// refetches its first page under it.
func (a *app) libFilterSet(value string) q2spot.Reply {
	switch value {
	case "", abs.ProgressFilter(abs.FilterInProgress), abs.ProgressFilter(abs.FilterFinished),
		abs.ProgressFilter(abs.FilterNotStarted):
	default:
		return q2spot.Fail(q2spot.Bad, "No such filter")
	}
	sort, _ := a.store.LibraryView()
	a.store.SetLibraryView(sort, value)
	return q2spot.Reply{Message: "Filter set"}
}

// filterName is a filter query value's words for the Filter row's subtitle.
func filterName(filter string) string {
	switch filter {
	case "":
		return "All"
	case abs.ProgressFilter(abs.FilterInProgress):
		return "In Progress"
	case abs.ProgressFilter(abs.FilterFinished):
		return "Finished"
	case abs.ProgressFilter(abs.FilterNotStarted):
		return "Not Started"
	}
	return ""
}

// searchPage is the T9 box's term asked of the library: book rows with what matched in the
// detail, then series rows. The search row leads again, its Position the term, so reopening the
// box prefills it.
func (a *app) searchPage(term string) q2spot.Reply {
	a.setLastSearch(term)
	if strings.TrimSpace(term) == "" {
		return q2spot.Reply{Rows: []q2spot.Row{searchRow("")}}
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	sr, err := a.store.Search(ctx, strings.TrimSpace(term))
	if err != nil {
		// the box keeps the typed query: the search row comes back prefilled with it
		return q2spot.Reply{Rows: []q2spot.Row{searchRow(term), info(unreachableTitle(err), cutMsg(err.Error()))}}
	}
	var rows []q2spot.Row
	rows = append(rows, searchRow(term))
	want := map[string]func() ([]byte, error){}
	for _, sb := range sr.Books {
		r := a.bookRow(sb.Item, want)
		r.Subtitle = matchSub(sb.Item, string(sb.MatchKey))
		rows = append(rows, r)
	}
	for _, ss := range sr.Series {
		name := ss.Series.Name
		if name == "" {
			name = ss.Name
		}
		if name == "" {
			continue
		}
		id := string(ss.Series.ID)
		if id == "" {
			id = string(ss.ID)
		}
		rows = append(rows, list("seriesbooks", name, "Series · matched "+string(ss.MatchKey), id))
	}
	if len(rows) == 1 {
		rows = append(rows, info("Nothing found", "Nothing matches "+cutMsg(term)))
	}
	a.covers(want)
	return q2spot.Reply{Rows: rows}
}

// matchSub is a search row's detail: the book's own line with what the server matched named.
func matchSub(it abs.Item, matchKey string) string {
	if matchKey == "" {
		return bookSub(it)
	}
	return bookSub(it) + " · matched " + matchKey
}

// unreachableTitle is an error's words for a search's info row.
func unreachableTitle(err error) string {
	if errors.Is(err, abs.ErrOffline) {
		return "The server is unreachable"
	}
	return "The search failed"
}

// bookPage is the read-only book page: metadata, the user's progress, and the links — its series,
// its first author, its chapters.
func (a *app) bookPage(id string) q2spot.Reply {
	ctx, cancel := sectionCtx()
	defer cancel()
	it, err := a.store.Book(ctx, id)
	if err != nil {
		return failFor(err)
	}
	m := it.Media.Metadata
	var rows []q2spot.Row
	if m.Subtitle != "" {
		rows = append(rows, info(m.Subtitle, ""))
	}
	if names := m.Authors.Names(); len(names) > 0 {
		sub := ""
		if narr := m.Narrators.Names(); len(narr) > 0 {
			sub = "Read by " + narr[0]
		}
		rows = append(rows, info("by "+strings.Join(names, ", "), sub))
	}
	facts := nonEmpty([]string{humanDur(it.Media.Duration), humanSize(it.Media.Size),
		string(m.PublishedYear), m.Publisher})
	if len(facts) > 0 {
		rows = append(rows, info(strings.Join(facts[:min(2, len(facts))], " · "),
			strings.Join(facts[min(2, len(facts)):], " · ")))
	}
	if p := it.Progress; p != nil && (p.Progress > 0 || p.IsFinished) {
		left := ""
		if !p.IsFinished && p.Duration > p.CurrentTime {
			left = humanDur(p.Duration-p.CurrentTime) + " left"
		}
		pct := int(p.Progress*100 + 0.5)
		rows = append(rows, info(fmt.Sprintf("%d%% — at %s", pct, clock(p.CurrentTime)), left))
		if p.IsFinished {
			rows[len(rows)-1] = info("Finished", "at "+clock(p.CurrentTime))
		}
	}
	if len(m.Series) > 0 {
		sr := m.Series[0]
		sub := ""
		if seq := strings.TrimSpace(string(sr.Sequence)); seq != "" {
			sub = "Book " + seq + " in the series"
		}
		rows = append(rows, list("seriesbooks", "Series: "+sr.Name, sub, string(sr.ID)))
	}
	if len(it.AuthorIDs()) > 0 {
		pa := it.AuthorIDs()[0]
		rows = append(rows, list("authorbooks", "More by "+pa.Name, "", pa.ID))
	}
	if m.Description != "" {
		rows = append(rows, info("About", cutRow(m.Description)))
	}
	// The play rows: Continue at the newest record's place when the book is under way, Play
	// when it is not — the same queue either way, so nothing on the card is a requirement.
	rec, _ := a.playRecordItem(it)
	p := it.Progress
	underway := p != nil && !p.IsFinished && p.Progress > 0
	at := 0.0
	if p != nil {
		at = p.CurrentTime
	}
	rows = append(rows, bookPlayRows(a, rec, at, underway, id)...)
	rows = append(rows, list("chapters", "Chapters", plural(len(it.Media.Chapters), "chapter"), id))
	// the card's side of this book: a Download row while nothing of it is on the card, a Remove
	// row when something landed (the hold Play/Pause on any book row toggles the sync set either
	// way). A record alone is not proof — the plan assigns a folder before any byte moves.
	if a.engine.HasFiles(id) {
		rows = append(rows, actCtx("dremove", "Remove", "From the card — press twice", id))
	} else {
		rows = append(rows, actCtx("syncadd", "Download", "To the card's Audiobooks", id))
	}
	if p != nil && p.IsFinished {
		rows = append(rows, actCtx("dmark", "Mark not finished", "On the server", id+" 0"))
	} else {
		rows = append(rows, actCtx("dmark", "Mark as Finished", "On the server", id+" 1"))
	}
	rows = append(rows, list("details", "Details", "Record, paths, server updated", id))
	return q2spot.Reply{Rows: rows}
}

// chaptersPage is a book's chapters: one row each, index · title · start, paged client-side.
const chaptersPerWindow = 48

func (a *app) chaptersPage(id, cursor string) q2spot.Reply {
	from := atoi(cursor)
	if from < 0 {
		from = 0
	}
	ctx, cancel := sectionCtx()
	defer cancel()
	it, err := a.store.Book(ctx, id)
	if err != nil {
		return failFor(err)
	}
	chs := it.Media.Chapters
	var rows []q2spot.Row
	end := min(from+chaptersPerWindow, len(chs))
	for _, ch := range chs[from:end] {
		// A press plays from the chapter: the queue starts at the track containing it.
		rows = append(rows, actCtx("chapterplay", fmt.Sprintf("%02d · %s", ch.ID+1, ch.Title),
			clock(ch.Start), id+" "+strconv.Itoa(ch.ID)))
	}
	if len(rows) == 0 {
		rows = append(rows, info("No chapters", "The book plays as one track"))
	}
	if q2.HasCap("window") {
		if from > 0 {
			rows = append(rows, pageRow(false, "Previous page", strconv.Itoa(from-chaptersPerWindow)))
		}
		if end < len(chs) {
			rows = append(rows, pageRow(true, "Next page", strconv.Itoa(end)))
		}
	}
	return q2spot.Reply{Rows: rows}
}

// sectionCtx is one section ask's clock: inside the firmware's 15 s with room to spare. The
// caller cancels it when its reply is built.
func sectionCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), sectionIn)
}

// lastSearch is the query the box prefills (fieldtext).
func (a *app) lastSearch() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastQuery
}

func (a *app) setLastSearch(q string) {
	a.mu.Lock()
	a.lastQuery = q
	a.mu.Unlock()
}

// signinError turns a sign-in failure into words for the phone page or the Q2's screen. token says
// the attempt was with an API token, which changes the refused-credentials words.
func signinError(err error, token bool) string {
	switch {
	case errors.Is(err, abs.ErrBadServer):
		return "That isn't a server address. Use https://… or http://…"
	case errors.Is(err, abs.ErrAuth):
		if token {
			return "The server refused the token."
		}
		return "The server refused the username or password."
	case errors.Is(err, abs.ErrRateLimited):
		return "The server is rate-limiting sign-ins. Wait a few minutes."
	case errors.Is(err, abs.ErrOffline):
		return "Couldn't reach the server. Check the address and the Q2's Wi-Fi."
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return "The server didn't answer in time. Try again."
	case err != nil && strings.Contains(err.Error(), "no book library"):
		return "The server has no audiobook (book) library."
	case err != nil:
		return err.Error()
	}
	return "The sign-in failed."
}

// The words and numbers the rows show.

func nonEmpty(parts []string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// humanDur is a length in words a row can hold: 6h 32m, 45m, 38s.
func humanDur(sec float64) string {
	s := int(sec + 0.5)
	if s <= 0 {
		return ""
	}
	if s < 60 {
		return strconv.Itoa(s) + "s"
	}
	m := s / 60
	if m < 60 {
		return strconv.Itoa(m) + "m"
	}
	h := m / 60
	m %= 60
	if m == 0 {
		return strconv.Itoa(h) + "h"
	}
	return strconv.Itoa(h) + "h " + strconv.Itoa(m) + "m"
}

// clock is a place in a book as a stop-watch reads it: 3:25:45 or 12:45.
func clock(sec float64) string {
	s := int(sec + 0.5)
	if s < 0 {
		s = 0
	}
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
}

// humanSize is a file's size: 1.2 GB, 340 MB.
func humanSize(b int64) string {
	switch {
	case b <= 0:
		return ""
	case b < 1<<20:
		return strconv.Itoa(int((b+1023)/1024)) + " KB"
	case b < 1<<30:
		return strconv.FormatFloat(float64(b)/(1<<20), 'f', 0, 64) + " MB"
	default:
		return strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64) + " GB"
	}
}

func plural(n int, one string) string {
	switch n {
	case 0:
		return "No " + one + "s"
	case 1:
		return "1 " + one
	default:
		return strconv.Itoa(n) + " " + one + "s"
	}
}

// cutRow fits a description in one row's title, on a word boundary when one is near.
func cutRow(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= 250 {
		return s
	}
	cut := q2spot.Cut(s, 250)
	if i := strings.LastIndexAny(cut[:245], " ,;.-"); i > 120 {
		cut = cut[:i]
	}
	return cut + "…"
}

// atoi is a cursor's number, 0 for anything that isn't one.
func atoi(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}
