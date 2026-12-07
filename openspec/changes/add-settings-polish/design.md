# Design: add-settings-polish

## Context

All daily behavior exists after add-playback-sync; the sections reply carries six sections and
the plan reserves eight. This change is small by design: two toggles, one picker, one sign-out,
an About row, diagnostics pages, docs, and the listing PR. Its deltas to `position-sync` and
`download-sync` are purely ADDED requirements — the archived behaviors are unchanged.

## Goals / Non-Goals

**Goals:**
- The user can leave a shared machine (sign out), pick a library on multi-library servers, and
  silence server write-backs without giving up downloads.
- Series listeners stop queueing by hand.
- The listing PR can go up with honest documentation.

**Non-Goals:**
- Podcast libraries, listening sessions, sleep timer, collections, stream cache, ebooks — PLAN
  §13's later list, untouched.
- Any firmware change; the listing PR is one line + one row, exactly.

## Decisions

- **Settings persist in `config.json`** (already holds the relay port and phone-page key/PIN);
  the library choice lives in `credentials` as the plan's file layout dictates (§7.4), so the
  browse sections pick it up on the next fetch without a second config surface.
- **Auto-download rides the existing engine**: the hourly/start check only *adds to the sync
  set*; planning, preview and downloads are the 0.3 engine's, which keeps one code path and makes
  all guard rails apply by construction. "Followed series" = series with ≥ 1 downloaded book at
  check time — no explicit follow action in v1.
- **Sync Progress Off is a write-side switch only**: the local record keeps advancing, so
  Continue (which prefers the newest record) still works and re-enabling resumes where the user
  is. Alternative — stop recording locally too — rejected: it breaks Continue and loses the
  position the user will want synced eventually.
- **Log/Details pages** reuse the log file and record state; the Details page renders the
  per-book record (tracks, local paths, state) read-only for troubleshooting.
- **Listing PR content fixed in the plan** (§4): `owner/q2-audiobookshelf Audiobookshelf` above
  `[Games]` in `sources.list` (older firmware reads the first 16/32 lines; landing late is fine
  and matches the sibling apps) and one row in `docs/apps.md`; nothing else in that PR.

## Risks / Trade-offs

- [Auto-download surprises a user watching free space] → default Off, and every guard rail
  (free-space preview, permissions, codecs) applies; the Downloads page shows exactly what will
  download before Start.
- [Sign-out vs pending progress writes] → flush pending writes before clearing credentials when
  the server is reachable; when unreachable, keep them until the next sign-in on the same server
  is hopeless — the record is dropped with a log note, never half-sent.
- [Listing PR reviewed before on-device testing] → the PR description carries "not yet tried on a
  Q2" honesty per q2-pod's contribution rules when no device was available (PLAN §16).

## Migration Plan

Additive; no data migration (new keys in `config.json` default sensibly).

## Open Questions

None.
