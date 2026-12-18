# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.1] - 2026-12-18

### Added

- **Mozart example** — `examples/mozart` plays ten bars of the "Eine Kleine Nachtmusik" Allegro as a square
  wave through WASAPI (Casio watch style).
- **Public-API golden** — `tools/apigolden` freezes the module's exported surface as a re-runnable
  signature golden: the 14 identifiers rendered for the Windows WASAPI and the non-Windows null-driver
  builds (#8).

### Fixed

- **Bounded WAV chunk parsing** — `DecodeWAV` now bounds each declared chunk size by the bytes remaining
  before converting it to `int` (an unsigned 32-bit size above `MaxInt` wrapped on 32-bit targets and could
  produce invalid slice bounds) and keeps chunk-end and padding arithmetic inside the input range; truncated
  chunks and a missing pad byte at EOF are tolerated as before (#5, by @besmpl).

### Changed

- **Go 1.27 floor.** Requires Go 1.27 or newer (was Go 1.25). Go 1.25 is out of support since 1.27 shipped,
  1.26 leaves the support window when 1.28 ships (~Feb 2027), and one supported version keeps the CI matrix
  honest. `go.mod` moves to `go 1.27.0` (the `tools/` module follows), CI reads the Go version from `go.mod`
  with `GOTOOLCHAIN: local`, and the README requirements line follows. PATCH-level: the public interface is
  unchanged.
- `golang.org/x/sys` updated to v0.51.0 (was v0.46.0).
- Documentation: AGENTS.md and llms.txt added, README examples and star-history chart, and platform support
  statements across README, doc comments, AGENTS.md and CONTRIBUTING aligned with the shipped driver —
  WASAPI on Windows; CoreAudio (macOS) and PulseAudio (Linux) planned.

## [0.1.0] - 2026-05-10

### Added

- **WASAPI driver** (Windows) — Pure Go audio output via COM vtable (`syscall.SyscallN`). Shared mode, event-driven, AUTOCONVERTPCM. Same COM pattern as gogpu/wgpu DX12 backend. Zero CGO.
- **Audio Context** — singleton manager, configurable sample rate and channels. Auto-selects platform driver (WASAPI on Windows, NullDriver elsewhere).
- **Player** — `io.Reader` PCM stream playback with play/pause/stop/volume
- **Driver interface** — pull-model platform abstraction (`ReadFloat32er`). Background goroutine feeds hardware.
- **NullDriver** — testing and headless mode (discards output)
- **WAV decoder** — Pure Go, 8/16/24/32-bit PCM + 32-bit float, stereo, duration
- **Mixer** — multi-channel mixing, per-source + master volume, clamping
- **`internal/wasapi/`** — COM vtable structs (IMMDeviceEnumerator, IAudioClient, IAudioRenderClient), GUIDs, DLL procs
- **`examples/play_wav`** — generates and plays 440Hz sine wave
- 42 tests, 94.8% coverage, lint 0 issues (Windows/Linux/macOS)
