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
	"sync"
	"sync/atomic"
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

// streamIdle is the default stall window for media streams (the Client's idle field): a hung
// server or a dead radio must not hold a track open forever, but a stream that trickles on is
// welcome to take all day — a whole-transfer deadline would cut exactly the big tracks this
// client exists to download.
const streamIdle = 20 * time.Second

// Client talks to one Audiobookshelf server with one token. Its methods take a context and are
// safe to call from several goroutines.
type Client struct {
	base  string // scheme://host[/path], no trailing slash
	token string
	http  *http.Client  // the API: one whole answer within the timeout
	media *http.Client  // media streams: no whole-transfer deadline, a stall guard instead
	idle  time.Duration // the media stream's stall window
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
	tr := tlsroots.Transport()
	return &Client{base: base, token: token, agent: agent, idle: streamIdle,
		http:  &http.Client{Transport: tr, Timeout: timeout},
		media: &http.Client{Transport: tr}}, nil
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

// stallBody wraps a media stream's body: every byte read pokes the watchdog, and a watchdog
// that goes idle without a poke cancels the request, ending the read with the context's
// error. The cancel is released on Close too, whatever ended the read. A caller whose reads
// are gated by a slower downstream (the relay's) pauses the watchdog between reads — a
// player that stops reading is no dead server.
type stallBody struct {
	io.ReadCloser
	poke   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
	once   sync.Once
	paused atomic.Bool
}

// newStallBody owns cancel from here on: the watchdog or the Close ends the request's context.
func newStallBody(rc io.ReadCloser, cancel context.CancelFunc, idle time.Duration) *stallBody {
	b := &stallBody{ReadCloser: rc, poke: make(chan struct{}, 1),
		done: make(chan struct{}), cancel: cancel}
	go b.watch(idle)
	return b
}

func (b *stallBody) watch(idle time.Duration) {
	t := time.NewTimer(idle)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if b.paused.Load() {
				// The bytes are travelling downstream, not waiting on the server: keep
				// the window armed until the reads resume.
				t.Reset(idle)
				continue
			}
			// A Resume pokes right before it unpauses: a timer that fired on that boundary
			// must see the poke instead of cutting a stream that just resumed.
			select {
			case <-b.poke:
				t.Reset(idle)
				continue
			default:
			}
			b.cancel()
			return
		case <-b.poke:
			if !t.Stop() { // it fired between the poke and the stop: drain, then re-arm
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(idle)
		case <-b.done:
			return
		}
	}
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		select {
		case b.poke <- struct{}{}:
		default:
		}
	}
	return n, err
}

// Pause disarms the watchdog; Resume arms it again. The relay calls them around each read
// through a Gated body.
func (b *stallBody) Pause() { b.paused.Store(true) }
func (b *stallBody) Resume() {
	select {
	case b.poke <- struct{}{}:
	default:
	}
	b.paused.Store(false)
}

func (b *stallBody) Close() error {
	b.once.Do(func() { close(b.done) })
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// Gated wraps a stream body for a caller whose reads a slower downstream gates (the relay
// writing to the player): the stall guard arms only while the body is being read, and is
// paused while the last read's bytes travel downstream. A body without the pause hook —
// anything but one of the client's own streams — passes through unchanged.
func Gated(rc io.ReadCloser) io.ReadCloser {
	pz, ok := rc.(interface {
		Pause()
		Resume()
	})
	if !ok {
		return rc
	}
	return &gatedBody{ReadCloser: rc, pz: pz}
}

type gatedBody struct {
	io.ReadCloser
	pz interface {
		Pause()
		Resume()
	}
}

func (g *gatedBody) Read(p []byte) (int, error) {
	g.pz.Resume() // armed while the server's bytes are waited for
	n, err := g.ReadCloser.Read(p)
	g.pz.Pause() // disarmed while they travel to the player
	return n, err
}

// SetStreamIdle changes the media stream's stall window — the link's own patience. The relay
// test shrinks it so a stalled server is cut in a test's time.
func (c *Client) SetStreamIdle(d time.Duration) { c.idle = d }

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
	b, err := c.doRaw(ctx, method, path, query, body)
	if err != nil || out == nil {
		return err
	}
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(out); err != nil {
		return fmt.Errorf("the server's answer didn't parse: %w", err)
	}
	return nil
}

// doRaw sends one API request and returns its whole answer body (at most 8 MiB), after the
// shared status checks. A few endpoints answer plain text ("OK"), so SetProgress needs the
// bytes before deciding how to read them.
func (c *Client) doRaw(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	req, err := c.request(ctx, method, path, query, b)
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
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, offline(err)
	}
	return raw, nil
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
