# Design: add-server-browse

## Context

The shell from add-app-skeleton serves a static page; this change gives `internal/abs` (the
client) and `internal/library` (the app's own model) their first jobs, and fills four of the
seven sections. API knowledge comes from api.audiobookshelf.org (read 2026-12) as distilled in
PLAN §3; the docs are officially stale, which drives the defensive-parsing rule.

## Goals / Non-Goals

**Goals:**
- Browsing a real server over Wi-Fi works end to end: sign in → sections → book page.
- Credentials stored once, validated cheaply at every start.
- Covers render on rows with the firmware's hard limits respected.

**Non-Goals:**
- Downloading, the Downloaded/Downloads sections, and every card write beyond `credentials` and
  the log (add-download-sync).
- Playback, the `.urls` queue, streaming relay, and position write-back (add-playback-sync).
- Settings rows including Sign Out and the library picker (add-settings-polish). Multi-library
  users pick nothing yet: the first book library returned is used, and `credentials` records it.

## Decisions

- **One `abs` client type, one `http.Client`.** The Mozilla bundle is injected as
  `tls.ClientCAs`-style root pool; `http://` hosts skip TLS entirely. User-Agent
  `q2-audiobookshelf/<version>`. Token travels as `Authorization: Bearer` for API calls and as
  `?token=` only where the endpoint requires it (media/cover URLs in later changes).
- **Auth flow owned by the app, not the phone page.** The phone page POSTs the form to the app;
  the app relays to the server. This keeps server URL handling, TLS rules, and error text in one
  place regardless of input path, and it is why a token can be accepted on the phone without
  ever passing through a Q2 `field` row.
- **http accepted with a warning** — divergence from q2-subsonic's refusal. A LAN-only,
  self-hosted audiobook server is the app's whole point; refusing http locks most of them out.
  The token alternative is offered first in the phone page as the safer default. The warning
  appears three ways, all driven by one `typedPlain(server)` helper: a static line on the phone
  page, an info row on the sign-in page while an http (or scheme-less) address is typed, and a
  once-only banner row on the sections root after signing in over http — dismissed by the first
  step into a section, not nagged after.
- **Scheme-less server addresses default to http.** `abs.New("10.0.0.5:13378")` is
  `http://10.0.0.5:13378`: the Q2's T9 box makes typing `https://` a chore, and a home server is
  nearly always plain http. One behind https must type its scheme out, which the sign-in page's
  warning row makes visible (no warning → https).
- **The phone page listens only while the QR page is open.** The firmware sends no word when the
  QR page opens or closes, so the app starts the listener when the "Sign In from Your Phone" row
  is pressed (the row turns `remote`, which opens the QR page; a second press reopens it) and
  stops it at the first `menu` request arriving more than 5 s after the previous one — the 2 s
  `refresh` coming back once the QR page was left (the q2-subsonic pattern). Known trade-off: a
  user who opens and leaves the QR page within ~4 s keeps the page serving until the 10-min
  timeout; accepted, as it mirrors q2-subsonic and the page is PIN-gated.
- **The app's `q2app` runs `qr=0`, not `qr=1`.** With `qr=1` the firmware's `pg.code = qr &&
  a->qr` (addon.c) auto-opens the QR page at every launch — before the user has asked for it —
  which conflicts with the press-to-open flow above. q2-podcasts and q2-subsonic both run `qr=0`;
  the card copy's lines match.
- **Sections fetched fresh; one-minute in-memory cache.** The cache lives in the worker layer
  (the Q2SPOT handler stays non-blocking), keyed by (endpoint, params). Good results only: an
  error is never cached, so the error page's Retry reaches the server on its first press (the
  firmware asks again only on user action, so a dead server is not hammered). No disk cache in
  this change — `books.json` arrives with the sync engine that has a reason to persist manifests.
- **`minified=1` + typed structs.** Only the fields listed in PLAN §3 are decoded; anything else
  is ignored by `encoding/json`'s default. This is the v1 answer to the stale docs.
- **Client-side author paging.** `/api/libraries/:id/authors` is unpaginated server-side; the app
  sorts by name and pages locally through `page` rows — the same shape q2-subsonic uses for
  windowed lists.
- **Filters encode values Base64-then-URL-encoded** (`progress.in-progress` →
  `progress.aW4tcHJvZ3Jlc3M%3D`); series filter adds `sort=sequence`. Encoding is centralized in
  one helper so the filter row can't ship a mis-encoded value.

## Risks / Trade-offs

- [API docs lag the server] → defensive parsing + `minified=1`; unit tests assert unknown-field
  tolerance with fixture responses carrying extra fields.
- [Login rate limiting (10/10 min default)] → one retry after 5 s, then stop; never a retry loop.
- [Large libraries] → 50/page with a hard stop at More… after 10 pages keeps memory and the
  socket bounded; series/authors add client-side paging.
- [WebP covers by server default] → `format=jpeg` asserted in the cover helper and in an
  httptest asserting the requested query parameters.
- [Credentials readable on exFAT] → cannot be fixed technically; README + sign-out row instruct a
  dedicated non-admin user (specced in add-settings-polish's settings rows, warned here too).

## Migration Plan

None — additive packages on top of the 0.1 shell.

## Open Questions

None.
