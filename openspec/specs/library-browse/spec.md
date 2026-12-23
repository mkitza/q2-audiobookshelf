# library-browse Specification

## Purpose

Browsing an Audiobookshelf server's book libraries on the Q2: the wheel-selected main menu
(Continue, Library, Series, Authors, Downloaded, Downloads, Settings), covers, the read-only book
detail page, and search.

## Requirements

### Requirement: First-level main menu
The app's first level SHALL be an ordinary wheel-selected list menu (not a `sections` reply the
firmware turns into swipeable tabs). Its rows SHALL name **Continue**, **Library**, **Series**,
**Authors**, **Downloaded**, **Downloads** and **Settings** in that order, each opening its page.
Every browse section's first row SHALL be a `search` row (the title-bar magnifying glass; under
Classic, which has no title bar, it stays a row).

#### Scenario: Main menu renders as a list
- **WHEN** the user opens the app signed in
- **THEN** the wheel moves through the main menu rows in the order Continue, Library, Series, Authors, Downloaded, Downloads, Settings, and pressing one opens that page

### Requirement: Library section lists and paging
The Library section SHALL list the chosen book library's items from
`GET /api/libraries/:id/items` paged at `limit=50` using a `pages` message, ending in a
**More…** row after 10 pages (books beyond 500 are reached no further in v1). Rows show
title / author · duration · size. Series SHALL be folded with `collapseseries=1` so a series
appears as one row.

#### Scenario: Paging ends in More…
- **WHEN** the library holds more than 500 books and the user pages to the end
- **THEN** the tenth page ends with a More… row and no further fetch happens in v1

#### Scenario: Series collapses to one row
- **WHEN** the library's items include several books of one series
- **THEN** the Library section shows one folded row for the series, not one row per book

### Requirement: Library sort and filter rows
The Library section SHALL carry a **Sort row** (Recently Added = `media.addedAt` desc, By Title =
`media.metadata.title`, By Year = `media.metadata.publishedYear` desc) and a **Filter row**
(All / In Progress / Finished / Not Started, sent as `filter=progress.…` with the value Base64-
then-URL-encoded). Changing either SHALL refetch the list from the first page.

#### Scenario: Switch to In Progress
- **WHEN** the user sets the filter to In Progress
- **THEN** the list refetches with the progress filter and shows only in-progress books

#### Scenario: Sort by year
- **WHEN** the user picks By Year
- **THEN** the list refetches sorted by published year, newest first

### Requirement: Series section
The Series section SHALL list the library's series from `GET /api/libraries/:id/series` paged the
same way as Library. A row shows name / N books · total duration; pressing it SHALL list that
series' `books[]` in the server's order (sequence), each a book row.

#### Scenario: Series page in reading order
- **WHEN** the user presses a series row
- **THEN** the books appear in the server's sequence order, not alphabetically

### Requirement: Authors section
The Authors section SHALL list the library's authors from `GET /api/libraries/:id/authors`,
sorted by name and paged **client-side** through `page` rows (the endpoint is not paginated
server-side). A row shows name / N books; pressing it SHALL list the author's books via
`filter=authors.<base64url id>`.

#### Scenario: Author page
- **WHEN** the user presses an author row
- **THEN** the books written by that author are listed, fetched with the author filter

### Requirement: Continue section
The Continue section SHALL list the user's in-progress books from
`GET /api/me/items-in-progress?limit=25`, skipping non-book media types. A row shows
title / `Author · 43% · at 3:12:45` with covers on.

#### Scenario: Podcast results excluded
- **WHEN** the server's items-in-progress response includes podcast items
- **THEN** only book items become rows

### Requirement: Covers
Book rows SHALL request covers at `width=64&height=64&format=jpeg` (always `format=jpeg`; the
server's WebP default cannot be decoded by the Q2), never larger than 128 px either way. A cover
SHALL be written whole to `/tmp/q2-audiobookshelf.art/<fnv1a-32 of uri + tab + context>.jpg`
before the row reply names it. A book whose cover fetch fails SHALL leave the row plain. Series
rows SHALL use the first book's cover; author rows the author image, same size rules.

#### Scenario: Cover appears on the row
- **WHEN** a book row is built and its cover fetch succeeds
- **THEN** the row reply names a cached 64 px JPEG under the art directory

#### Scenario: Cover fetch fails
- **WHEN** the cover request fails or returns an undecodable image
- **THEN** the row still appears, without a cover

### Requirement: Book detail page (read-only)
Pressing a book row SHALL open the book page built from
`GET /api/items/:id?expanded=1&include=progress`, showing the book's metadata, the user's
progress when present, a Chapters list, and links to the book's series and first author.
Download and play actions are out of scope in this capability (they arrive with
add-download-sync / add-playback-sync).

#### Scenario: Detail renders from one fetch
- **WHEN** the user opens a book page
- **THEN** the item fetch with `include=progress` supplies the metadata (title/subtitle, authors, narrators, series + sequence, publisher, publishedYear, description, duration, size) and the user's position without a second progress request

#### Scenario: Chapters list
- **WHEN** the user opens a book's Chapters list
- **THEN** one row per track shows index, title, and start time (e.g. `07 · The Pale Prison · 1:40:04`)

### Requirement: Search
The title-bar glass (or the search row under Classic) SHALL open the T9 box and send the query to
`GET /api/libraries/:id/search`. Results SHALL render the `book` array as rows with the `matchKey`
in the detail (e.g. "matched author"), then series rows. Searching while the server is
unreachable SHALL say so; reopening the box SHALL prefill the last query (`fieldtext`).

#### Scenario: Search matches by author
- **WHEN** the query matches a book's author but not its title
- **THEN** the book appears with "matched author" in the detail line

#### Scenario: Search offline
- **WHEN** the user searches while the server is unreachable
- **THEN** a message says the server is unreachable and the box keeps the typed query

### Requirement: Fresh lists with a short cache
Library, Series and Authors SHALL be fetched fresh when their section opens, with an in-memory
cache of about one minute so backing out and re-entering does not re-hit the server. Continue
SHALL refresh when the section is reopened after a position sync.

#### Scenario: Back and forth does not re-hit the server
- **WHEN** the user reopens a section within a minute of closing it
- **THEN** the rows come from the in-memory cache with no new server request

### Requirement: Defensive API parsing
Every server response SHALL be decoded into structs carrying only the fields the app uses;
unknown fields SHALL be ignored and missing optional fields SHALL leave defaults, so a server
newer or older than the docs cannot break rendering. List endpoints SHALL be read with
`minified=1` where offered.

#### Scenario: Unexpected fields do not break the list
- **WHEN** the server returns items with extra or renamed unknown fields
- **THEN** the app renders the rows from the fields it knows and drops the rest
