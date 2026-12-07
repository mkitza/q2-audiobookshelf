# Design: add-playback-sync

## Context

Downloads (add-download-sync) fill `/mnt/mmc/Audiobooks/`; the firmware already plays that folder
with resume, speed memory and chapters. What the app adds is the queue (so a book plays as one
unit, mixing downloaded and streamed tracks), the relay (so not-downloaded tracks play at all),
and the loop that turns firmware playback events into server-side progress.

## Goals / Non-Goals

**Goals:**
- One playback model: the user never chooses between "streamed" and "downloaded" — every play is
  the same `.urls` queue.
- Positions survive reboots (firmware resume) and reach the server (PATCH + batch retry).
- The token never lands in a file the player reads.

**Non-Goals:**
- Stream Cache — not in v1; a self-evicting cache under a book is more harm than help here.
- Listening-time sessions (`POST /api/session/local-all`) — stretch, later.
- Sleep Timer in the playing page — stretch, later.
- The Sync Progress On/Off switch — arrives with add-settings-polish; until then sync is always on.

## Decisions

- **`.urls` queues, not `.play` m3u**: the URL queue's `start=<i>` picks the entry track, `now=1`
  gives the app its progress feed, `waiting`-entry behavior lets a book play while still
  downloading, and card-path lines get the full local-file treatment (no online ID3 fetch, file's
  own art, resume ring). The whole file is written via temp+rename on every play intent.
- **Relay mirrors q2-jellyfin**: `127.0.0.1` only, path-shaped `/s/<itemId>/<index>` so queue
  lines stay short, Range passed through verbatim (the server route is the same static handler
  the web player streams from), Bearer header attached server-side. Port picked free at first
  run and persisted in `config.json` so queue URLs stay valid across restarts.
- **Book time is the app's own coordinate**: `<n>` → queue track → `startOffset + sec`. All
  server writes and Continue math speak book time; track indexes are bookkeeping.
- **Write policy — reading wins on open, writing wins while listening**: Continue compares
  `lastUpdate` and picks the newest; while playing here, our PATCHes carry our time. No merging,
  last-writer-wins per event, documented in the README (PLAN §14).
- **Pending queue = one entry per book, latest wins, 64 cap**: a book re-positioned ten times
  offline needs only the last position; the cap bounds the batch. Flush is one
  `batch/update` call at start-up or hourly.
- **Finished detection at last track's end within 30 s**: the same window the firmware's
  resume-ring uses for "track had finished playing through" — a track that ran out is not a
  resume candidate, so treating it as book-finished matches what the listener experienced.
- **`seq` discipline**: the app writes `<unix-ms>-<n>` and treats any `.now` line with a
  different sequence as a ended session — the same rule that keeps q2-subsonic from fighting
  another app for the player.
- **`more=playing <title>`** joins `q2app` now that the op exists; the op reply is the playing
  page, and the ≤ 15-byte limits shaped the name.

## Risks / Trade-offs

- [`.now` position granularity is 5 s while playing] → accepted; server progress lands within
  seconds, and pause/stop writes are exact.
- [Relay keeps the app alive while streaming] → the relay's activity count feeds the idle-exit
  rule (no exit while a stream is active), matching the 0.1 idle spec's "no active relay stream".
- [Clock not set before time sync] → timestamps come from server responses where possible;
  comparisons degrade to local-wins (specced).
- [Two devices listening to the same book] → last-writer-wins per event; documented, no merge.

## Migration Plan

Additive. The book page's Continue/Download rows (0.2/0.3 placeholders for playback) become live;
the Chapters list gains its press action.

## Open Questions

None.
