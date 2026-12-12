// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build !windows && (!android || !arm64)

package audio

func defaultDriver() Driver {
	return &NullDriver{}
}
