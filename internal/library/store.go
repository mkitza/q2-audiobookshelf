package library

import (
	"context"
	"errors"
	"sort"
	"strconv"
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
	cache  map[string]cacheEntry
}

type cacheEntry struct {
	data any
	err  error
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

// Client is the signed-in client, nil when signed out. The Q2SPOT handler uses it for the calls
// the store doesn't shape.
func (s *Store) Client() *abs.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// Check validates the stored token at start: 401 signs the user out (the sign-in page says so at
// the next look), a network error leaves the local sections working and marks the server ones.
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
	return s.finish(ctx, Credentials{Server: server, Token: lr.User.Token,
		Username: lr.User.Username, UserID: lr.User.ID})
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
	return s.finish(ctx, Credentials{Server: server, Token: token,
		Username: ar.User.Username, UserID: ar.User.ID})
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
	s.mu.Unlock()
	return nil
}

// SignOut clears the credentials and the cache. Downloads stay (they arrive with a later change).
func (s *Store) SignOut() error {
	err := ClearCredentials(s.Dir)
	s.mu.Lock()
	s.creds, s.client, s.state, s.reason = Credentials{}, nil, StateOK, ""
	s.cache = map[string]cacheEntry{}
	s.mu.Unlock()
	return err
}

// cached runs fetch, keeping its result for TTL; a second ask within the window is served from
// the cache. An error is kept too, for the window: a server that just failed isn't hit again at
// once.
func get[T any](s *Store, key string, fetch func() (T, error)) (T, error) {
	s.mu.Lock()
	if e, ok := s.cache[key]; ok && time.Since(e.at) < s.TTL {
		s.mu.Unlock()
		data, _ := e.data.(T)
		return data, e.err
	}
	s.mu.Unlock()
	data, err := fetch()
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]cacheEntry{}
	}
	s.cache[key] = cacheEntry{data: any(data), err: err, at: time.Now()}
	s.mu.Unlock()
	return data, err
}

// Continue lists the user's in-progress books.
func (s *Store) Continue(ctx context.Context) ([]abs.InProgress, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	return c.ItemsInProgress(ctx, 25)
}

// Library returns the library's items from the from-th on, at most count of them, in the asked
// order (sort: abs.SortAdded/Title/Year) and filter (a query value from abs's filter helpers,
// "" for all). Series are folded (collapseseries=1). The server's pages of 50 are cached, so a
// list's windows and a re-entered section read from memory.
func (s *Store) Library(ctx context.Context, sort, filter string, from, count int) ([]abs.Item, error) {
	c := s.Client()
	if c == nil {
		return nil, ErrNoCredentials
	}
	var out []abs.Item
	for len(out) < count {
		page := (from + len(out)) / pageLimit
		items, err := get(s, "items:"+sort+":"+filter+":"+itoa(page), func() ([]abs.Item, error) {
			return c.Items(ctx, s.Creds().LibraryID, abs.ItemsQuery{
				Sort: sort, Filter: filter, Page: page, Collapse: true})
		})
		if err != nil {
			return nil, err
		}
		start := (from + len(out)) % pageLimit
		if start >= len(items) {
			break // this page is spent and the next is empty
		}
		end := min(start+(count-len(out)), len(items))
		out = append(out, items[start:end]...)
		if len(items) < pageLimit {
			break // the server's list ended
		}
	}
	return out, nil
}

// MoreLibrary is whether the list goes on past index from (a More… row's business).
func (s *Store) MoreLibrary(ctx context.Context, sort, filter string, from int) bool {
	items, err := s.Library(ctx, sort, filter, from, 1)
	return err == nil && len(items) > 0
}

// Series lists the library's series, one page.
func (s *Store) Series(ctx context.Context, page int) (abs.SeriesList, error) {
	c := s.Client()
	if c == nil {
		return abs.SeriesList{}, ErrNoCredentials
	}
	return get(s, "series:"+itoa(page), func() (abs.SeriesList, error) {
		return c.Series(ctx, s.Creds().LibraryID, page)
	})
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
