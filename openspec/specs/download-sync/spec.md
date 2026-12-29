# download-sync Specification

## Purpose

Selecting books for download, planning and previewing, downloading tracks resumably into the
firmware's Audiobooks layout, the Downloads/Downloaded sections, removal, and the format,
length and free-space guard rails — so a book survives Wi-Fi drops and USB storage pulls and is
fully offline afterwards.

## Requirements

### Requirement: Sync set selection
Holding Play/Pause on any book row SHALL add the book to the sync set, or remove it when already
in it, with a toast naming the action. The book detail page SHALL carry Download and Remove rows
to the same effect. The sync set SHALL persist as `.audiobookshelf/sync.json` (atomic write,
defensive read, missing file = empty set) and keep books in the order they were added.

#### Scenario: Add from a book row
- **WHEN** the user holds Play/Pause on a book not in the sync set
- **THEN** a toast says the book was added and it appears in Downloads waiting to start

#### Scenario: Toggle off
- **WHEN** the user holds Play/Pause on a book already in the sync set
- **THEN** the book leaves the sync set, and a running download of it stops after the current track

### Requirement: Download permission
A user whose `permissions.download == false` SHALL get "Your account can't download" and an
empty sync set, whatever they select.

#### Scenario: Download permission refused
- **WHEN** a user without download permission selects any book
- **THEN** the app says "Your account can't download" and the sync set stays empty

### Requirement: Plan and preview
A Downloads page SHALL show the computed plan before anything moves: per book the tracks missing
or size-mismatched on the card, the book's and the queue's total bytes, and the card's free
space from `statvfs`. Nothing SHALL download without an explicit Start press. Starting SHALL
download books in the order they were added, one track at a time.

#### Scenario: Preview before start
- **WHEN** the user opens Downloads with books queued
- **THEN** the page shows each queued book's remaining bytes and the card's free space, and no server request for audio happens until Start

#### Scenario: Books run in add order
- **WHEN** the user adds book B then book A and presses Start
- **THEN** B's tracks download before A's, one track at a time

### Requirement: Manifest cache
The app SHALL cache each queued book's item detail in `.audiobookshelf/books.json` with
`fetchedAt` and the server's `updatedAt`. A plan or download SHALL refetch the manifest only
when the server's `updatedAt` differs from the cached one; a book deleted on the server SHALL
be reported, not silently skipped forever. Tracks the server dropped SHALL never be deleted
locally.

#### Scenario: No refetch while unchanged
- **WHEN** the plan is computed twice within the window and the server's `updatedAt` still matches
- **THEN** the cached manifest serves both, with one item fetch on the wire

#### Scenario: Server files changed
- **WHEN** the server's `updatedAt` moves before a download
- **THEN** the plan is recomputed from a fresh manifest and changed tracks re-download on size mismatch

### Requirement: Track download
Tracks SHALL download one at a time from the server's track route or the sidecar MP3-part route
(Bearer header, Range support), written to `.audiobookshelf/partial/<itemId>-<index>.part` and
checkpointed every 8 MB. A file SHALL be renamed into its Audiobooks place only when verified
complete (200 or a 206 to the end) and its length equals the exact expected size.

#### Scenario: Rename waits for a verified transfer
- **WHEN** a track's transfer completes
- **THEN** the partial is renamed into the Audiobooks folder only after the status and length check pass

#### Scenario: Sidecar part exact size
- **WHEN** a derived MP3 part is about to download
- **THEN** the app asks the sidecar HEAD for the exact length, updates the part record, and
  verifies the body against that length

### Requirement: Resume and size verification
A retry SHALL resume from the partial's length with `Range: bytes=<have>-`. Interruptions
(Wi-Fi drop, standby, app stop) SHALL leave the partial and resume from it on the next start. A
finished transfer whose length differs from the manifest's `size` SHALL discard the partial and
refetch from byte 0.

#### Scenario: Resume after a cut connection
- **WHEN** the connection drops mid-track and the download restarts
- **THEN** the request resumes from the partial's length and the final file matches the manifest size

#### Scenario: Size mismatch refetch
- **WHEN** a finished transfer's length differs from the manifest's size
- **THEN** the partial is discarded and the track refetches from byte 0

### Requirement: Download failure states
A track that fails twice SHALL be marked `failed` and the book move on; a **Retry failed** row
SHALL re-arm failed tracks. A track the server answers 404 for SHALL be marked `missing` and the
book finish without it.

#### Scenario: Two failures park a track
- **WHEN** a track's download fails twice
- **THEN** the book finishes its other tracks and Retry failed re-arms the failed one

#### Scenario: Server track gone
- **WHEN** the server answers 404 for a track
- **THEN** the book finishes with its remaining tracks and the row says the track is missing

### Requirement: Free space guard
Before every track the app SHALL check the card's free space (`statvfs`) and skip a track that
cannot fit, continuing the book with the rest and saying so on the Downloads page.

#### Scenario: Card fills mid-book
- **WHEN** the card runs out of space partway through a book
- **THEN** the tracks that fit land, the rest are skipped with a reason, and the app keeps the partial out of the final folder

### Requirement: Downloaded layout
A downloaded book SHALL land at `/mnt/mmc/Audiobooks/<Author>/<Book Title>/` with tracks named
`NN - <clean title><ext>`, the index zero-padded to the track-count width. A native single-file
M4B SHALL be `<Book Title>.m4b`; a book using derived MP3 parts SHALL use numbered MP3 part files
in the same folder. Each book folder SHALL hold `cover.jpg` at 400 px jpeg. A colliding
author+title folder SHALL get ` (2)`.

#### Scenario: Firmware sorts tracks by name
- **WHEN** a 46-track book is downloaded
- **THEN** the files are `01 - …` through `46 - …` and the firmware's folder order equals book order

#### Scenario: MP3 parts layout
- **WHEN** a single-file M4B downloads as sidecar MP3 parts
- **THEN** the folder holds numbered `NN - <part title>.mp3` files instead of `<Book Title>.m4b`

#### Scenario: Duplicate titles
- **WHEN** two different books share author and title
- **THEN** the second folder gets ` (2)` and both records point at their own folder

### Requirement: Name sanitizer
The name sanitizer SHALL map `/:\?*"<>|` to `·`, drop control bytes, trim, and cut to 60 bytes
on a whole-character boundary, keeping the full path within 1020 bytes. A track title falls
back to the filename less extension, then "Chapter N".

#### Scenario: Awkward titles are safe
- **WHEN** a title holds path separators, format-specifier-looking text, or long CJK run-on
- **THEN** the sanitized name is one safe file the firmware shows whole

### Requirement: Codec gate
Only mp3, aac/m4a/m4b, flac, wav and ape SHALL download; ogg, opus, vorbis, wma, webm, video
and unknown codecs SHALL be refused (fail closed). A book with refused tracks SHALL keep its
playable tracks and say `N tracks not playable on this Q2`.

#### Scenario: Mixed codecs
- **WHEN** a book holds 6 mp3 tracks and 2 ogg tracks
- **THEN** the mp3 tracks download and the Downloads page reports 2 tracks not playable on this Q2

### Requirement: Single-file M4B length guard
A native single-file M4B/M4A longer than 15 hours SHALL warn before downloading; longer than
24 hours SHALL require a second "Download anyway" press. Multi-file books and books using
available sidecar MP3 parts SHALL never trigger either.

#### Scenario: Long M4B warning
- **WHEN** a 20-hour native single-file M4B is selected without MP3 parts available
- **THEN** the app warns about the firmware's m4b limits before adding it

#### Scenario: Over-24-hour double press
- **WHEN** a 30-hour native single-file M4B is selected without MP3 parts available
- **THEN** the first press warns and the download starts only on a second "Download anyway" press

#### Scenario: MP3 parts bypass the guard
- **WHEN** a 25-hour single-file M4B is selected while the sidecar plans MP3 parts
- **THEN** it is added without the native-M4B warning or double press

### Requirement: Streamed single-file M4B memory guard
The app SHALL apply the native streamed single-file M4B limits only when the queue uses the
native M4B file: refuse longer than 15 hours, and for shorter ones read the MP4 sample count over
HTTP Range and refuse when its index (28 bytes per sample plus 16 MB spare) would not fit the
Q2's free memory, writing no queue and answering "Too long to play on the Q2 — split it into
parts". Books played through derived MP3 parts SHALL bypass this guard.

#### Scenario: Too-long streamed M4B refused
- **WHEN** Play or Continue starts a streamed native single-file M4B whose sample index will not fit the Q2's free memory
- **THEN** the app answers "Too long to play on the Q2 — split it into parts" and writes no queue

#### Scenario: Streamed M4B that fits plays
- **WHEN** a streamed native single-file M4B's sample index fits the Q2's free memory
- **THEN** the app queues its relay URLs as usual

#### Scenario: MP3 parts bypass the guard
- **WHEN** a long single-file M4B plays through sidecar MP3 parts
- **THEN** the app queues the MP3-part relay URLs without the native M4B memory check

### Requirement: Downloads progress UI
While downloading, the Downloads section SHALL show live `progress` rows refreshed every
2 seconds in the form `34% · 412 of 1200 MB · 8 min left` (the bar from the row's permille).
Each downloading book SHALL also carry action rows beside its progress row — the firmware
ignores presses and holds on a progress row — and the queue's rows SHALL end with Retry failed
when tracks failed and a whole-queue Cancel.

#### Scenario: Live row
- **WHEN** a book is downloading
- **THEN** its row shows percent, downloaded and total MB, and time left, refreshing every 2 seconds

#### Scenario: Action rows
- **WHEN** the user looks at a downloading book's rows
- **THEN** Pause or Resume and Cancel sit beside its progress row as action rows, with Retry failed for the failed list and a whole-queue Cancel on the page

### Requirement: Pause and resume
Pausing a book SHALL stop it after the current track and resume where it stood; a paused book
with nothing else to do ends the queue, and resuming it starts the queue again.

#### Scenario: Pause and resume
- **WHEN** the user pauses a downloading book and later resumes it
- **THEN** the current track finishes, no new track of that book starts while paused, and resume continues the queue in order

### Requirement: Downloaded section and book page
A **Downloaded** section SHALL list recorded books and work with the server unreachable. Its
book page SHALL offer Continue, Play from start, Remove (press twice to confirm), Mark …,
Chapters, Re-download, and a location row. When Downloaded opens, books whose folder or files
were hand-deleted SHALL drop out of the list.

#### Scenario: Offline browsing of downloads
- **WHEN** the server is unreachable and the user opens Downloaded
- **THEN** the downloaded books list and their book pages work without a server request

#### Scenario: Hand-deleted book
- **WHEN** the user deletes a book's folder through USB and opens Downloaded
- **THEN** the book is gone from the list

### Requirement: Removal
Remove SHALL delete exactly the files the book's record lists, then the folder when empty, and
drop the record and its sync-set entry. Files the app did not write SHALL survive removal.

#### Scenario: Clean removal
- **WHEN** the user confirms Remove on a downloaded book
- **THEN** the record's files and the empty folder are gone, the card's other content is untouched, and the book leaves Downloaded

### Requirement: Atomic card writes
Media files, `cover.jpg`, `books.json`, `sync.json` and `partial/` writes SHALL be atomic
(temp file then rename) so a power cut or USB pull never leaves a half-written record.

#### Scenario: Records survive a pull
- **WHEN** the card is pulled mid-write and reinserted
- **THEN** books.json and sync.json are either the old or the new content, never truncated
