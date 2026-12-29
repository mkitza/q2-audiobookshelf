<p align="center">
  <img src="assets/logo.svg" alt="q2-audiobookshelf — Audiobookshelf for the Shanling Q2" width="960">
</p>

<p align="center">
  <a href="https://github.com/mkitza/q2-audiobookshelf/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/mkitza/q2-audiobookshelf?style=flat-square&amp;color=4f5bd5&amp;label=release"></a>
  <a href="LICENSE"><img alt="License: GPL-3.0-only" src="https://img.shields.io/badge/license-GPL--3.0--only-4f5bd5?style=flat-square"></a>
  <img alt="Go 1.22+" src="https://img.shields.io/badge/Go-1.22%2B-00ADD8?style=flat-square&amp;logo=go&amp;logoColor=white">
</p>

# q2-audiobookshelf

**Your Audiobookshelf library, offline on the Shanling Q2.**

q2-audiobookshelf is a Go client for [Audiobookshelf](https://www.audiobookshelf.org/) on the
Shanling Q2 running [Q2 Pod](https://github.com/DiamondBond/q2-pod). Browse your server, download
books to the card over Wi-Fi, and listen offline with Q2 Pod's own resume, speed memory and
chapters. Books that aren't on the card yet stream through a token-safe loopback relay.

## Why you'll like it

- **Offline first** — whole books land in the firmware's `Audiobooks/` folder and keep playing
  with the app stopped, Wi-Fi off, and across reboots.
- **Stream the rest** — undownloaded tracks play through a loopback relay; your Audiobookshelf
  token never reaches the player, queue files or logs.
- **Long books, handled** — built-in guards protect the Q2 from oversized single-file M4B indexes,
  and the optional `q2-audiomp3` sidecar serves long books as MP3 parts.
- **Small and self-contained** — one static Go binary, no third-party Go dependencies.
- **Phone-assisted** — sign in and manage libraries, sync and downloads from a QR code and PIN.
- **Progress that follows you** — Continue, chapters, in-track resume, and server sync that keeps
  pending positions when the network drops.

## Install

- **App Store:** once the q2-pod listing is merged, open **Library → App Store** on the Q2 and
  install **Audiobookshelf**.
- **From the card:** unzip the `audiobookshelf.zip` from the
  [latest release](https://github.com/mkitza/q2-audiobookshelf/releases/latest) at the card's root;
  it creates `.audiobookshelf/`, and the app appears under **Streaming**.

You need a Shanling Q2 running Q2 Pod with card apps (1.9.6 or newer for in-track resume) and an
Audiobookshelf 2.x server.

## First run

Scan the QR code to sign in from your phone, entering the server address and either an API token
or your password. You can also type the details on the Q2. Use a dedicated non-admin
Audiobookshelf user, and prefer HTTPS or an API token on `http://` LANs.

## Optional: MP3 sidecar for long books

`q2-audiomp3` runs beside a stock Audiobookshelf server and serves single-file M4B/M4A books as
MP3 parts when reachable under `/q2-audio/`. It needs read-only access to the audiobook mounts,
an ffmpeg binary, and a cache directory:

```sh
q2-audiomp3 -addr :8080 -abs http://audiobookshelf:80 \
  -root /audiobooks-en -root /audiobooks-de -cache /cache
```

## Documentation

- **[AGENTS.md](AGENTS.md)** — detailed behavior, architecture, card layout, and build/test/release
  reference
- **[PLAN.md](PLAN.md)** — design notes and roadmap
- **[CHANGELOG.md](CHANGELOG.md)** — release notes

## License

[GPL-3.0-only](LICENSE).