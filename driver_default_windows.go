// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build windows

package audio

import "github.com/gogpu/audio/internal/wasapi"

// WASAPIDriver plays interleaved float32 PCM on the default Windows
// endpoint in shared mode. Its zero value is ready for use. Do not copy
// a driver after first use. Source reads must return promptly and must
// not call Start, Stop, Open or Close on this driver.
type WASAPIDriver struct {
	inner wasapi.Driver
}

// NewWASAPIDriver returns an unopened Windows driver for direct playback.
func NewWASAPIDriver() *WASAPIDriver { return &WASAPIDriver{} }

// Err reports the first terminal error until the next Open attempt.
// After endpoint loss, close the driver before reopening it.
func (w *WASAPIDriver) Err() error { return w.inner.Err() }

// Open prepares the shared endpoint. Windows selects its actual buffer size.
func (w *WASAPIDriver) Open(sampleRate, channels, bufferSizeMs int) error {
	return w.inner.Open(sampleRate, channels, bufferSizeMs)
}

// SetSource replaces the PCM source. A nil source produces silence.
func (w *WASAPIDriver) SetSource(src ReadFloat32er) {
	w.inner.SetSource(src)
}

// Start primes the buffer and starts playback.
func (w *WASAPIDriver) Start() error {
	return w.inner.Start()
}

// Stop pauses playback and waits for the current source read.
func (w *WASAPIDriver) Stop() error {
	return w.inner.Stop()
}

// Close waits for all source reads and COM cleanup to finish.
func (w *WASAPIDriver) Close() error {
	return w.inner.Close()
}

func defaultDriver() Driver {
	return NewWASAPIDriver()
}
