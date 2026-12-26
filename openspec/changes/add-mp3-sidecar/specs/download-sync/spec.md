# Spec Delta

## Purpose

Adjusts download-sync so single-file M4B/M4A books with sidecar MP3 parts use the derived part
manifest for planning, download, layout and guards.

## MODIFIED Requirements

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
