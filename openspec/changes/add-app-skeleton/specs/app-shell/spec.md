# Spec Delta

## Purpose

Defines the card app's identity, install layout, and process lifecycle: how the app presents
itself to Q2 Pod, how it starts and stops, how it serves pages over Q2SPOT/1, and how it is
packaged and released. Every later capability runs inside this shell.

## ADDED Requirements

### Requirement: Card app identity and install layout
The app SHALL be packaged as a card folder named `.audiobookshelf/` carrying its `q2app`
identity keys, a `run` launcher, the app binary, and its icons. The app id SHALL be
`audiobookshelf`, and every runtime path it owns SHALL derive from it.

#### Scenario: Installed card contents
- **WHEN** the release zip is installed on the card
- **THEN** the folder `.audiobookshelf/` contains `q2app`, `run`, the app binary, and both icons, and the q2app file carries exactly the keys `name=Audiobookshelf`, `search=Search Audiobooks`, `qr=1`, `wifi=1`, `scrobble=0`

#### Scenario: Runtime paths derive from the app id
- **WHEN** the app runs
- **THEN** its socket is `/tmp/q2-audiobookshelf.browse.sock`, its art cache `/tmp/q2-audiobookshelf.art/`, and its pid file `/tmp/q2-audiobookshelf`

#### Scenario: Launcher returns at once
- **WHEN** the firmware runs the `run` launcher
- **THEN** the launcher starts the binary detached and exits immediately

### Requirement: Single instance and pid file
While the app runs, `/tmp/q2-audiobookshelf` SHALL hold the decimal pid of the launcher loop that
supervises it (the firmware TERMs that pid to stop the app), and the pid file SHALL be removed on
every exit path, TERM included — a loop that leaves it behind costs every firmware wait its full
limit. A second launch while the app runs SHALL start nothing.

#### Scenario: Second start starts nothing
- **WHEN** the launcher runs while the pid file names a live process
- **THEN** it exits at once and the running app is untouched

#### Scenario: TERM removes the pid file
- **WHEN** the app receives TERM (Stop row, update, or remove)
- **THEN** it exits cleanly and the pid file is gone, so firmware waits never run to their limits

### Requirement: Wi-Fi follower lifecycle
Because the app declares `wifi=1`, the firmware starts it when Wi-Fi comes up and stops it about
10 s after Wi-Fi drops. The app SHALL treat such a stop as a checkpoint: it exits cleanly, leaves
its state files intact, and does not corrupt any file it had been writing.

#### Scenario: Wi-Fi drop ends the app cleanly
- **WHEN** Wi-Fi drops and the firmware stops the app
- **THEN** the app exits cleanly and its state files under `.audiobookshelf/` remain complete and readable

### Requirement: Idle exit
The app SHALL end itself after 15 minutes with no open page, no active download, and no active
relay stream: remove the pid file and exit. Work that holds the app open SHALL keep it running
until the work finishes or fails out.

#### Scenario: Idle app ends itself
- **WHEN** 15 minutes pass with no open page, no download, and no relay stream
- **THEN** the app removes the pid file and exits

### Requirement: Q2SPOT/1 socket serves pages
The app SHALL serve Q2SPOT/1 on `/tmp/q2-audiobookshelf.browse.sock`. Pressing the app's card row
SHALL open its page; closing SHALL return to the launcher. The socket handler SHALL NOT block on
network work: it answers from in-memory state or dispatches work and replies when ready. An
unsupported or malformed request SHALL receive an error reply, never silence.

#### Scenario: Row opens and closes
- **WHEN** the user opens the app's row on the card and then closes the page
- **THEN** the app draws its page and the close returns to the launcher without leaving the socket in a bad state

#### Scenario: Unknown op does not hang
- **WHEN** the socket receives an op this change does not implement
- **THEN** the server replies with an error reply immediately

### Requirement: Logging
The app SHALL append one line per operation to `.audiobookshelf/log.txt`, rotated at 256 KB
(oldest content dropped). Log lines SHALL record the operation and, for URLs, the host only —
never the auth token, never a password.

#### Scenario: Log carries host only
- **WHEN** the app logs an HTTP operation against `https://abs.example.com/…`
- **THEN** the log line names `abs.example.com` and contains no token or path query carrying credentials

#### Scenario: Rotation caps the log
- **WHEN** the log would exceed 256 KB
- **THEN** it is rotated and stays bounded

### Requirement: Atomic card writes
Every file the app writes to the card (state, config, records) SHALL be written to a temporary
file and renamed into place, so an interrupted write never leaves a half-written file under its
real name (exFAT has no journal).

#### Scenario: Interrupted write keeps the old file
- **WHEN** a write to a state file is interrupted (power, stop, card removal)
- **THEN** the file under its real name is either the previous complete content or the new complete content, never a partial mix

### Requirement: Release packaging
The build SHALL cross-compile the binary (CGO_ENABLED=0, GOARCH=mipsle, linux) and package a
release zip named `audiobookshelf.zip` whose files sit under `.audiobookshelf/`. Releases SHALL
be published per version tag named `audiobookshelf-vX.Y.Z`; a fixed tag such as `latest` SHALL
never be used, so an old install never reads it as an update.

#### Scenario: Zip layout
- **WHEN** the packaging script produces the release zip
- **THEN** unzipping yields `.audiobookshelf/` with the q2app, run, binary, and icons

#### Scenario: Tag naming
- **WHEN** a release is published
- **THEN** its tag matches `audiobookshelf-v<semver>` and no fixed alias tag points at it
