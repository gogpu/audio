# iOS playback

The default driver on `ios/arm64` and `ios/amd64` uses the same
[Audio Queue Services](https://developer.apple.com/documentation/audiotoolbox/audioqueuenewoutput(_:_:_:_:_:_:_:))
implementation as macOS. The host owns the app-wide
[AVAudioSession](https://developer.apple.com/documentation/avfaudio/avaudiosession).
Device and simulator playback still need verification.

## Build

These checks compile the library packages without an Apple SDK or a C compiler.

```sh
GOOS=ios GOARCH=arm64 CGO_ENABLED=0 go build . ./internal/coreaudio
GOOS=ios GOARCH=amd64 CGO_ENABLED=0 go build . ./internal/coreaudio
```

Use macOS and Xcode for the app. The Go audio package has no C source or
`import "C"`. An iOS app still needs external linking, the SDK for its
destination and, for a physical device, code signing. Leave cgo enabled for
the host build. A Go package archive alone cannot run on an iPhone.
Build separately for the device and simulator even on an arm64 Mac.

## Host bridge

One option is to wrap the audio package in a small Go package for
[gomobile bind](https://pkg.go.dev/golang.org/x/mobile/cmd/gomobile).
The example below plays a mono or stereo WAV from the beginning. It copies
the bytes because the decoder retains them after the host call returns.

```go
package playback

import (
    "bytes"

    "github.com/gogpu/audio"
)

type Playback struct {
    ctx    *audio.Context
    driver *audio.CoreAudioDriver
    player *audio.Player
}

func NewPlayback(wav []byte) (*Playback, error) {
    src, err := audio.DecodeWAV(bytes.Clone(wav))
    if err != nil {
        return nil, err
    }
    driver := audio.NewCoreAudioDriver()
    ctx, err := audio.NewContext(audio.WithDriver(driver),
        audio.WithSampleRate(src.SampleRate()), audio.WithChannels(src.Channels()))
    if err != nil {
        return nil, err
    }
    p := ctx.NewPlayer(src)
    p.Play()
    return &Playback{ctx, driver, p}, nil
}

func (p *Playback) Interrupt() error {
    p.player.Pause()
    return p.driver.Stop()
}

func (p *Playback) Resume() error {
    if err := p.driver.Start(); err != nil {
        return err
    }
    p.player.Resume()
    return nil
}

func (p *Playback) Check() error { return p.driver.Err() }
func (p *Playback) Close() error { return p.ctx.Close() }
```

Save the wrapper in `./playback` in your app's Go module. Use a revision of
`github.com/gogpu/audio` that includes the iOS driver. With matching
`gomobile`, `gobind` and `golang.org/x/mobile/bind` versions, run
`gomobile bind -target=ios,iossimulator -o Playback.xcframework ./playback`.
Add the resulting framework to your Xcode app and use the generated header
for Swift names. Keep a strong reference to the playback object and
serialize its lifecycle calls on a control queue.

## Session lifecycle

1. Configure the category and mode for your app. Activate the session just
   before starting playback. For example, a game that mixes with other apps
   and respects silent mode can use the following Swift calls from a throwing
   function after importing `AVFAudio`.

   ```swift
   let session = AVAudioSession.sharedInstance()
   try session.setCategory(.ambient, mode: .default)
   try session.setActive(true)
   ```

2. After successful activation, call `NewPlayback`. Keep the desired playback
   state in your host. Call `Check()` periodically to detect asynchronous
   queue errors.
3. On a [system interruption](https://developer.apple.com/documentation/avfaudio/handling-audio-interruptions),
   call `Interrupt`. Observe `didBecomeInactiveNotification` and
   `resumptionRecommendationNotification` on iOS 27 and later, or
   `interruptionNotification` on earlier systems.
   Resume only when the system recommends it and the user still wants playback.
   Reactivate the session before calling `Resume`. If activation or startup
   fails, stay paused until a later request. The driver primes buffers before
   starting, so the example keeps the player paused during that step.
4. On [headphone removal](https://developer.apple.com/documentation/avfaudio/responding-to-audio-route-changes),
   pause to avoid unexpectedly switching to the speaker. Stop before
   deliberately deactivating the session. Stop discards queued samples, so
   resumption may skip a small amount of audio.
5. If `Check()` reports a failure, close the object and create a new one
   after the session is available. After a [media services reset](https://developer.apple.com/documentation/avfaudio/avaudiosession/mediaserviceswereresetnotification),
   discard the old playback object even if closing it reports an error.
   Restore the category and mode. Wait for a user action before activating
   and creating a new playback object. This example restarts the WAV.
6. Call `Close` when finished. The host can deactivate the session when no
   other app audio needs it.

## Verify on Apple hardware

Play a known stereo clip on a simulator and a physical device. Verify both
channels, background and foreground transitions, an incoming call, unplugging
headphones, and reopening after Reset Media Services in the developer settings.
Confirm silence while paused and check for duplicate playback after resuming.
`TestInterruptedPlaybackRetry` exercises queue replacement with a fake device.
It cannot verify audio delivery or session notifications.
