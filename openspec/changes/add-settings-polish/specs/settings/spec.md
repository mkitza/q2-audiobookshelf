# Spec Delta

## Purpose

The Settings section: account and sign-out, which book library to browse, the phone page from
anywhere, and the About facts a troubleshooting user needs.

## ADDED Requirements

### Requirement: Settings section rows
The app SHALL add a **Settings** section (the 7th of at most 8) with rows: Account
(`<username> · <server host>`), Sign Out, Library (when the server has more than one book
library), Sync Progress, New Books Auto-Download, Manage from Your Phone, and About. When the
server has exactly one book library, the Library row SHALL be absent.

#### Scenario: Settings section layout
- **WHEN** a signed-in user opens Settings on a server with two book libraries
- **THEN** all rows appear including Library; on a single-library server the Library row is absent

### Requirement: Sign out
Sign Out SHALL require a second press to confirm. On confirmation the app SHALL clear
`credentials` and stream-cache bookkeeping, leave downloaded books and their records untouched,
and return to the sign-in page.

#### Scenario: Sign out clears credentials only
- **WHEN** the user presses Sign Out twice
- **THEN** the next start shows the sign-in page, downloaded books remain on the card and in Downloaded

### Requirement: Library choice
When the server has more than one `mediaType == "book"` library, the Library row SHALL list them
and the choice SHALL be stored in `credentials` (`libraryId`, `libraryName`), refetching the
browse sections for the new library at once.

#### Scenario: Switch libraries
- **WHEN** the user picks a different book library
- **THEN** the browse sections immediately show the chosen library's books and the choice survives a restart

### Requirement: Manage from Your Phone
The Settings section SHALL offer the QR/phone page (the same key + PIN protected page as
sign-in), reachable at any time while signed in — where the user can also see the sync queue on a
screen bigger than two inches.

#### Scenario: Phone page from Settings
- **WHEN** the user opens Manage from Your Phone
- **THEN** the QR page shows the address and PIN and the phone page is served while it stays open

### Requirement: About facts
The About row SHALL show the app version, the server's version (`serverSettings.version`), and
the card space the app's downloads occupy.

#### Scenario: About reflects the server
- **WHEN** the user opens About while signed in
- **THEN** the server version matches the server's own settings and the space figure matches the sum of downloaded book sizes
