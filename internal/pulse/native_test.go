// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

package pulse

import (
	"errors"
	"math"
	"runtime"
	"slices"
	"testing"
	"unsafe"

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
	h, err := loadPulseLibrary(runtime.GOOS, ffi.LoadLibrary)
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

func TestPulseLibrarySearch(t *testing.T) {
	const bsd, soname, port = "freebsd", "libpulse.so.0", "/usr/local/lib/libpulse.so.0"
	handle := unsafe.Pointer(new(byte))
	missing, broken := errors.New("missing"), errors.New("broken")
	for _, tc := range []struct {
		os, available string
		paths         []string
	}{
		{"linux", port, []string{soname}},
		{bsd, soname, []string{soname}},
		{bsd, port, []string{soname, port}},
		{bsd, "", []string{soname, port}},
	} {
		var paths []string
		got, err := loadPulseLibrary(tc.os, func(name string) (unsafe.Pointer, error) {
			paths = append(paths, name)
			if name == tc.available {
				return handle, nil
			}
			if name == soname {
				return nil, missing
			}
			return nil, broken
		})
		if !slices.Equal(paths, tc.paths) {
			t.Fatalf("%+v: paths %v", tc, paths)
		}
		if slices.Contains(paths, tc.available) {
			if got != handle || err != nil {
				t.Fatal(tc, got, err)
			}
		} else if got != nil || !errors.Is(err, missing) || errors.Is(err, broken) != (len(paths) == 2) {
			t.Fatal(tc, got, err)
		}
	}
}
