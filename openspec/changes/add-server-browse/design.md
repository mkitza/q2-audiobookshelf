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
  The token alternative is offered first in the phone page as the safer default.
- **Sections fetched fresh; one-minute in-memory cache.** The cache lives in the worker layer
  (the Q2SPOT handler stays non-blocking), keyed by (endpoint, params). No disk cache in this
  change — `books.json` arrives with the sync engine that has a reason to persist manifests.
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
