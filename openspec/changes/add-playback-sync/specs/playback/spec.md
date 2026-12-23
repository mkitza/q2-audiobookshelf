# Spec Delta

## Purpose

Turning a play intent (Play, Continue, a chapter, the playing page) into a firmware URL queue the
stock player runs — card paths for downloaded tracks, app-relayed URLs for the rest — without
ever exposing the auth token to the player.

## ADDED Requirements

### Requirement: Queue file from a play intent
When the user presses Play, Continue, or a chapter row, the app SHALL write
`/tmp/q2-audiobookshelf.urls` whole (temp + rename): a `#Q2URLS/1` header carrying `start=<i>`
and `now=1`, then one line per track in book order — card paths for downloaded tracks, relay URLs
for not-downloaded ones, and the loopback cover relay URL in the cover field. The queue's sequence
SHALL be `<unix-ms>-<n>`.

#### Scenario: Play from the start
- **WHEN** the user presses Play on a new downloaded book
- **THEN** the queue is written with `start=0`, one line per track in book order, and the player starts track 1

#### Scenario: Mixed downloaded and streamed book
- **WHEN** the user plays a book with tracks 1–3 downloaded and 4–10 not
- **THEN** lines 1–3 are card paths and lines 4–10 are `http://127.0.0.1:<port>/s/<itemId>/<index>` relay URLs, in one queue

#### Scenario: Chapter play-from-here
- **WHEN** the user presses chapter 7 in the Chapters list
- **THEN** the queue starts at the track containing that chapter

#### Scenario: Queue lines respect card limits
- **WHEN** any queue is written
- **THEN** every line stays well under the 1024-byte card path limit and the header names the queue's own sequence

#### Scenario: Queue lines carry the loopback cover
- **WHEN** any queue is written
- **THEN** each line's cover field is `http://127.0.0.1:<port>/cover/<itemId>` and carries no auth token

### Requirement: Local files play with full firmware behavior
A queue of card paths SHALL play as local files through the stock player type: the firmware's
resume ring, per-folder speed memory, chapter handling for M4B and Audiobooks-folder treatment
apply in full, and playback SHALL survive the app stopping itself, standby, and reboots — no app
needs to be running for a downloaded book to keep playing.

#### Scenario: Offline playback without the app
- **WHEN** a downloaded book is playing and the app is stopped (or the Q2 reboots)
- **THEN** playback continues and the firmware's own resume brings the position back

### Requirement: Streaming relay
While the app runs it SHALL listen on `127.0.0.1:<port>` (chosen free at first run, kept in
`config.json`). `GET /s/<itemId>/<index>` SHALL proxy that track from the server's static route
with the Bearer token attached server-side and Range passed through. The token SHALL appear in
no queue line, no player-visible URL, and no log.

#### Scenario: Streamed track plays
- **WHEN** the player requests a relay URL for a not-downloaded track
- **THEN** the relay fetches the track from the server with the Bearer header and streams it, honoring a Range request

#### Scenario: Token never leaks
- **WHEN** a queue file or a relay URL is inspected while streaming
- **THEN** no token appears in the queue, the URL, or the app's log

#### Scenario: Stream kept playing after a stop
- **WHEN** a streamed queue keeps playing after the app stops
- **THEN** Q2 Pod's `addon_wake` restarts the app so the relay keeps serving

### Requirement: Streamed cover relay
`GET /cover/<itemId>` SHALL answer the book's 400 px JPEG cover fetched from the server with the
Bearer token, as `image/jpeg`, and SHALL refuse an empty, slash-bearing, `..`-bearing or missing
id without reaching the server.

#### Scenario: Streamed cover shows while playing
- **WHEN** the firmware's cover thread requests the queue line's cover relay URL
- **THEN** the relay answers the book's JPEG cover fetched with the Bearer header and the response carries no token

#### Scenario: Bad cover id refused
- **WHEN** a cover request names an empty, slash-bearing or `..`-bearing id
- **THEN** the relay answers 400 and never asks the server

### Requirement: Queue ownership
The queue belongs to the latest `seq`; a queue started by another app or a stock reload SHALL end
this app's session — the app SHALL treat a `.now` report naming a foreign sequence as no longer
its business and SHALL stop syncing positions for it.

#### Scenario: Another app takes the player
- **WHEN** the user starts music from another app while a book plays
- **THEN** this app stops reporting position for the book and does not overwrite the new queue

### Requirement: Playing page in Now Playing's ⋯
With one of the app's books playing, Now Playing's ⋯ SHALL open the app's `playing` page for that
book: Download or Remove (state-dependent), Mark as Finished, Chapters, and a plain row with the
place (`Bookshelf · 43%`). The op name SHALL be ≤ 15 bytes and the title ≤ 15 bytes (`playing`
qualifies).

#### Scenario: Open the playing book's actions
- **WHEN** a book from this app is playing and the user opens Now Playing's ⋯
- **THEN** the app's playing page appears with the rows above instead of the stock menu


### Requirement: Resume inside the starting track
`q2app` SHALL carry `player=1`. A play intent that starts inside a track SHALL write the queue
with that track's `start=<track>` and, after `.now` reports that seq playing or paused, write
`/tmp/q2-audiobookshelf.player` with a fresh `seek <ms>` for the offset inside the track.

#### Scenario: Continue mid-track seeks after start
- **WHEN** Continue resumes 100 s into the second track
- **THEN** the queue starts at `start=1`, no player request is written until `.now` names that queue playing, and the player request is `<seq>` (1–23 `[0-9A-Za-z]` bytes) then `seek 100000`

#### Scenario: Single-file M4B resumes at the hour
- **WHEN** Continue resumes a single-file M4B at book time 3600.5 s
- **THEN** the queue has one line with `start=0` and the player request seeks 3600500 ms

#### Scenario: Pre-seek report does not overwrite resume
- **WHEN** the firmware's first `.now` report says the starting track at second 0 while a resume seek is pending
- **THEN** the app keeps the resume position and writes no progress until the seek lands or the window expires

#### Scenario: Seek retries with a new sequence
- **WHEN** the seek does not land and another `.now` report arrives inside the seek window
- **THEN** the app writes the request again with a different request seq, and after the window it stops blocking position writes

#### Scenario: Play from start does not seek
- **WHEN** the user presses Play from start or a track row
- **THEN** the queue starts at that track and no player request is written

#### Scenario: Firmware without the player capability
- **WHEN** the firmware ignores `player=1`
- **THEN** the queue plays from the track's start and the app stops blocking progress writes after the seek window
