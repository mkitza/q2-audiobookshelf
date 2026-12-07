package abs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
// and after a token sign-in.
func (c *Client) Authorize(ctx context.Context) (AuthorizeResult, error) {
	var out AuthorizeResult
	err := c.do(ctx, "GET", "/api/authorize", nil, nil, &out)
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
func (c *Client) ItemsInProgress(ctx context.Context, limit int) ([]InProgress, error) {
	v := url.Values{"limit": {itoa(limit)}}
	var raw []json.RawMessage
	if err := c.get(ctx, "/api/me/items-in-progress", v, &raw); err != nil {
		return nil, err
	}
	out := make([]InProgress, 0, len(raw))
	for _, r := range raw {
		var ip InProgress
		if err := ip.unmarshal(r); err == nil && ip.Item.ID != "" && ip.Item.IsBook() {
			out = append(out, ip)
		}
	}
	return out, nil
}

// Cover fetches an item's cover as a 64 px JPEG — always format=jpeg, for the server's default is
// WebP, which the Q2 cannot decode — at most 256 KB of it.
func (c *Client) Cover(ctx context.Context, itemID string) ([]byte, error) {
	return c.image(ctx, "/api/items/"+esc(itemID)+"/cover")
}

// AuthorImage fetches an author's portrait, same rules as a cover.
func (c *Client) AuthorImage(ctx context.Context, authorID string) ([]byte, error) {
	return c.image(ctx, "/api/authors/"+esc(authorID)+"/image")
}

// SeriesImage is a series' cover: the server keeps its first book's, one file for the whole
// series (server 2.6 up; an older one answers 404 and the row stays plain).
func (c *Client) SeriesImage(ctx context.Context, seriesID string) ([]byte, error) {
	return c.image(ctx, "/api/series/"+esc(seriesID)+"/image")
}

func (c *Client) image(ctx context.Context, path string) ([]byte, error) {
	v := url.Values{"width": {"64"}, "height": {"64"}, "format": {"jpeg"}}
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
	return io.ReadAll(io.LimitReader(resp.Body, 256<<10))
}
