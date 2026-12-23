# Tasks

## 1. Queue writer

- [x] 1.1 Implement `.urls` queue writing (header with `start=<i>` and `now=1`, one line per track, card paths for downloaded tracks, relay URLs for the rest, seq `<unix-ms>-<n>`, temp+rename) and verify a unit test asserts the exact file content for play-from-start, continue-at-4, and a mixed downloaded/streamed book
- [x] 1.2 Wire Play / Play from start / Continue / chapter press on the book and downloaded-book pages to the queue writer, and verify each intent produces the expected `start=<i>`
- [x] 1.3 Add `more=playing <title>` to q2app and verify the op name and title fit the 15-byte limits

## 2. Relay

- [x] 2.1 Implement `internal/relay` on `127.0.0.1:<port>` (free port at first run, persisted in `config.json`) serving `/s/<itemId>/<index>` by proxying the server route with the Bearer header and passing Range through — verify with httptest: a Range request reaches the server route and the response streams intact
- [x] 2.2 Verify no token appears in any queue file, relay URL, or log line, with a test that scans all three while a stream is active
- [x] 2.3 Keep the app alive while a relay stream is active (idle-exit hold) and verify the idle timer does not fire during one

## 3. Position mapping

- [x] 3.1 Implement the `.now` reader (change-driven parse, CRLF/short/garbage tolerance, foreign-seq ends the session) and verify unit tests cover each malformed case from the plan
- [x] 3.2 Implement the book-time mapping (`tracks[n].startOffset + sec`) with the `progress.json` record, and verify unit tests at track boundaries: 0, exact offsets, past-end, and the track containing a boundary second
- [x] 3.3 Implement finished detection (last track's end within 30 s → `isFinished: true`) and verify with a fixture sequence

## 4. Server sync

- [x] 4.1 Implement the PATCH policy (pause / track change / stop / ≤ every 60 s while playing) and verify a fake-server test counts the expected number of PATCHes for a scripted listen
- [x] 4.2 Implement the pending store (one per book, latest wins, 64 cap) and the batch flush at start-up and hourly, and verify a test flushes accumulated positions in one batch request
- [x] 4.3 Implement Continue (server vs local, newest `lastUpdate`/`updatedAt` wins, local-wins when the clock is unset, first-track-not-downloaded → relay or `N tracks not downloaded`) and verify each branch with fixtures

## 5. Playing page

- [x] 5.1 Implement the `playing` page (Download/Remove by state, Mark as Finished, Chapters, `Bookshelf · 43%` place row) and verify the reply from a scripted playing state

## 6. Streaming fixes found on the Q2

- [x] 6.1 Add `player=1` to q2app and, when a play intent starts inside a track, write a `seek <ms>` request to the player capability once `.now` confirms the queue plays, with a fresh request seq per attempt, no pre-seek progress writes and a give-up window; verify with player tests
- [x] 6.2 Add the loopback `/cover/<itemId>` relay route (400 px JPEG, Bearer token server-side, bad ids refused) and put its tokenless URL in each queue line's cover field; verify with relay and play-intent tests including the no-token scan
- [x] 6.3 Fix the stall guard boundary race and make the paused-player relay test hold the relay in backpressure reliably

## 7. On-device check

- [ ] 7.1 On a Q2: play a downloaded book, reboot mid-book and verify resume; play a partly-downloaded book and verify streamed + downloaded tracks mix in one queue; stop the app mid-stream and verify `addon_wake` keeps it playing; verify the server's web app shows the same position after a listen

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result.
