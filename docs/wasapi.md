# Direct WASAPI playback on Windows

Use `audio.NewWASAPIDriver()` in Windows-specific code to supply interleaved float32 PCM directly. The driver is also the Windows default for `audio.NewContext`. An application that already mixes its own audio can skip the context.

```go
func playPCM(src audio.ReadFloat32er, done <-chan struct{}) error {
    d := audio.NewWASAPIDriver()
    if err := d.Open(48000, 2, 20); err != nil {
        return err
    }
    d.SetSource(src)
    if err := d.Start(); err != nil {
        return errors.Join(err, d.Close())
    }

    poll := time.NewTicker(100 * time.Millisecond)
    defer poll.Stop()
    for {
        select {
        case <-done:
            closeErr := d.Close()
            return errors.Join(d.Err(), closeErr)
        case <-poll.C:
            if err := d.Err(); err != nil {
                return errors.Join(err, d.Close())
            }
        }
    }
}
```

The example uses `errors`, `time` and `github.com/gogpu/audio`. Use a Windows filename suffix or build constraint.

## Buffer and source

- Windows chooses the endpoint buffer size in [shared event-driven mode](https://learn.microsoft.com/en-us/windows/win32/api/audioclient/nf-audioclient-iaudioclient-initialize). The duration argument to `Open` is a nonnegative hint. The driver requests the engine period and allocates scratch space for the returned capacity, up to 16 MiB.
- `Open` does not read the source. `Start` fills the available space [before starting](https://learn.microsoft.com/en-us/windows/win32/api/audioclient/nf-audioclient-iaudioclient-start). The first read can occur before `Start` returns.
- Return a sample count, including all channels. A short read or `io.EOF` pads the remainder with silence. EOF does not stop the stream. A nil source supplies silence. Other read errors end playback. A replacement source takes effect on a subsequent read.
- Return promptly. Do not retain the slice or call lifecycle methods from a read. A blocked source can delay startup, pause and shutdown. Use a separate producer for file or network I/O.
- `Stop` waits for an in-flight read and pauses the endpoint. `Start` resumes queued audio. Repeated starts or stops have no additional effect.

## Endpoint loss

All native calls use one locked OS thread, including [buffer acquisition and release](https://learn.microsoft.com/en-us/windows/win32/api/audioclient/nf-audioclient-iaudiorenderclient-getbuffer) and [COM teardown](https://learn.microsoft.com/en-us/windows/win32/api/combaseapi/nf-combaseapi-coinitializeex). During playback, an event timeout also probes the current padding. Native failures and a buffer that stays full for over two seconds terminate playback. While stopped, endpoint changes may only surface at the next start.

`Err` retains the terminal error through `Close`. A new open attempt resets it. `Close` waits for source reads and thread cleanup, reports teardown errors separately and is idempotent. To recover from device removal, close, reopen and reattach the source. The driver does not migrate active streams between output devices.
