# Proposal: add-download-sync

Milestone 0.3 of PLAN.md. The app's core value: getting whole audiobooks onto the card so they
play offline from the firmware's own Audiobooks folder.

## Why

Browsing is read-only until a book is on the card. Q2 Pod already treats `/mnt/mmc/Audiobooks/`
as first-class spoken audio (resume at any length, per-folder speed memory, excluded from music
views, Audiobooks row in Local Music) — the app's job is to fill that folder reliably over a
small, flaky Wi-Fi. The 0.3 bar: a book survives Wi-Fi drops and USB storage pulls and is fully
offline afterwards.

## What Changes

- `internal/sync`, the download engine: a sync set (`sync.json`), manifest fetches cached in
  `books.json` with `fetchedAt`/`serverUpdatedAt`, a computed plan (missing or size-mismatched
  tracks, per-book and total bytes, `statvfs` free space), a Start-gated preview, and
  **one track at a time** — books in the order they were added.
- Resumable track downloads from `GET /s/item/:id/<filename>` with `Range: bytes=<have>-`, written
  to `.audiobookshelf/partial/<itemId>-<index>.part`, checkpointed every 8 MB, renamed into place
  only when complete and size-matched. Failed twice → `failed` with a **Retry failed** row;
  server 404 on a track → `missing`, the book finishes with the rest.
- Naming and layout under `/mnt/mmc/Audiobooks/<Author>/<Book Title>/`:
  `NN - <clean title><ext>` (index zero-padded to track-count width; sanitizer maps
  `/:\?*"<>|` → `·`, drops control bytes, trims, cuts to 60 bytes on a whole-character boundary,
  full path under the 1020-byte rule), single-file M4B as `<Book Title>.m4b`, plus `cover.jpg`
  at 400 px jpeg for Cover Flow/Now Playing art.
- Card-format guard rails: only codecs the Q2 plays (mp3, aac/m4a/m4b, flac, wav, ape; ogg/opus/
  vorbis/wma/webm/video/unknown refused, book keeps the playable tracks and says
  `N tracks not playable on this Q2`); single-file M4B longer than 15 h warns, longer than 24 h
  needs a second "Download anyway" press.
- UI: **Downloaded** section (works with the server unreachable) with the downloaded book page
  (Continue, Play from start, Remove press-twice, Mark …, Chapters, Re-download, location row);
  **Downloads** section with live `progress` rows every 2 s (`34% · 412 of 1200 MB · 8 min left`),
  pause/resume/cancel, Retry failed; hold Play/Pause on any book row to add/remove from the sync
  set; download/removal actions on the book detail page from add-server-browse.
- Removal that deletes only files its record lists, then the empty folder, and notices
  hand-deleted books via an `access` check.
- Edge cases from PLAN §14: card-full mid-track, book deleted on the server, server files changed
  (`updatedAt` moved → changed tracks re-download, removed tracks never deleted), duplicate
  author+title folders getting ` (2)`, 0-audio-track books ("No audio tracks"),
  `permissions.download == false` ("Your account can't download").

## Capabilities

### New Capabilities

- `download-sync`: selecting books for download, planning and previewing, downloading tracks
  resumably into the Audiobooks layout, the Downloads/Downloaded UI, removal, and the format/
  length/free-space guard rails.

### Modified Capabilities

- *(none)*

## Impact

- New package `internal/sync`; `internal/library` grows real record persistence (`books.json`,
  `sync.json`, `partial/`).
- New server endpoints: `GET /s/item/:id/<filename>` (Range-capable static route) as the download
  source; item detail already fetched in 0.2 now doubles as the download manifest.
- Card writes: media files, `cover.jpg`, `books.json`, `sync.json`, `partial/` — all atomic.
- No firmware changes; downloads ride the existing `wifi=1` lifecycle (checkpoint on stop).
