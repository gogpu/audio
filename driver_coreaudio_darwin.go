// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build darwin && (amd64 || arm64)

package audio

import "github.com/gogpu/audio/internal/coreaudio"

// CoreAudioDriver routes interleaved float PCM to the default macOS or iOS output.
// On iOS the host activates AVAudioSession and handles interruptions.
// A source must return promptly and must not call lifecycle methods from a read.
type CoreAudioDriver struct{ inner coreaudio.Driver }

var _ Driver = (*CoreAudioDriver)(nil)

func defaultDriver() Driver { return NewCoreAudioDriver() }

// NewCoreAudioDriver creates an unopened Audio Queue driver.
func NewCoreAudioDriver() *CoreAudioDriver { return &CoreAudioDriver{} }

// Open allocates four buffers with a combined duration of about bufferSizeMs.
func (d *CoreAudioDriver) Open(sampleRate, channels, bufferSizeMs int) error {
	return d.inner.Open(sampleRate, channels, bufferSizeMs)
}

// SetSource selects the source for subsequent reads. Nil produces silence.
func (d *CoreAudioDriver) SetSource(src ReadFloat32er) { d.inner.SetSource(src) }

// Start primes and starts playback.
func (d *CoreAudioDriver) Start() error { return d.inner.Start() }

// Stop waits for pending reads and retains the source.
func (d *CoreAudioDriver) Stop() error { return d.inner.Stop() }

// Close releases the queue and its source.
func (d *CoreAudioDriver) Close() error { return d.inner.Close() }

// Err reports asynchronous failures until the next successful Open.
func (d *CoreAudioDriver) Err() error { return d.inner.Err() }
