# Host-driven output

Use `github.com/gogpu/audio/host` when your application or embedding
runtime already owns an output callback. The host supplies the clock,
device and interleaved float32 buffer. This adapter opens no speakers,
spawns no worker and does not add native audio support to WASI or BSD.

```go
func prepare(pcm io.Reader) (*audio.Context, func([]float32) (int, error), error) {
    output := host.New(48000, 2)
    ctx, err := audio.NewContext(
        audio.WithDriver(output),
        audio.WithSampleRate(48000),
        audio.WithChannels(2),
    )
    if err != nil {
        return nil, nil, err
    }
    ctx.NewPlayer(pcm).Play()
    return ctx, output.Callback, nil
}
```

Provide little-endian interleaved float32 PCM at the same rate and
channel count. Register the returned function with your host and call it
once per output block. A stereo block of 256 frames needs 512 float32
samples. The mixer and driver do no resampling or channel conversion.
`NewContext` rejects a format that differs from the one passed to `host.New`.

The callback returns the number of valid **samples** and any source error.
The rest of the slice is silent. Submit the whole block to maintain the
clock, even on a short read. An invalid buffer length, invalid source
count or concurrent pull produces a silent block and an error. Each
invocation needs its own writable slice. The adapter allocates no memory
in the callback. The mixer and players can allocate on the first pull
and on larger blocks. Use fast in-memory readers for time-sensitive audio.

Keep the driver if you need `Stop` and `Start`. Before starting, while
stopped and after closing, valid callbacks return silence and zero
samples. Stop and Close wait for a running source read. Never call
either from that read. Unregister the host callback before reusing the
driver, and call `ctx.Close()` when finished.
