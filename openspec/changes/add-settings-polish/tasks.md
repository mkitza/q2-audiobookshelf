# Tasks

## 1. Settings section

- [x] 1.1 Add the Settings section (rows per spec, Library row conditional on multi-library servers) and verify the wheel-selected main menu now carries 7 rows with the right items
- [x] 1.2 Implement Sign Out (press-twice confirm; clears credentials + stream-cache bookkeeping, leaves downloads; flush pending progress writes when the server is reachable) and verify a scripted sign-out leaves Downloaded intact and the next start at the sign-in page
- [x] 1.3 Implement the Library picker (book libraries only; stores `libraryId`/`libraryName` in credentials; sections refetch at once) and verify a switch survives a restart and rebinds the browse sections
- [x] 1.4 Implement Manage from Your Phone (QR page from Settings) and About (app version, server version, card space used) and verify the About figures against fixture records

## 2. Behavior toggles

- [x] 2.1 Implement Sync Progress On/Off in `config.json` with the write-side-only semantics and verify a fake-server test shows zero PATCH/batch traffic while Off, local records advancing, and a correct write-back after turning On
- [x] 2.2 Implement the auto-download check (start + hourly; series with ≥ 1 downloaded book; adds to the sync set through the normal engine) and verify a fixture where a new series book is queued and guard rails (free space, permission, codec, M4B length) can refuse it

## 3. Diagnostics and docs

- [x] 3.1 Implement the log page (view the rotated log) and the per-book Details page (record: tracks, local paths, state, serverUpdatedAt) and verify both render from real state
- [x] 3.2 Write the README (usage, security note incl. the dedicated non-admin user and last-writer-wins progress rule, http warning, codec list) and CHANGELOG for 0.1–0.5, and verify the documented flows match the shipped behavior
- [x] 3.3 Prepare the q2-pod listing PR: the `sources.list` line above `[Games]` and the `docs/apps.md` row from PLAN §4, nothing else — verify the diff is exactly two lines

## 4. Final on-device pass

- [ ] 4.1 Run PLAN §15's full checklist on a Q2 (sign-in both paths, sections + covers, download resilience, offline playback + reboot resume, server shows the position, mark finished, speed memory, M4B guards, remove, uninstall leaves `Audiobooks/` and takes `.audiobookshelf/`) and record results for the PR description

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result.
