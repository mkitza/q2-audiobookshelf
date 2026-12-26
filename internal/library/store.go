package library

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"q2-audiobookshelf/internal/abs"
)

// The states the server can be in, as the page says them.
const (
	StateOK      = ""
	StateOut     = "signedout"   // the token died: the sign-in page with "Signed out: log in again"
	StateUnreach = "unreachable" // the server can't be reached: local sections still serve
)

// pageLimit is how many items one server page holds.
const pageLimit = 50

// Store is the app's view of its server: the signed-in client, what the Q2's page has asked for,
// and the one-minute cache that keeps backing out and re-entering from re-hitting the server.
// Its methods may block on the network (the caller bounds them); nothing here starts goroutines.
type Store struct {
	Dir     string
	Agent   string
	Timeout time.Duration
	TTL     time.Duration // the cache's window; a minute, a test shortens it

	mu     sync.Mutex
	creds  Credentials
	client *abs.Client // nil while signed out
	state  string      // StateOK, StateOut or StateUnreach
	reason string      // the unreachable state's words
	sort   string      // the Library section's order: abs.SortAdded, SortTitle or SortYear
	filter string      // the Library section's filter: a query value from abs's helpers, "" all
	cache  map[string]cacheEntry

	mp3At time.Time // sidecar health's last look
	mp3OK bool
}

type cacheEntry struct {
	data any
	at   time.Time
}

// Open loads the credentials file and builds the client from it, without asking the server yet:
// the start-up authorize runs in the background while the page already serves (Check).
func Open(dir, agent string, timeout time.Duration) (*Store, error) {
	s := &Store{Dir: dir, Agent: agent, Timeout: timeout, TTL: time.Minute,
		cache: map[string]cacheEntry{}}
	if creds, err := LoadCredentials(dir); err == nil {
		s.creds = creds
		if c, err := abs.New(creds.Server, creds.Token, agent, timeout); err == nil {
			s.client = c
		}
	}
	return s, nil
}

// Creds is the stored sign-in, 0 when signed out.
func (s *Store) Creds() Credentials {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creds
}

// SignedIn is whether a client is ready.
func (s *Store) SignedIn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client != nil
}

// State is the server's state and, when unreachable, the words for it.
func (s *Store) State() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.reason
}

// CanDownload is whether the signed-in user's server permissions allow downloads: the sign-in
// stored the answer (an old credentials file without it: allowed).
func (s *Store) CanDownload() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.creds.NoDownload
}

// Client is the signed-in client, nil when signed out. The Q2SPOT handler uses it for the calls
// the store doesn't shape.
func (s *Store) Client() *abs.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// Check validates the stored token at start: 401 signs the user out (the sign-in page says so at
// the next look; the credentials file stays, so the address prefills the retry), a network error
// leaves the local sections working and marks the server ones unreachable.
func (s *Store) Check(ctx context.Context) {
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	if c == nil {
		return
	}
	_, err := c.Authorize(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.state, s.reason = StateOK, ""
	case errors.Is(err, abs.ErrAuth):
		s.client = nil
		s.state, s.reason = StateOut, ""
	default:
		s.state, s.reason = StateUnreach, err.Error()
	}
}

// SignIn signs in with a username and password (the server rate-limits; abs.Login retries once),
// then picks the first book library and stores everything.
func (s *Store) SignIn(ctx context.Context, server, username, password string) error {
	lr, err := abs.Login(ctx, server, username, password, s.Agent, s.Timeout)
	if err != nil {
		return err
	}
	creds := Credentials{Server: server, Token: lr.User.Token,
		Username: lr.User.Username, UserID: lr.User.ID, NoDownload: !lr.CanDownload()}
	return s.finish(ctx, creds)
}

// SignInWithToken signs in with an API token, checked against the server first. It is the phone
// page's first offer; a token is never typed on the Q2 (the field rows' 64-byte rule can't hold one).
func (s *Store) SignInWithToken(ctx context.Context, server, token string) error {
	c, err := abs.New(server, token, s.Agent, s.Timeout)
	if err != nil {
		return err
	}
	ar, err := c.Authorize(ctx)
	if err != nil {
		return err
	}
	// the download permission rides /api/me; an older server without it leaves the user allowed
	noDL := false
	if me, err := c.Me(ctx); err == nil && me.Perms.Download != nil {
		noDL = !*me.Perms.Download
	}
	return s.finish(ctx, Credentials{Server: server, Token: token,
		Username: ar.User.Username, UserID: ar.User.ID, NoDownload: noDL})
}

// finish picks the library, saves the credentials, and makes the client live.
func (s *Store) finish(ctx context.Context, creds Credentials) error {
	c, err := abs.New(creds.Server, creds.Token, s.Agent, s.Timeout)
	if err != nil {
		return err
	}
	libs, err := c.Libraries(ctx)
	if err != nil {
		return err
	}
	var lib *abs.Library
	for i := range libs {
		if libs[i].MediaType == "book" {
			lib = &libs[i]
			break
		}
	}
	if lib == nil {
		return errors.New("the server has no book library")
	}
	creds.LibraryID, creds.LibraryName = lib.ID, lib.Name
	if err := SaveCredentials(s.Dir, creds); err != nil {
		return err
	}
	s.mu.Lock()
	s.creds, s.client, s.state, s.reason = creds, c, StateOK, ""
	s.cache = map[string]cacheEntry{}
	s.mp3At = time.Time{}
	s.mu.Unlock()
	return nil
}

// SignOut clears the credentials and the cache. Downloads stay (they arrive with a later change).
func (s *Store) SignOut() error {
	err := ClearCredentials(s.Dir)
	s.mu.Lock()
	s.creds, s.client, s.state, s.reason = Credentials{}, nil, StateOK, ""
	s.cache = map[string]cacheEntry{}
	s.mp3At = time.Time{}
	s.mu.Unlock()
	return err
}

// sidecarTTL is how long a sidecar health answer is reused: a play press and a downloads preview
// should not each pay a probe, while a sidecar started after the app is found within half a minute.
const sidecarTTL = 30 * time.Second

// MP3Available reports whether the sidecar transcoder is reachable. It is cached briefly; a
// signed-out state or a probe failure is false, so the app falls back to native M4B playback.
func (s *Store) MP3Available(ctx context.Context) bool {
	s.mu.Lock()
	c := s.client
	if c == nil {
		s.mu.Unlock()
		return false
	}
	if !s.mp3At.IsZero() && time.Since(s.mp3At) < sidecarTTL {
		ok := s.mp3OK
		s.mu.Unlock()
		return ok
	}
	s.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok := c.SidecarAvailable(pctx)
	s.mu.Lock()
	// Another goroutine may have just probed; its fresh answer is as good as ours.
	if s.mp3At.IsZero() || time.Since(s.mp3At) >= sidecarTTL {
		s.mp3At, s.mp3OK = time.Now(), ok
	} else {
		ok = s.mp3OK
	}
	s.mu.Unlock()
	return ok
}

// SetMP3Available pins the health answer for tests and for an explicit setting refresh.
func (s *Store) SetMP3Available(ok bool) {
	s.mu.Lock()
	s.mp3At, s.mp3OK = time.Now(), ok
	s.mu.Unlock()
}

// StreamRange opens a track's bytes with Range, routing sidecar-part URLs to the sidecar client
// (Authorization header only) and everything else to Abs's static route.
func (s *Store) StreamRange(ctx context.Context, rel, rangeHdr string) (*http.Response, error) {
	c := s.Client()
	if c == nil {
		return nil, abs.ErrAuth
	}
	if abs.IsSidecarURL(rel) {
		return c.StreamRangeSidecar(ctx, rel, rangeHdr)
	}
	return c.StreamRange(ctx, rel, rangeHdr)
}

// TrackStream is StreamRange from a byte offset, for the download engine's per-track resume.
func (s *Store) TrackStream(ctx context.Context, rel string, from int64) (io.ReadCloser, int, error) {
	if abs.IsSidecarURL(rel) {
		c := s.Client()
		if c == nil {
			return nil, 0, abs.ErrAuth
		}
		rangeHdr := ""
		if from > 0 {
			rangeHdr = "bytes=" + strconv.FormatInt(from, 10) + "-"
		}
		resp, err := c.StreamRangeSidecar(ctx, rel, rangeHdr)
		if err != nil {
			return nil, 0, err
		}
		return resp.Body, resp.StatusCode, nil
	}
	c := s.Client()
	if c == nil {
		return nil, 0, abs.ErrAuth
	}
	return c.TrackStream(ctx, rel, from)
}

// SidecarSize asks the sidecar for the exact Content-Length of a transcoded part.
func (s *Store) SidecarSize(ctx context.Context, rel string) (int64, error) {
	c := s.Client()
	if c == nil {
		return 0, abs.ErrAuth
	}
	return c.SidecarSize(ctx, rel)
}

// SidecarParts asks the sidecar for the item's MP3 plan; a good answer also marks the sidecar
// available for the health cache.
func (s *Store) SidecarParts(ctx context.Context, id string) ([]abs.SidecarPart, error) {
	c := s.Client()
	if c == nil {
		return nil, abs.ErrAuth
	}
	parts, err := c.SidecarParts(ctx, id)
	if err == nil {
		s.SetMP3Available(true)
	}
	return parts, err
}

// cached runs fetch, keeping a good result for TTL; a second ask within the window is served from
// the cache. An error is not kept: the firmware's Retry on an error page asks again at once, and
// it must reach the server — a dead one is hit no more than the user's presses ask for.
func get[T any](s *Store, key string, fetch func() (T, error)) (T, error) {
	s.mu.Lock()
	if e, ok := s.cache[key]; ok && time.Since(e.at) < s.TTL {
		s.mu.Unlock()
		data, _ := e.data.(T)
		return data, nil
	}
	s.mu.Unlock()
	data, err := fetch()
	if err != nil {
		return data, err // nothing cached: the next ask (Retry) reaches the server
	}
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]cacheEntry{}
	}
	s.cache[key] = cacheEntry{data: any(data), at: time.Now()}
	s.mu.Unlock()
	return data, err
}

// Continue lists the user's in-progress books, fetched fresh: the place the user is at is the
// section's whole point (the other lists' minute of cache would show a stale one).
func (s *Store) Continue(ctx context.Context) ([]abs.InProgress, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return c.ItemsInProgress(ctx, 25)
}

// SetLibraryView sets the Library section's sort (abs.SortAdded, SortTitle or SortYear) and
// filter (a query value from abs's helpers, "" for all). Changing either clears the items' cache,
// so the next page ask refetches from the first page.
func (s *Store) SetLibraryView(sort, filter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sort == s.sort && filter == s.filter {
		return
	}
	s.sort, s.filter = sort, filter
	for k := range s.cache {
		if strings.HasPrefix(k, "items:") {
			delete(s.cache, k)
		}
	}
}

// BookLibraries lists the server's audiobook libraries (mediaType == "book"), cached for the
// minute like the other metadata asks. The Library picker shows them when there is more than one.
func (s *Store) BookLibraries(ctx context.Context) ([]abs.Library, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return get(s, "booklibraries", func() ([]abs.Library, error) {
		all, err := c.Libraries(ctx)
		if err != nil {
			return nil, err
		}
		var out []abs.Library
		for _, l := range all {
			if l.MediaType == "book" {
				out = append(out, l)
			}
		}
		return out, nil
	})
}

// SetLibrary switches which book library the app browses: the choice is stored in credentials
// (libraryId, libraryName) and every cached page is dropped, so the next ask reads the new
// library at once. A library the server doesn't list as a book library is refused.
func (s *Store) SetLibrary(ctx context.Context, id string) (abs.Library, error) {
	libs, err := s.BookLibraries(ctx)
	if err != nil {
		return abs.Library{}, err
	}
	var chosen *abs.Library
	for i := range libs {
		if libs[i].ID == id {
			chosen = &libs[i]
			break
		}
	}
	if chosen == nil {
		return abs.Library{}, errors.New("no such book library on the server")
	}
	s.mu.Lock()
	creds := s.creds
	creds.LibraryID, creds.LibraryName = chosen.ID, chosen.Name
	s.mu.Unlock()
	if err := SaveCredentials(s.Dir, creds); err != nil {
		return abs.Library{}, err
	}
	s.mu.Lock()
	s.creds = creds
	s.cache = map[string]cacheEntry{}
	s.mu.Unlock()
	return *chosen, nil
}

// ServerVersion is the server's own version word (GET /status, no auth needed).
func (s *Store) ServerVersion(ctx context.Context) (string, error) {
	c := s.Client()
	if c == nil {
		return "", ErrNoCredentials
	}
	return get(s, "serverversion", func() (string, error) {
		st, err := c.Status(ctx)
		if err != nil {
			return "", err
		}
		return st.ServerVersion, nil
	})
}

// LibraryView is the Library section's sort and filter.
func (s *Store) LibraryView() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sort, s.filter
}

// LibraryPage is one server page (50 items) of the Library section's current view, series folded
// (collapseseries=1), cached for the minute like the rest.
func (s *Store) LibraryPage(ctx context.Context, page int) ([]abs.Item, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	s.mu.Lock()
	sort, filter, lib := s.sort, s.filter, s.creds.LibraryID
	s.mu.Unlock()
	return get(s, "items:"+sort+":"+filter+":"+itoa(page), func() ([]abs.Item, error) {
		return c.Items(ctx, lib, abs.ItemsQuery{
			Sort: sort, Filter: filter, Page: page, Collapse: true})
	})
}

// SeriesPage is one server page of the library's series.
func (s *Store) SeriesPage(ctx context.Context, page int) (abs.SeriesList, error) {
	c := s.Client()
	if c == nil {
		return abs.SeriesList{}, ErrNoCredentials
	}
	return get(s, "series:"+itoa(page), func() (abs.SeriesList, error) {
		return c.Series(ctx, s.Creds().LibraryID, page)
	})
}

// Series lists the library's series, one page. (SeriesPage's older name.)
func (s *Store) Series(ctx context.Context, page int) (abs.SeriesList, error) {
	return s.SeriesPage(ctx, page)
}

// AllSeries lists the current library's series with their books, walking the pages (bounded at
// ten, the Library's own walk): the auto-download check wants every followed series at once.
func (s *Store) AllSeries(ctx context.Context) ([]abs.SeriesRef, error) {
	var out []abs.SeriesRef
	for page := 0; page < 10; page++ {
		sl, err := s.Series(ctx, page)
		if err != nil {
			return nil, err
		}
		out = append(out, sl.Results...)
		if len(sl.Results) < pageLimit {
			break
		}
	}
	return out, nil
}

// SeriesBooks is one series' books in the server's order (sequence): the books the series list
// already carried, found in the cache or by asking the series pages again, at most a few.
func (s *Store) SeriesBooks(ctx context.Context, id string) ([]abs.Item, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	for page := 0; page < 5; page++ {
		sl, err := s.Series(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, sr := range sl.Results {
			if sr.ID == abs.FlexString(id) {
				return sr.Books, nil
			}
		}
		if len(sl.Results) < pageLimit {
			break
		}
	}
	return nil, abs.ErrNotFound
}

// Authors lists the library's authors by name; the server sends them all at once.
func (s *Store) Authors(ctx context.Context) ([]abs.Author, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	ars, err := get(s, "authors", func() ([]abs.Author, error) {
		return c.Authors(ctx, s.Creds().LibraryID)
	})
	if err != nil {
		return nil, err
	}
	out := append([]abs.Author(nil), ars...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AuthorBooks lists an author's books, one server page.
func (s *Store) AuthorBooks(ctx context.Context, id string, page int) ([]abs.Item, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return get(s, "authorbooks:"+id+":"+itoa(page), func() ([]abs.Item, error) {
		return c.Items(ctx, s.Creds().LibraryID, abs.ItemsQuery{
			Filter: abs.AuthorFilter(id), Page: page})
	})
}

// Search asks the library's search; never cached, the query is always fresh.
func (s *Store) Search(ctx context.Context, q string) (abs.Search, error) {
	c := s.Client()
	if c == nil {
		return abs.Search{}, ErrNoCredentials
	}
	return c.Search(ctx, s.Creds().LibraryID, q)
}

// Book asks one item expanded, with the user's progress along; never cached, the progress is
// always fresh.
func (s *Store) Book(ctx context.Context, id string) (abs.Item, error) {
	c := s.Client()
	if c == nil {
		return abs.Item{}, ErrNoCredentials
	}
	return c.Item(ctx, id)
}

// Cover fetches an item's cover as 64 px JPEG bytes.
func (s *Store) Cover(ctx context.Context, itemID string) ([]byte, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return c.Cover(ctx, itemID)
}

// SeriesCover fetches a series' cover — its first book's — as 64 px JPEG bytes.
func (s *Store) SeriesCover(ctx context.Context, seriesID string) ([]byte, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return c.SeriesImage(ctx, seriesID)
}

// AuthorImage fetches an author's portrait as 64 px JPEG bytes.
func (s *Store) AuthorImage(ctx context.Context, authorID string) ([]byte, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return c.AuthorImage(ctx, authorID)
}

// itoa is strconv.Itoa for the cache keys.
func itoa(n int) string { return strconv.Itoa(n) }
