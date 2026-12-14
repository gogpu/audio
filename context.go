// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"fmt"
	"io"
	"sync"
)

const defaultBufferSizeMs = 20

const (
	defaultSampleRate = 44100
	defaultChannels   = 2
)

// Context manages audio output for an application. It owns the platform
// audio device and coordinates player lifecycle and mixing. Typically
// one Context exists per application.
//
// The driver uses a pull model: a background goroutine inside the driver
// reads PCM data from the Mixer via ReadFloat32s and feeds it to the
// hardware. NewContext starts the driver; Context.Close stops it.
type Context struct {
	mu         sync.Mutex
	sampleRate int
	channels   int
	driver     Driver
	mixer      *Mixer
	closeOnce  sync.Once
	closeErr   error
	running    bool
}

// Option configures the audio context during construction.
type Option func(*Context)

// WithSampleRate sets the audio sample rate in Hz. Default is 44100.
func WithSampleRate(rate int) Option {
	return func(c *Context) {
		if rate > 0 {
			c.sampleRate = rate
		}
	}
}

// WithChannels sets the number of output channels. Default is 2 (stereo).
func WithChannels(ch int) Option {
	return func(c *Context) {
		if ch > 0 {
			c.channels = ch
		}
	}
}

// WithDriver sets a specific audio driver. If not set, NullDriver is used
// until platform drivers are implemented.
func WithDriver(d Driver) Option {
	return func(c *Context) {
		c.driver = d
	}
}

// NewContext creates an audio context, opens the audio device, and starts
// playback. The driver pulls audio data from the internal Mixer, which
// sums all active players.
func NewContext(opts ...Option) (*Context, error) {
	c := &Context{
		sampleRate: defaultSampleRate,
		channels:   defaultChannels,
		mixer:      NewMixer(),
	}

	for _, opt := range opts {
		opt(c)
	}

	if c.driver == nil {
		c.driver = defaultDriver()
	}

	if err := c.driver.Open(c.sampleRate, c.channels, defaultBufferSizeMs); err != nil {
		return nil, fmt.Errorf("audio: failed to open driver: %w", err)
	}

	// Wire the mixer as the driver's audio source.
	c.driver.SetSource(c.mixer)

	if err := c.driver.Start(); err != nil {
		// Clean up on start failure.
		_ = c.driver.Close() // best-effort
		return nil, fmt.Errorf("audio: failed to start driver: %w", err)
	}

	c.running = true
	return c, nil
}

// Close stops all players and releases the audio device. Concurrent
// callers wait for the same driver shutdown.
func (c *Context) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		running := c.running
		c.running = false
		c.mu.Unlock()
		if running {
			c.mixer.stopAll()
			c.closeErr = c.driver.Close()
		}
	})
	return c.closeErr
}

// NewPlayer creates a player from a PCM audio stream. The reader should
// provide interleaved float32 PCM samples encoded as little-endian bytes
// (4 bytes per sample, same layout as WAVDecoder.Read output) at the
// context sample rate and channel count. If src also implements
// ReadFloat32er, playback uses its float samples directly. Readers must
// return promptly. A (0, nil) read yields until the next callback.
// A closed context or nil source produces a permanently stopped player.
func (c *Context) NewPlayer(src io.Reader) *Player {
	p := &Player{
		ctx:    c,
		src:    src,
		volume: 1.0,
	}

	c.mu.Lock()
	if c.running && src != nil {
		c.mixer.AddSource(p)
	} else {
		p.finish()
	}
	c.mu.Unlock()

	return p
}

// PlayWAV decodes WAV data and starts playback immediately.
// Mono and stereo audio are converted to the context layout and rate
// (8–192 kHz). Mono feeds both channels. Stereo is averaged for mono.
// Other layouts must already match. Returns the player for playback control.
func (c *Context) PlayWAV(data []byte) (*Player, error) {
	dec, err := DecodeWAV(data)
	if err != nil {
		return nil, err
	}
	src, err := newWAVPlayback(dec, c.sampleRate, c.channels)
	if err != nil {
		return nil, err
	}
	p := c.NewPlayer(src)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return nil, io.ErrClosedPipe
	}
	p.playing = true
	return p, nil
}

// SampleRate returns the context's configured sample rate.
func (c *Context) SampleRate() int {
	return c.sampleRate
}

// Channels returns the context's configured channel count.
func (c *Context) Channels() int {
	return c.channels
}
