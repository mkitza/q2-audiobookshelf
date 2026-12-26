package abs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PageLimit is how many items one server page of Items holds, and the app's own "full page" test
// for whether a list goes on.
func PageLimit() int { return pageLimit }

// Sorts and filters, as the Library section offers them. The names are the app's own UI keys;
// the query values are ABS's.
const (
	SortAdded = "" // Recently Added: media.addedAt, newest first
	SortTitle = "title"
	SortYear  = "year"

	FilterAll        = ""
	FilterInProgress = "in-progress"
	FilterFinished   = "finished"
	FilterNotStarted = "not-started"

	pageLimit = 50 // items a server page holds
)

// FilterValue is a filter's value as the query carries it: the kind, a dot, and the value
// Base64-encoded — the URL encoding is url.Values.Encode's, so the wire reads
// filter=progress.aW4tcHJvZ3Jlc3M%3D. One helper, so no row ships a mis-encoded value.
func FilterValue(kind, value string) string {
	return kind + "." + base64.StdEncoding.EncodeToString([]byte(value))
}

// ProgressFilter is a progress filter's query value ("in-progress", "finished", "not-started").
func ProgressFilter(value string) string { return FilterValue("progress", value) }

// AuthorFilter is an author listing's query value, the author's server id.
func AuthorFilter(id string) string { return FilterValue("authors", id) }

// SeriesFilter is a series listing's query value; the caller adds sort=sequence for reading order.
func SeriesFilter(id string) string { return FilterValue("series", id) }

// loginClient is a client without a token, for POST /login.
func loginClient(server, agent string, timeout time.Duration) (*Client, error) {
	return New(server, "", agent, timeout)
}

// loginRetryWait is how long a rate-limited login waits before its one retry. A var so a test
// runs the rule without the wait.
var loginRetryWait = 5 * time.Second

// Login signs in with username and password, returning the token the rest of the API wants. The
// server rate-limits logins (10 per 10 minutes by default): the first refusal waits 5 seconds and
// tries once more, then stops — never a retry loop.
func Login(ctx context.Context, server, username, password, agent string, timeout time.Duration) (LoginResult, error) {
	c, err := loginClient(server, agent, timeout)
	if err != nil {
		return LoginResult{}, err
	}
	var out LoginResult
	err = c.do(ctx, "POST", "/login", nil, map[string]string{"username": username, "password": password}, &out)
	if err == ErrRateLimited {
		select {
		case <-ctx.Done():
			return LoginResult{}, ctx.Err()
		case <-time.After(loginRetryWait):
		}
		err = c.do(ctx, "POST", "/login", nil, map[string]string{"username": username, "password": password}, &out)
	}
	if err != nil {
		return LoginResult{}, err
	}
	if out.User.Token == "" {
		return LoginResult{}, ErrAuth
	}
	return out, nil
}

// AuthorizeResult is GET /api/authorize's reply, as far as the app reads it.
type AuthorizeResult struct {
	User struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
}

// Authorize checks the token cheaply, returning the user it belongs to; the app calls it at start
// and after a token sign-in. Servers since 2.26 — the JWT auth system — dropped /api/authorize:
// their 404 falls back to /api/me, which has always answered and carries the same user fields.
func (c *Client) Authorize(ctx context.Context) (AuthorizeResult, error) {
	var out AuthorizeResult
	err := c.do(ctx, "GET", "/api/authorize", nil, nil, &out)
	if err == nil {
		return out, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return AuthorizeResult{}, err
	}
	me, err := c.Me(ctx)
	if err != nil {
		return AuthorizeResult{}, err
	}
	out.User.ID, out.User.Username = me.ID, me.Username
	return out, nil
}

// ServerStatus is GET /status's public reply: the server's version and whether it is set up.
type ServerStatus struct {
	App           string `json:"app"`
	ServerVersion string `json:"serverVersion"`
	IsInit        bool   `json:"isInit"`
}

// Status reads the server's public status endpoint — no auth needed — for its version.
func (c *Client) Status(ctx context.Context) (ServerStatus, error) {
	var out ServerStatus
	err := c.do(ctx, "GET", "/status", nil, nil, &out)
	return out, err
}

// Libraries lists the server's libraries.
func (c *Client) Libraries(ctx context.Context) ([]Library, error) {
	var out struct {
		Libraries []Library `json:"libraries"`
	}
	if err := c.do(ctx, "GET", "/api/libraries", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Libraries, nil
}

// ItemsQuery shapes one ask of the library's items.
type ItemsQuery struct {
	Sort     string // SortAdded, SortTitle or SortYear
	Filter   string // a full query value from ProgressFilter/AuthorFilter/SeriesFilter, or ""
	Page     int    // the server page, 0-based, pageLimit items each
	Collapse bool   // fold series into one row
}

// Items asks the library's items, one server page of them.
func (c *Client) Items(ctx context.Context, lib string, q ItemsQuery) ([]Item, error) {
	v := url.Values{
		"limit":    {itoa(pageLimit)},
		"page":     {itoa(q.Page)},
		"minified": {"1"},
	}
	if q.Sort != "" {
		v.Set("sort", map[string]string{SortTitle: "media.metadata.title", SortYear: "media.metadata.publishedYear"}[q.Sort])
		if q.Sort == SortYear {
			v.Set("desc", "1")
		}
	} else {
		v.Set("sort", "media.addedAt")
		v.Set("desc", "1")
	}
	if q.Filter != "" {
		v.Set("filter", q.Filter)
	}
	if q.Collapse {
		v.Set("collapseseries", "1")
	}
	var out struct {
		Results []Item `json:"results"`
	}
	if err := c.do(ctx, "GET", "/api/libraries/"+esc(lib)+"/items", v, nil, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// Series asks the library's series, one page.
func (c *Client) Series(ctx context.Context, lib string, page int) (SeriesList, error) {
	v := url.Values{"limit": {itoa(pageLimit)}, "page": {itoa(page)}, "minified": {"1"}}
	var out SeriesList
	if err := c.do(ctx, "GET", "/api/libraries/"+esc(lib)+"/series", v, nil, &out); err != nil {
		return SeriesList{}, err
	}
	return out, nil
}

// Authors lists the library's authors, unpaginated server-side.
func (c *Client) Authors(ctx context.Context, lib string) ([]Author, error) {
	var out struct {
		Authors []Author `json:"authors"`
	}
	if err := c.do(ctx, "GET", "/api/libraries/"+esc(lib)+"/authors", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Authors, nil
}

// Search asks the library's search.
func (c *Client) Search(ctx context.Context, lib, q string) (Search, error) {
	v := url.Values{"q": {q}, "minified": {"1"}}
	var out Search
	if err := c.do(ctx, "GET", "/api/libraries/"+esc(lib)+"/search", v, nil, &out); err != nil {
		return Search{}, err
	}
	return out, nil
}

// Item asks one item expanded, with the user's progress along.
func (c *Client) Item(ctx context.Context, id string) (Item, error) {
	v := url.Values{"expanded": {"1"}, "include": {"progress"}}
	var out Item
	if err := c.do(ctx, "GET", "/api/items/"+esc(id), v, nil, &out); err != nil {
		return Item{}, err
	}
	return out, nil
}

// InProgress is one entry of the user's items in progress: the item and where they are in it.
type InProgress struct {
	Item Item
	At   float64 // seconds in
	Pct  float64 // 0 to 1
}

func (ip *InProgress) unmarshal(b []byte) error {
	var wrap struct {
		Item        Item    `json:"libraryItem"`
		CurrentTime float64 `json:"currentTime"`
		Progress    float64 `json:"progress"`
	}
	if err := json.Unmarshal(b, &wrap); err == nil && wrap.Item.ID != "" {
		*ip = InProgress{Item: wrap.Item, At: wrap.CurrentTime, Pct: wrap.Progress}
		return nil
	}
	var item Item
	if err := json.Unmarshal(b, &item); err != nil {
		return err
	}
	at, pct := 0.0, 0.0
	if item.Progress != nil {
		at, pct = item.Progress.CurrentTime, item.Progress.Progress
	}
	*ip = InProgress{Item: item, At: at, Pct: pct}
	return nil
}

// ItemsInProgress lists the user's in-progress items, at most limit of them.
//
// The endpoint's two shapes: servers before 2.26 answer a bare array whose elements carry the
// position — a {libraryItem, currentTime, progress} wrapper, or an item with the progress
// inside; 2.26-and-later answer {"libraryItems":[…]} of bare items with no position, and their
// positions come from /api/me/progress, joined by the item id.
func (c *Client) ItemsInProgress(ctx context.Context, limit int) ([]InProgress, error) {
	v := url.Values{"limit": {itoa(limit)}}
	var body json.RawMessage
	if err := c.get(ctx, "/api/me/items-in-progress", v, &body); err != nil {
		return nil, err
	}
	var old []json.RawMessage
	if err := json.Unmarshal(body, &old); err == nil {
		return parseInProgress(old), nil
	}
	var wrapped struct {
		LibraryItems []json.RawMessage `json:"libraryItems"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return nil, fmt.Errorf("the server's answer didn't parse: %w", err)
	}
	pos := map[string][2]float64{}
	if pm, err := c.progressMap(ctx); err == nil {
		pos = pm
	}
	out := make([]InProgress, 0, len(wrapped.LibraryItems))
	for _, r := range wrapped.LibraryItems {
		var item Item
		if err := json.Unmarshal(r, &item); err != nil || item.ID == "" || !item.IsBook() {
			continue
		}
		ip := InProgress{Item: item}
		if p, ok := pos[item.ID]; ok {
			ip.At, ip.Pct = p[0], p[1]
		}
		out = append(out, ip)
	}
	return out, nil
}

// parseInProgress reads the old-shape elements: either the wrapper with the position beside it,
// or a bare item carrying its own userMediaProgress. Unreadable or non-book items drop out.
func parseInProgress(raw []json.RawMessage) []InProgress {
	out := make([]InProgress, 0, len(raw))
	for _, r := range raw {
		var ip InProgress
		if err := ip.unmarshal(r); err == nil && ip.Item.ID != "" && ip.Item.IsBook() {
			out = append(out, ip)
		}
	}
	return out
}

// progressMap is /api/me/progress as an item id and its [seconds in, share]: the positions the
// 2.26-and-later items-in-progress leaves out. The answer's two shapes — an object wrapper now,
// a bare array before — hold the same elements.
func (c *Client) progressMap(ctx context.Context) (map[string][2]float64, error) {
	type ref struct {
		LibraryItemID string  `json:"libraryItemId"`
		CurrentTime   float64 `json:"currentTime"`
		Progress      float64 `json:"progress"`
	}
	var body json.RawMessage
	if err := c.get(ctx, "/api/me/progress", nil, &body); err != nil {
		return nil, err
	}
	var wrap struct {
		MediaProgress []ref `json:"mediaProgress"`
	}
	var list []ref
	if err := json.Unmarshal(body, &wrap); err == nil {
		list = wrap.MediaProgress
	} else if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the server's answer didn't parse: %w", err)
	}
	out := make(map[string][2]float64, len(list))
	for _, p := range list {
		out[p.LibraryItemID] = [2]float64{p.CurrentTime, p.Progress}
	}
	return out, nil
}

// Cover fetches an item's cover as a 64 px JPEG — always format=jpeg, for the server's default is
// WebP, which the Q2 cannot decode — at most 256 KB of it.
func (c *Client) Cover(ctx context.Context, itemID string) ([]byte, error) {
	return c.image(ctx, "/api/items/"+esc(itemID)+"/cover", 64)
}

// CoverSize fetches an item's cover at px square, the download engine's 400 px card cover among
// them. Same rules as a cover: always jpeg, at most 512 KB.
func (c *Client) CoverSize(ctx context.Context, itemID string, px int) ([]byte, error) {
	return c.image(ctx, "/api/items/"+esc(itemID)+"/cover", px)
}

// AuthorImage fetches an author's portrait, same rules as a cover.
func (c *Client) AuthorImage(ctx context.Context, authorID string) ([]byte, error) {
	return c.image(ctx, "/api/authors/"+esc(authorID)+"/image", 64)
}

// SeriesImage is a series' cover: the server keeps its first book's, one file for the whole
// series (server 2.6 up; an older one answers 404 and the row stays plain).
func (c *Client) SeriesImage(ctx context.Context, seriesID string) ([]byte, error) {
	return c.image(ctx, "/api/series/"+esc(seriesID)+"/image", 64)
}

func (c *Client) image(ctx context.Context, path string, px int) ([]byte, error) {
	v := url.Values{"width": {itoa(px)}, "height": {itoa(px)}, "format": {"jpeg"}}
	req, err := c.request(ctx, "GET", path, v, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, offline(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrAuth
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<10))
}

// TrackStream opens a track's bytes for downloading: rel is the track's contentUrl (a
// /s/item/:id/<filename> path, tokened as ?token=), from the byte to resume at. The caller
// verifies the answer (200 whole, 206 when a range was asked), reads and closes the stream.
// There is no whole-transfer deadline — a 300 MB track over slow Wi-Fi takes what it takes —
// but the stream is guarded: a server that stops sending for streamIdle is cut, and closing
// the body (or the caller's context) ends the request for good.
func (c *Client) TrackStream(ctx context.Context, rel string, from int64) (io.ReadCloser, int, error) {
	rangeHdr := ""
	if from > 0 {
		rangeHdr = "bytes=" + itoa64(from) + "-"
	}
	resp, err := c.StreamRange(ctx, rel, rangeHdr)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.StatusCode, nil
}

// StreamRange opens a track's bytes with the Range header passed through verbatim — the
// relay's way of serving the player's own asks, seek included. No header (an empty string)
// fetches whole. The reply carries the guarded body the downloads use, with the response's
// own headers (Content-Range, Content-Length) intact for the relay to pass on; only 200 and
// 206 return — everything else is an error, the body closed.
func (c *Client) StreamRange(ctx context.Context, rel, rangeHdr string) (*http.Response, error) {
	return c.streamRangeURL(ctx, c.MediaURL(rel), rangeHdr)
}

// streamRangeURL opens one media GET through the stall-guarded media client. The caller supplies
// the complete URL; token placement is decided by the caller (Abs media uses ?token=, the
// sidecar uses the Authorization header only).
func (c *Client) streamRangeURL(ctx context.Context, u, rangeHdr string) (*http.Response, error) {
	rctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(rctx, "GET", u, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	resp, err := c.media.Do(req)
	if err != nil {
		cancel()
		return nil, offline(err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		resp.Body.Close()
		cancel()
		return nil, ErrAuth
	case resp.StatusCode == http.StatusNotFound:
		resp.Body.Close()
		cancel()
		return nil, ErrNotFound
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent:
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	resp.Body = newStallBody(resp.Body, cancel, c.idle)
	return resp, nil
}

// SidecarPrefix is the path prefix the sidecar transcoder is served under on the Abs origin.
const SidecarPrefix = "/q2-audio/"

// IsSidecarURL reports whether rel belongs to the sidecar rather than Abs's static media route.
func IsSidecarURL(rel string) bool { return strings.HasPrefix(rel, SidecarPrefix) }

// sidecarURL resolves a sidecar-relative path against the server's origin, deliberately without
// the ?token= query Abs media URLs use: the sidecar receives the Bearer header server-side and
// reverse-proxy logs never see a credential in a URL.
func (c *Client) sidecarURL(rel string) string {
	if !strings.HasPrefix(rel, "/") {
		rel = "/" + rel
	}
	return c.base + rel
}

// StreamRangeSidecar opens a sidecar part through the stall-guarded media client, passing Range
// verbatim and authenticating with the Authorization header only.
func (c *Client) StreamRangeSidecar(ctx context.Context, rel, rangeHdr string) (*http.Response, error) {
	if !IsSidecarURL(rel) {
		return nil, ErrNotFound
	}
	return c.streamRangeURL(ctx, c.sidecarURL(rel), rangeHdr)
}

// SidecarAvailable checks the sidecar's unauthenticated health endpoint, bounded by ctx.
func (c *Client) SidecarAvailable(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", c.sidecarURL(SidecarPrefix+"healthz"), nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", c.agent)
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	return resp.StatusCode == http.StatusOK
}

// SidecarPart is one entry of GET /q2-audio/v1/items/:id/parts.
type SidecarPart struct {
	Index    int     `json:"index"`
	Start    float64 `json:"start"`
	Duration float64 `json:"duration"`
	Title    string  `json:"title"`
	Bytes    int64   `json:"bytes"`
}

// SidecarParts asks the sidecar for the item's MP3 part plan. It authenticates with the Bearer
// header only; a missing sidecar is ErrNotFound (the proxy's 404) or a transport error.
func (c *Client) SidecarParts(ctx context.Context, id string) ([]SidecarPart, error) {
	u := c.sidecarURL(SidecarPrefix + "v1/items/" + url.PathEscape(id) + "/parts")
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, offline(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, ErrAuth
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the sidecar answered %s", resp.Status)
	}
	var out struct {
		Parts []SidecarPart `json:"parts"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Parts) == 0 {
		return nil, errors.New("the sidecar planned no parts")
	}
	return out.Parts, nil
}

// SidecarSize asks the sidecar for a cached/generated part's exact length via HEAD. The first
// ask may trigger encoding, so the caller gives it a generous context.
func (c *Client) SidecarSize(ctx context.Context, rel string) (int64, error) {
	if !IsSidecarURL(rel) {
		return 0, ErrNotFound
	}
	req, err := http.NewRequestWithContext(ctx, "HEAD", c.sidecarURL(rel), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.media.Do(req)
	if err != nil {
		return 0, offline(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return 0, ErrAuth
	case resp.StatusCode == http.StatusNotFound:
		return 0, ErrNotFound
	case resp.StatusCode != http.StatusOK:
		return 0, fmt.Errorf("the sidecar answered %s", resp.Status)
	}
	if resp.ContentLength < 0 {
		return 0, errors.New("the sidecar gave no part length")
	}
	return resp.ContentLength, nil
}

// MeResult is GET /api/me's reply, as far as the app reads it.
type MeResult struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Perms    struct {
		Download *bool `json:"download"`
	} `json:"permissions"`
}

// Me asks the server who the token belongs to and what it may do; the download permission is
// the one the app gates on. An older server without it leaves the pointer nil.
func (c *Client) Me(ctx context.Context) (MeResult, error) {
	var out MeResult
	err := c.do(ctx, "GET", "/api/me", nil, nil, &out)
	return out, err
}

// MarkFinished sets a book's finished flag on the server.
func (c *Client) MarkFinished(ctx context.Context, id string, finished bool) error {
	return c.do(ctx, "PATCH", "/api/me/progress/"+esc(id), nil,
		map[string]bool{"isFinished": finished}, nil)
}

// ServerProgress is one book's position as the server holds it: GET /api/me/progress/:itemId.
// A book never started answers ErrNotFound. LastUpdate is the server's own stamp (ms) — stored
// and compared, never invented.
type ServerProgress struct {
	LastUpdate  int64   `json:"lastUpdate"`
	Duration    float64 `json:"duration"`
	CurrentTime float64 `json:"currentTime"`
	Progress    float64 `json:"progress"`
	IsFinished  bool    `json:"isFinished"`
}

// GetProgress asks the server where the user stands in one book.
func (c *Client) GetProgress(ctx context.Context, id string) (ServerProgress, error) {
	var out ServerProgress
	err := c.do(ctx, "GET", "/api/me/progress/"+esc(id), nil, nil, &out)
	return out, err
}

// SetProgress writes the position (book time in seconds, its fraction, the book's length) and
// returns the server's own lastUpdate from the reply, so the record never stamps itself with a
// locally invented time when the server spoke. Servers up to 2.38 answer a plain-text "OK"
// with no stamp; that is a delivered write, and 0 says the server gave no comparable time.
func (c *Client) SetProgress(ctx context.Context, id string, duration, currentTime, progress float64) (int64, error) {
	raw, err := c.doRaw(ctx, "PATCH", "/api/me/progress/"+esc(id), nil, map[string]float64{
		"duration": duration, "currentTime": currentTime, "progress": progress,
	})
	if err != nil {
		return 0, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("OK")) {
		return 0, nil
	}
	var out ServerProgress
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return 0, fmt.Errorf("the server's answer didn't parse: %w", err)
	}
	return out.LastUpdate, nil
}

// ProgressUpdate is one book's position for the batch flush; IsFinished carries a finished
// mark that waited with it.
type ProgressUpdate struct {
	LibraryItemID string  `json:"libraryItemId"`
	Duration      float64 `json:"duration"`
	CurrentTime   float64 `json:"currentTime"`
	Progress      float64 `json:"progress"`
	IsFinished    bool    `json:"isFinished,omitempty"`
}

// BatchProgress flushes pending positions in one ask (PATCH /api/me/progress/batch/update);
// the server answers a bare 200.
func (c *Client) BatchProgress(ctx context.Context, updates []ProgressUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	return c.do(ctx, "PATCH", "/api/me/progress/batch/update", nil, updates, nil)
}

// itoa64 is strconv.FormatInt for the Range header.
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
