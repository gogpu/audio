// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build linux && !android && (amd64 || arm64)

package pulse

import (
	"math"
	"testing"

	"github.com/go-webgpu/goffi/ffi"
)

func TestNativeBounds(t *testing.T) {
	n := new(native)
	for _, p := range [][2]int{{0, 2}, {math.MaxUint32 + 1, 2}, {48000, 0}, {48000, 33}} {
		if _, err := n.streamNew(nil, p[0], p[1]); err == nil {
			t.Errorf("accepted sample spec %v", p)
		}
	}
	for _, size := range []int{-1, 0, math.MaxUint32, math.MaxUint32 + 1} {
		if err := n.streamConnect(nil, size); err == nil {
			t.Errorf("accepted target length %d", size)
		}
	}
}

// Exercise loading, polling and teardown without opening a server connection.
func TestNativeMainloop(t *testing.T) {
	h, err := ffi.LoadLibrary("libpulse.so.0")
	if err != nil {
		t.Skipf("libpulse unavailable: %v", err)
	}
	defer func() {
		if err := ffi.FreeLibrary(h); err != nil {
			t.Error(err)
		}
	}()
	n, err := loadNative()
	if err != nil {
		t.Fatal(err)
	}
	loop, err := n.loopNew()
	if err != nil {
		t.Fatal(err)
	}
	defer n.loopFree(loop)
	ctx, err := n.contextNew(loop)
	if err != nil {
		t.Fatal(err)
	}
	defer n.contextFree(ctx)
	if err := n.iterate(loop); err != nil {
		t.Fatal(err)
	}
	if state := n.contextState(ctx); state != 0 {
		t.Fatalf("new context state = %d, want PA_CONTEXT_UNCONNECTED", state)
	}
}
