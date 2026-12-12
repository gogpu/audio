// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import "testing"

// Exercise the public driver without touching the machine's default device.
func TestWASAPIPublicDriver(t *testing.T) {
	d := NewWASAPIDriver()
	var driver Driver = d
	driver.SetSource(nil)
	if err := driver.Open(0, 2, 20); err == nil || d.Err() == nil {
		t.Fatal("accepted invalid sample rate")
	}
	if err := driver.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := defaultDriver().(*WASAPIDriver); !ok {
		t.Fatal("wrong Windows default")
	}
}
