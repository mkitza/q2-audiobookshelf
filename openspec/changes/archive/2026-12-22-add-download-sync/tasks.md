# Tasks

## 1. Records and manifest

- [x] 1.1 Add `books.json` / `sync.json` persistence to `internal/library` (atomic writes, defensive reads, missing file = default) and verify unit tests cover round-trip and corrupt-file recovery
- [x] 1.2 Implement the manifest fetch + cache rule (`fetchedAt`, `serverUpdatedAt` re-check) and verify an httptest shows a refetch only when `updatedAt` differs
- [x] 1.3 Implement plan computation (missing/size-mismatched tracks, per-book and total bytes, `statvfs`) and verify unit tests cover the empty book, fully-downloaded book, and partial cases

## 2. Engine

- [x] 2.1 Implement the queue runner: one track at a time, books in add order, Start-gated — verify a test asserts no request leaves before Start and that two books run strictly sequentially
- [x] 2.2 Implement track download with Range resume, 8 MB checkpoints, rename-into-place on verified completion, and size-mismatch refetch — verify with httptest cutting the connection at 8 MB, resuming, and asserting the final file matches the manifest size
- [x] 2.3 Implement failure states: fail twice → `failed` with Retry failed re-arm; 404 → `missing` and the book finishes without it — verify both with fake-server scenarios
- [x] 2.4 Implement pre-track `statvfs`: skip a track that cannot fit, continue the book, surface it on the Downloads page — verify with a fake low-free-space statvfs

## 3. Naming and layout

- [x] 3.1 Implement the name sanitizer (`/:\?*"<>|` → `·`, control bytes dropped, trim, 60-byte whole-glyph cut, 1020-byte path check) and verify unit tests cover percent signs, format-specifier-looking strings, CJK truncation, and the width-padded index
- [x] 3.2 Implement folder layout (`Audiobooks/<Author>/<Book Title>/`, no series level, ` (2)` collision, single-file M4B as `<Book Title>.m4b`, 400 px `cover.jpg`) and verify an end-to-end test lands the expected tree for a 3-track book, a 1-file M4B, and a duplicate-title case
- [x] 3.3 Implement removal (record-listed files only, empty folder then removed, record + sync-set entry dropped) and verify a test shows unrelated files in the folder survive

## 4. Guard rails

- [x] 4.1 Implement the codec allowlist with unsupported-track bookkeeping and verify a mixed-codec fixture downloads the allowed tracks and reports `2 tracks not playable on this Q2`
- [x] 4.2 Implement the single-file M4B length guard (> 15 h warning row, > 24 h second press) and verify both thresholds with duration fixtures and no warning for multi-file books
- [x] 4.3 Implement permission gating (`permissions.download == false` → `Your account can't download`) and verify the sync set stays empty for such a user

## 5. UI

- [x] 5.1 Add the Downloaded and Downloads sections to the sections reply (6 of 8 used) and verify the reply shape
- [x] 5.2 Implement Downloads progress rows (refresh every 2 s, pause/resume press, cancel hold, whole-queue Cancel, Retry failed + failed list) and verify row text (`34% · 412 of 1200 MB · 8 min left`) against state fixtures
- [x] 5.3 Implement the downloaded book page (Continue/Play-from-start placeholders where playback is later, Remove press-twice, Mark …, Chapters, Re-download, location row) and verify navigation from Downloaded
- [x] 5.4 Implement hold Play/Pause selection toasts and the book-page Download/Remove rows, and verify toasts match the specified strings
- [x] 5.5 Implement the existence check when Downloaded opens (hand-deleted books drop out) and verify with a test deleting a folder behind the app's back

## 6. On-device check

- [x] 6.1 On a Q2: download a multi-file book while pausing/resuming, dropping Wi-Fi mid-track, pulling USB storage mid-track, and with the card nearly full — verify the book ends fully offline, playable from Local Music → Audiobooks with no app running
  Hardware pass 2026-12-22 on a Q2 Pod 2.0.7 card (real Audiobookshelf 2.38 over LAN): download completed and the book plays offline from `Audiobooks/` with no app running. Server-shape findings folded in as code (the `/api/authorize` fallback and the `{"libraryItems":…}` + `/api/me/progress` join), and 2.0.x's Smart Wi-Fi handled with `wifi_hold`.

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result.
