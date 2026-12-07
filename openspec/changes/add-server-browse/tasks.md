# Tasks

## 1. abs client

- [x] 1.1 Create `internal/abs` with the HTTP plumbing (base URL, Bearer token, `?token=` for media URLs, User-Agent, Mozilla roots for https, plain http accepted) and verify a unit test asserts the Authorization header and User-Agent on every API request
- [x] 1.2 Implement login + authorize with the rate-limit rule (one retry after 5 s) against an httptest fake server covering ok / 401 / rate-limited, and verify the tests pass
- [x] 1.3 Implement libraries, library items (paging, sorts, progress filter with Base64-then-URL encoding, collapseseries), series, authors, search, item detail with `include=progress`, items-in-progress — with httptest fixtures that include unknown fields, and verify decoding ignores them (`minified=1` asserted on the wire)
- [x] 1.4 Implement cover fetching (64 px, `format=jpeg`) writing whole files to the art cache keyed by FNV-1a of uri + tab + context, and verify an httptest asserts `format=jpeg` and a failure leaves the row plain (caller returns no art path)

## 2. Sign-in

- [x] 2.1 Wire the first-run sign-in page: remote row → QR page via the copied `.state` machinery (hold=1, addr, pin), and verify the QR renders and the phone page is served only while the page is open
- [x] 2.2 Build the phone page (server URL, username, password **or** API token first, plain-http warning, POSTs to the app) and verify an httptest round-trips a form post into a successful `POST /login`
- [x] 2.3 Build the Type It Here path (three `field` rows within the 64-byte rule) and verify a scripted flow signs in without the phone page
- [x] 2.4 Write `credentials` atomically with server/token/username/userId/libraryId/libraryName and verify a restart picks it up and skips sign-in
- [x] 2.5 Implement start-up `GET /api/authorize`: 401 → sign-in page with "Signed out: log in again"; network error → local sections stay usable — verify both against the fake server

## 3. Browse sections

- [x] 3.1 Implement the sections reply with Continue / Library / Series / Authors, each starting with a search row, and verify the reply shape against the firmware's documented sections format
- [x] 3.2 Implement the Library section: paged items with `pages` message, More… after 10 pages, sort row (Recently Added / By Title / By Year), filter row (All / In Progress / Finished / Not Started) — verify each sort/filter produces the expected query against the fake server
- [x] 3.3 Implement Series (paged; series page lists books in server order) and Authors (name-sorted, client-paged via `page` rows, author press → author filter listing) and verify paging behavior with fixture data
- [x] 3.4 Implement Continue from items-in-progress with podcast results filtered out and the `Author · 43% · at 3:12:45` detail line — verify with a fixture including a podcast item
- [x] 3.5 Add the one-minute in-memory cache in the worker layer and verify a test observes no second fetch within the window and a fresh fetch after it
- [x] 3.6 Implement covers on rows (book, series-first-book, author image) and verify a fake-server run shows art paths in row replies and plain rows on failure

## 4. Book detail and search

- [x] 4.1 Implement the read-only book page (metadata rows, duration/size, user progress, Chapters list rows, series and author links) and verify pressing a Library row lands on it with data from one item fetch
- [x] 4.2 Implement search (T9 box → `/api/libraries/:id/search`, book rows with matchKey detail, series rows after, offline message, `fieldtext` prefill) and verify each with fixture responses

## 5. On-device check

- [x] 5.1 On a Q2 (or emulator): sign in via phone page and via fields, browse all four sections with covers, open a book page and its chapters, search, and verify nothing hangs with the server stopped mid-browse
  - Emulator, against `contrib/emulator/absfake` on the host's LAN address (slirp's
    `--disable-host-loopback` keeps the guest from reaching 127.0.0.1, so the fake listens on
    `:8099` and the credentials name `http://192.168.178.84:8099`). Verified on device: browse
    all four sections with covers (Continue's progress line, Library's sort icon + Filter row,
    Series' books in server order, Authors name-sorted with portraits), a book page and its
    chapters, search with matchKey details, server stopped mid-browse → the error page with
    Retry, and Retry recovering on the first press once the server is back. Sign-in via the
    fields typed on the T9 box (address, user, password shown as `***`) round-trips a real
    `POST /login` and lands on the sections. The QR page renders (code, address, spaced PIN) and
    opens only on the second press of the phone row (`qr=0`); the phone page's HTTP round-trip is
    httptest-verified only — the host cannot reach the guest's listener (slirp, no hostfwd).

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result.
