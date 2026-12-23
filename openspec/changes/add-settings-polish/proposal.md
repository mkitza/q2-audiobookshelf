# Proposal: add-settings-polish

Milestone 0.5 of PLAN.md. Finishing the product: the Settings section users need, the one
automated behavior left (new books in followed series), diagnostics pages, documentation, and the
q2-pod listing PR.

## Why

Everything a user does daily works after 0.4; what's missing is control (sign out, library pick,
sync toggle) and the automation a series listener expects (new books download themselves). The
0.5 bar: the q2-pod listing PR goes up — one line in `sources.list` and one row in
`docs/apps.md`, nothing else.

## What Changes

- **Settings** section (7 of 8 sections used):
  - **Account** row (`<username> · <server host>`) and **Sign Out** (press twice; clears
    credentials and stream-cache bookkeeping, leaves downloads).
  - **Library** row: which ABS book library to browse, offered when the server has more than one.
  - **Sync Progress**: On (default) / Off — whether listening updates the server.
  - **New Books Auto-Download**: Off (default) / On — download new books in series you have
    downloaded before, checked at start and hourly.
  - **Manage from Your Phone**: the QR/phone page from anywhere.
  - **About**: app version, server version, card space used by the app's downloads.
- Sync Progress Off stops every position write (PATCH and batch); downloads still work.
- Auto-download adds new books in followed series to the sync set, subject to the same
  permission, free-space and guard-rail checks as manual selection.
- Log and Details pages surfacing the app's log and state for troubleshooting.
- README, CHANGELOG; the q2-pod listing PR (sources.list line above `[Games]` + docs/apps.md row).

## Capabilities

### New Capabilities

- `settings`: the Settings section's rows and the behaviors behind them (sign out, library
  choice, phone management, About).

### Modified Capabilities

- `position-sync`: adds the Sync Progress switch — Off stops all position writes (ADDED
  requirement; the on-by-default behavior from add-playback-sync is unchanged).
- `download-sync`: adds auto-download of new books in followed series (ADDED requirement; all
  engine behavior from add-download-sync is unchanged).

## Impact

- `config.json` gains the settings; the settings UI joins the wheel-selected main menu list (7 of 8 items used).
- The auto-download check reuses the sync engine's plan path (no second engine).
- Repo/product work (not spec behavior): README, CHANGELOG, the listing PR text and its
  "not yet tried on a Q2" honesty per q2-pod's contribution rules.
