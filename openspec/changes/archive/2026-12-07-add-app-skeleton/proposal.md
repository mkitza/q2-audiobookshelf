# Proposal: add-app-skeleton

Milestone 0.1 of PLAN.md. Establishes the installable card-app skeleton everything else builds on:
the q2-podcasts code lineage, the app's identity, and the process lifecycle — validated by
"installs from the App Store; its row opens and closes cleanly".

## Why

There is no code yet. Every later change (browse, download, playback) sits on the same plumbing:
the Q2SPOT/1 socket server, card-app lifecycle (pid file, TERM, idle exit, Wi-Fi follower), the
QR machinery, the TLS roots, and the cross-compile/packaging scripts. Landing that as a thin,
installable app first means the risky contract with the firmware — does the row open, does the
process die cleanly — is proven before any server logic exists.

## What Changes

- New Go module (Go ≥ 1.22, standard library only) with `cmd/q2-audiobookshelf` and the internal
  packages copied from q2-podcasts: `internal/q2spot` (socket server), `internal/q2` (card
  plumbing: pid file, `.state/` QR page, TERM, idle exit), `internal/qr`, `internal/tlsroots`.
- Card app identity under `.audiobookshelf/`: `q2app` (`name=Audiobookshelf`,
  `search=Search Audiobooks`, `qr=1`, `wifi=1`, `scrobble=0`), `run` launcher (starts the binary in
  the background, exits at once), `icon.png` / `icon-40.png`.
- Process lifecycle: a single instance, its supervised pid left in `/tmp/q2-audiobookshelf` by the
  launcher's loop and removed on every exit path (TERM included); 15-minute idle exit when nothing
  holds the app open; clean stop when the Wi-Fi follower ends it or USB storage asks the app to end.
- Q2SPOT/1 server on `/tmp/q2-audiobookshelf.browse.sock` serving one static page, so the card
  row opens and closes; unsupported ops get a safe reply instead of a hang.
- Logging to `.audiobookshelf/log.txt` (op, URL host only), rotated at 256 KB; atomic
  write-to-temp + rename for every card file.
- `contrib/shanlingq2/` build scripts (build.sh, package.py, test_launcher.py) producing a
  cross-compiled binary (CGO_ENABLED=0, GOARCH=mipsle, linux) and a versioned zip artifact.

## Capabilities

### New Capabilities

- `app-shell`: the card app's identity, install layout, process lifecycle (single instance, TERM,
  idle exit, Wi-Fi follower), the Q2SPOT/1 socket surface, logging, atomic card writes, and
  release packaging.

### Modified Capabilities

- *(none — first change in an empty spec tree)*

## Impact

- New Go module and packages in this repo; no firmware changes (every capability word used is
  already in `/tmp/q2-addon.caps`).
- Artifacts: `audiobookshelf.zip` built and verified locally in the emulator per version
  (`audiobookshelf-v0.1.0-<sha>` style); tags and published releases wait for real hardware.
- The q2-pod listing PR is explicitly *not* part of this change (lands at milestone 0.5).
