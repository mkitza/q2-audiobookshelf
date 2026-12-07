# Design: add-app-skeleton

## Context

Greenfield repo; PLAN.md is the accepted plan. The code lineage to copy from is q2-podcasts
(Go, standard library only, MIT, proven against this firmware in q2-filebrowser/q2-subsonic/
q2-podcasts). The firmware contracts this change relies on are documented in q2-pod's
`docs/internals.md` (card apps, stream mode) and require no firmware changes: every capability
word the app uses is already in `/tmp/q2-addon.caps`.

## Goals / Non-Goals

**Goals:**
- An app that installs from the App Store, whose row opens a page and closes cleanly.
- All shared plumbing in place so later changes add packages, not scaffolding.
- Packaging that produces a correct release zip from one script.

**Non-Goals:**
- Any Audiobookshelf server contact (`internal/abs` arrives with add-server-browse).
- Downloads, playback, streaming relay, settings, progress sync (later changes).
- The q2-pod listing PR (explicitly milestone 0.5).

## Decisions

- **Copy q2-podcasts' plumbing rather than re-derive it** (`internal/q2spot`, `internal/q2`,
  `internal/qr`, `internal/tlsroots`, `contrib/shanlingq2`). These packages encode firmware
  quirks (reply shapes, `field` limits, state-file protocol) that were learned the hard way in
  three sibling apps; keeping them close to upstream makes firmware-driven fixes easy to absorb.
  Alternative: write from the docs — rejected; the docs are good but the lineage is proven.
- **App id `audiobookshelf`** (repo name less `q2-`): 14 bytes, fits the 1–15 `a-z0-9-` id rule;
  socket, art dir and pid file names derive from it exactly as the siblings do.
- **`q2app` keys at 0.1**: `search=Search Audiobooks`, `qr=1`, `wifi=1`, `scrobble=0`. PLAN §4
  said "`search=1` and `qr=1` as q2-subsonic has them", but q2-subsonic's actual manifest is
  `search=Search Subsonic`, `qr=0`, `goto=1`, and the firmware reads `search` as the search box's
  *hint text* (`field(raw, "search", a->tips, …)` in patch/addon.c — a missing key defaults to
  "Search"), so a literal `search=1` would show "1" as the hint. The correction keeps the plan's
  intent: a search row's hint naming the app, and `qr=1` because the QR sign-in page (0.2) is the
  app's front door rather than a row deep in a menu. `wifi=1` because this app is meaningless
  without the network; `scrobble=0` explicit — nothing here is music. The `more=playing <title>`
  key lands with the playing page (add-playback-sync), not here.
- **The launcher loop owns the pid file, not the app process.** PLAN §4 implied the app writes
  `/tmp/q2-audiobookshelf` itself; the proven architecture (q2-pod's internals: "The launcher's
  loop leaves its pid alone, in decimal, in /tmp/q2-<id> and must remove it as it ends") has the
  `run` loop write its own pid there, TERM to it stopping the app. The observable contract is
  unchanged — one instance, pid gone on every exit path — and the firmware's wait-ending behavior
  depends on exactly this shape, so the spec was rewritten to the mechanism, not the other way
  around.
- **One process, goroutines behind channels.** The Q2SPOT handler never blocks on network work;
  at 0.1 there is no network work, but the dispatch shape is established now so later changes
  don't restructure the handler.
- **Atomic writes from day one.** exFAT has no journal; the temp+rename helper is a utility in
  `internal/q2`-adjacent code and every later write goes through it.
- **Logging pattern copied from q2-subsonic**: op + URL host only, 256 KB rotation — the token
  (150–400 bytes) must never reach a file the user can hand around.

## Risks / Trade-offs

- [Copied plumbing drifts from upstream q2-podcasts] → keep the copy minimal-diff; record the
  upstream commit in a comment so fixes can be cherry-picked.
- [Capability words missing on older firmware builds] → all words used are already in
  `/tmp/q2-addon.caps` today; verify on the 0.1 on-device check.
- [Icon assets missing at first release] → produce both sizes (`icon.png`, `icon-40.png`) as part
  of packaging; a missing icon is a listing-blocker later.
- [Idle exit firing while a page is open on a slow reader] → idle timer resets on any socket
  activity, matching q2-podcasts.

## Migration Plan

None — first code in the repo. Rollback is deleting the change; nothing external depends on it.

## Open Questions

None.
