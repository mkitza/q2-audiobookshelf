# Spec Delta

## Purpose

Adds one trigger to the download-sync engine from add-download-sync — auto-download of new books
in followed series. All engine behavior from add-download-sync is unchanged.

## ADDED Requirements

### Requirement: Auto-download new books in followed series
With Settings' New Books Auto-Download On (default Off), the app SHALL check at start and hourly
for books newly added to any series from which the user has already downloaded at least one book,
and SHALL add such new books to the sync set automatically. Auto-added books SHALL pass through
the same permission, free-space, codec and M4B-length guard rails as manually selected books; a
book the guard rails refuse SHALL be skipped, not silently forced.

#### Scenario: New book in a followed series
- **WHEN** the server gains a new book in a series the user has downloaded from, with auto-download On
- **THEN** the book is added to the sync set and downloads with the next Start (or immediately if the queue is running)

#### Scenario: Guard rails still apply
- **WHEN** an auto-discovered book is over the card's free space or holds unplayable codecs
- **THEN** the ordinary guard-rail behavior applies and nothing is downloaded against it
