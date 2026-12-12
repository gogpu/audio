// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

package pulse

import (
	"errors"
	"math"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"unsafe"

	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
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

// Check the libpulse enum positions independent of the spelling fed to
// pa_channel_map_parse. No server or audio device is involved.
func TestStreamMap(t *testing.T) {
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
	// Query the stream directly, catching an accidentally omitted map
	// argument as well as mistakes in the parser's input.
	get := function{name: "pa_stream_get_channel_map"}
	get.addr, err = ffi.GetSymbol(h, get.name)
	if err != nil {
		t.Fatal(err)
	}
	if err = ffi.PrepareCallInterface(&get.cif, types.DefaultCall, types.PointerTypeDescriptor, []*types.TypeDescriptor{types.PointerTypeDescriptor}); err != nil {
		t.Fatal(err)
	}
	const (
		fl, fr, fc, lfe    = 1, 2, 3, 7
		bl, br, sl, sr     = 5, 6, 10, 11
		tfl, tfr, tbl, tbr = 45, 46, 48, 49
	)
	want := map[int][]int32{
		4:  {fl, fr, bl, br},
		6:  {fl, fr, fc, lfe, sl, sr},
		8:  {fl, fr, fc, lfe, bl, br, sl, sr},
		12: {fl, fr, fc, lfe, bl, br, sl, sr, tfl, tfr, tbl, tbr},
	}
	for ch := 1; ch <= 32; ch++ {
		if want[ch] == nil {
			if got, err := n.streamMap(ch); got != nil || err != nil {
				t.Fatalf("overrode library default for %d channels: %v", ch, err)
			}
			continue
		}
		t.Run(strconv.Itoa(ch), func(t *testing.T) {
			stream, err := n.streamNew(ctx, 48000, ch)
			if err != nil {
				t.Fatal(ch, err)
			}
			defer n.streamFree(stream)
			ptr, err := n.pointer(&get, addr(&stream))
			if err != nil {
				t.Fatal(ch, err)
			}
			got := (*channelMap)(ptr)
			if got == nil || int(got.channels) != ch || !slices.Equal(got.positions[:ch], want[ch]) {
				t.Fatalf("map %d: got %+v, want %v", ch, got, want[ch])
			}
		})
	}
}
