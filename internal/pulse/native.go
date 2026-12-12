// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

package pulse

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
)

type function struct {
	name string
	addr unsafe.Pointer
	cif  types.CallInterface
}

type bindings struct {
	mainNew, mainFree, mainIterate, mainAPI               function
	ctxNew, ctxConnect, ctxState, ctxDisconnect, ctxUnref function
	pcmNew, pcmConnect, pcmState, pcmDisconnect, pcmUnref function
	pcmWritable, pcmWrite, pcmUnderflow, mapParse         function
}

// Let the runtime linker honor its configured search paths first. FreeBSD
// ports normally install under /usr/local, which can be missing from the
// linker's hints in a minimal jail.
func loadPulseLibrary(goos string, load func(string) (unsafe.Pointer, error)) (unsafe.Pointer, error) {
	const soname = "libpulse.so.0"
	h, err := load(soname)
	if err == nil || goos != "freebsd" {
		return h, err
	}
	h, fallbackErr := load("/usr/local/lib/" + soname)
	if fallbackErr != nil {
		return nil, errors.Join(err, fallbackErr)
	}
	return h, nil
}

// Successful loads keep one dlopen reference for the lifetime of the process.
// Only immutable call interfaces are shared between sessions.
var pulseBindings = sync.OnceValues(func() (*bindings, error) {
	h, err := loadPulseLibrary(runtime.GOOS, ffi.LoadLibrary)
	if err != nil {
		return nil, err
	}
	b := new(bindings)
	if err = b.bind(h); err != nil {
		return nil, errors.Join(err, ffi.FreeLibrary(h))
	}
	return b, nil
})

func (b *bindings) bind(h unsafe.Pointer) error {
	var err error
	bind := func(fn *function, name string, ret *types.TypeDescriptor, args ...*types.TypeDescriptor) {
		if err != nil {
			return
		}
		fn.name = name
		fn.addr, err = ffi.GetSymbol(h, name)
		if err == nil {
			err = ffi.PrepareCallInterface(&fn.cif, types.DefaultCall, ret, args)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
	}
	ptr, void := types.PointerTypeDescriptor, types.VoidTypeDescriptor
	integer, flags := types.SInt32TypeDescriptor, types.UInt32TypeDescriptor
	size, offset := types.UInt64TypeDescriptor, types.SInt64TypeDescriptor
	bind(&b.mainNew, "pa_mainloop_new", ptr)
	bind(&b.mainFree, "pa_mainloop_free", void, ptr)
	bind(&b.mainIterate, "pa_mainloop_iterate", integer, ptr, integer, ptr)
	bind(&b.mainAPI, "pa_mainloop_get_api", ptr, ptr)
	bind(&b.ctxNew, "pa_context_new", ptr, ptr, ptr)
	bind(&b.ctxConnect, "pa_context_connect", integer, ptr, ptr, flags, ptr)
	bind(&b.ctxState, "pa_context_get_state", integer, ptr)
	bind(&b.ctxDisconnect, "pa_context_disconnect", void, ptr)
	bind(&b.ctxUnref, "pa_context_unref", void, ptr)
	bind(&b.mapParse, "pa_channel_map_parse", ptr, ptr, ptr)
	bind(&b.pcmNew, "pa_stream_new", ptr, ptr, ptr, ptr, ptr)
	bind(&b.pcmConnect, "pa_stream_connect_playback", integer, ptr, ptr, ptr, flags, ptr, ptr)
	bind(&b.pcmState, "pa_stream_get_state", integer, ptr)
	bind(&b.pcmDisconnect, "pa_stream_disconnect", integer, ptr)
	bind(&b.pcmUnref, "pa_stream_unref", void, ptr)
	bind(&b.pcmWritable, "pa_stream_writable_size", size, ptr)
	bind(&b.pcmWrite, "pa_stream_write", integer, ptr, ptr, size, ptr, offset, integer)
	bind(&b.pcmUnderflow, "pa_stream_get_underflow_index", offset, ptr)
	return err
}

// One native per serialized mainloop owner. Reuse the argument vector and
// scalar storage on the polling and playback paths. Pointer arguments are
// addresses of pointer slots (not uintptr), keeping Go buffers live in goffi.
type native struct {
	*bindings
	args               [6]unsafe.Pointer
	object, data, null unsafe.Pointer
	size               uint64
	offset             int64
	zero               int32
	status             int32
	index              int64
}

func loadNative() (*native, error) {
	b, err := pulseBindings()
	if err != nil {
		return nil, err
	}
	return &native{bindings: b}, nil
}

func addr[T any](v *T) unsafe.Pointer {
	return unsafe.Pointer(v) // #nosec G103 -- goffi needs the address of the typed argument, without pointer arithmetic.
}

func (n *native) call(fn *function, out unsafe.Pointer, args ...unsafe.Pointer) error {
	a := n.args[:len(args)]
	copy(a, args)
	_, err := ffi.CallFunction(&fn.cif, fn.addr, out, a)
	clear(a)
	if err != nil {
		return fmt.Errorf("%s: %w", fn.name, err)
	}
	return nil
}

func (n *native) pointer(fn *function, args ...unsafe.Pointer) (unsafe.Pointer, error) {
	var result unsafe.Pointer
	if err := n.call(fn, addr(&result), args...); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("%s returned NULL", fn.name)
	}
	return result, nil
}

func (n *native) check(fn *function, args ...unsafe.Pointer) error {
	if err := n.call(fn, addr(&n.status), args...); err != nil {
		return err
	}
	if n.status < 0 {
		return fmt.Errorf("%s failed (%d)", fn.name, n.status)
	}
	return nil
}

func (n *native) state(fn *function, obj unsafe.Pointer) int {
	n.object = obj
	if err := n.call(fn, addr(&n.status), addr(&n.object)); err != nil {
		return -1
	}
	return int(n.status)
}

func (n *native) loopNew() (unsafe.Pointer, error) { return n.pointer(&n.mainNew) }

func (n *native) loopFree(loop unsafe.Pointer) {
	if loop != nil {
		_ = n.call(&n.mainFree, nil, addr(&loop)) // Best effort during teardown.
	}
}

// The server may queue multiple events per audio period. Drain pending
// work without blocking, with a bound so shutdown cannot be starved.
func (n *native) iterate(loop unsafe.Pointer) error {
	n.object = loop
	for range 16 {
		if err := n.check(&n.mainIterate, addr(&n.object), addr(&n.zero), addr(&n.null)); err != nil {
			return err
		}
		if n.status == 0 {
			break
		}
	}
	return nil
}

func (n *native) contextNew(loop unsafe.Pointer) (unsafe.Pointer, error) {
	api, err := n.pointer(&n.mainAPI, addr(&loop))
	if err != nil {
		return nil, err
	}
	name := &[]byte("gogpu/audio\x00")[0]
	return n.pointer(&n.ctxNew, addr(&api), addr(&name))
}

func (n *native) contextConnect(ctx unsafe.Pointer) error {
	flags := uint32(1) // PA_CONTEXT_NOAUTOSPAWN
	return n.check(&n.ctxConnect, addr(&ctx), addr(&n.null), addr(&flags), addr(&n.null))
}

func (n *native) contextState(ctx unsafe.Pointer) int { return n.state(&n.ctxState, ctx) }

func (n *native) contextFree(ctx unsafe.Pointer) {
	if ctx != nil {
		_ = n.call(&n.ctxDisconnect, nil, addr(&ctx)) // Always release our reference.
		_ = n.call(&n.ctxUnref, nil, addr(&ctx))      // No recovery on teardown.
	}
}

// pa_channel_map has a channel count and an aligned array of
// PA_CHANNELS_MAX pa_channel_position_t values (C enums).
type channelMap struct {
	channels  uint8
	positions [32]int32
}

// Pulse's default maps can reorder surround channels. Describe the source
// order explicitly, leaving other widths to the library as before.
func (n *native) streamMap(channels int) (*channelMap, error) {
	const front = "front-left,front-right"
	const rear = "rear-left,rear-right"
	const sides = "side-left,side-right"
	const center = front + ",front-center,lfe"
	const surround = center + "," + rear + "," + sides
	var layout string
	switch channels {
	case 4:
		layout = front + "," + rear
	case 6:
		layout = center + "," + sides
	case 8:
		layout = surround
	case 12:
		layout = surround + ",top-front-left,top-front-right,top-rear-left,top-rear-right"
	default:
		return nil, nil
	}
	m := new(channelMap)
	name := &[]byte(layout + "\x00")[0]
	if _, err := n.pointer(&n.mapParse, addr(&m), addr(&name)); err != nil {
		return nil, err
	}
	if int(m.channels) != channels {
		return nil, fmt.Errorf("pulse: parsed %d channels, want %d", m.channels, channels)
	}
	return m, nil
}

func (n *native) streamNew(ctx unsafe.Pointer, rate, channels int) (unsafe.Pointer, error) {
	if rate <= 0 || rate > math.MaxUint32 || channels <= 0 || channels > 32 {
		return nil, errors.New("pulse: invalid sample specification")
	}
	layout, err := n.streamMap(channels)
	if err != nil {
		return nil, err
	}
	// pa_sample_spec. Both supported architectures use PA_SAMPLE_FLOAT32LE.
	spec := struct {
		format   int32
		rate     uint32
		channels uint8
	}{5, uint32(rate), uint8(channels)}
	p := addr(&spec)
	name := &[]byte("Playback\x00")[0]
	return n.pointer(&n.pcmNew, addr(&ctx), addr(&name), addr(&p), addr(&layout))
}

func (n *native) streamConnect(stream unsafe.Pointer, targetBytes int) error {
	if targetBytes <= 0 || targetBytes >= math.MaxUint32 {
		return errors.New("pulse: invalid target length")
	}
	// pa_buffer_attr: maxlength, tlength, prebuf, minreq, fragsize.
	const auto = math.MaxUint32
	attr := [5]uint32{auto, uint32(targetBytes), auto, auto, auto}
	p := addr(&attr)
	flags := uint32(0x2000) // PA_STREAM_ADJUST_LATENCY
	return n.check(&n.pcmConnect, addr(&stream), addr(&n.null), addr(&p), addr(&flags), addr(&n.null), addr(&n.null))
}

func (n *native) streamState(stream unsafe.Pointer) int { return n.state(&n.pcmState, stream) }

func (n *native) writable(stream unsafe.Pointer) (int, error) {
	n.object = stream
	if err := n.call(&n.pcmWritable, addr(&n.size), addr(&n.object)); err != nil {
		return 0, err
	}
	if n.size > math.MaxInt {
		return 0, errors.New("pa_stream_writable_size failed")
	}
	return int(n.size), nil
}

func (n *native) write(stream unsafe.Pointer, samples []float32) error {
	if len(samples) == 0 {
		return nil
	}
	n.object, n.data = stream, addr(&samples[0])
	n.size = uint64(len(samples)) * 4
	// NULL free_cb asks libpulse to copy before returning. Offset zero, PA_SEEK_RELATIVE.
	err := n.check(&n.pcmWrite, addr(&n.object), addr(&n.data), addr(&n.size), addr(&n.null), addr(&n.offset), addr(&n.zero))
	n.data = nil
	return err
}

func (n *native) underflowIndex(stream unsafe.Pointer) (int64, error) {
	n.object = stream
	if err := n.call(&n.pcmUnderflow, addr(&n.index), addr(&n.object)); err != nil {
		return 0, err
	}
	return n.index, nil // -1 means no known underflow.
}

func (n *native) streamFree(stream unsafe.Pointer) {
	if stream != nil {
		_ = n.call(&n.pcmDisconnect, addr(&n.status), addr(&stream)) // May already be disconnected.
		_ = n.call(&n.pcmUnref, nil, addr(&stream))                  // Always release our reference.
	}
}
