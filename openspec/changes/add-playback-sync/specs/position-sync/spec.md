# Spec Delta

## Purpose

Knowing where the listener is, everywhere: mapping the firmware's now-playing reports to book
time, keeping the local record that powers Continue, and writing positions back to the
Audiobookshelf server — including when the write has to wait for the network.

## ADDED Requirements

### Requirement: Now-playing reports map to book time
The app SHALL read `/tmp/q2-audiobookshelf.now` after every change
(`<seq>\t<n>\t<state>\t<sec>\t<length>`, written only on change). It SHALL map the reported track
`<n>` through the queue to the book and record the position as book time
(`tracks[n].startOffset + sec`) in `progress.json` (`{itemId, trackIndex, bookTime, length,
updatedAt}`). Parsing SHALL tolerate CRLF line endings, short lines, and garbage; a foreign
sequence SHALL end the session for that book.

#### Scenario: Position recorded while playing
- **WHEN** the firmware reports playing track 3 at second 615 of a book whose track 3 starts at offset 7200
- **THEN** `progress.json` records book time 7815 for that book

#### Scenario: Garbage in the report file
- **WHEN** the `.now` file contains a truncated or non-numeric line
- **THEN** the app ignores that line and keeps the last good position

### Requirement: Position write-back to the server
While the user listens, the app SHALL write the position to the server with
`PATCH /api/me/progress/:itemId` (`{duration, progress, currentTime}`) on pause, on track change,
on stop, and at most every 60 seconds while playing. `lastUpdate` (ms) SHALL be stored and only
compared, never invented.

#### Scenario: Pause writes the position
- **WHEN** the user pauses a book
- **THEN** a PATCH carries the current book time, fraction, and duration

#### Scenario: Long listen throttled
- **WHEN** the user listens continuously for an hour
- **THEN** at most one PATCH per 60-second window is sent while playing, plus the track-change ones

### Requirement: Finished detection
When a book reaches its last track's end (within 30 seconds of the end), the app SHALL PATCH
`{isFinished: true}`. The book page's Mark as Finished/Unfinished rows SHALL PATCH `isFinished`
explicitly.

#### Scenario: Book plays to the end
- **WHEN** the last track of a book finishes playing
- **THEN** the server marks the book finished without the user doing anything

#### Scenario: Mark unfinished
- **WHEN** the user presses Mark as Unfinished on a finished book
- **THEN** the server's progress shows it unfinished again

### Requirement: Offline write retry
A progress write that cannot reach the server SHALL be kept in `progress.json` — one pending
entry per book, latest wins, capped at 64 pending books — and SHALL be retried in one
`PATCH /api/me/progress/batch/update` at the next start-up or hourly.

#### Scenario: Writes wait for the network
- **WHEN** the user listens offline (or the server is unreachable) and then the network returns
- **THEN** the accumulated positions flush in one batch request, the latest position per book winning

### Requirement: Continue picks the newest record
Pressing Continue SHALL compare the server's progress (`GET /api/me/progress/:itemId`) with the
local record and follow the newest `lastUpdate`/`updatedAt`; the queue SHALL start at the track
containing that book time, and the app SHALL seek to the seconds within that track through Q2
Pod's player capability once the queue plays (a downloaded file also keeps the firmware's own
resume). Reading wins on open; writing wins while listening here.

#### Scenario: Server has the newer position
- **WHEN** the user listened further on another device and opens Continue here
- **THEN** the queue starts at the track containing the server's position and seeks to its offset inside that track

#### Scenario: Local has the newer position
- **WHEN** the last sync failed but the local record is newer
- **THEN** the queue starts at the local position and the next successful PATCH carries it

#### Scenario: Clock not set
- **WHEN** the Q2's clock is not yet synced and the two records must be compared
- **THEN** the comparison degrades to local-wins rather than trusting locally invented timestamps

#### Scenario: First track not downloaded
- **WHEN** Continue lands on a track that is not downloaded
- **THEN** the track streams through the relay, or the row says `N tracks not downloaded` and offers Download first
