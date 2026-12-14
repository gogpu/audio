// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

package audio

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gogpu/audio/internal/pulse"
)

func defaultDriver() Driver { return NewPulseDriver() }

// PulseDriver sends float32 audio to PulseAudio or PipeWire's Pulse server.
// A failed stream stays stopped until Close and Open. The source must return
// promptly from ReadFloat32s and must not call Stop or Close from a read.
type PulseDriver struct {
	mu                          sync.Mutex
	session                     playbackSession
	open                        func(int, int, int) (playbackSession, error)
	opened                      bool
	rate, channels, targetBytes int
	block                       []float32
	interval, timeout           time.Duration
	stop, done                  chan struct{}

	state     sync.Mutex
	source    ReadFloat32er
	failure   error
	underruns atomic.Uint64
}

type playbackSession interface {
	Poll() (writableBytes int, underflow bool, err error)
	Write([]float32) error
	Close()
}

var _ Driver = (*PulseDriver)(nil)

// NewPulseDriver creates an unopened PulseAudio playback driver. Pass it to
// WithDriver to retain access to Err and Underruns during playback.
func NewPulseDriver() *PulseDriver { return &PulseDriver{} }

// Open connects to the default server with a target buffer length in ms.
func (d *PulseDriver) Open(sampleRate, channels, bufferSizeMs int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.opened {
		return errors.New("audio: PulseAudio device already open")
	}
	if sampleRate < 8000 || sampleRate > 384000 || channels < 1 || channels > 32 || bufferSizeMs < 1 || bufferSizeMs > 1000 {
		return errors.New("audio: invalid PulseAudio format or buffer size")
	}
	if d.open == nil {
		d.open = func(rate, ch, size int) (playbackSession, error) { return pulse.Open(rate, ch, size) }
	}
	d.rate, d.channels = sampleRate, channels
	frames := (sampleRate*bufferSizeMs + 999) / 1000
	d.targetBytes = frames * channels * 4
	stream, err := d.open(d.rate, d.channels, d.targetBytes)
	if err != nil {
		return err
	}
	d.session = stream
	d.block = make([]float32, min(frames, (sampleRate+99)/100)*channels)
	duration := time.Duration(bufferSizeMs) * time.Millisecond
	d.interval = min(4*time.Millisecond, max(time.Millisecond, duration/20))
	d.timeout = max(500*time.Millisecond, 3*duration)
	d.opened = true
	d.setFailure(nil)
	d.underruns.Store(0)
	return nil
}

// SetSource selects the PCM producer. A nil source produces silence.
func (d *PulseDriver) SetSource(src ReadFloat32er) {
	d.state.Lock()
	d.source = src
	d.state.Unlock()
}

// Err returns the most recent asynchronous playback error until the next
// successful Open. Server disconnection and stalled streams are reported.
func (d *PulseDriver) Err() error {
	d.state.Lock()
	defer d.state.Unlock()
	return d.failure
}

func (d *PulseDriver) setFailure(err error) {
	d.state.Lock()
	d.failure = err
	d.state.Unlock()
}

// Underruns counts distinct underflow positions reported by the server
// since Open. Multiple underruns between polls can appear as one.
func (d *PulseDriver) Underruns() uint64 { return d.underruns.Load() }

// Start starts pulling samples, reopening the stream after Stop.
func (d *PulseDriver) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.opened {
		return errors.New("audio: PulseAudio device not open")
	}
	if err := d.Err(); err != nil {
		return err
	}
	if d.stop != nil {
		return nil
	}
	if d.session == nil {
		stream, err := d.open(d.rate, d.channels, d.targetBytes)
		if err != nil {
			return err
		}
		d.session = stream
	}
	d.stop, d.done = make(chan struct{}), make(chan struct{})
	go d.run()
	return nil
}

// A newly started sink can accept the initial queue before its clock
// begins consuming it. PulseAudio's null sink may take two seconds.
// Filling the same grant over several polls is not a server refill.
type playbackWatch struct {
	last            time.Time
	remaining       int
	primed, running bool
}

func (w *playbackWatch) wrote(now time.Time, writable, written int) {
	if w.primed && writable > w.remaining {
		w.running = true
	}
	w.primed = true
	w.remaining = writable - written
	w.last = now
}

func (w *playbackWatch) stalled(now time.Time, timeout time.Duration) bool {
	if !w.running {
		timeout = max(timeout, 2500*time.Millisecond)
	}
	return now.Sub(w.last) > timeout
}

func (d *PulseDriver) run() {
	defer close(d.done)
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	watch := playbackWatch{last: time.Now()}
	for {
		n, underrun, err := d.session.Poll()
		if err != nil {
			d.setFailure(err)
			return
		}
		if underrun {
			d.underruns.Add(1)
		}
		// Accept only whole frames. Bound each refill so a slow source
		// cannot keep shutdown waiting for a large device buffer.
		samples := min(n, d.targetBytes) / (4 * d.channels) * d.channels
		if samples > 0 {
			if err = d.fill(samples); err != nil {
				d.setFailure(err)
				return
			}
			watch.wrote(time.Now(), n, samples*4)
		} else if watch.stalled(time.Now(), d.timeout) {
			d.setFailure(errors.New("audio: PulseAudio playback stalled"))
			return
		}
		select {
		case <-d.stop:
			return
		case <-ticker.C:
		}
	}
}

func (d *PulseDriver) fill(samples int) error {
	for samples > 0 {
		select {
		case <-d.stop:
			return nil
		default:
		}
		buf := d.block[:min(samples, len(d.block))]
		d.state.Lock()
		src := d.source
		d.state.Unlock()
		n := 0
		if src != nil {
			var err error
			n, err = src.ReadFloat32s(buf)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if n < 0 || n > len(buf) {
				return errors.New("audio: invalid sample count from source")
			}
		}
		clear(buf[n:])
		if err := d.session.Write(buf); err != nil {
			return err
		}
		samples -= len(buf)
	}
	return nil
}

// Stop waits for a pending source read and releases the playback stream.
// The source and its position are retained for the next Start.
func (d *PulseDriver) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopLocked()
	return nil
}

func (d *PulseDriver) stopLocked() {
	if d.stop != nil {
		close(d.stop)
		<-d.done
		d.stop, d.done = nil, nil
	}
	if d.session != nil {
		d.session.Close()
		d.session = nil
	}
}

// Close stops every read, drops queued audio and releases the device.
func (d *PulseDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopLocked()
	d.opened = false
	d.block = nil
	d.SetSource(nil)
	return nil
}
