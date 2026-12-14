# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- **Go 1.27 floor.** Requires Go 1.27 or newer (was Go 1.25). Go 1.25 is out of support since 1.27 shipped,
  1.26 leaves the support window when 1.28 ships (~Feb 2027), and one supported version keeps the CI matrix
  honest. `go.mod` moves to `go 1.27.0` (the `tools/` module follows), CI reads the Go version from `go.mod`
  with `GOTOOLCHAIN: local`, and the README requirements line follows. PATCH-level: the public interface is
  unchanged.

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
