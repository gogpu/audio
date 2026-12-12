# Android arm64 playback preview

The default driver on Android arm64 uses the NDK's [AAudio API](https://developer.android.com/ndk/guides/audio/aaudio/aaudio). Plan for API level 29 or later and an arm64 process. Other Android architectures still use the null driver. The [goffi Android port](https://github.com/go-webgpu/goffi/blob/v0.6.8/docs/ANDROID.md) is a preview. Physical-device startup, playback and route changes still need validation. A cross-build alone cannot establish compatibility.

## App integration

Let the host app decide when to play. For example, start from the Play button once the activity has [audio focus](https://developer.android.com/media/optimize/audio-focus). The driver has no gesture detector and does not request focus, manage a foreground service or receive activity events. Apps targeting API 35 or newer need to be the top app or run a foreground service to request focus. Handle a denied request before starting audio.

On Android arm64, keep a reference to the driver if you need to detect asynchronous failures.

```go
driver := audio.NewAAudioDriver()
ctx, err := audio.NewContext(
    audio.WithDriver(driver),
    audio.WithSampleRate(48000),
    audio.WithChannels(2),
)
if err != nil {
    return err
}
// Keep ctx and driver with your playback state.
```

- NewContext starts playback. Pass interleaved float32 samples at the configured rate and channel count. AAudio may adjust the buffer size. An incompatible stream format fails Open.
- Serialize lifecycle calls in the host. For a temporary pause, call driver.Stop and later driver.Start after regaining focus. Stop releases the stream and discards any pending tail. Start reopens the current default route and retains the mixer. Close the context when playback ends.
- Check driver.Err from your app loop or lifecycle handler. A headset removal or Bluetooth switch can disconnect a stream. On failure the worker requests stop and closes the stream. Close the old context, handle any cleanup error and create a new context and players on an available route. There is no automatic switch or position recovery.
- Return promptly from source reads. Never call Stop or Close inside a source read. Shutdown waits for the active read and write to finish.

The driver loads libaaudio.so via goffi and uses no native callbacks. [AAudioStream_write](https://developer.android.com/ndk/reference/group/audio#aaudiostream_write) uses a zero timeout and accepts frame counts. The worker sends at most 10 ms per write, retries unaccepted frames in order, and waits 1 ms on zero progress. It reports a stall after more than 500 ms without progress or three requested buffer durations, whichever is longer. This polling path makes no low-latency guarantee.

## Validation

Host tests exercise partial writes, route loss, shutdown, retries and source errors using a simulated stream.

```sh
go test -race ./internal/aaudio
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go test -c -o audio.test .
```

On an authorized API 29+ arm64 test device, run the test binary in a location where the host permits execution and audio output. The opt-in test pulls stereo silence twice and checks progress after reopening.

```sh
GOGPU_AUDIO_TEST_AAUDIO=1 ./audio.test -test.run '^TestAAudioPlayback$' -test.v
```

Also check real media in a foreground app. Verify stereo orientation, pause and resume, focus loss, switching between headphones and speaker, and recovery from an unavailable route. Record the device, API level, Go version and output route with the result. Silent writes do not verify audibility.
