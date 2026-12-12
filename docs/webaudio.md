# Web Audio on js/wasm

In a browser, call `audio.NewContext()` directly from a click or key
handler. To prepare audio earlier, keep the driver so a gesture can resume it.

```go
func prepareAudio() (*audio.Context, *audio.WebAudioDriver, error) {
    driver := audio.NewWebAudioDriver()
    ctx, err := audio.NewContext(audio.WithDriver(driver))
    return ctx, driver, err
}
```

Check the returned error before using the context. Call `driver.Start()`
directly in the user gesture callback and check its error. Keep the Go
runtime alive while playing and call `ctx.Close()` on shutdown.

A successful start can leave the browser waiting for activation. Check
`driver.Suspended()` to show a play button. The driver leaves the source
untouched while suspended or interrupted. Check `driver.Err()` for asynchronous
failures. After a terminal failure, close the context and create another.
In a JS runtime without Web Audio, select `audio.WithDriver(&audio.NullDriver{})`
explicitly for headless use.

The driver accepts mono or stereo float32 PCM at 8–96 kHz and buffer
requests of 1–1000 ms, subject to browser support. It schedules four
blocks on the audio clock, with at least 128 frames each. When the graph
reports baseLatency, the queue covers at least two reported periods up to
the one-second request limit. This leaves time to refill on coarse output
clocks and can increase buffering on high-latency devices. Keep source
reads short and synchronous. Long main-thread work and throttled tabs
can exhaust the queue. `Underruns()` counts scheduler gaps.
`Stop()` cancels queued audio, so a restart continues from the next source
read. Closing disconnects the nodes and requests browser resource release
without blocking the event loop on a promise.

## Tests

Run the unit tests with Node installed. To also test a real Web Audio
graph, build the browser fixture and serve it on loopback.

```sh
GOOS=js GOARCH=wasm go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" ./...
out=$(mktemp -d)
GOOS=js GOARCH=wasm go test -c -o "$out/audio.test.wasm" .
cp testdata/webaudio.html "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/"
python3 -m http.server 8000 --bind 127.0.0.1 --directory "$out"
```

Open `http://127.0.0.1:8000/webaudio.html` in Chromium and click the
button. The fixture requires a silent sink. It checks for a suspended
source, a 440 Hz tone, silence after Stop, the tone after Start and
a closed context. See the browser console for frequency and RMS readings.
