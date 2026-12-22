# Design: add-download-sync

## Context

The shell (add-app-skeleton) and browse (add-server-browse) exist; item detail already fetched
for the book page doubles as the download manifest (`media.tracks[]` is ordered and complete).
The firmware treats `/mnt/mmc/Audiobooks/` as spoken audio with no app involvement — this change
only has to fill that folder correctly and survive hostile conditions (Wi-Fi drops, USB pulls,
standby, a full card).

## Goals / Non-Goals

**Goals:**
- Books fully offline after surviving Wi-Fi drops and USB storage pulls mid-track.
- Predictable, observable progress; nothing downloads without an explicit Start.
- Files land with names the firmware's folder browser sorts correctly and keeps.

**Non-Goals:**
- Playback queues, streaming relay, position sync (add-playback-sync) — "Play" on a partially
  downloaded book arrives there; this change's completion state is the card folder + records.
- Transcoding (downloads are original files; the codec gate filters, never converts).
- Auto-download of new books in followed series (add-settings-polish).

## Decisions

- **One track at a time.** The Q2's Wi-Fi and CPU are small; parallel connections starve
  playback. Books in add order keeps the queue explainable ("yours first"). Alternative:
  per-book parallelism — rejected with the plan's own rationale.
- **Partial files named per book+track** (`partial/<itemId>-<index>.part`) so resume state needs
  no bookkeeping beyond the file itself; the 8 MB checkpoint is simply "the partial as it stands
  is the checkpoint", matching q2-podcasts' survive-anything behavior.
- **Rename-into-place only on verified completion.** Completion = status 200, or 206 that ran to
  the end, and length == `metadata.size`. Size mismatch → discard the partial and refetch from
  the start (guards against silently corrupt audio from a lying cache).
- **Records drive deletion, never directory scans.** Remove deletes exactly the files its record
  lists, then the folder if empty; hand-deleted books are detected by a cheap existence check
  when Downloaded opens. Scanning the card for "orphans" would risk touching files the app
  doesn't own — the app writes only inside `Audiobooks/` (paths computed from its own records)
  and `.audiobookshelf/`.
- **Naming:** index zero-padded to track-count width (01…46, 001…120) keeps firmware name-order
  == book order; series stays out of the folder path (sequence order lives in the app's UI);
  sanitizer mirrors the firmware's `utf8_mend` whole-character cut at 60 bytes, then the
  1020-byte full-path rule can trim further. `tagTitle` fallback order: track title → filename
  less extension → "Chapter N".
- **books.json as the manifest cache** with `fetchedAt` + `serverUpdatedAt`: re-check when the
  server's `updatedAt` differs (the items list already carries it in minified form); changed
  tracks re-download on size mismatch; tracks the server dropped are never deleted locally.
- **statvfs before every track**, not once per book — a book that mostly fits should land what
  fits, with the Downloads page explaining the skips.
- **Codec gate by `audioFiles[].codec` / mimeType** with a fixed allowlist; unknown codecs are
  refused (fail closed) — a file the Q2 can't decode is worse than a skipped track. The codec
  is normalized (lower-case, `mp4`→`m4a`) and a server that fills only `mimeType` still gets
  its playable books through: the MIME type answers for the missing codec field.
- **Downloaded means files on the card.** A record alone is not proof — planning assigns a
  folder before any byte moves — so the Downloaded list and the book page's Remove row ask for
  at least one recorded file that exists; a queued book is the Downloads page's news only.
- **M4B guard from measured firmware numbers** (~2.5–2.8 MB of sample index per hour, 16 MB
  spare): warn > 15 h, double-press > 24 h. Both thresholds conservative under the measured
  refusal point (~18 h plays; ~47 h refuses).
- **Per-book pause as a phase, not a queue flag.** Pause marks the book's `BookState` paused; the
  picker skips paused books, the track in flight finishes, and a paused book with nothing else
  pending lets the queue end by itself — Resume then simply Start()s it again. A book that
  completed under its own pause still reads Done (a finished book is finished). This also makes
  the UI honest: Pause/Resume/Cancel are action rows beside each progress row, because the
  firmware ignores presses and holds on a `progress` row (addon.c's `progress_row`).
- **Auto-resume at app start.** When the app starts signed-in with a non-empty `sync.json`, the
  queue Start()s itself — the wifi=1 lifecycle restarts the app on Wi-Fi return, which is the
  design's "resume next time". Partials stand as they are; the plan re-checks them.
- **The status file holds the radio for the download** (`wifi_hold=1` while `working()`, caps
  word `wifihold`). Q2 Pod 2.0.0's Smart Wi-Fi turns the radio off about five minutes after its
  last use, and a `wifi=1` app explicitly "follows the link, it doesn't hold it" — a long
  download with nothing playing would otherwise ride one 5-minute window after another. The ask
  only keeps a link that is up (never turns one on), and 1.9.x firmware, which writes no caps
  file, simply never sees the key. `hold=1` for the same window already keeps standby and the
  2.0.6 fresh-install auto-shutdown (10 minutes without playback) off the transfer.
- **The server's shapes drift with versions; the app bends, not the user.** Audiobookshelf
  2.26-and-later (found live on the home server's 2.38) dropped `/api/authorize` — the token
  check falls back to `/api/me` — and wrapped `/api/me/items-in-progress` in
  `{"libraryItems":…}`, its positions moved to `/api/me/progress` and joined by item id. Both
  shapes are handled permissively, and the app's read paths run against the real server in
  `internal/abs/integ_test.go` (`Q2ABS_INTEG`/`Q2ABS_TOKEN`; skipped by default), so the next
  server upgrade is checked from the laptop, not on the player.
- **A whole-size partial finalizes without a GET.** A `.part` already the track's full size means
  an earlier pass died between write and rename (a USB pull, a crash, a cross-device rename):
  pick treats it as work, fetchTrack moves it into place and records it — the queue can never
  stall calling a complete download "done in the partial dir".
- **All `books.json` writes under one lock** (`library.MutateBooks`: load → modify → save inside
  a library mutex), so the runner's record writes, the plan's folder assignment, a manifest
  refresh and the UI's mark/remove cannot interleave — and a refresh merges into the old record
  (folder, files, finished flag survive), or a routine updatedAt bump would look like an
  unowned book and download everything again into a fresh ` (2)` folder.
- **Media streams have no whole-transfer deadline — a stall guard instead.** The API client's
  8 s timeout would cut any track that takes longer than 8 s to transfer; a server without
  Range support would then restart such a track forever. `TrackStream` runs on a client with
  no total timeout, guarded per read: no byte for 20 s (a hung server, a dead radio) cancels
  the request; a slow-but-moving stream may take all day.
- **Each queue worker owns its context and generation.** Start waits for the previous worker
  to leave before launching the next, so a Stop followed by a quick Start cannot run two
  downloaders racing the card and the state; a retired worker sees its own cancelled context
  and touches nothing.
- **A track's rename and its record entry happen under the engine lock** (`renameRecorded`), so
  a Remove racing the final rename either sees both or neither — never an untracked file — and
  Remove takes the book's partials with it.
- **The card write batches into whole checkpoint chunks.** The network hands out small reads;
  staging them in memory and syncing one 8 MB chunk per write keeps a real card's exFAT from
  grinding, and the live byte count moves per chunk so a single-file book's row crawls forward.
- **Free space is an engine field, not a package global** (`Engine.Free`, statvfs by default) —
  tests inject it per engine instead of racing a global.

## Risks / Trade-offs

- [exFAT rename semantics on a full card] → statvfs pre-check plus the atomic write helper; a
  rename that fails leaves the partial, not a half file — and the whole-size partial rule turns
  that partial into the finished file on the next run.
- [Long single-file M4Bs still refuse on old firmware even under 24 h] → the 15 h warning row
  exists precisely because the firmware decides; the app never promises playback.
- [Server tracks change between plan and download] → size check at completion catches it; the
  next open re-checks `updatedAt`.
- [Two books, same author+title, downloaded concurrently across sessions] → the ` (2)` rule plus
  the record's folder pointer; the check happens at plan time.

## Migration Plan

None — additive; the Downloaded/Downloads sections join the sections reply built in 0.2 (still
≤ 8 sections: Continue, Library, Series, Authors, Downloaded, Downloads = 6).

## Open Questions

None.
