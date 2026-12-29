# Proposal: add-mp3-sidecar

Play and download single-file M4B/M4A books as MP3 parts, so long books no longer hit the Q2's
single-file M4B memory/index limits and playback/download use the firmware's most reliable codec.

## Why

The Q2's player indexes every sample of an MP4 file in RAM before playing; long single-file M4Bs
stall or are refused, and the app currently has to block or warn on them. Audiobookshelf (2.38)
has no native multi-format versions. A small sidecar next to stock Audiobookshelf can serve MP3
parts cut from the same read-only library mounts, while the app prefers those parts on the Q2.

## What Changes

- `internal/mp3parts`: shared deterministic planner. Uses valid chapters, splits overlong chapters,
  and falls back to fixed-length parts; targets roughly 10–15 minutes per part (10 min cap in
  this implementation).
- `cmd/q2-audiomp3` + `internal/sidecar`: local HTTP sidecar. Validates the caller's existing
  Audiobookshelf Bearer token against Audiobookshelf, resolves the item's source path from
  expanded `audioFiles[].metadata.path` inside configured read-only roots, encodes MP3 parts
  (64 kbps mono CBR by default) into an NVMe cache with singleflight, bounded concurrency,
  atomic writes and size pruning, and serves Range/HEAD plus a part-plan endpoint.
- Q2 app playback: single-file M4B/M4A records switch to a virtual MP3-part queue when the
  sidecar answers; relay URLs stay loopback, the Bearer token stays server-side, and book-time
  offsets preserve Continue, chapter jumps, seeks, progress and Revive.
- Q2 app downloads: MP3 parts are planned on the record while keeping the original manifest,
  downloaded with Range resume/retry/removal/re-download into numbered MP3 card files, and play
  locally without Audiobookshelf or the sidecar. The 15 h/24 h native-M4B guards are bypassed
  when MP3 parts are available.
- Tests: sidecar unit tests with a fake Audiobookshelf and real ffmpeg when present; app/sync
  tests with a fake sidecar; a hermetic full-stack app test through the real sidecar handler; and
  env-gated read-only integration tests against a deployed sidecar.

## Capabilities

### New Capabilities

- `mp3-parts`: planning and serving MP3 parts of single-file M4B/M4A books, plus Q2 playback and
  download of those parts.

### Modified Capabilities

- `download-sync`: MP3-parts books use the derived part manifest for planning/progress/layout,
  and native single-file M4B length guards only apply when no MP3 parts are used.

## Impact

- New server binary `q2-audiomp3` and packages `internal/mp3parts`, `internal/sidecar`.
- Audiobookshelf itself stays stock; deployment adds one sidecar container/service and a
  reverse-proxy route for `/q2-audio/` (deployment changes intentionally separate from this code
  change).
- Card records (`books.json`) gain optional `chapters`, `mp3` and `parts` fields; existing records
  and downloaded native M4Bs remain valid. No firmware changes; no token in queues, URLs or logs.
