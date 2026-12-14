// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build android && arm64

package audio

import "github.com/gogpu/audio/internal/aaudio"

// AAudioDriver provides interleaved float32 playback on Android arm64.
// This backend uses the goffi preview for API level 29 and later.
// A source must return promptly and must not call lifecycle methods from a read.
type AAudioDriver struct{ inner aaudio.Driver }

var _ Driver = (*AAudioDriver)(nil)

func defaultDriver() Driver { return NewAAudioDriver() }

// NewAAudioDriver creates an unopened playback driver. Pass it to WithDriver
// to monitor output errors after NewContext returns.
func NewAAudioDriver() *AAudioDriver { return &AAudioDriver{} }

// Open selects Android's default output and requests a buffer size in ms.
func (d *AAudioDriver) Open(sampleRate, channels, bufferSizeMs int) error {
	return d.inner.Open(sampleRate, channels, bufferSizeMs)
}

// SetSource replaces the producer. Nil produces silence.
func (d *AAudioDriver) SetSource(src ReadFloat32er) { d.inner.SetSource(src) }

// Start starts playback and reopens the default route after Stop.
func (d *AAudioDriver) Start() error { return d.inner.Start() }

// Stop releases the output stream and retains the source.
func (d *AAudioDriver) Stop() error { return d.inner.Stop() }

// Close stops playback, releases the stream and clears the source.
func (d *AAudioDriver) Close() error { return d.inner.Close() }

// Err reports a playback failure until the next successful Open.
func (d *AAudioDriver) Err() error { return d.inner.Err() }
