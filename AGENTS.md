# AGENTS.md

Detailed working reference for coding agents and contributors on **q2-audiobookshelf**. The
[README](README.md) is the short landing page; this file holds the behavior, architecture, file
layout, build/test and release details. Design rationale and roadmap live in [PLAN.md](PLAN.md);
release notes live in [CHANGELOG.md](CHANGELOG.md).

## Project snapshot

q2-audiobookshelf is an Audiobookshelf client for the Shanling Q2 running
[Q2 Pod](https://github.com/DiamondBond/q2-pod). It is a single Go binary (`cmd/q2-audiobookshelf`)
that drives the Q2's own Q2SPOT pages, download queue, firmware URL queue and player capability.
An optional companion service (`cmd/q2-audiomp3`, `internal/sidecar`) serves MP3 parts cut from
single-file M4B/M4A books.

- **Language:** Go 1.22, standard library only. Do not add third-party Go modules to the app or
  the sidecar.
- **Packaging:** Python 3 is used only by `contrib/shanlingq2/build.sh` and `package.py`.
- **License:** GPL-3.0-only (see [LICENSE](LICENSE)).
- **Docs map:** README (short landing page), AGENTS.md (this detailed reference), PLAN.md (design
  and roadmap), CHANGELOG.md (Keep a Changelog release notes).

## Requirements

- A Shanling Q2 running Q2 Pod with card apps (the `q2app`/`.audiobookshelf/` layout). Q2 Pod
  1.9.6 or newer lets the app resume inside a track via its `player=1` capability; older firmware
  ignores that key and starts a resumed track at its beginning.
- An Audiobookshelf server (2.x tested). `http://` on a LAN works; `https://` is verified against
  the bundled Mozilla CA roots.
- Go 1.22 or newer for building; Python 3 for packaging only.

## Build, test and package

```sh
go test -race -count=1 ./...        # unit and fake-server tests
go vet ./...
openspec validate --all --strict    # change/spec workflow, when openspec is installed
./contrib/shanlingq2/build.sh       # stages the card folder and zips target/shanlingq2/
python3 contrib/shanlingq2/test_launcher.py
```

`build.sh` cross-compiles `GOOS=linux GOARCH=mipsle GOMIPS=softfloat`, sets the MIPS `nan2008`
ABI flag in `package.py`, and writes
`target/shanlingq2/q2-audiobookshelf-vX.Y-ZZZZZZZ.zip` plus `audiobookshelf.zip` (the name a
release attaches). The optional server-side MP3 sidecar builds separately with
`go build ./cmd/q2-audiomp3` (same standard-library-only rule; it shells out to ffmpeg).

For manual checks without a server, `contrib/emulator/absfake` is a small stand-in Audiobookshelf
server with fixtures (`go run ./contrib/emulator/absfake -addr :8099`); see
`contrib/emulator/run_emulator.py`.

Optional read-only integration tests against a real server (set the server URL and a token; the
tests do not change library data):

```sh
Q2ABS_INTEG=http://your-server:28086 Q2ABS_TOKEN=<api-token> \
  go test -run Integ ./internal/abs/ -v

# sidecar integration (Q2MP3_INTEG defaults to Q2ABS_INTEG when /q2-audio/ shares the origin)
Q2ABS_INTEG=http://your-server:28086 Q2ABS_TOKEN=<api-token> Q2MP3_INTEG=http://your-server:28086 \
  go test -run Integ ./internal/sidecar/ -v
```

CI (`.github/workflows/ci.yml`) runs the race tests, `go vet`, the launcher test and `build.sh`.
A `v*` tag runs `.github/workflows/release.yml`, which repeats those checks, verifies that
`audiobookshelf.zip` contains exactly `.audiobookshelf/{q2app,icon.png,icon-40.png,run,q2-audiobookshelf}`,
writes `SHA256SUMS`, extracts the matching `## [version]` section from `CHANGELOG.md`, and
publishes the GitHub release.

## Repository layout

- `cmd/q2-audiobookshelf/` — main, Q2SPOT pages (sections, book, downloads, playing, settings),
  sign-in and phone management pages, playback wiring.
- `internal/abs/` — Audiobookshelf HTTP client (login, libraries, items, search, covers, progress,
  stream range, sidecar plan/HEAD/range routes).
- `internal/library/` — credentials, records (`books.json`, including derived MP3 parts), manifest
  cache, cover art, store cache and the library views.
- `internal/mp3parts/` — shared MP3 part planner (chapters, overlong splits, fixed fallback).
- `cmd/q2-audiomp3/`, `internal/sidecar/` — optional MP3 sidecar HTTP service (Bearer validation
  against Audiobookshelf, read-only library mounts, ffmpeg encoding, cache, Range/HEAD).
- `internal/sync/` — download engine: sync set, plan/preview, resumable runner, guard rails,
  auto-download add.
- `internal/playback/` — `.urls` queue writer, `.now` parser, book-time mapping, `progress.json`,
  PATCH policy, pending store, Continue, Revive.
- `internal/relay/` — loopback stream relay with Range pass-through and idle/backpressure guard.
- `internal/q2spot/`, `internal/q2/`, `internal/qr/`, `internal/tlsroots/` — Q2SPOT protocol, card
  state/logger, QR encoder, CA bundle.
- `contrib/` — Q2 build/packaging, launcher test, emulator fixtures.
- `assets/` — project logo, mark and social-preview artwork.
- `openspec/` — change/spec workflow.

## Install and first run

### Install

- **App Store:** once the q2-pod listing is merged, install **Audiobookshelf** from
  **Library → App Store** on the Q2 (it installs the release zip over Wi-Fi).
- **From the card:** download `audiobookshelf.zip` from
  [GitHub releases](https://github.com/mkitza/q2-audiobookshelf/releases/latest) and unzip it at
  the card's root, so it creates `.audiobookshelf/` with `q2app`, `run`, `q2-audiobookshelf`,
  `icon.png` and `icon-40.png`. The app then appears as **Audiobookshelf** under Streaming.

The app keeps its state in `.audiobookshelf/` on the card and downloads media to
`/mnt/mmc/Audiobooks/<Author>/<Book>/` — the firmware's own Audiobooks folder, so downloaded books
also play with the app stopped, across reboots and with Wi-Fi off. Removing the app removes
`.audiobookshelf/` but leaves `Audiobooks/` alone.

### First run and sign-in

With no stored sign-in the app shows two ways in:

1. **Sign In from Your Phone** — press the phone row; the Q2 shows a QR code and a six-digit PIN.
   Scan the code (or type the address and PIN). On the phone page enter the server address and
   either an **API token** (offered first; from the server's config → users page) or your
   username and password. The app performs the server login itself, writes `credentials`, and
   leaves the page.
2. **Type It Here** — server address, username and password typed on the Q2 (each field is capped
   at 64 bytes by the firmware; this is why tokens are never typed on the device).

**Security notes:**

- Use a **dedicated non-admin Audiobookshelf user** for the Q2. `credentials` lives on an exFAT
  card and cannot be made private; the user's `download` permission also gates whether the app
  offers downloads (without it books still stream).
- `http://` is accepted for LAN servers but the password crosses the Wi-Fi unencrypted. Prefer
  `https://` or an **API token**; the app warns once when signed in over plain http.
- The token is only sent to the server (as `Authorization: Bearer`), never written into queue
  files, playlists or logs (logs carry the host only).

On start the stored token is re-validated with `GET /api/authorize`; a 401 returns to the sign-in
page, and an unreachable server leaves the local sections (Downloaded, Downloads) usable.

## User-facing behavior

### Main menu and browsing

The first level is an ordinary list menu selected with the wheel: **Continue**, **Library**,
**Series**, **Authors**, **Downloaded**, **Downloads** and **Settings**.

- **Continue** — in-progress books from the server (`title / Author · 43% · at 3:12:45`), podcasts
  excluded. Pressing a book opens its page with Continue/Play at the place the newest record says.
- **Library** — the chosen book library, paged 50 at a time; series folded into one row. Sort
  (Recently Added, By Title, By Year) and Filter (All, In Progress, Finished, Not Started) rows.
  The first 500 books are reachable in v1.
- **Series** and **Authors** — the library's series in sequence order and authors sorted by name
  (paged on the device).
- **Downloaded** — what is on the card, from the app's records; works with the server unreachable.
- **Downloads** — the sync queue and its plan preview.
- **Settings** — see below.

Search is the magnifying-glass row leading the browse sections (Continue, Library, Series,
Authors), using the server's search endpoint; under Classic it stays a row. Covers are fetched as
64 px JPEGs into `/tmp/q2-audiobookshelf.art/`.

### Downloading

- Hold **Play/Pause** on any book row, or press **Download** on a book's page, to add/remove it
  from the sync set (`sync.json`). A book already on the card says so; remove it from its page.
- Opening **Downloads** shows the plan: the books, tracks and bytes to move versus the card's free
  space, then **Start**. Nothing downloads before Start. The queue runs one track at a time, in
  the order books were added; a running queue resumes by itself at the next app start.
- While a queue runs the page refreshes live with progress, rate/ETA and **Pause**, **Resume** and
  per-book **Cancel**; **Cancel all** empties the queue; **Retry failed** re-arms failed tracks.
- Downloads are resumable: each partial file is the checkpoint, written in 8 MB synced chunks, so
  a Wi-Fi drop, a stopped app or USB storage mid-track resumes from where it stopped. A file is
  renamed into `Audiobooks/` only after it is complete and size-matched.
- The codecs the Q2 can play are **mp3, aac, m4a, m4b, alac, flac, wav and ape**. A book with an
  unplayable codec skips that track (the row says how many were not playable). Free space is
  checked before each track.
- A single-file **M4B/M4A** uses the firmware's chapter support. Because the firmware indexes the
  whole file in RAM, books over **15 hours** warn before downloading and books over **24 hours**
  need a second press to add — unless the MP3 sidecar below is available, in which case the book
  downloads as MP3 parts and neither guard applies. Multi-file books are unaffected.
- A book deleted by hand from the card drops out of **Downloaded** and the sync set.

### MP3 parts (optional server sidecar)

A small companion service, `q2-audiomp3`, can run beside a stock Audiobookshelf installation and
serve MP3 parts cut from single-file M4B/M4A books. When it answers at the same origin under
`/q2-audio/`, the Q2 app uses those parts for **every** single-file `.m4b`/`.m4a` book, short or
long:

- Streaming queues and downloads become MP3 parts (64 kbps mono by default), so the firmware no
  longer indexes one huge M4B in RAM; books over 15/24 hours download normally.
- Part boundaries follow the server's chapters where usable, split overlong chapters, and fall
  back to fixed-length parts (about 10 minutes each). Chapter jumps, Continue, resume and progress
  keep working in book time.
- Downloaded parts are numbered MP3 files (`01 - <title>.mp3`, …) in the book's folder and play
  fully offline. Existing downloaded native M4B files stay as they are until removed and
  re-downloaded; without sidecar reachability playback and downloads fall back to the native M4B.
- The sidecar validates the app's existing Audiobookshelf Bearer token, never stores a separate
  server key, reads the audiobook mounts read-only, and caches encoded parts locally. The token
  stays in the `Authorization` header server-side — never in queue lines, relay URLs or logs.

Run it on a host with the same read-only audiobook mounts and an ffmpeg binary (see
`cmd/q2-audiomp3`):

```sh
q2-audiomp3 -addr :8080 -abs http://audiobookshelf:80 \
  -root /audiobooks-en -root /audiobooks-de -cache /cache
```

Put it behind the Audiobookshelf reverse proxy under `/q2-audio/` (or use a separate origin and
route as appropriate). Deployment changes on the server are intentionally separate from the app.

### Listening, streaming and progress sync

- Pressing **Play from start**, **Continue**, a chapter, or a track writes the firmware's URL
  queue (`/tmp/q2-audiobookshelf.urls` + `.play`, with `now=1`). Downloaded tracks are card paths;
  not-yet-downloaded tracks are `http://127.0.0.1:<port>/s/<itemId>/<index>` relay URLs. A mixed
  book plays downloaded and streamed tracks in one queue. The relay proxies the server's static
  route with the Bearer token attached server-side and forwards `Range` unchanged. Each line's
  cover field names `http://127.0.0.1:<port>/cover/<itemId>`, which the relay answers with the
  book's 400 px JPEG (token attached server-side) so streamed books show their cover in Now
  Playing; the cover URL carries no token either.
- Continue and chapter presses resume **inside** the starting track: the queue picks the track,
  and once Q2 Pod's `.now` report confirms that queue plays, the app sends a `seek <ms>` through
  the firmware's player capability (`player=1` in `q2app`). A single-file M4B therefore resumes
  at the exact book time, and the pre-seek 0:00 report never overwrites the saved position. Play
  from start and track rows start at the track's beginning.
- Streamed playback keeps the app alive: the status file holds standby off while a stream is read,
  and Q2 Pod's `addon_wake` restarts the app for a relay URL after it was stopped.
- A streamed native single-file M4B over **15 hours** is refused, and a shorter one is checked
  against the Q2's free memory: the app reads its MP4 sample count over HTTP Range (the check Q2
  Pod makes for files on the card) and refuses one whose index will not fit with **Too long to
  play on the Q2 — split it into parts**, instead of letting the firmware index it over the
  network and stall. The log records the sample count, memory needed and memory available. When
  the MP3 sidecar serves the book as MP3 parts, this native M4B guard does not apply.
- **Continue** compares the server's `GET /api/me/progress/:itemId` (`lastUpdate`) with the app's
  local record (`progress.json`): the newest wins, and a pending local write is newest by
  construction. The app never invents a server timestamp.
- While you listen, the app PATCHes progress on pause, track change and stop, and at most once
  per minute while playing. A position that cannot reach the server is kept pending (one per book,
  latest wins, at most 64 books) and flushed in one `PATCH /api/me/progress/batch/update` at the
  next start and hourly; a finished mark rides along. Reaching the last track's end within 30 s
  marks the book finished on the server.
- **Progress is last-writer-wins per event, with no merging.** If two devices listen to the same
  book, whichever wrote most recently is the position both devices open to; bookmarks/notes are
  not merged.
- Now Playing's **⋯** for an app queue opens the **playing** page: Download/Remove, Mark as
  Finished, Chapters and the `Bookshelf · 43%` place row.
- Offline listening needs no app at all once a book is downloaded: the firmware's own resume ring,
  speed memory per book folder, and chapters work with the app stopped or after a reboot.

### Settings

- **Account** — `<username> · <server host>`.
- **Sign Out** — press twice. Pending positions are flushed first when the server answers; if it
  cannot be reached — or if Sync Progress is Off — they are dropped with a log note saying why,
  rather than going to the next user. Any open phone page is detached at once (its keys leave
  the state file and its socket closes), so the next phone press starts a fresh page. Sign-out
  clears `credentials` and the in-memory stream/track-fact cache; downloaded books and their
  records stay on the card. The next start shows the sign-in page.
- **Library** — shown only when the server has more than one `mediaType == "book"` library. The
  choice is stored in `credentials` as `libraryId`/`libraryName`, and the browse sections refetch
  from it immediately.
- **Sync Progress** — On (default) / Off. Off sends no position PATCH, no batch flush and no
  manual Mark as Finished write; downloads are unaffected and the local record keeps advancing
  (a Mark as Finished made while Off changes only the local flag), so Continue still works.
  Turning it On flushes the kept position to the server; a manual finished mark made while Off
  is not carried back.
- **New Books Auto-Download** — Off (default) / On. At app start and hourly, the app looks at the
  book libraries' series. Any series you have already downloaded a book from is followed; books
  in it that are neither on the card nor queued are added to the sync set automatically. They wait
  for the next **Start**, or join a queue that is already running. The same guard rails apply:
  no permission, no playable track, a single-file M4B over 24 hours, or not enough free space
  skips the book (with a log note); a long M4B over 15 hours is added with a warning note. The
  free-space check reserves the bytes already queued in the same pass, and a book refused for
  space is tried again on the next check. A permanent refusal (codec or M4B length) is not
  retried every hour (toggle Off/On or restart to retry), and a book you cancel or remove from
  the card is not auto-added again for the rest of the run. A book's first listed series is the
  one followed, matched by series name.
- **Manage from Your Phone** — opens the same key + PIN protected QR page as sign-in, now showing
  the signed-in management page: the account and playing book, pending count, the library picker,
  the two toggles, the sync queue with progress, and Sign Out. The page listens only while the QR
  page is open on the Q2 (it stops about five seconds after you leave it) and is protected by a
  new key and PIN each time.
- **About** — the app version, the server's version (from the public `/status`), the card space
  used by the app's downloaded records, and the server address (host only).
- **Log** — the app's rotated log (`.audiobookshelf/log.txt`, newest first, paged 24 lines at a
  time). The log records operations and hosts, never tokens or passwords.
- **Details** — on a book page and on a downloaded book's page: the local record's state, server
  `updatedAt`, folder, and every track's card path (or `not on card`); for a book with no record,
  what the server reports instead.

## Files on the card

```text
.audiobookshelf/
  q2app, run, q2-audiobookshelf, icon.png, icon-40.png   installed app
  credentials        server, token, user, chosen library (removed on sign-out)
  config.json        idle_minutes, relay_port, sync_off, auto_download
  books.json         per-book manifest records and what landed on the card
  sync.json          the download sync set (add order)
  progress.json      per-book local position / pending write
  partial/           in-flight download partials (the checkpoint)
  log.txt            rotated app log (256 KB)
Audiobooks/<Author>/<Book>/...   downloaded tracks and cover.jpg
```

All card writes are whole-file temp + rename.

Runtime files live in `/tmp/q2-audiobookshelf.*`: `browse.sock` (Q2SPOT/1), `control.sock`, `state`,
`urls`/`play`/`now`/`player` (the firmware queue and player request) and `art/` (covers).

## Limits (v1)

Podcasts, ebook files, listening-session upload, sleep timer, collections, stream cache and
offline bookmark UI are out of scope; see PLAN.md §13. There is no background sync when the app
is not started by Q2 Pod's own lifecycle (Wi-Fi-up and an active stream restart it).

## Invariants and gotchas

- **Keep Go dependency-free.** The app and the MP3 sidecar use only the Go standard library; the
  sidecar shells out to ffmpeg.
- **Keep secrets out of URLs, queues, playlists and logs.** The Audiobookshelf token is attached
  as `Authorization: Bearer` only server-side (app requests or sidecar). Relay and cover URLs never
  carry a token. Logs record operations and hosts, never tokens or passwords. `credentials` on the
  exFAT card is not private — document the dedicated non-admin user and HTTPS/token trade-offs.
- **Sign-out must not leak state to the next user.** Flush or drop pending positions with a log
  reason, detach any open phone page and remove its keys, clear `credentials` and the in-memory
  stream/track-fact cache, and leave downloads and their records on the card.
- **Use atomic state writes.** Card state is written whole-file via temp + rename. Download
  partials are resumable checkpoints in `partial/`; only complete, size-matched files are renamed
  into `Audiobooks/`.
- **Respect the Q2's limits.** Playable codecs are mp3, aac, m4a, m4b, alac, flac, wav and ape.
  Firmware text fields are capped at 64 bytes. Single-file M4B download guards (warn >15 h, second
  press >24 h) and the streamed native-M4B guard are bypassed only when the MP3 sidecar serves
  parts. The Q2 Pod 1.9.6+ `player=1` capability is what makes in-track resume possible.
- **Progress is last-writer-wins.** Compare server `lastUpdate` with the local record; never invent
  a server timestamp; pending local writes are newest by construction.
- **Do not tie server deployment to the app.** The sidecar is deployed separately by the server
  operator under `/q2-audio/` or another routed origin.
- **Release assets are exact.** `build.sh` must keep producing `audiobookshelf.zip` with the five
  `.audiobookshelf/` entries checked by the release workflow, and `CHANGELOG.md` must keep the
  `## [version]` heading format the release notes extractor expects.
- **Update the right docs.** README stays short and user-facing; detailed behavior belongs here
  (or PLAN.md for design); user-visible changes and releases go through CHANGELOG.md. Run tests,
  `go vet`, the launcher test and `build.sh` when the change touches packaging.