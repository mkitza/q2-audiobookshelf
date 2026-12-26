package abs

import (
	"encoding/json"
	"strings"
)

// The response shapes, as the app reads them. Only the fields used are declared; json.Unmarshal
// ignores the rest, so a server newer or older than the docs can't break rendering. Fields the
// server has sent in more than one shape (a string or a list of objects) go through the flex
// types below.

// Item is a library item: minified (lists) or expanded (a book's page, with Chapters).
type Item struct {
	ID        string     `json:"id"`
	MediaType string     `json:"mediaType"`
	Updated   FlexInt64  `json:"updatedAt"` // ms epoch; the cache rule's freshness mark
	Media     ItemMedia  `json:"media"`
	Collapsed *Collapsed `json:"collapsedSeries"`
	Progress  *Progress  `json:"userMediaProgress"`
}

// IsBook is whether the item is an audiobook (podcasts and ebooks are skipped).
func (i Item) IsBook() bool { return i.MediaType == "book" || i.MediaType == "" }

// Title is the book's title, or a folded series' name.
func (i Item) Title() string {
	if i.Collapsed != nil && i.Collapsed.Name != "" {
		return i.Collapsed.Name
	}
	return i.Media.Metadata.Title
}

// Authors names the book's authors, however the server named them.
func (i Item) Authors() []string {
	if n := i.Media.Metadata.Authors.Names(); len(n) > 0 {
		return n
	}
	if i.Media.Metadata.AuthorName != "" {
		return strings.Split(i.Media.Metadata.AuthorName, ", ")
	}
	return nil
}

// AuthorIDs is the expanded item's authors as id+name pairs.
func (i Item) AuthorIDs() []Person { return i.Media.Metadata.Authors.People }

// SeriesRef is a book's place in a series.
type SeriesRef struct {
	Name     string     `json:"name"`
	Sequence FlexString `json:"sequence"`
	ID       FlexString `json:"id"` // the expanded item's series carry ids
	Books    []Item     `json:"books,omitempty"`
	Duration float64    `json:"totalDuration"`
	NumBooks FlexNumber `json:"numBooks"`
}

type ItemMedia struct {
	Duration   float64      `json:"duration"`
	Size       int64        `json:"size"`
	Metadata   ItemMetadata `json:"metadata"`
	Chapters   []Chapter    `json:"chapters"`
	Tracks     []MediaTrack `json:"tracks"` // the download manifest (§3 of the plan)
	AudioFiles []AudioFile  `json:"audioFiles"`
}

// MediaTrack is one entry of media.tracks[]: ordered, complete, the download manifest.
type MediaTrack struct {
	Index       int     `json:"index"`
	StartOffset float64 `json:"startOffset"`
	Duration    float64 `json:"duration"`
	Title       string  `json:"title"`
	ContentURL  string  `json:"contentUrl"`
	MimeType    string  `json:"mimeType"`
	Metadata    struct {
		Filename string `json:"filename"`
		Ext      string `json:"ext"`
		Size     int64  `json:"size"`
	} `json:"metadata"`
}

// AudioFile is one entry of media.audioFiles[]: its codec gates what may be downloaded.
// Real servers nest filename/ext/size/path under metadata, while some fixtures and older
// answers flatten them; both are read, with the nested metadata winning when present.
type AudioFile struct {
	Index    int               `json:"index"`
	Filename string            `json:"filename"`
	Ext      string            `json:"ext"`
	Size     int64             `json:"size"`
	Codec    string            `json:"codec"`
	MimeType string            `json:"mimeType"`
	Exclude  bool              `json:"exclude"`
	Metadata AudioFileMetadata `json:"metadata"`
}

// AudioFileMetadata is media.audioFiles[].metadata: where the server's copy of the file sits
// inside the Audiobookshelf container.
type AudioFileMetadata struct {
	Filename string `json:"filename"`
	Ext      string `json:"ext"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	MtimeMs  int64  `json:"mtimeMs"`
}

// Path is the server-side file path, whether the server nested it under metadata or flattened it.
func (a AudioFile) Path() string { return a.Metadata.Path }

// SizeBytes is the file's size from the nested metadata or the flattened field.
func (a AudioFile) SizeBytes() int64 {
	if a.Metadata.Size > 0 {
		return a.Metadata.Size
	}
	return a.Size
}

type ItemMetadata struct {
	Title         string      `json:"title"`
	Subtitle      string      `json:"subtitle"`
	AuthorName    string      `json:"authorName"` // the minified item's one line
	Authors       NameList    `json:"authors"`    // the expanded item's [{id, name}]
	Narrators     NameList    `json:"narrators"`
	Series        []SeriesRef `json:"series"`
	Publisher     string      `json:"publisher"`
	PublishedYear FlexString  `json:"publishedYear"`
	Description   string      `json:"description"`
}

type Person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// NameList is authors or narrators: the expanded item sends [{id, name}] (or [{name}]), the
// minified one a plain string elsewhere — both end as names, the ids kept when they came.
type NameList struct {
	People []Person
}

func (l *NameList) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		// a plain string: one name, comma-separated
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		for _, n := range strings.Split(s, ", ") {
			if n != "" {
				l.People = append(l.People, Person{Name: n})
			}
		}
		return nil
	}
	for _, e := range arr {
		var p Person
		if err := json.Unmarshal(e, &p); err == nil && (p.Name != "" || p.ID != "") {
			l.People = append(l.People, p)
			continue
		}
		var s string
		if err := json.Unmarshal(e, &s); err == nil && s != "" {
			l.People = append(l.People, Person{Name: s})
		}
	}
	return nil
}

// Names is the entries' names.
func (l NameList) Names() []string {
	var out []string
	for _, p := range l.People {
		if p.Name != "" {
			out = append(out, p.Name)
		}
	}
	return out
}

// Chapter is one chapter of a book, start and end in seconds.
type Chapter struct {
	ID    int     `json:"id"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Title string  `json:"title"`
}

// Progress is the user's place in a book.
type Progress struct {
	Duration    float64 `json:"duration"`
	CurrentTime float64 `json:"currentTime"`
	Progress    float64 `json:"progress"` // 0 to 1
	IsFinished  bool    `json:"isFinished"`
}

// Collapsed is the series a collapseseries row stands for.
type Collapsed struct {
	ID       FlexString `json:"id"`
	Name     string     `json:"name"`
	NumBooks FlexNumber `json:"numBooks"`
}

// Library is one of the server's libraries.
type Library struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
}

// Author is an author of the library.
type Author struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	NumBooks int    `json:"numBooks"`
}

// SeriesList is GET /api/libraries/:id/series, paged.
type SeriesList struct {
	Results []SeriesRef `json:"results"`
	Total   int         `json:"total"`
}

// Search is GET /api/libraries/:id/search.
type Search struct {
	Books  []SearchBook   `json:"book"`
	Series []SearchSeries `json:"series"`
}

type SearchBook struct {
	Item     Item       `json:"libraryItem"`
	MatchKey FlexString `json:"matchKey"`
}

type SearchSeries struct {
	Series   SeriesRef  `json:"series"`
	ID       FlexString `json:"id"` // some servers put the series at the top
	Name     string     `json:"name"`
	MatchKey FlexString `json:"matchKey"`
}

// LoginResult is POST /login's reply.
type LoginResult struct {
	User struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Token    string `json:"token"`
		Perms    struct {
			Download *bool `json:"download"`
		} `json:"permissions"`
	} `json:"user"`
}

// CanDownload is whether the login's user may download (the permission absent: yes).
func (lr LoginResult) CanDownload() bool {
	return lr.User.Perms.Download == nil || *lr.User.Perms.Download
}

// FlexString is a JSON value that may be a string or a number.
type FlexString string

func (f *FlexString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = FlexString(s)
		return nil
	}
	*f = FlexString(b)
	return nil
}

// FlexNumber is a JSON value that may be a number or a numeric string.
type FlexNumber int

// FlexInt64 is FlexNumber's 64-bit form: ms epoch values overflow a 32-bit int on the Q2.
type FlexInt64 int64

func (f *FlexInt64) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		b = []byte(strings.TrimSpace(s))
	}
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = FlexInt64(n)
	return nil
}

func (f *FlexNumber) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		b = []byte(strings.TrimSpace(s))
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = FlexNumber(n)
	return nil
}
