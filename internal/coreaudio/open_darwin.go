// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build darwin && !ios && (amd64 || arm64)

package coreaudio

// Open creates the native playback queue and allocates all its buffers.
func (d *Driver) Open(rate, channels, ms int) error {
	return d.open(rate, channels, ms, openNative)
}
