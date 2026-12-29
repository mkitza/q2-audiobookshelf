# Tasks: add-mp3-sidecar

- [x] 1. Shared planner `internal/mp3parts` with chapter splitting, fixed-part fallback, coverage
      and size estimates; unit tests.
- [x] 2. Sidecar HTTP service `internal/sidecar` and binary `cmd/q2-audiomp3` with Bearer token
      validation, root path safety, ffmpeg encode, atomic cache, singleflight, bounded concurrency,
      pruning, Range/HEAD, plan endpoint and tests.
- [x] 3. ABS client/store sidecar routes (plan, HEAD size, Range stream) with Bearer-only auth
      and token redaction.
- [x] 4. `BookRecord` derived MP3 parts (`PlayTracks`, `CardSingleFile`, plan/refresh handling)
      and unit tests.
- [x] 5. Q2 playback wiring: virtual MP3-part queue via relay, chapters/Continue/seek/Revive
      offsets, long-M4B guards bypassed in MP3 mode.
- [x] 6. Q2 download wiring: plan/free-space/progress over parts, exact sizes via HEAD,
      resumable download, MP3 card layout, local offline playback, long-M4B guard bypass, tests.
- [x] 7. Hermetic full-stack app test through the real sidecar handler and env-gated read-only
      integration tests for the sidecar.
- [x] 8. Documentation: README, PLAN non-goals/limits, CHANGELOG, OpenSpec change/spec deltas.
- [x] 9. Deployment: sidecar service/container and `/q2-audio/` reverse-proxy route on anna
      (kept separate from this code change).
