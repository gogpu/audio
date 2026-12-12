// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build plan9

package audio

import "testing"

func TestPlan9OptIn(t *testing.T) {
	if _, ok := defaultDriver().(*NullDriver); !ok {
		t.Fatal("unexpected default device")
	}
	d := NewPlan9Driver()
	if d.Open(48000, 2, 20) == nil {
		t.Fatal("accepted nonstandard rate")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}
