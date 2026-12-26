# q2-audiobookshelf — plan

An Audiobookshelf client for the **Shanling Q2** running [Q2 Pod](https://github.com/DiamondBond/q2-pod).
Browse an Audiobookshelf server's audiobook libraries on the Q2, download whole books over
Wi-Fi, and listen to them offline with Q2 Pod's own audiobook playback: resume, speed memory,
chapters, the Audiobooks folder — all firmware features an app gets for free.

Modelled on two existing card apps, reusing their code lineage (both Go, standard library only,
MIT, from q2-filebrowser):

- **q2-subsonic** — sign-in from a phone page, picking what to sync, a download queue with
  progress and resume, free-space previews, server-side progress reporting.
- **q2-podcasts** — resumable downloads into a visible spoken-audio folder, idle auto-off,
  downloads that survive Wi-Fi drops and standby.

Everything here is grounded in two documents that were read in full while writing this plan:

- Q2 Pod: `docs/internals.md` → [Card apps](https://github.com/DiamondBond/q2-pod/blob/main/docs/internals.md#card-apps),
  [Podcasts and Audiobooks](…#podcasts-and-audiobooks), [Resume](…#resume), [Stream mode](…#stream-mode)
  (and the same contracts in `patch/addon.c`, `patch/tidal.c`, `patch/chapters.c`).
- Audiobookshelf: [api.audiobookshelf.org](https://api.audiobookshelf.org/) (read 2026-12; the docs
  themselves note they lag the server — responses below are parsed defensively, unknown fields ignored).

---

## 1. Summary

| | |
| --- | --- |
| App id | `audiobookshelf` (repo name less `q2-`; 14 bytes, fits the 1–15 `a-z0-9-` id rule) |
| Card folder | `.audiobookshelf/` (state, credentials, download records) |
| Downloaded media | `/mnt/mmc/Audiobooks/<Author>/<Book>/…` — the firmware's own Audiobooks folder |
| UI | Card-app pages over Q2SPOT/1, drawn by Q2 Pod in the user's theme |
| Language | Go ≥ 1.22, standard library only; cross-compiled in `contrib/shanlingq2/build.sh` |
| q2app keys | `name=Audiobookshelf`, `search=1`, `qr=1`, `wifi=1`, `scrobble=0`, `more=playing <title>` |
| Firmware changes needed | **None.** Every capability word the app uses is already in `/tmp/q2-addon.caps` |
| Listing | One PR to q2-pod: one line in `sources.list` + one row in `docs/apps.md`, nothing else |

### Non-goals (v1)

- **Streaming podcasts from ABS podcast libraries.** q2-podcasts already covers podcasts; ABS's
  podcast support is a stretch goal for later (§13).
- **Server-side transcoding library-wide.** Downloads are normally original files; the Q2's codec
  list decides what is offered (§12.1). An optional local sidecar derives MP3 parts for
  single-file M4B/M4A books (milestone 0.6); the stock Audiobookshelf server is untouched.
- **Ebooks.** Audiobookshelf items with only `ebookFile` and no audio tracks are shown but not
  downloadable (§14).
- **Bookmarks** (`/api/me/progress/:id/bookmark`) — no Q2 UI for them yet.

---

## 2. What the firmware already does (and what that means for the design)

Q2 Pod gives spoken audio under `/mnt/mmc/Audiobooks/` (and any `.m4b` anywhere) special
treatment, with **no app involvement**:

| Firmware behaviour | Consequence for this app |
| --- | --- |
| A dedicated **Audiobooks** row in Local Music (icon drawn by the firmware) and Home Shortcut support; the folder browser opens at `/mnt/mmc/Audiobooks` | Downloads in a *visible* `Audiobooks/` folder are browsable with no app running, no Wi-Fi, ever |
| **Resume at any length** for tracks under `Audiobooks/` (per-file place, FNV-1a ring of 512 in `/mnt/data/ringnav-resume`, written every 60 s, on pause, on track change, on stop), with a "Press again to restart" guard | Playback position survives reboots without the app running at all |
| Excluded from every music view (Songs/Albums/Artists/…), from play counts, Most Played and the scrobble log | No `library` capability needed, no `.m3u` imports needed, no scrobble pollution |
| **Playback speed 0–3 saved per parent folder** | A book folder keeps its speed across sessions for free |
| **Chapters page** for `.m4b`/`.m4a`/`.mp4` (`patch/chapters.c`), Next/Previous between chapters | Single-file M4B books get chapter navigation from the file's own chapter atoms |
| **M4B RAM guard**: FFmpeg's mov demuxer indexes every sample (~16 B each, ~2.5–2.8 MB of index per hour of 44.1 kHz audio); a file whose index would not fit `MemAvailable − 16 MB` refuses to start. ~18 h still plays (~51 MB), a 47-hour book is refused (~117 MB) | **Do not download very long single-file M4Bs silently.** Warn at > 15 h, refuse > 24 h with an explicit "Download anyway" (§12.2). Multi-file books are unaffected |
| Stream mode queue files with **waiting** entries: a `.play` playlist or `.urls` queue whose later lines name files that do not exist yet is queued in order and followed as files land | A download and a playback can run at once; "Play" works on a book that is still downloading |
| URL queues (`#Q2URLS/1`) accept **card paths or web URLs** per line; `now=1` makes the firmware report `<seq> <n> <state> <sec> <length>` to `/tmp/q2-<id>.now` on every change | This is the app's playback *and* progress-reporting channel (§8) |
| A queue URL on `http://127.0.0.1:port` is **served by the app itself** (q2-jellyfin's relay pattern); the player starts the app for its songs (`addon_wake`) | Streamed books never put the ABS token in a file the player reads (§8.4) |
| `progress` rows draw real progress bars; `refresh` replies update lists in place every 2 s | Download progress, no flicker |
| `field` rows cap text at **64 bytes** ("Too long" toast) | ABS JWT tokens (150–400 bytes) must never be typed into the Q2 — they come from the login response or the phone page (§7) |
| Card paths must be under `/mnt/mmc/`, no `..`, ~1020 bytes max in playlists (`AU_PATH` 1024 in `.urls`, 512-byte m3u lines) | The app renames downloaded files to short, ordered names (§9.4) |
| `wifi=1` apps are started when Wi-Fi comes up and stopped ~10 s after it drops; USB storage asks every app to end (3 s) and restarts them after | Downloads checkpoint on every stop; the partial file makes them resumable (§9.6) |
| Apps run as **uid 1000**, no root | Nothing here needs root; credentials live in the app's own folder |
| Idle apps should end themselves (Stop Streaming Services exists; q2-podcasts stops after 15 min idle) | Auto-off when nothing is downloading and no page is open (§11.4) |

---

## 3. Audiobookshelf API surface used

Base URL = the user's server, e.g. `https://abs.example.com`. Auth: `Authorization: Bearer <token>`;
for GET requests the token may instead be a `?token=` query parameter (needed for media URLs).
All requests are JSON unless noted. The app sends a `User-Agent` of `q2-audiobookshelf/<version>`.

| Endpoint | Use in this app |
| --- | --- |
| `POST /login` `{username, password}` | Sign-in. Response gives `user.token` (the JWT used for everything), `user.permissions.download`, `user.mediaProgress[]`, `serverSettings.version`. Returns 401 on bad credentials. Server rate-limits logins (default 10 / 10 min) — one retry after a 5 s wait, then stop |
| `GET /api/authorize` | Re-validate a stored token at app start (cheap; also returns user + server info) |
| `GET /api/libraries` | List libraries; filter `mediaType == "book"`. More than one book library → the user picks one in Settings (§6.8) |
| `GET /api/libraries/:id/items?limit=50&page=N&sort=…&minified=1&collapseseries=1` | The Library section, paged. Sorts used: `media.metadata.title`, `media.addedAt` (desc, "Recently Added"), `media.metadata.publishedYear` (desc). `collapseseries=1` folds series into one row with `collapsedSeries` |
| `GET /api/libraries/:id/items?filter=authors.<b64url>` / `…series.<b64url>` / `…narrators.<b64url>` / `…tags.<b64url>` | Author, series, narrator and tag listings. Filter values are **Base64 then URL encoded** (`progress.in-progress` → `filter=progress.aW4tcHJvZ3Jlc3M%3D`). When filtering by series add `sort=sequence` so books come in reading order |
| `GET /api/libraries/:id/series?limit=50&page=N` | The Series section: `{results: [{id, name, books: [<item minified>], totalDuration}], total, page, …}`. A series' page lists its `books[]` (server order = sequence) |
| `GET /api/libraries/:id/authors` | The Authors section: `{authors: [{id, name, numBooks, imagePath, …}]}`. Not paginated server-side — the app sorts by name and pages client-side through `page` rows (`window` capability) |
| `GET /api/libraries/:id/search?q=…` | Search: `{book: [{libraryItem, matchKey}], tags: [], series: [], narrators: []}`. v1 renders the `book` array only |
| `GET /api/libraries/:id` `include=filterdata` | (Only if needed later for filter menus; v1 does not use it) |
| `GET /api/me/items-in-progress?limit=25` | The Continue section — "library items that are in progress". Books only (skip `mediaType == "podcast"` results) |
| `GET /api/items/:id?expanded=1&include=progress` | Book detail: `media.metadata` (title, subtitle, authors, narrators, series+sequence, publisher, publishedYear, description), `media.duration`, `media.size`, `media.tracks[]` (**the download manifest**, see below), `media.chapters[]`, `media.audioFiles[].codec`, `userMediaProgress` |
| `GET /api/items/:id/cover?width=64&height=64&format=jpeg` | Row covers. **Always pass `format=jpeg`** — the default is WebP, which the Q2 cannot decode. ≤ 128 px either way (the firmware refuses larger) |
| `GET /api/authors/:id/image?width=64&height=64&format=jpeg` | Author portraits, same rules |
| `GET /api/me/progress/:libraryItemId` | The user's place in a book: `{duration, progress, currentTime, isFinished, lastUpdate, startedAt, …}`. 404 = never started |
| `PATCH /api/me/progress/:libraryItemId` `{duration, progress, currentTime, isFinished}` | **Position sync back to the server** (§8.5) and Mark Finished/Unfinished |
| `PATCH /api/me/progress/batch/update` `[{libraryItemId, currentTime, …}, …]` | Flush several books' positions in one request after a listening stretch |
| `POST /api/session/local-all` `{sessions: [<Playback Session>…]}` | *(stretch)* offline listening-time sessions for the server's stats; UUIDv4 ids minted by the app. v1 ships progress sync only and leaves this out (§13) |
| `GET /s/item/:id/<filename>` (+ `?token=`, `Range:`) | **The download source.** `media.tracks[].contentUrl` is exactly this path. Supports HTTP Range requests (it is the same static route the web player streams from) — that is what makes resumable downloads work |
| `POST /logout` | Sign out (no socketId; the app keeps no socket session) |

### The download manifest: `media.tracks[]`

An expanded book item's `media.tracks[]` is ordered and complete — this alone drives downloads
and playback:

```json
{
  "index": 1,
  "startOffset": 0,               // seconds into the whole book where this track begins
  "duration": 6004.6675,
  "title": "… 01.mp3",
  "contentUrl": "/s/item/li_8gch9ve09orgn4fdz8/Terry Goodkind - SOT Bk01 - … 01.mp3",
  "mimeType": "audio/mpeg",
  "metadata": { "filename": "…", "ext": ".mp3", "size": 48037888, … }
}
```

- `index` + `startOffset` + `duration` + `metadata.filename/ext/size` → download plan and the
  book→track → book-time mapping for progress sync (§8.5).
- `media.chapters[]` (`{id, start, end, title}`) is kept in the record only for display ("Ch 3 of
  24 · started") — the Q2 reads chapters from the M4B file itself.
- `media.audioFiles[]`'s `codec` field gates what may be downloaded (§12.1).
- `userMediaProgress` (with `include=progress`) saves a request when opening a book page — one
  round trip instead of item + progress.

Parsing rule: every response is decoded into structs with only the fields the app needs
(`json.Unmarshal` into typed structs; unknown fields ignored). The API docs are officially
stale, so nothing may depend on fields not used here, and every list response is read with
`minified=1` where the endpoint offers it.

---

## 4. Identity, install, listing

Card contents (exactly the q2-filebrowser lineage's five files):

```
.audiobookshelf/
  q2app                 name=Audiobookshelf
                        search=Search Audiobooks
                        qr=0
                        wifi=1
                        player=1
                        scrobble=0
                        more=playing Bookshelf
  run                   launcher (starts ./q2-audiobookshelf in the background, exits at once)
  q2-audiobookshelf     the Go binary (CGO_ENABLED=0, GOARCH=mipsle, linux)
  icon.png / icon-40.png
```

- `search=Search Audiobooks`: the stock search row leads to the app's search; `qr=0` because the
  app's own phone sign-in page draws its QR on the screen rather than using stock's QR page.
- `wifi=1` so the app starts with Wi-Fi and is stopped after it drops — downloads checkpoint.
  *Not* `wifi=0`: this app is meaningless without the network.
- `player=1` so Q2 Pod's player capability accepts `seek <ms>` requests (resume inside a track
  and the streamed cover). Older firmware ignores the key.
- `scrobble=0`: streamed books' rows name no folder, but be explicit — nothing here is music.
- `more=playing Bookshelf`: with one of the app's books playing, Now Playing's **⋯** opens the
  app's `playing` page (the playing book's actions: Download, Mark Finished, Chapters) instead of
  stock's menu. Op of ≤ 15 bytes, title ≤ 15 bytes — `playing` qualifies.
- The runtime socket is `/tmp/q2-audiobookshelf.browse.sock`; covers go to
  `/tmp/q2-audiobookshelf.art/<fnv1a-32>.jpg`; the pid file `/tmp/q2-audiobookshelf` is removed on
  every exit path (TERM included) so firmware waits never run to their limits.

Release zip: `audiobookshelf.zip` with the folder's files under `.audiobookshelf/`, published per
version tag (`audiobookshelf-v0.1.0` style — a fixed tag such as `latest` must never read as an
update). q2-pod listing PR: add `owner/q2-audiobookshelf Audiobookshelf` above `[Games]` in
`sources.list` (older firmware reads the first 16/32 lines — this app lands late in the list, which
is fine and matches the other servers' apps) and one row in `docs/apps.md`:

> **Audiobookshelf** — Browse your Audiobookshelf server's audiobooks and download them to the
> card's Audiobooks folder to listen offline. Syncs your position back to the server.

Nothing else in that PR: no other line of `sources.list`, no firmware code, no docs beyond the row.

---

## 5. App architecture

```
cmd/q2-audiobookshelf/     main: flags, single-instance check, top-level loop
internal/q2spot/           Q2SPOT/1 socket server + row/reply types      (copy from q2-podcasts)
internal/q2/               card plumbing: pid file, .state/QR page, TERM, idle exit (copy from q2-podcasts)
internal/qr/               QR encoder                                    (copy from q2-podcasts)
internal/tlsroots/         Mozilla CA bundle for https://                (copy from q2-podcasts)
internal/abs/              Audiobookshelf client: login, libraries, items, search, progress, cover
internal/library/          the card's own model: records, downloads, partials, free space
internal/sync/             download engine: queue, workers, resume, deletion
internal/playback/         queue writer (.urls), .now reader, progress mapping
internal/relay/            127.0.0.1 HTTP relay for streamed books
contrib/shanlingq2/        build.sh, package.py, test_launcher.py        (copy from q2-podcasts)
```

- One process, goroutines behind channels; the Q2SPOT handler never blocks on the network
  (requests are answered from cache or dispatched to a worker, like q2-subsonic's "a list you
  opened is kept for a minute").
- All card writes are **write-to-temp + rename** (`config.json`, `books.json`, `.urls`, media
  files); exFAT has no journal — a cut write must never leave a half file with a real name.
- Every operation logs to `.audiobookshelf/log.txt` (op, URL host only — never the token, never
  passwords), rotated at 256 KB, as q2-subsonic does.

---

## 6. The UI (main menu and rows)

The first level is an ordinary wheel-selected list menu naming the sections; pressing one opens
its page. Every browse section's first row is a `search` row (title-bar magnifying glass; under
Classic, which has no title bar, it stays a row). Up to 8 sections:

| # | Section | Source | Rows |
| --- | --- | --- | --- |
| 1 | **Continue** | `GET /api/me/items-in-progress?limit=25` | One row per in-progress book: title / `Author · 43% · at 3:12:45`. Press → Continue flow (§8.3). Hold Play/Pause → Download/Remove. Covers on |
| 2 | **Library** | `GET /api/libraries/:id/items` paged, `pages` message | Rows per book (title / author · duration · size), **Sort row** (Recently Added / By Title / By Year), **Filter row** (All / In Progress / Finished / Not Started — `filter=progress.…`) |
| 3 | **Series** | `GET /api/libraries/:id/series` paged | Row per series (name / N books · total duration); press → the series' `books[]` in sequence order, each a book row |
| 4 | **Authors** | `GET /api/libraries/:id/authors`, client-paged via `page` rows | Row per author (name / N books); press → `filter=authors.<id>` listing |
| 5 | **Downloaded** | local `books.json` | What is on the card, with per-book state; press → Downloaded book page (§6.6); this section works with the server unreachable |
| 6 | **Downloads** | local queue state, `refresh` reply while active | A `progress` row per active/waiting book (`34% · 412 of 1200 MB · 8 min left`), press = pause/resume, hold = cancel; **Retry failed** and the failed list when anything failed |
| 7 | **Settings** | — | §6.8 |

Section replies are `refresh`-marked only where they change live (Downloads; Continue after a
sync). Library/Series/Authors are fetched fresh on open (a minute's in-memory cache as
q2-subsonic keeps, so back-and-forth does not re-hit the server).

### 6.1 Book rows and covers

- Cover files are fetched at `width=64&height=64&format=jpeg`, written whole to
  `/tmp/q2-audiobookshelf.art/<hex(fnv1a32(uri + "\t" + context))>.jpg`, then the reply is sent.
  A book whose cover fetch fails just leaves the row plain.
- Series rows use the first book's cover; author rows the author image; both also ≤ 64 px.
- Details are short: `Author · 9h 23m` (books), `12 books · 4d 3h` (series). The firmware truncates
  with a marquee; nothing to do.

### 6.2 Book detail page (`book <itemId>`)

```
Continue  ·  at 3:12:45, chapter 7        (action → §8.3; "Play" and "from the start" when new)
Download  ·  1.2 GB · 46 tracks           (action; becomes Remove when downloaded; hold Play/Pause toggles too)
Mark as Finished / Mark as Unfinished      (action → PATCH isFinished)
Chapters                                   (list → one row per track: "07 · The Pale Prison · 1:40:04";
                                            press = "play from here" → §8.3 with start=<i>)
Downloaded · 34%                          (progress row, only while downloading)
Series: Sword of Truth #1                  (list → the series)
By Terry Goodkind                          (list → the author)
```

### 6.3 Downloaded book page

`Continue`, `Play from start`, `Remove` (press twice, like q2-podcasts' delete), `Mark …`,
`Chapters`, `Re-download` (after a failed or partial sync), and a plain row showing where it
lives: `Audiobooks/Terry Goodkind/Wizards First Rule`.

### 6.4 Search

The title-bar glass (or the row, under Classic) opens the T9 box; the query goes to
`/api/libraries/:id/search`. Results: the `book` array as rows with `matchKey` in the detail
("matched author"), then `series` rows. A search while offline says so; the box is prefilled on
reopen (`fieldtext`).

### 6.5 The QR / phone page (sign-in, §7) and Settings' "Manage from Your Phone"

Same machinery as q2-subsonic: `/tmp/q2-audiobookshelf.state` gets `hold=1`, `addr`, `pin`,
`qr`, `qrsize`, `note`; the phone page (served only while the QR page is open, key + PIN
protected) takes server URL, username, password **or an API token** from the server's config →
users page. The phone page also offers: sign out, pick which book library to use, and see the
sync queue on a screen bigger than 2 inches.

### 6.6 Now Playing's ⋯ (`playing` page)

The playing book's rows: `Download` / `Remove`, `Mark as Finished`, `Chapters`,
`Sleep Timer` (stretch, §13), and where it is: `Bookshelf · 43%`.

### 6.7 What plays while offline needs no app

Every row that plays a downloaded book does so through a queue whose lines are card paths, so
playback survives the app stopping itself, Standby, and reboots (Memory Playback brings the
queue back; the firmware resumes the file by itself).

### 6.8 Settings rows

- **Account**: `<username> · <server host>`; **Sign Out** (press twice; clears credentials and
  the stream cache bookkeeping, leaves downloads).
- **Library**: which ABS book library to browse, when there is more than one.
- **Sync Progress**: On (default) / Off — whether listening updates the server (§8.5).
- **New Books Auto-Download**: Off (default) / On — download new books in series you have
  downloaded before, checked when the app starts and hourly.
- **Manage from Your Phone**: the QR page.
- **About**: version, server version, card space used by the app's downloads.

---

## 7. Sign-in and credentials

1. First run (no credentials): the only page is **Sign In from Your Phone** (`remote` row → QR
   page) plus **Type It Here** (`field` rows: Server address, Username, Password) for a user
   without a phone at hand. The field path is limited by the 64-byte rule — fine for URLs and
   passwords, and it is why tokens are never typed.
2. Both paths end the same way: the app calls `POST /login` itself (phone page POSTs the form to
   the app, which relays to the server, so the server URL, TLS rules and error text are the
   app's to own). On success it stores the response's token and writes `credentials`.
3. `https://` is verified against the Mozilla bundle (q2-podcasts' `tlsroots`).
   `http://` is accepted — ABS is most often hosted on a plain LAN — but the phone page and the
   signed-in banner say once, plainly: *the password crosses your Wi-Fi unencrypted; prefer
   https:// or an API token*. This is a deliberate divergence from q2-subsonic (which refuses
   http): a LAN-only, self-hosted audiobook server is this app's whole point, and refusing http
   would lock out most of them. The token alternative is offered first in the phone page.
4. `credentials` is JSON in `.audiobookshelf/`: `{"server": "https://…", "token": "…",
   "username": "…", "userId": "usr_…", "libraryId": "lib_…", "libraryName": "Main"}`.
   exFAT cannot keep it private (no permissions); the README and the sign-out row both tell the
   user to make a **dedicated non-admin ABS user** — its `permissions.download` even gates what
   the app offers (a user without it gets streaming-only, and the sync rows say why).
5. On start: `GET /api/authorize`. 401 → the sign-in page with "Signed out: log in again"
   (q2-subsonic's wording pattern). Network error → the app still serves Downloaded/Downloads
   and says the server is unreachable everywhere else.

---

## 8. Playback and position sync

This is the heart of the app, and every piece below is a mechanism Q2 Pod already has
(`docs/internals.md` → Stream mode, Stream mode: URL queues, Stream mode: what a URL queue plays).

### 8.1 The queue file

When the user presses Play/Continue/a chapter, the app writes `/tmp/q2-audiobookshelf.urls`
**whole** (temp + rename):

```
#Q2URLS/1	start=<i>	now=1
/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule/01 - Prologue.mp3	Terry Goodkind - Wizards First Rule	Prologue	Wizards First Rule	http://127.0.0.1:<port>/cover/<itemId>	6004
/mnt/mmc/Audiobooks/Terry Goodkind/Wizards First Rule/02 - Chapter 1.mp3	…	Chapter 1	Wizards First Rule	http://127.0.0.1:<port>/cover/<itemId>	5996
…
```

- One line per **track** (file), in book order, `start=<i>` selecting where the queue begins
  (0 for Play from start, the resume track for Continue, the pressed chapter for play-from-here).
- Card paths for downloaded tracks; `http://127.0.0.1:<port>/s/<itemId>/<index>` for not-yet-
  downloaded ones (§8.4) — a book can be played while it downloads, streamed tracks relayed,
  downloaded ones played from the card.
- The fifth field is the app's loopback cover URL `http://127.0.0.1:<port>/cover/<itemId>`,
  which the relay answers with the 400 px JPEG fetched from the server with the Bearer header
  attached server-side; the token never appears in the queue or the URL.
- `now=1` so the firmware reports what plays to `/tmp/q2-audiobookshelf.now`:
  `<seq>\t<n>\t<playing|paused|stopped>\t<sec>\t<length>`, written only on change (5 s position
  granularity while playing).
- The queue belongs to the latest `seq` (first token up to the first space, ≤ 23 bytes; the app
  writes `<unix-ms>-<n>`); a queue from another app or a stock reload simply ends the session.
- Every line is kept well under the 1024-byte path rule because of the short local names (§9.4).

The firmware then runs the whole queue with the stock Tidal player type (0xf1) and Q2 Pod's
`app_track` handling; Next/Previous/auto-advance/View Queue/scrub are stock's. Card-path lines
play as local files: no `get_onlineid3info`, no cover fetch by URL — Now Playing shows the
file's own art, and the **resume ring, speed memory and Audiobooks behaviour apply in full**.

### 8.2 What the app does with `.now`

`playback` reads `.now` after every change and maps `<n>` → the queue's track → the book:

- builds the current position as **book time**: `tracks[n].startOffset + sec`;
- records it in `progress.json` (`{itemId, trackIndex, bookTime, length, updatedAt}`) — this is
  the app's own "where was I", used by Continue and by server sync;
- on `paused`/`stopped`/track change → PATCH progress (§8.5);
- a book that reached its last track's end within 30 s of the end → PATCH `{isFinished: true}`.

### 8.3 Continue

`GET /api/me/progress/:itemId` (when signed in and reachable) and the local record, latest
`lastUpdate`/`updatedAt` wins → find `i` = the track containing that book time
(`startOffset ≤ t < startOffset + duration`) → write the `.urls` queue with `start=<i>`.

The firmware's own resume handles a downloaded first file under `Audiobooks/`; for the exact
book time inside the starting track — and wherever the first track is a relay URL, including a
single-file M4B — the app writes the queue with that track's `start=<i>` and, once `.now`
reports the queue playing, sends `seek <ms>` for the within-track offset through Q2 Pod's player
capability (`/tmp/q2-audiobookshelf.player`, `player=1` in q2app). The pre-seek 0:00 report is
not recorded over the resume position; a seek that has not landed is retried with a fresh
request sequence and the block on position writes ends after the seek window. A queued-but-not-
downloaded first track is a relay URL instead (§8.4), or the row says `n tracks not downloaded`
and offers "Download first".

### 8.4 Streaming (not-yet-downloaded tracks)

The relay listens on `127.0.0.1:<port>` while the app runs (port in `config.json`, picked free
at first run). `GET /s/<itemId>/<index>` proxies the book's track from the server with the
Bearer header (token never in the queue, never in a URL the player logs), passing Range
requests through; `GET /cover/<itemId>` answers the book's 400 px JPEG cover the same way, for
the firmware's cover thread. This is q2-jellyfin's pattern; Q2 Pod starts the app for such songs
by itself (`addon_wake`), so a stream kept playing from a stopped app wakes it.

A streamed track is played via the same `.urls` queue as a downloaded one — the user does not
choose a mode. **Stream Cache** (keeping streamed tracks like q2-subsonic's) is *not* in v1:
downloaded books are this app's answer to offline listening, and a cache that decides its own
eviction under a book's feet hurts more than it helps here.

### 8.5 Progress sync back to the server

- Written on: pause, track change, stop, and at most every 60 s while playing
  (`PATCH /api/me/progress/:itemId {duration: <book duration>, progress: <fraction>,
  currentTime: <bookTime>}`).
- Failures are kept in `progress.json` (one pending entry per book, latest wins) and retried in
  one `PATCH /api/me/progress/batch/update` at the next start-up or hourly — the same
  "a play that can't be sent waits" rule q2-subsonic uses, capped at 64 pending books.
- Reading wins on open (§8.3); writing wins while listening here. `lastUpdate` (ms) is stored
  and only compared, never invented.
- **Sync Progress: Off** stops all of it; downloads still work.

---

## 9. Sync (downloads)

### 9.1 Selection

Hold Play/Pause on any book row, or the Download row on the book page, toggles the book into
the sync set (`.audiobookshelf/sync.json`: itemId + requestedAt). The toast answers as
q2-subsonic's: `Added to Sync · 46 tracks`, `Removed from Sync`, `Already downloaded · Remove first`.

### 9.2 The plan

Opening **Downloads** (or the sync set changing while the page is open) makes the engine:

1. For each selected book, `GET /api/items/:id?expanded=1` → the manifest (§3), cached in
   `books.json` with `fetchedAt` (a day's freshness, refreshed when the server's `updatedAt`
   differs — Subsonic's cache rule, simplified: books are re-checked when their `updatedAt`
   changes, which the items list already carries in `minified` form).
2. Compute the work: tracks whose target file is missing or short (size mismatch), minus tracks
   present and complete → per-book and total bytes; `statvfs` on `/mnt/mmc` for free space.
3. Show the preview: `3 books · +46 tracks · 2.4 GB · 11 GB free`, then **Start** — nothing
   downloads before the press. Card too small → no Start, with the numbers.
4. The engine runs **one track at a time** (the Q2's Wi-Fi and CPU are small; parallel
   connections starve playback), books in the order they were added.

### 9.3 Downloading a track

`GET <server>/s/item/:itemId/<filename>?token=…` with `Range: bytes=<have>-` when resuming.
Written to `.audiobookshelf/partial/<itemId>-<index>.part`; when the response is complete
(status 200 or 206 to the end, length matches `metadata.size`), renamed into place under
`Audiobooks/` (§9.4) and the record updated. Every 8 MB the partial's size is the checkpoint —
a stop (TERM, USB storage, Wi-Fi gone 10 s, standby) leaves a valid `.part` and the position;
the next run resumes from it. A track that fails twice is marked failed; the book stays in the
queue and the **Retry failed** row re-arms it. Server 404 on a track (file gone from the
server) → the track is marked `missing` and skipped, the book still finishes with the rest.

### 9.4 Naming and layout

```
/mnt/mmc/Audiobooks/<Author>/<Book Title>/
    01 - Prologue.mp3
    02 - The Pale Prison.mp3
    cover.jpg
```

- Author = first `media.metadata.authors[].name`; book title as-is; a series is *not* a folder
  level (the firmware's folder browser reads name order, and `01 -`-padding keeps tracks in
  order; series order lives in the app's UI, not the card's).
- Track names: `<NN> - <clean title><ext>` where NN is the track index zero-padded to the
  width of the track count (01…46, 001…120) and *clean title* is the track's own title
  (filename less extension, `tagTitle`, else "Chapter N"), sanitized: `/:\?*"<>|` → `·`,
  control bytes dropped, trimmed, **cut to 60 bytes on a whole-character boundary** (the
  firmware's own `utf8_mend` rule, so no half a CJK glyph). The full path is checked against
  the 1020-byte rule; anything longer trims the title further.
- M4B books with one file: `<Book Title>.m4b` in the same folder.
- `cover.jpg`: the 400 px cover (`width=400&format=jpeg`), beside the tracks, for Cover Flow
  and Now Playing art from the card itself.
- The app writes **only** inside `Audiobooks/` (paths it computed from its own records) and
  `.audiobookshelf/`. It never touches anything else on the card.

### 9.5 Removal

`Remove` (book page or hold on a Downloaded row) deletes the book's folder (only files the
app's record lists, then the folder if empty) and the record. Books the record has lost track
of (deleted by hand over USB) are noticed by a cheap `access` check when Downloaded opens, and
drop out of the list.

### 9.6 While it runs

- `refresh` on the Downloads section every 2 s: per-book progress rows (`34% · 412 of 1200 MB ·
  8 min left`), Pause / Resume / Cancel per book, and a whole-queue Cancel.
- The screen may sleep; the app keeps running (it is a `wifi=1` app; only Standby ends it —
  and downloads finishing keeps the Q2 awake the way q2-podcasts' downloads do).
- After the last track: books get `Downloaded`; `books.json` is rewritten whole.

---

## 10. State on the card (`.audiobookshelf/`)

| File | Contents |
| --- | --- |
| `credentials` | server, token, username, userId, libraryId, libraryName (§7) |
| `config.json` | settings (§6.8), relay port, phone-page key + PIN |
| `books.json` | per book: id, title, author, series (+sequence), duration, size, narrators, publishedYear, tracks[] (`index, startOffset, duration, filename, ext, size, codec`), local paths once downloaded, `fetchedAt`, `serverUpdatedAt` |
| `sync.json` | the sync set |
| `progress.json` | per book: last position (trackIndex, bookTime), `lastUpdate`, pending server updates |
| `partial/` | in-flight downloads |
| `log.txt` | the log |

All JSON, all written whole (temp + rename), all read defensively (missing file = default).

---

## 11. Lifecycle

1. **Start**: pid file; read state; `GET /api/authorize` in the background; serve the socket.
2. **Wi-Fi follower** (`wifi=1`): started when the link comes up, stopped 10 s after it drops.
   A stop during a download is a checkpoint, not a loss (§9.3).
3. **Idle exit**: 15 minutes with no open page, no active download and no relay stream (the
   relay's own activity count) → remove the pid file and exit, as q2-podcasts does. Downloads
   hold the app open until they finish or fail out.
4. **USB storage**: firmware asks every app to end (3 s) — same checkpoint rule; on return the
   follower restarts the app and the queue resumes from its `.part`s.
5. **TERM** (Stop row, update, remove): stop the relay, checkpoint, remove the pid file, exit.
   The download queue survives in `sync.json`/`books.json`.

---

## 12. Constraints, and how the design respects them

### 12.1 Codecs

Download only what the Q2's player handles, by `audioFiles[].codec` / mimeType:

| Allowed | Refused |
| --- | --- |
| `mp3`, `aac`/`m4a`/`m4b` (AAC and ALAC), `flac`, `wav`, `ape` | `ogg`/`opus`/`vorbis`, `wma`, `webm`, video files, anything unknown |

A book with any refused track keeps its allowed tracks and marks the rest `unsupported` in the
book page (`2 tracks not playable on this Q2`). Audiobook files in the wild are overwhelmingly
mp3/m4b/m4a/flac, so this bites rarely; it is stated in the README.

### 12.2 Single-file M4B length

`mp4_fits` refuses an MP4-family file whose sample index would not fit RAM (~2.5–2.8 MB per
hour of 44.1 kHz audio, 16 MB spare). Rule in the app: single-file `.m4b`/`.m4a` longer than
**15 h** shows a warning row in the book page (`Long single-file M4B — may not play; the
server can split it`); longer than **24 h** requires a second press ("Download anyway").
Multi-file books are never warned. (Measured numbers live in q2-pod's internals; both
thresholds are conservative under them.)

When the optional local MP3 sidecar answers under `/q2-audio/`, every single-file `.m4b`/`.m4a`
book instead uses derived MP3 parts: the shared planner uses chapters, splits overlong chapters
and falls back to fixed parts; the app queues/downloads those parts with book-time offsets and
bypasses the native M4B length and stream-memory guards. The sidecar validates the caller's
Audiobookshelf Bearer token, reads the same read-only mounts, and caches ffmpeg output with
Range/HEAD serving. Existing native downloaded M4Bs remain until removed and re-downloaded;
without sidecar reachability the app falls back to native behavior.

### 12.3 Lengths and limits

| Limit | Value | Handling |
| --- | --- | --- |
| `field` text | 64 bytes | tokens never typed; passwords/URLs fit |
| `.urls` line path | 1024 bytes (`}` ×5) | short local names; relay URLs are short |
| m3u line | 512 bytes | n/a (no `.play` m3u in v1) |
| Search box | 256 bytes (app-side) | the query is passed through |
| `pages` replies | 10 pages then More… | limit=50; > 500 books end in **More…** like q2-subsonic's older mode |
| Covers | ≤ 128 px | 64 px requested |
| Card app slots | 64 apps | irrelevant |
| Menu sections | 8 | exactly 7 used |
| Login rate limit | server-side | one 5 s retry, then stop |
| WebP covers | server default | always `format=jpeg` |

### 12.4 Text

Titles/details are UTF-8; the firmware truncates on whole characters and the app pre-sanitizes
file names the same way (§9.4). CJK titles render with the pack's CJK fallback font when the
user has one; nothing to do.

---

## 13. Later (not v1)

- **ABS podcast libraries**: episodes from `GET /api/libraries/:id/recent-episodes` and the
  podcast item endpoints, downloaded into `Podcasts/` — reusing this app's engine; only worth
  it if it earns its keep beside q2-podcasts.
- **Listening sessions** (`POST /api/session/local-all`) for the server's stats pages.
- **Sleep Timer** in the playing page, the way q2-podcasts' timer works (its README says Q2 Pod
  keeps the timer running after the app stops — its `internal/q2` is the reference).
- **Collections** (`GET /api/collections`) as an extra section.
- **Stream Cache** if streaming without downloading turns out to be wanted after all.
- **Ebook files**: open `.epub`/`.txt` beside the audio? The Books app already reads the card's
  `Books/` folder; out of scope, noted so nobody rediscovers this.

---

## 14. Edge cases

| Case | Behaviour |
| --- | --- |
| Server unreachable mid-download | Track fails twice → `failed`; the queue holds; **Retry failed** re-arms; Wi-Fi's return restarts the engine by itself |
| Book deleted on the server | Item fetch 404 → the sync entry is dropped with a note in the log and the Downloads page (`1 book gone from the server`) |
| Book's files change on the server (`updatedAt` moves) | Re-checked on next open; changed tracks re-download (size mismatch), removed tracks are left alone (never delete what the server no longer lists) |
| Two books, same author+title | Folder name gets ` (2)` like q2-subsonic's playlist rule; the record remembers which folder is whose |
| Book with 0 audio tracks (ebook only) | Book page says `No audio tracks`; nothing downloadable |
| `permissions.download == false` | Download rows say `Your account can't download`; streaming still works |
| Token expired mid-session | 401 anywhere → the pending action says `Signed out — open Settings`; state is never lost |
| Progress: two devices listening | Server `lastUpdate` newer wins on open (§8.3); our writes carry ours; last-writer-wins per event, no merging — documented in the README |
| Clock not set (fresh boot before time sync) | `lastUpdate` comparisons degrade to local-wins; timestamps come from the server's responses, not the Q2's clock, wherever possible |
| Card full mid-track | `statvfs` before each track; a track that cannot fit is skipped and the book continues with the rest; the Downloads page says so |
| Very long author/book/track names | §9.4's sanitizer; the firmware's own truncation covers display |
| The app's folder removed over USB while running | Every write checks its parent dir; a vanished folder ends the app cleanly |

---

## 15. Testing

- **Unit (Go)**: manifest → download plan; name sanitizer (percent signs, `%d`-style strings,
  CJK cut on whole characters, 60-byte rule); book-time ↔ track mapping at track boundaries
  (0, exact offsets, past-end); `.now` line parsing (CRLF, short lines, garbage seq); progress
  conflict (`lastUpdate`) rules; free-space arithmetic.
- **Fake server** (`httptest`): login (ok/401/rate-limited), items paging, search shapes, cover
  jpeg/webp, Range-resumed downloads (cut at 8 MB, resume, size mismatch → refetch), 404 track
  → `missing`, batch progress.
- **Launcher**: `test_launcher.py` from q2-podcasts' contrib, as-is.
- **On a Q2** (`--dev` build of q2-pod + this app's zip): the checklist below, each with a
  stock V1.39 build and the newest main. A `--dev` q2-pod gives screenshots over Wi-Fi
  (`docs/remote.md`); [Q2 Emulator](https://github.com/bryanmario/q2-emulator) boots the
  firmware for anything that needs no sound.

Checklist: sign in (phone page, token path, http + https); sections + covers; download a
multi-file book (pause/resume, Wi-Fi drop mid-track, USB storage mid-track, card nearly full);
play offline with the app stopped; reboot mid-book → resume; Continue lands on the right
chapter; position shows on the server's web app; mark finished; speed change sticks per book;
a > 15 h single-file M4B warns and plays or refuses as the firmware decides; a 47 h one is
refused by the firmware and the app's message explains; remove a book; uninstall leaves
`Audiobooks/` and takes `.audiobookshelf/` with it.

---

## 16. Milestones

| Step | Contents | Bar to ship |
| --- | --- | --- |
| **0.1 — skeleton** | q2-podcasts' plumbing copied (q2spot, q2, qr, tlsroots, contrib), app id + q2app + icons, one static page, releases a zip | Installs from the App Store; its row opens and closes cleanly |
| **0.2 — browse** | abs client; sign-in both ways; Continue/Library/Series/Authors/Search with covers; book detail read-only | Browsing a real server over Wi-Fi works end to end |
| **0.3 — download** | sync engine: selection, preview, progress rows, resume, naming, removal; Downloaded section | A book survives Wi-Fi drops and USB storage and is fully offline afterwards |
| **0.4 — playback + sync** | `.urls` queues (card paths + relay), `.now` mapping, Continue, progress PATCH/batch, mark finished | Listen offline across reboots; the server's web app shows the same position |
| **0.5 — polish** | Settings rows, auto-download new books in followed series, log/Details pages, README, CHANGELOG, q2-pod listing PR | The listing PR is one line + one row |
| **0.6 — MP3 parts** | optional `q2-audiomp3` sidecar; shared MP3 part planner; single-file M4B/M4A playback and downloads prefer MP3 parts, preserve Continue/chapters/progress, bypass native M4B guards, offline after download | A long single-file M4B streams and downloads as numbered MP3 parts, and a downloaded book plays offline |

The listing PR goes up at 0.5, with "not yet tried on a Q2" honesty in its description if no
device was available (per q2-pod's contribution rules), and the repo carries the build/test
docs from the first commit so others can pick it up.
