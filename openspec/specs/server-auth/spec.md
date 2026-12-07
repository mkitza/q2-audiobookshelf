# server-auth Specification

## Purpose

Signing in to an Audiobookshelf server and keeping that sign-in: both input paths (phone page and
on-device fields), credential storage, TLS policy, start-up authorization, and what the app shows
when the token dies or the server is unreachable.

## Requirements

### Requirement: First-run sign-in paths
With no stored credentials the app SHALL offer exactly two ways in: **Sign In from Your Phone**
(a `remote` row opening the QR page) and **Type It Here** (`field` rows for server address,
username, password). Auth tokens SHALL never be typed into the Q2 (the 64-byte `field` limit
cannot hold them); a token is entered on the phone page only.

#### Scenario: Fresh start shows both paths
- **WHEN** the app starts with no credentials file
- **THEN** the sign-in page shows the phone-page row and the field rows, and nothing else is browsable

#### Scenario: Token is not typable on-device
- **WHEN** the user wants to sign in with an API token
- **THEN** the phone page offers a token input, while the on-device fields accept only server, username, and password

### Requirement: Login is performed by the app
Both paths SHALL end with the app itself calling `POST /login` (the phone page posts its form to
the app, which relays to the server). On success the app SHALL store the response's `user.token`
and write `credentials`. Wrong credentials (401) SHALL produce a clear error on the page that
started the attempt.

#### Scenario: Phone page sign-in succeeds
- **WHEN** the phone page submits a valid server URL, username, and password
- **THEN** the app logs in server-side, writes credentials, and the sign-in page is replaced by the browse sections

#### Scenario: Wrong password
- **WHEN** the server answers 401 to the login attempt
- **THEN** the user sees a wrong-credentials message and may retry without losing what they typed

### Requirement: Login rate-limit handling
When the server rate-limits login attempts, the app SHALL retry once after a 5-second wait and
then stop, telling the user to wait, instead of hammering the server.

#### Scenario: Rate-limited login
- **WHEN** the server rate-limits the first login attempt
- **THEN** the app waits 5 seconds, retries once, and on a second failure stops with a wait message

### Requirement: Phone page protection
The phone page SHALL be served only while the QR page is open on the Q2, and SHALL be protected
by a per-run key shown in the `.state` file (`hold=1`, `addr`, `pin`) — a random PIN the user
confirms on both screens.

#### Scenario: Page closed stops serving
- **WHEN** the QR page is closed on the Q2
- **THEN** the phone page is no longer served

### Requirement: TLS and http policy
`https://` SHALL be verified against the bundled Mozilla CA roots. `http://` SHALL be accepted,
with the phone page and the signed-in banner stating once, plainly, that the password crosses the
network unencrypted and that https or an API token is preferred. The token alternative SHALL be
offered first in the phone page.

#### Scenario: Plain-http warning
- **WHEN** the user signs in to an `http://` server
- **THEN** the sign-in succeeds and a warning about unencrypted passwords is shown once, not on every interaction

#### Scenario: Invalid https certificate
- **WHEN** the server presents a certificate the Mozilla bundle does not trust
- **THEN** the request fails with a certificate error, not a silent downgrade

### Requirement: Credentials file
Credentials SHALL be stored atomically as JSON in `.audiobookshelf/credentials` with the server
URL, token, username, userId, and the chosen book library (`libraryId`, `libraryName`). Because
exFAT cannot keep the file private, the app's README and its sign-out row SHALL both tell the
user to use a dedicated non-admin Audiobookshelf user.

#### Scenario: Credentials survive a restart
- **WHEN** the app restarts after a successful sign-in
- **THEN** it reads `credentials` and goes straight to the browse sections without asking again

### Requirement: Start-up authorization
On start the app SHALL validate the stored token with `GET /api/authorize` in the background
while already serving local pages. A 401 SHALL return the user to the sign-in page with
"Signed out: log in again". A network error SHALL leave local sections (later: Downloaded,
Downloads) working and mark server-backed sections as unreachable with the reason.

#### Scenario: Expired token
- **WHEN** `/api/authorize` answers 401 at start
- **THEN** the app shows the sign-in page with the signed-out message and discards nothing else

#### Scenario: Server unreachable at start
- **WHEN** the server cannot be reached at start
- **THEN** the app still opens its local sections and server-backed sections explain the server is unreachable instead of hanging
