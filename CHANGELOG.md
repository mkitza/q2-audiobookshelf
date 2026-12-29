# Changelog

All notable changes to q2-audiobookshelf, the Audiobookshelf client for the Shanling Q2, are
documented in this file.

The format is based on [Keep a Changelog 1.1.0](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning 2.0.0](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.6.0] - 2026-12-29

### Added

- **MP3 sidecar** (`cmd/q2-audiomp3`, `internal/sidecar`): a local service that runs beside a
  stock Audiobookshelf, validates the caller's existing Bearer token, reads the same read-only
  audiobook mounts, encodes single-file M4B/M4A books into cached MP3 parts with ffmpeg (64 kbps
  mono CBR default), and serves `/q2-audio/` health, plan, HEAD and Range endpoints. Encodes are
  singleflight per part, bounded in concurrency, written atomically, and cache-pruned by size.
- **Shared MP3 part planner** (`internal/mp3parts`): uses valid chapters, splits overlong
  chapters, covers gaps/overlaps continuously, and falls back to fixed-length parts.
- **MP3 playback on the Q2**: all single-file M4B/M4A books prefer the sidecar's MP3 parts when
  reachable, in a virtual multi-part queue whose lines remain loopback relay URLs; the token is
  attached server-side only. Chapter jumps, Continue/resume seeks, progress and Revive work in
  book time. Existing downloaded native M4Bs stay native; an unreachable sidecar falls back to
  native playback.
- **MP3 downloads**: sidecar parts are planned and downloaded with Range resume/retry/remove and
  re-download into numbered MP3 files, exact sizes resolved by HEAD, and play locally offline
  without Audiobookshelf or the sidecar. Long single-file books bypass the native 15 h/24 h M4B
  guards when MP3 parts are available.
- Hermetic sidecar/app tests (fake and real ffmpeg, full-stack app test through the real sidecar
  handler) and env-gated read-only integration tests (`Q2ABS_INTEG`/`Q2MP3_INTEG`).

## [0.5.0] - 2026-12-23

### Added

- **Settings** section (the seventh of at most eight sections):
  - **Account** row (`<username> · <server host>`) and press-twice **Sign Out** (flushes pending
    progress writes when the server answers, drops them with a log note otherwise, closes any
    open phone page, clears credentials and the in-memory stream-fact cache, leaves downloads and
    their records untouched).
  - **Library** picker, shown when the server has more than one book library; the choice is
    stored in `credentials` and the browse sections refetch immediately.
  - **Sync Progress** On/Off toggle in `config.json`: Off stops all position PATCH, batch and
    manual Mark as Finished traffic while the local record keeps advancing and downloads
    continue.
  - **New Books Auto-Download** Off/On toggle: at start and hourly, checks followed series (those
    with at least one downloaded book) and adds missing books to the sync set through the normal
    engine and its permission, codec, cumulative free-space and M4B-length guard rails;
    permanent refusals are remembered for the run, space refusals are retried on the next check,
    and books the user cancels or removes are not added back.
  - **Manage from Your Phone**: the signed-in phone page over the same key+PIN protected QR
    mechanism, showing account, playing book, libraries, toggles, sync queue and Sign Out.
  - **About**: app version, server version, card space used by downloads, server address.
- The main menu is an ordinary wheel-selected list of the sections instead of sideways-swipe
  tabs.
  - **Log** page (newest-first, paged) and per-book **Details** page (record state, server
    `updatedAt`, folder, track paths, missing files, or the server's facts when no record exists).
- README with usage, install, security notes, codec list and development instructions; this
  CHANGELOG.
- q2-pod listing PR text: `owner/q2-audiobookshelf Audiobookshelf` above `[Games]` in
  `sources.list` and one row in `docs/apps.md`.

### Fixed

- Progress writes against Audiobookshelf 2.38: its `PATCH /api/me/progress/:id` answers plain
  `OK` instead of progress JSON, which the app took as a failed write and retried every few
  seconds. A plain `OK` is now a delivered write with no server stamp.
- Streaming a very long single-file M4B no longer stalls the Q2 at 0:00 and makes the device
  unresponsive: the firmware's local-file sample-index memory guard does not see a relay URL,
  so the app now refuses a streamed single-file M4B over 15 hours outright and checks shorter
  ones' MP4 sample count over HTTP Range against `MemAvailable` before queuing, with “Too long
  to play on the Q2 — split it into parts” and a log line of the sample count and memory.
- Continue and chapter presses now resume inside the starting track: after the firmware's own
  `.now` report confirms the queue plays, the app sends a `seek <ms>` through Q2 Pod's player
  capability (`player=1` in `q2app`), with a fresh request sequence per retry and never letting
  the pre-seek 0:00 report overwrite the saved position. Single-file M4Bs and mid-track
  continues no longer start again from the beginning of the track.
- Streamed books now show their cover in Now Playing: each queue line's cover field names the
  app's loopback `/cover/<itemId>` route, which fetches the 400 px JPEG from the server with the
  Bearer header attached server-side; the cover URL carries no token.
- The media-stream stall guard no longer cancels a stream that resumes exactly as its idle
  timer fires.

## [0.4.0] - 2026-12-22

### Added

- Playback queues written whole to the firmware's `#Q2URLS/1` format with `now=1`: downloaded
  tracks as card paths, missing tracks as loopback relay URLs in the same queue.
- Loopback HTTP relay (`127.0.0.1`, port persisted in `config.json`) proxying the server's static
  track route with the Bearer token attached server-side and `Range` forwarded unchanged; stream
  activity holds standby off and survives pauses/backpressure.
- `.now` reader and book-time mapping; `progress.json` local position store.
- Progress PATCH policy: pause, track change and stop exactly; at most one per minute while
  playing; automatic finished mark near the book's end.
- Pending-position store (latest per book, cap 64) flushed in one batch at startup and hourly,
  with finished marks.
- **Continue** newest-record rule against the server's `lastUpdate`, without invented stamps.
- **Playing** page for Now Playing's `more=playing` action: Download/Remove, Mark as Finished,
  Chapters, place row.
- Idle-exit hold while a relay stream reads.

### Fixed

- `.gitignore` no longer excludes `cmd/q2-audiobookshelf/downloads.go` and its test.

## [0.3.0] - 2026-12-22

### Added

- Sync selection by hold Play/Pause on a book row or the book page's Download row.
- Plan and preview (books, tracks, bytes, free space) with explicit **Start**.
- One-track-at-a-time resumable download queue with 8 MB checkpointed partials, size
  verification, temp+rename into `Audiobooks/`, pause/resume/cancel/retry, and restart on app
  start.
- **Downloads** live progress page and **Downloaded** offline page.
- Playable-codec gate (mp3, aac, m4a, m4b, alac, flac, wav, ape), free-space checks, and the
  single-file M4B length guards (warn over 15 h, confirm over 24 h).
- Removal, re-download after server changes, hand-deleted folder detection.

## [0.2.0] - 2026-12-07

### Added

- Sign-in both ways: phone QR/PIN page with API-token or username/password, and Type It Here
  fields; app-performed login, credential storage and start-up authorization.
- Plain-http warning and https verification against bundled Mozilla roots.
- **Continue**, **Library** (sort/filter, paging), **Series** and **Authors** sections with
  64 px JPEG covers.
- Book detail page, chapter list, series/author links and search.
- Login rate-limit retry and friendly offline/expired-token pages.

## [0.1.0] - 2026-12-07

### Added

- Card app layout (`.audiobookshelf/` with `q2app`, launcher, binary, icons) and release zip
  build script for MIPS32 soft-float.
- Q2SPOT/1 browse socket, status/state file, single instance, idle exit, logging with host-only
  URLs and 256 KB rotation, Wi-Fi follow lifecycle.
- Emulator fixtures (`contrib/emulator/absfake`).

[Unreleased]: https://github.com/mkitza/q2-audiobookshelf/compare/v0.6.0...HEAD
[0.6.0]: https://github.com/mkitza/q2-audiobookshelf/releases/tag/v0.6.0
