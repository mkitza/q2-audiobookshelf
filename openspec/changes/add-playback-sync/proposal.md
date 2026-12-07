# Proposal: add-playback-sync

Milestone 0.4 of PLAN.md. The heart of the app: playing books — downloaded ones from the card,
not-yet-downloaded ones through a local relay — and syncing the listening position back to the
server.

## Why

Q2 Pod already gives audiobooks under `/mnt/mmc/Audiobooks/` resume-at-any-length, per-folder
speed memory and chapters with no app involvement; the firmware's stream-mode URL queues even
play a mix of local files and app-served URLs, and can queue files that do not exist yet. The
app's job is to write those queues, relay the not-yet-downloaded tracks without leaking the
token, read the firmware's now-playing reports, and turn them into server-side progress. The
0.4 bar: listen offline across reboots, and the server's web app shows the same position.

## What Changes

- `internal/playback`: the `.urls` queue writer and the `.now` reader. Play/Continue/a chapter
  writes `/tmp/q2-audiobookshelf.urls` whole (`#Q2URLS/1 start=<i> now=1`, one line per track in
  book order, `now=1` so the firmware reports `<seq> <n> <state> <sec> <length>` to
  `/tmp/q2-audiobookshelf.now`). Downloaded tracks queue as card paths (stock player type, full
  firmware behavior); not-yet-downloaded tracks queue as relay URLs.
- `internal/relay`: an HTTP relay on `127.0.0.1:<port>` (port in `config.json`, picked free at
  first run) serving `GET /s/<itemId>/<index>` by proxying the server's static route with the
  Bearer header — q2-jellyfin's pattern, so the token is never in a file or URL the player sees.
  Range requests pass through; a stream kept playing from a stopped app wakes the app
  (`addon_wake`).
- Position mapping and sync: `.now` changes are mapped `<n>` → queue track → book time
  (`tracks[n].startOffset + sec`), recorded in `progress.json`, and written back with
  `PATCH /api/me/progress/:itemId` on pause, track change, stop, and at most every 60 s while
  playing. Failed writes wait in `progress.json` (one pending per book) and flush in one
  `PATCH /api/me/progress/batch/update` at next start or hourly, capped at 64 books.
- **Continue**: server progress vs local record, latest `lastUpdate`/`updatedAt` wins; the queue
  starts at the track containing that book time; the firmware's own resume handles the rest. A
  not-downloaded first track streams via the relay, or the row says `N tracks not downloaded` and
  offers Download first.
- Mark Finished/Unfinished (`PATCH … isFinished`), including automatic finish when a book reaches
  its last track's end.
- Now Playing's **⋯** opens the app's `playing` page for the playing book: Download/Remove,
  Mark as Finished, Chapters, and the place row (`Bookshelf · 43%`).
- Stream Cache is explicitly not built: downloaded books are the answer to offline listening.

## Capabilities

### New Capabilities

- `playback`: turning a play intent into a firmware URL queue (card paths + relay URLs), the
  streaming relay, and the playing-book page in Now Playing's ⋯.
- `position-sync`: reading the firmware's now-playing reports, mapping them to book time, the
  Continue flow, and writing positions back to the server (with offline retry).

### Modified Capabilities

- *(none)*

## Impact

- New packages `internal/playback`, `internal/relay`; `progress.json` and the relay port join the
  app's state; `q2app` gains `more=playing <title>` for the ⋯ page.
- Server endpoints: `GET /api/me/progress/:itemId` (already read in 0.2), `PATCH
  /api/me/progress/:itemId`, `PATCH /api/me/progress/batch/update`, and the static track route
  as relay source.
- Firmware interplay: stream-mode URL queues (`#Q2URLS/1`), `.now` reports, `addon_wake`, stock
  Tidal player type for queues — all existing behavior, no firmware changes.
