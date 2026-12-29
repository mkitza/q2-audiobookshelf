# mp3-parts Specification

## Purpose

Planning and serving MP3 parts of single-file M4B/M4A audiobooks from a local sidecar, and the
Q2 app's playback and download of those parts without exposing credentials or requiring firmware
changes.

## Requirements

### Requirement: Shared MP3 part planner
The app and sidecar SHALL use the same deterministic planner for a single-file M4B/M4A book.
The planner SHALL produce ordered, contiguous parts covering the whole duration: valid chapters
SHALL be boundaries, chapters longer than the maximum part length SHALL be split evenly, and
books with no usable chapters SHALL use equal fixed-length parts. Every part SHALL have a
positive duration, start offset, title and expected byte size, with part indexes 1-based.

#### Scenario: Chapters become parts
- **WHEN** a book has valid chapters within the maximum part length
- **THEN** each chapter is one part with its title and start offset

#### Scenario: Overlong chapter split
- **WHEN** one chapter spans hours
- **THEN** it is split into parts no longer than the cap, each titled with its split number

#### Scenario: No chapters
- **WHEN** a book has no valid chapters
- **THEN** fixed-length numbered parts cover the whole book

### Requirement: Sidecar authentication and source safety
The sidecar SHALL serve under `/q2-audio/`. Its health endpoint SHALL be unauthenticated; every
item endpoint SHALL require `Authorization: Bearer <token>`, validate the token by fetching the
expanded item from Audiobookshelf, and serve only single-file M4B/M4A sources whose
`audioFiles[].metadata.path` lies inside configured read-only roots. The token SHALL NOT be
logged or placed in a URL.

#### Scenario: Unauthenticated item ask refused
- **WHEN** a client asks for parts without a valid Bearer token
- **THEN** the sidecar answers 401 and encodes/reads nothing

#### Scenario: Path outside roots refused
- **WHEN** the item's source path is outside the configured roots or the book is multi-file
- **THEN** the sidecar answers an error and never reads the file

### Requirement: Sidecar MP3 encoding and cache
The sidecar SHALL encode requested parts with ffmpeg as MP3 (mono, CBR, configurable bitrate,
64 kbps default) into a local cache, using singleflight per part, bounded concurrent encodes,
atomic temp-file-then-rename writes, cache keys that include source/plan identity, and optional
size pruning. It SHALL serve `GET|HEAD /q2-audio/v1/items/{id}/parts/{n}.mp3` with HTTP Range
support and a JSON plan at `/q2-audio/v1/items/{id}/parts`.

#### Scenario: Concurrent first asks encode once
- **WHEN** several clients request the same uncached part at once
- **THEN** one encode runs and all receive the completed MP3

#### Scenario: Range and HEAD
- **WHEN** a client sends a Range request or HEAD for a cached part
- **THEN** the sidecar answers 206 with the requested bytes/Content-Range or 200 with the exact
  Content-Length

#### Scenario: Bounded encodes
- **WHEN** more parts are requested concurrently than the configured encode limit
- **THEN** at most the configured number of ffmpeg encodes run at once

### Requirement: App playback of MP3 parts
For every single-file M4B/M4A book when the sidecar is reachable and no native local files exist,
the app SHALL record the sidecar's plan as derived MP3 tracks (keeping the original manifest) and
play a virtual multi-part queue. Offsets SHALL preserve chapter jumps, Continue, seek, progress
and Revive. Existing native downloads stay native; no sidecar falls back to native playback.

#### Scenario: Short and long single-file books prefer MP3
- **WHEN** a single-file M4B/M4A book is played while the sidecar is reachable
- **THEN** its queue contains the derived MP3 parts rather than the M4B, bypassing native M4B
  length/memory refusals

#### Scenario: Chapter and Continue offsets
- **WHEN** a chapter starts at or inside an MP3 part, or Continue resumes inside a part
- **THEN** the queue starts at the containing part and seeks to the in-part offset

### Requirement: Playback token redaction
Queue lines and relay URLs SHALL carry no auth token; the relay SHALL attach the Bearer token
server-side and sidecar part requests SHALL use the Authorization header only. No token SHALL
appear in queue files, player-visible URLs, responses or logs.

#### Scenario: Token redaction
- **WHEN** the queue, relay URLs, sidecar requests or app log are inspected while streaming
- **THEN** no auth token appears in the queue/URL/log, and sidecar requests carry it only in the
  Authorization header

### Requirement: App download of MP3 parts
When sidecar MP3 parts are available, the app SHALL plan and download them instead of the
original M4B/M4A, using the derived manifest for space, progress and resume, resolving exact
HEAD sizes, and writing numbered MP3 card files. The original manifest SHALL be retained.
Downloaded parts SHALL play locally without Audiobookshelf or the sidecar, and the 15 h/24 h
native single-file M4B guards SHALL NOT block MP3-part downloads.

#### Scenario: Long single-file book downloads as MP3 parts
- **WHEN** a 25-hour single-file M4B is added while the sidecar answers
- **THEN** it is queued without the native over-24h double press and its MP3 parts land as
  `01 - <title>.mp3`, `02 - ...` with exact sizes

#### Scenario: Offline playback after download
- **WHEN** MP3 parts have downloaded and the app is signed out or the server is unreachable
- **THEN** playing the book queues the card MP3 paths and needs no network

#### Scenario: Resume and retry
- **WHEN** a sidecar part download is interrupted
- **THEN** it resumes from the partial with Range, completes only when the exact size matches,
  and failed parts can be retried

### Requirement: Sidecar integration tests
The repository SHALL include hermetic tests with a fake Audiobookshelf and fake or real ffmpeg,
a full-stack app test through the real sidecar handler, and env-gated read-only integration tests
against a deployed server/sidecar that never print credentials.

#### Scenario: Default test run
- **WHEN** `go test ./...` runs without server environment variables
- **THEN** all sidecar/app tests pass hermetically and real-server integration tests skip cleanly
