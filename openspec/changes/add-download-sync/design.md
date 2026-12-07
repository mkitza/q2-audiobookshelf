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
  refused (fail closed) — a file the Q2 can't decode is worse than a skipped track.
- **M4B guard from measured firmware numbers** (~2.5–2.8 MB of sample index per hour, 16 MB
  spare): warn > 15 h, double-press > 24 h. Both thresholds conservative under the measured
  refusal point (~18 h plays; ~47 h refuses).

## Risks / Trade-offs

- [exFAT rename semantics on a full card] → statvfs pre-check plus the atomic write helper; a
  rename that fails leaves the partial, not a half file.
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
