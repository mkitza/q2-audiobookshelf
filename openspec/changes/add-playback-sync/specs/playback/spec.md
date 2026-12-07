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
for not-downloaded ones. The queue's sequence SHALL be `<unix-ms>-<n>`.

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

### Requirement: Local files play with full firmware behavior
A queue of card paths SHALL play as local files through the stock player type: the firmware's
resume ring, per-folder speed memory, chapter handling for M4B and Audiobooks-folder treatment
apply in full, and playback SHALL survive the app stopping itself, standby, and reboots — no app
needs to be running for a downloaded book to keep playing.

#### Scenario: Offline playback without the app
- **WHEN** a downloaded book is playing and the app is stopped (or the Q2 reboots)
- **THEN** playback continues and the firmware's own resume brings the position back

### Requirement: Streaming relay
While the app runs it SHALL listen on `127.0.0.1:<port>` (port chosen free at first run and kept
in `config.json`). `GET /s/<itemId>/<index>` SHALL proxy that track from the server's static
route, attaching the Bearer token server-side and passing Range requests through. The token
SHALL appear in no queue line, no player-visible URL, and no log. A stream kept playing after the
app is stopped SHALL wake the app (`addon_wake`) so the relay keeps serving.

#### Scenario: Streamed track plays
- **WHEN** the player requests a relay URL for a not-downloaded track
- **THEN** the relay fetches the track from the server with the Bearer header and streams it, honoring a Range request

#### Scenario: Token never leaks
- **WHEN** a queue file or a relay URL is inspected while streaming
- **THEN** no token appears in the queue, the URL, or the app's log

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
