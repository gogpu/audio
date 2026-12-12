// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

// Package host connects an audio.Context to an application-owned output
// callback. The host supplies the playback clock, buffer and device.
package host

import (
	"errors"
	"sync"

	"github.com/gogpu/audio"
)

var (
	// ErrFormat indicates an invalid configuration or a host format mismatch.
	ErrFormat = errors.New("audio/host: incompatible output format")
	// ErrOpen indicates a second Open without an intervening Close.
	ErrOpen = errors.New("audio/host: driver already open")
	// ErrClosed indicates an attempt to start a closed driver.
	ErrClosed = errors.New("audio/host: driver not open")
	// ErrBuffer indicates an output slice containing a partial frame.
	ErrBuffer = errors.New("audio/host: incomplete output frame")
	// ErrBusy indicates that another callback or control operation has the driver.
	ErrBusy = errors.New("audio/host: concurrent callback or control operation")
	// ErrCount indicates an invalid sample count returned by the source.
	ErrCount = errors.New("audio/host: invalid source sample count")
)

// Driver adapts an audio.ReadFloat32er to a host-driven pull loop. Create
// it with New and pass it to audio.WithDriver. Do not copy it after use.
type Driver struct {
	rate, channels int
	pull           sync.Mutex // fences source reads without holding the state lock
	mu             sync.Mutex
	open, running  bool
	source         audio.ReadFloat32er
}

var _ audio.Driver = (*Driver)(nil)

// New records the host's required sample rate in Hz and channel count.
// Open checks both when audio.NewContext configures the driver.
func New(sampleRate, channels int) *Driver {
	return &Driver{rate: sampleRate, channels: channels}
}

// Open checks the mixer format against the host. The positive buffer size
// is a hint only. The host chooses the number of whole frames in each call.
func (d *Driver) Open(sampleRate, channels, bufferSizeMs int) error {
	if sampleRate <= 0 || channels <= 0 || bufferSizeMs <= 0 || sampleRate != d.rate || channels != d.channels {
		return ErrFormat
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.open {
		return ErrOpen
	}
	d.open = true
	return nil
}

// SetSource selects the input on an open driver. In-flight reads
// keep their existing source. A nil source produces silence.
func (d *Driver) SetSource(src audio.ReadFloat32er) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.open {
		d.source = src
	}
}

// Start allows callbacks to pull samples. It does not create a goroutine.
func (d *Driver) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.open {
		return ErrClosed
	}
	d.running = true
	return nil
}

// Callback fills dst with interleaved float32 PCM. It returns the number
// of valid samples (not frames) and any source error. Short reads leave a
// silent tail. Before Start, after Stop or Close, or without a source, it
// returns silence and (0, nil). Overlapping callbacks never wait on a read.
//
// The host owns dst and must provide distinct storage to concurrent calls.
// The source must return promptly and must not call Stop or Close itself.
func (d *Driver) Callback(dst []float32) (int, error) {
	clear(dst)
	if len(dst) == 0 {
		return 0, nil
	}
	if d.channels <= 0 || len(dst)%d.channels != 0 {
		return 0, ErrBuffer
	}
	if !d.pull.TryLock() {
		return 0, ErrBusy
	}
	defer d.pull.Unlock()
	if !d.mu.TryLock() {
		return 0, ErrBusy
	}
	running, source := d.running, d.source
	d.mu.Unlock()
	if !running || source == nil {
		return 0, nil
	}
	// Do not expose capacity beyond the host's requested output slice.
	n, err := source.ReadFloat32s(dst[:len(dst):len(dst)])
	if n < 0 || n > len(dst) || n%d.channels != 0 {
		clear(dst)
		return 0, ErrCount
	}
	clear(dst[n:])
	return n, err
}

// Stop waits for any current read to finish and pauses future reads.
// Start resumes from the same source.
func (d *Driver) Stop() error {
	d.quiesce(false)
	return nil
}

// Close waits for any current read to finish and releases the source.
// Unregister old host callbacks before reusing a driver for a new context.
func (d *Driver) Close() error {
	d.quiesce(true)
	return nil
}

func (d *Driver) quiesce(release bool) {
	d.pull.Lock()
	defer d.pull.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.running = false
	if release {
		d.source = nil
		d.open = false
	}
}
