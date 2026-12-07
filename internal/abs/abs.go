// Package abs is the client for an Audiobookshelf server (api.audiobookshelf.org, read 2026-12):
// sign in, browse a book library, search, read item details and fetch covers. The server's API
// docs lag the server, so every response is decoded into structs carrying only the fields the app
// uses — unknown fields are ignored, missing ones leave their zero value — and list endpoints are
// asked with minified=1 wherever the endpoint offers it.
package abs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"q2-audiobookshelf/internal/tlsroots"
)

// Errors the callers tell apart.
var (
	ErrBadServer   = errors.New("that isn't a server address")  // not a http(s) URL with a host
	ErrAuth        = errors.New("the server refused the login") // 401 or 403
	ErrRateLimited = errors.New("the server is rate-limiting logins")
	ErrOffline     = errors.New("the server can't be reached")
	ErrNotFound    = errors.New("not on the server")
)

// Client talks to one Audiobookshelf server with one token. Its methods take a context and are
// safe to call from several goroutines.
type Client struct {
	base  string // scheme://host[/path], no trailing slash
	token string
	http  *http.Client
	agent string
}

// New builds a client for server (an address the user typed: "https://abs.example.com",
// "http://192.168.1.10:13378", a path prefix allowed) with token. https:// is verified against
// the bundled Mozilla roots; http:// is accepted plainly — a LAN-only, self-hosted server is this
// app's point — and the caller warns about it where the user types the address.
func New(server, token, agent string, timeout time.Duration) (*Client, error) {
	server = strings.TrimSpace(server)
	if u, err := url.Parse(server); err != nil || (u.Host == "" && u.Scheme == "") {
		// scheme-less ("10.0.0.5:13378", "abs.example.com"): the Q2's T9 box makes typing a
		// scheme a chore, and a home server is nearly always plain http — so bare means http.
		// One behind https must type its scheme out.
		server = "http://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ErrBadServer
	}
	base := u.Scheme + "://" + u.Host
	if p := strings.Trim(u.Path, "/"); p != "" {
		base += "/" + p
	}
	return &Client{base: base, token: token, agent: agent, http: &http.Client{
		Transport: tlsroots.Transport(), Timeout: timeout}}, nil
}

// Host is the server's host, for the log and for messages.
func (c *Client) Host() string {
	u, _ := url.Parse(c.base)
	if u == nil {
		return ""
	}
	return u.Host
}

// Plain reports whether the server is http:// — the caller warns once, where the user typed it.
func (c *Client) Plain() bool { return strings.HasPrefix(c.base, "http://") }

// MediaURL is an item-relative address (a cover's or a track's contentUrl) with the token as
// ?token=, the way media requests are authenticated. Never logged: the query carries the token.
// The path is normalized through url.URL, so escapes stay escapes and spaces become %20.
func (c *Client) MediaURL(rel string) string {
	if !strings.HasPrefix(rel, "/") {
		rel = "/" + rel
	}
	u, err := url.Parse(c.base + rel)
	if err != nil {
		return c.base + rel
	}
	q := u.Query()
	q.Set("token", c.token)
	u.RawQuery = q.Encode()
	return u.String()
}

// request builds one API request: the token as Authorization: Bearer (media URLs use MediaURL's
// ?token= instead), the app's User-Agent.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body []byte) (*http.Request, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// do sends one API request and decodes the JSON reply into out, when out isn't nil.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
	}
	req, err := c.request(ctx, method, path, query, b)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return offline(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrAuth
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("the server's answer didn't parse: %w", err)
	}
	return nil
}

// get is a GET whose JSON reply is decoded into out.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, "GET", path, query, nil, out)
}

// itoa is strconv.Itoa, kept here so api.go's imports stay about the API.
func itoa(n int) string { return strconv.Itoa(n) }

// esc is a path's id, escaped.
func esc(s string) string { return url.PathEscape(s) }

// offline folds a transport failure into ErrOffline, keeping its words for the message.
func offline(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrOffline, err)
}
