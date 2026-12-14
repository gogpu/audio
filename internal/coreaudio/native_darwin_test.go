// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build darwin && !ios && (amd64 || arm64)

package coreaudio

import (
	"math"
	"testing"
	"unsafe"
)

// Load the real framework and register the completion trampoline without
// opening an output device or requiring a logged-in desktop session.
func TestAudioToolboxABI(t *testing.T) {
	var d streamDescription
	if unsafe.Sizeof(d) != 40 || unsafe.Offsetof(d.formatID) != 8 ||
		unsafe.Offsetof(d.bytesPerFrame) != 24 || unsafe.Offsetof(d.reserved) != 36 {
		t.Fatal("unexpected AudioStreamBasicDescription layout")
	}
	var h bufferHeader
	if unsafe.Offsetof(h.data) != 8 || unsafe.Offsetof(h.size) != 16 {
		t.Fatal("unexpected AudioQueueBuffer layout")
	}
	first, err := audioToolbox()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := audioToolbox(); err != nil || again != first || first.callback == 0 {
		t.Fatal("AudioToolbox did not reuse the completion callback", err)
	}
}

func TestNativeBounds(t *testing.T) {
	for _, tc := range []struct {
		rate, channels int
		token          uintptr
	}{
		{7999, 2, 1}, {384001, 2, 1}, {48000, 0, 1}, {48000, 33, 1}, {48000, 2, 0},
	} {
		if _, err := openNative(tc.rate, tc.channels, tc.token); err == nil {
			t.Fatalf("accepted invalid configuration %+v", tc)
		}
	}
	q := &nativeQueue{channels: 2, ref: addr(new(byte))}
	for _, n := range []int{-1, 0, 1, 3, math.MaxUint32/4 + 1, math.MaxInt} {
		if _, _, err := q.allocate(n); err == nil {
			t.Fatalf("accepted %d samples", n)
		}
	}
}

func TestNativeBuffer(t *testing.T) {
	q := &nativeQueue{buffers: make(map[uintptr]nativeBuffer)}
	pcm := new([4]float32)
	const size = uint32(unsafe.Sizeof(*pcm))
	unaligned := (*float32)(unsafe.Add(addr(pcm), 1))
	for _, h := range []*bufferHeader{nil, {capacity: size}, {capacity: size - 1, data: &pcm[0]}, {capacity: size, data: unaligned}} {
		if _, _, err := q.attach(h, size); err == nil {
			t.Fatalf("accepted malformed buffer %+v", h)
		}
	}
	h := &bufferHeader{capacity: size, data: &pcm[0]}
	id, data, err := q.attach(h, size)
	if err != nil || id != uintptr(addr(h)) || len(data) != len(pcm) || &data[0] != &pcm[0] {
		t.Fatal("sample buffer must alias native storage", err)
	}
	if _, _, err := q.attach(h, size); err == nil {
		t.Fatal("duplicate buffer accepted")
	}
	if err := q.enqueue(id + 1); err == nil {
		t.Fatal("unknown buffer accepted")
	}
}
