# Design: add-mp3-sidecar

## Context

Single-file M4B/M4A books are the common long-book format on the server. The Q2's firmware
indexes the whole MP4 sample table before playback and cannot handle long files reliably (local
or streamed). Audiobookshelf cannot hold two audio versions of one book (issue #2315 open), and
sidecar-by-sibling-folder would duplicate items/progress. The chosen architecture keeps
Audiobookshelf stock and puts MP3 derivation in a separate local service.

## Goals / Non-Goals

Goals:
- One shared part planner, so the app and sidecar agree on boundaries.
- Stream and download MP3 parts for every single-file M4B/M4A book when the sidecar is reachable,
  including short books.
- Keep the auth token server-side, out of queue lines, relay URLs, responses and logs.
- Existing local native M4Bs keep working until removed/re-downloaded.

Non-goals:
- Re-encoding multi-file MP3/AAC books.
- Native multi-format versions in Audiobookshelf.
- Stream Cache or firmware changes.

## Decisions

- **Sidecar beside stock Audiobookshelf**: same container paths/mounts (`/audiobooks-en`,
  `/audiobooks-de`) are mounted read-only; the sidecar calls Audiobookshelf with the caller's
  Bearer token to fetch expanded item metadata and reads `audioFiles[].metadata.path` from it.
  No extra ABS API key is stored.
- **Shared planner** (`internal/mp3parts`): chapters are boundaries where valid; gaps/overlaps
  still produce one continuous cover of the duration; a chapter longer than the cap is split
  evenly; books without chapters get equal fixed-length parts. Estimated CBR size is stored in
  the manifest, and exact lengths are resolved with HEAD before download.
- **Sidecar HTTP**: `GET /q2-audio/healthz`, `GET /q2-audio/v1/items/{id}/parts` and
  `GET|HEAD /q2-audio/v1/items/{id}/parts/{n}.mp3` with Bearer auth (health is open). Parts are
  encoded with ffmpeg (libmp3lame, mono, 44.1 kHz, 64k default) into a temp file and atomically
  renamed; per-part singleflight plus a bounded encode semaphore; cache keys include item
  update stamp, source size/mtime and plan; cache pruning is best-effort.
- **App wiring**: the store exposes sidecar plan/size/range methods; the abs client sends the
  token only in the `Authorization` header for sidecar URLs. Enabling MP3 records the sidecar's
  plan as `Parts` on `BookRecord` while keeping the original `Tracks` manifest. Playback and
  download use `PlayTracks()`/`CardSingleFile()`; existing native downloads (`Files` present)
  stay native.
- **Downloads**: sidecar parts download through the same resumable runner with Range support;
  HEAD gives exact sizes; filenames are `NN - <part>.mp3`; removal/re-download use record files;
  local playback after download needs no network.
- **Tests**: fake sidecars, the real sidecar handler with a fake encoder, real ffmpeg tests when
  installed, and env-gated (`Q2ABS_INTEG`/`Q2MP3_INTEG`) read-only integration tests.

## Risks / Trade-offs

- Sidecar sharing the ABS origin via reverse proxy is a deployment step; direct separate origin
  can be supported by configuration. → Keep all routes under `/q2-audio/`.
- Cached chapter metadata may lag server changes → app requests the sidecar's plan directly when
  enabling MP3, so boundaries always match the sidecar.
- ffmpeg is CPU-heavy for many long books → bounded concurrency and cache; encode is lazy per
  requested part.
