# Proposal: add-server-browse

Milestone 0.2 of PLAN.md. Gives the skeleton its reason to exist: talking to an Audiobookshelf
server — sign in, browse audiobook libraries, search, and read book details with covers.

## Why

After 0.1 the app can only draw a static page. The user's core loop starts here: point the app at
their server, sign in from the phone page (or type it on the device), and browse their audiobooks.
The 0.2 bar to ship is "browsing a real server over Wi-Fi works end to end".

## What Changes

- `internal/abs`: the Audiobookshelf client — login, authorize, libraries, library items (paged,
  sorted, filtered), series, authors, search, item detail, covers, and reading user progress.
  Defensive parsing throughout (`json.Unmarshal` into typed structs, unknown fields ignored,
  `minified=1` wherever the endpoint offers it), since the official API docs lag the server.
- Sign-in both ways (PLAN §7): the QR/phone page (key + PIN protected, server URL + username +
  password **or an API token**) and "Type It Here" `field` rows. `https://` verified against the
  Mozilla bundle; `http://` accepted with a plainly stated warning — a deliberate divergence from
  q2-subsonic, because LAN-only self-hosted servers are this app's point.
- `credentials` file (server, token, username, userId, libraryId, libraryName), written atomically.
- UI sections: **Continue** (items-in-progress), **Library** (paged, sort + filter rows),
  **Series** (paged; series page lists its books in sequence order), **Authors** (client-paged),
  plus the search flow and the read-only book detail page with chapter list and cover art.
- Covers fetched at `width=64&height=64&format=jpeg` (never the server's WebP default), cached
  under `/tmp/q2-audiobookshelf.art/` keyed by FNV-1a of uri + context.

Downloads, the Downloaded/Downloads sections, and the Settings section are deferred
(add-download-sync, add-settings-polish). Sections used stay within the 8-section limit.

## Capabilities

### New Capabilities

- `server-auth`: signing in to an Audiobookshelf server (both input paths), credential storage,
  TLS policy, start-up authorization, and signed-out/unreachable handling.
- `library-browse`: the browse sections (Continue, Library, Series, Authors), covers, the book
  detail page, search, and the list-fetch/caching behavior.

### Modified Capabilities

- *(none)*

## Impact

- New packages `internal/abs` (client) and `internal/library` (read-only records at this stage);
  phone page reuses the QR machinery copied in add-app-skeleton.
- Server APIs touched: `POST /login`, `GET /api/authorize`, `GET /api/libraries`,
  `GET /api/libraries/:id/items`, `…/series`, `…/authors`, `…/search`,
  `GET /api/items/:id?expanded=1&include=progress`, `GET /api/items/:id/cover`,
  `GET /api/authors/:id/image`, `GET /api/me/items-in-progress`, `GET /api/me/progress/:id`.
- No firmware changes; no card writes beyond `credentials` and the log at this stage.
