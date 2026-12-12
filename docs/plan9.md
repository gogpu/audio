# Plan 9 playback

Plan 9 keeps the null driver by default. Select `audio.NewPlan9Driver()` in Plan 9 code only if the process namespace already provides a writable, functioning `/dev/audio`. Device I/O can block indefinitely. Applications that need a shutdown deadline should keep the default or supply a driver with an appropriate cancellation mechanism.

## Device contract

The [Plan 9 audio(3) manual](https://9p.io/sources/plan9/sys/man/3/audio) describes interleaved stereo with the left channel first and signed 16-bit little-endian samples. The default rate is 44,100 Hz. The driver assumes that rate is active. It does not inspect or change the volume controls, reconfigure the rate, bind devices or resample audio. Confirm the rate before opening the device.

```go
// In a file ending in _plan9.go
driver := audio.NewPlan9Driver()
ctx, err := audio.NewContext(
    audio.WithDriver(driver),
    audio.WithSampleRate(44100),
    audio.WithChannels(2),
)
if err != nil {
    return err
}
// Retain ctx and driver until playback ends.
```

The mixer supplies normalized float32 samples. The driver converts each sample to PCM16 with saturation. NaNs become silence. The device controls the playback pace. A 20 ms block holds 882 stereo frames or 3,528 bytes. When opening the driver directly, choose a block duration from 1 to 1,000 ms. The worker caps individual transfers at 20 ms and retries short writes from the first unwritten byte. This limit controls transfer size only.

## Lifecycle and failure handling

- `NewContext` starts output. Opening a missing or busy device returns an error.
- `driver.Stop()` waits for pending work and keeps the device and source. `driver.Start()` resumes playback. The device may still hold queued audio after Stop.
- Check `driver.Err()` for read and write failures. A failed worker remains stopped. Call `ctx.Close()`, handle the returned error and create a fresh context when the device is available.
- Sources must return promptly and avoid lifecycle calls inside reads. Closing waits for active I/O before releasing the descriptor. [Go's Plan 9 file implementation](https://go.dev/src/os/file_plan9.go) has no write deadlines or guaranteed cancellation of pending writes. A stalled device can therefore delay Stop or Close indefinitely.

## Validation

Host tests use in-memory writers. They exercise PCM byte order, clipping, short writes, error reporting, repeated starts and shutdown during active reads and writes. No test requires an audio device.

```sh
go test -race ./internal/plan9audio
for arch in 386 amd64 arm; do
    GOOS=plan9 GOARCH="$arch" CGO_ENABLED=0 go build ./...
    GOOS=plan9 GOARCH="$arch" CGO_ENABLED=0 go vet ./...
done
```

Native device timing and audibility remain unverified. On a dedicated Plan 9 machine, confirm the active sample rate, play a known stereo clip at a safe volume, verify channel order and speed, then exercise Stop, Start and Close.
