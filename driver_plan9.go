// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build plan9

package audio

import (
	"io"
	"os"

	"github.com/gogpu/audio/internal/plan9audio"
)

// Plan9Driver plays 44.1 kHz stereo audio through /dev/audio. The device
// must already use that rate. Stop and Close wait for pending reads and
// writes, which have no deadline on Plan 9. Sources must return promptly
// and must not call driver lifecycle methods from a read.
type Plan9Driver struct{ inner plan9audio.Driver }

var _ Driver = (*Plan9Driver)(nil)

// NewPlan9Driver creates an unopened driver for explicit use with WithDriver.
// Plan 9 keeps the null driver as its default.
func NewPlan9Driver() *Plan9Driver { return &Plan9Driver{} }

// Open opens /dev/audio for output without changing device settings.
func (d *Plan9Driver) Open(sampleRate, channels, bufferSizeMs int) error {
	return d.inner.Open(sampleRate, channels, bufferSizeMs, func() (io.WriteCloser, error) {
		return os.OpenFile("/dev/audio", os.O_WRONLY, 0)
	})
}

// SetSource changes the interleaved float32 producer. Nil selects silence.
func (d *Plan9Driver) SetSource(src ReadFloat32er) { d.inner.SetSource(src) }

// Start starts or resumes playback.
func (d *Plan9Driver) Start() error { return d.inner.Start() }

// Stop waits for pending I/O and retains the device and source.
func (d *Plan9Driver) Stop() error { return d.inner.Stop() }

// Close stops playback and releases the device and source.
func (d *Plan9Driver) Close() error { return d.inner.Close() }

// Err reports an asynchronous playback failure until the next successful Open.
func (d *Plan9Driver) Err() error { return d.inner.Err() }
