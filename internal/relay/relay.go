// Package relay serves the player's not-yet-downloaded tracks: an HTTP server on 127.0.0.1
// that proxies the Audiobookshelf server's static route, attaching the Bearer token
// server-side so no queue line, player URL or log ever carries it (q2-jellyfin's pattern).
// Range requests pass through verbatim, so the player's seeks work; a stream kept playing
// after the app ends is what the firmware's addon_wake restarts the app for. Cover URLs are
// served here too (/cover/<itemId>), so the firmware's cover thread curls the app and never
// sees the server's token.
package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"q2-audiobookshelf/internal/abs"
)

// connectTimeout bounds one upstream connect; the stream itself is the abs client's guarded
// body, which cuts a server that stops sending.
const connectTimeout = 15 * time.Second

// passthroughHeaders are the range-answer headers the player reads and the relay passes on
// from the server's response, verbatim.
var passthroughHeaders = []string{"Content-Range", "Content-Length", "Content-Type", "Accept-Ranges"}

// Relay is the 127.0.0.1-only proxy.
type Relay struct {
	port int
	// lookup names a track's server route (/s/item/:id/<filename>) by the queue's address
	// (/s/<itemId>/<index>). The cmd side wires it to the app's records.
	lookup func(itemID string, index int) (string, bool)
	// fetch opens the track's bytes with the player's Range header verbatim.
	fetch func(ctx context.Context, rel, rangeHdr string) (*http.Response, error)
	// cover fetches a book's cover (always a JPEG, the Q2's decoder takes nothing else).
	cover func(ctx context.Context, itemID string) ([]byte, error)

	ln     net.Listener
	srv    *http.Server
	active atomic.Int32 // streams in flight: the idle-exit hold's other leg
}

// New builds the relay. The fetch is the abs client's StreamRange; the lookup the app's
// records. A port of 0 picks a free one, and Port answers the truth after Serve.
func New(port int, lookup func(itemID string, index int) (string, bool),
	fetch func(ctx context.Context, rel, rangeHdr string) (*http.Response, error),
	cover func(ctx context.Context, itemID string) ([]byte, error)) *Relay {
	return &Relay{port: port, lookup: lookup, fetch: fetch, cover: cover}
}

// Port is the port the relay serves.
func (r *Relay) Port() int { return r.port }

// Active is how many streams are in flight; nonzero holds the app open.
func (r *Relay) Active() int32 { return r.active.Load() }

// Listen binds the loopback listener and builds the server. The port the relay serves is the
// listener's own, so a port of 0 picks a free one — call Port after Listen, and persist it
// before Serve.
func (r *Relay) Listen() error {
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(r.port))
	if err != nil {
		return err
	}
	r.ln = ln
	// The listener's own port is the truth: a port of 0 picked a free one.
	r.port = ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/", r.serve)
	mux.HandleFunc("GET /cover/", r.serveCover)
	r.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	return nil
}

// Serve serves until Close, listening first when Listen has not run. The loopback bind is
// the token's guard: no other host can even reach the proxy.
func (r *Relay) Serve() error {
	if r.srv == nil {
		if err := r.Listen(); err != nil {
			return err
		}
	}
	return r.srv.Serve(r.ln)
}

// Close stops the relay: the server's asks end and the listener shuts, whether or not the
// serving goroutine has picked it up yet.
func (r *Relay) Close() error {
	if r.srv != nil {
		r.srv.Close()
	}
	if r.ln != nil {
		return r.ln.Close()
	}
	return nil
}

// serve answers one /s/<itemId>/<index> ask with the server's track: the Bearer header added
// here, the Range passed through, the range-answer headers passed back.
func (r *Relay) serve(w http.ResponseWriter, req *http.Request) {
	rest := strings.TrimPrefix(req.URL.Path, "/s/")
	item, tail, ok := strings.Cut(rest, "/")
	if !ok || item == "" || strings.Contains(item, "/") || strings.Contains(item, "..") {
		http.Error(w, "bad address", http.StatusBadRequest)
		return
	}
	index, err := strconv.Atoi(tail)
	if err != nil || index < 0 {
		http.Error(w, "bad track", http.StatusBadRequest)
		return
	}
	rel, ok := r.lookup(item, index)
	if !ok {
		http.Error(w, "no such track", http.StatusNotFound)
		return
	}
	// The ask counts as a stream from here — an upstream still connecting is as much the
	// player's business as the copy that follows, and the idle hold covers both.
	r.active.Add(1)
	defer r.active.Add(-1)
	// The connect is bounded: a server that accepts and never answers headers cannot hold
	// the ask forever. The answer, once in, streams under the player's own context with no
	// deadline — a 300 MB track over slow Wi-Fi takes what it takes, and the abs body's
	// stall guard cuts a server that stops sending.
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	connect := time.AfterFunc(connectTimeout, cancel)
	resp, err := r.fetch(ctx, rel, req.Header.Get("Range"))
	connect.Stop() // the answer is in: only the stall guard and the player end the stream
	if err != nil {
		switch {
		case errors.Is(err, abs.ErrNotFound):
			http.Error(w, "no such track", http.StatusNotFound)
		case errors.Is(err, abs.ErrAuth):
			http.Error(w, "signed out", http.StatusForbidden)
		default:
			http.Error(w, "the track would not come", http.StatusBadGateway)
		}
		return
	}
	defer resp.Body.Close()
	h := w.Header()
	for _, name := range passthroughHeaders {
		if v := resp.Header.Get(name); v != "" {
			h.Set(name, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	// The copy honours the player's context: a player gone away ends the fetch, and a cut
	// mid-stream is the player's business — not a line in the log. The gated body keeps the
	// stall guard honest: a paused player is no dead server.
	_, _ = io.Copy(w, abs.Gated(resp.Body))
}

// serveCover answers one /cover/<itemId> ask with the book's cover. The URL carries no token:
// the fetch attaches it upstream, as the track relay does.
func (r *Relay) serveCover(w http.ResponseWriter, req *http.Request) {
	id := strings.TrimPrefix(req.URL.Path, "/cover/")
	if id == "" || strings.Contains(id, "/") || strings.Contains(id, "..") {
		http.Error(w, "bad book", http.StatusBadRequest)
		return
	}
	if r.cover == nil {
		http.Error(w, "no such cover", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), connectTimeout)
	defer cancel()
	b, err := r.cover(ctx, id)
	if err != nil {
		switch {
		case errors.Is(err, abs.ErrNotFound):
			http.Error(w, "no such cover", http.StatusNotFound)
		case errors.Is(err, abs.ErrAuth):
			http.Error(w, "signed out", http.StatusForbidden)
		default:
			http.Error(w, "the cover would not come", http.StatusBadGateway)
		}
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}
