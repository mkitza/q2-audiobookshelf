# Tasks

## 1. Copy the plumbing lineage

- [x] 1.1 Copy `internal/q2spot`, `internal/q2`, `internal/qr`, `internal/tlsroots` from q2-podcasts, rewrite import paths to this module, and verify `go vet ./...` and `go build ./...` pass
- [x] 1.2 Copy `contrib/shanlingq2/` (build.sh, package.py, test_launcher.py), switch the app id and folder name to `audiobookshelf`, and verify build.sh cross-compiles a mipsle binary (`file` shows MIPS LSB executable)
- [x] 1.3 Record the upstream q2-podcasts commit each copied file came from in a header comment, and verify every copied package still builds

## 2. Identity and packaging

- [x] 2.1 Write `.audiobookshelf/q2app` with `name=Audiobookshelf`, `search=Search Audiobooks`, `qr=1`, `wifi=1`, `scrobble=0` and verify the keys against the firmware's q2app parser (q2-pod's patch/addon.c)
- [x] 2.2 Write the `run` launcher (start binary detached, exit at once) and verify test_launcher.py passes: restarts with backoff, one at a time, TERM tidies
- [x] 2.3 Produce `icon.png` and `icon-40.png` and verify both are valid PNGs at the sizes the firmware expects
- [x] 2.4 Run package.py and verify the zip unzips to `.audiobookshelf/` containing q2app, run, binary, and both icons

## 3. Lifecycle and socket

- [x] 3.1 Implement main: flags, clean exit on TERM/INT/HUP (the launcher loop owns `/tmp/q2-audiobookshelf` and removes it on every exit path) — verify with test_launcher.py (second run starts nothing, TERM tidies) and a unit test that shutdown removes the state and socket files
- [x] 3.2 Implement the 15-minute idle exit (no open page, no active work) with the timer reset on socket activity — verify by shortening the timeout in a test build
- [x] 3.3 Implement the Q2SPOT/1 server on `/tmp/q2-audiobookshelf.browse.sock` serving one static page, with error replies for unsupported ops — verify with test_launcher.py and a manual socket probe that an unknown op gets an immediate error reply
- [x] 3.4 Add the log (op + URL host only, 256 KB rotation) with a unit test covering a long-URL line asserting no token appears and that rotation truncates
- [x] 3.5 Add the atomic write helper (temp + rename in the same directory) with a unit test that a failed write leaves the previous content intact

## 4. Verification

- [x] 4.1 Verify the zip installs on a Q2 via the emulator: the card's row opens the app, its menu page shows, and it closes cleanly with no firmware waits left running (see design.md "Emulator verification")

Releases wait for real hardware: everything is built and verified locally in the emulator until
then (no tags, no GitHub releases).

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result.
