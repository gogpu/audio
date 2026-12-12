// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package wasapi

import (
	"runtime"
	"syscall"
	"testing"
)

func TestOwnerThread(t *testing.T) {
	var w worker
	var owner int
	d := &fakeEndpoint{check: func() {
		if owner == 0 {
			owner = syscall.Gettid()
		}
		runtime.Gosched()
		if tid := syscall.Gettid(); tid != owner {
			t.Errorf("thread switched: %d -> %d", owner, tid)
		}
	}}
	if err := w.open(d, 48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		if err := w.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
