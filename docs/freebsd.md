# FreeBSD playback

FreeBSD builds use `NullDriver` by default. On amd64 and arm64, opt in to
the same PulseAudio driver as Linux with `-tags=gogpu_pulse`. Install the
[PulseAudio port](https://github.com/freebsd/freebsd-ports/blob/main/audio/pulseaudio/pkg-plist)
and start a PulseAudio-compatible server before opening the device. The
loader tries `libpulse.so.0` first, then `/usr/local/lib/libpulse.so.0`.

## Build without cgo

Run this in your app's module. Use the same flags for tests.

```sh
CGO_ENABLED=0 go build -tags=gogpu_pulse \
  -gcflags=github.com/go-webgpu/goffi/internal/fakecgo=-std ./...
```

[goffi v0.6.8](https://github.com/go-webgpu/goffi/blob/v0.6.8/internal/fakecgo/freebsd.go)
requires the package-specific compiler flag to export `environ` and
`__progname` for libc. Scope it to that package only. The binary loads
libpulse at runtime and needs no PulseAudio headers.

With the tag, `audio.NewContext()` opens the default PulseAudio output.
To inspect `Err()` and `Underruns()`, retain `d := audio.NewPulseDriver()`
and pass `audio.WithDriver(d)` to `NewContext`. If the server disappears,
close the context and create another after service returns.

## Validation

The driver and its tests have been cross-compiled for both architectures.
Native playback remains unverified. On FreeBSD, set `PULSE_SERVER` to an
isolated server with a test sink and run this from the audio repository.

```sh
GOGPU_AUDIO_TEST_PULSE=1 CGO_ENABLED=0 go test -count=1 -v \
  -tags=gogpu_pulse -gcflags=github.com/go-webgpu/goffi/internal/fakecgo=-std \
  -run '^TestPulsePlayback$' .
```

This test streams silence and checks frame progress. Verify audible output
separately with a known clip.
