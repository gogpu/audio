// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build darwin && !ios && (amd64 || arm64)

package coreaudio

import (
	"errors"
	"fmt"
	"math"
	"structs"
	"sync"
	"unsafe"

	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
)

// AudioStreamBasicDescription and the public prefix of AudioQueueBuffer.
// Both supported Darwin ABIs use 64-bit pointers and native little-endian PCM.
type streamDescription struct {
	_                                              structs.HostLayout
	sampleRate                                     float64
	formatID, flags                                uint32
	bytesPerPacket, framesPerPacket, bytesPerFrame uint32
	channels, bitsPerChannel, reserved             uint32
}

type bufferHeader struct {
	_        structs.HostLayout
	capacity uint32
	data     *float32
	size     uint32
}

type function struct {
	name string
	addr unsafe.Pointer
	cif  types.CallInterface
}

type bindings struct {
	create, allocate, enqueue, start, stop, dispose function
	callback                                        uintptr
}

// Keep the framework loaded and register exactly one callback for all queues.
// goffi's callback slots are process-lifetime resources. Never capture a stream.
var audioToolbox = sync.OnceValues(func() (*bindings, error) {
	h, err := ffi.LoadLibrary("/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox")
	if err != nil {
		return nil, err
	}
	b := new(bindings)
	if err = b.bind(h); err != nil {
		return nil, errors.Join(err, ffi.FreeLibrary(h))
	}
	b.callback, err = registerOutputCallback()
	if err != nil {
		return nil, errors.Join(err, ffi.FreeLibrary(h))
	}
	return b, nil
})

// NewCallback panics if other framework users have exhausted the global
// trampoline table. Treat this as a failed audio probe, not a process crash.
func registerOutputCallback() (cb uintptr, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("coreaudio: register output callback: %v", v)
		}
	}()
	return ffi.NewCallback(completed), nil
}

func (b *bindings) bind(h unsafe.Pointer) error {
	var err error
	bind := func(f *function, name string, args ...*types.TypeDescriptor) {
		if err != nil {
			return
		}
		f.name = name
		f.addr, err = ffi.GetSymbol(h, name)
		if err == nil {
			err = ffi.PrepareCallInterface(&f.cif, types.DefaultCall, types.SInt32TypeDescriptor, args)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
	}
	ptr, u32, boolean := types.PointerTypeDescriptor, types.UInt32TypeDescriptor, types.UInt8TypeDescriptor
	bind(&b.create, "AudioQueueNewOutput", ptr, ptr, ptr, ptr, ptr, u32, ptr)
	bind(&b.allocate, "AudioQueueAllocateBuffer", ptr, u32, ptr)
	bind(&b.enqueue, "AudioQueueEnqueueBuffer", ptr, ptr, u32, ptr)
	bind(&b.start, "AudioQueueStart", ptr, ptr)
	bind(&b.stop, "AudioQueueStop", ptr, boolean)
	bind(&b.dispose, "AudioQueueDispose", ptr, boolean)
	return err
}

type nativeBuffer struct {
	header *bufferHeader
	size   uint32
}

// One owner serializes calls on a queue. Only that owner dereferences native
// buffers. The callback passes their opaque IDs back for lookup, never casting
// a stale integer back into a pointer.
type nativeQueue struct {
	api      *bindings
	ref      unsafe.Pointer
	channels int
	buffers  map[uintptr]nativeBuffer
	// Reuse the goffi call frame, including pointer slots, on every refill.
	args   [7]unsafe.Pointer
	buffer *bufferHeader
	null   unsafe.Pointer
	zero   uint32
	status int32
}

func addr[T any](v *T) unsafe.Pointer {
	return unsafe.Pointer(v) // #nosec G103 -- goffi takes the address of each typed argument slot.
}

func (q *nativeQueue) call(f *function, args ...unsafe.Pointer) error {
	a := q.args[:len(args)]
	copy(a, args)
	_, err := ffi.CallFunction(&f.cif, f.addr, addr(&q.status), a)
	clear(a)
	if err != nil {
		return fmt.Errorf("%s: %w", f.name, err)
	}
	if q.status != 0 {
		return fmt.Errorf("%s: OSStatus %d", f.name, q.status)
	}
	return nil
}

func openNative(rate, channels int, token uintptr) (queue, error) {
	if rate < 8000 || rate > 384000 || channels < 1 || channels > 32 || token == 0 {
		return nil, errors.New("coreaudio: invalid queue configuration")
	}
	b, err := audioToolbox()
	if err != nil {
		return nil, err
	}
	q := &nativeQueue{api: b, channels: channels, buffers: make(map[uintptr]nativeBuffer)}
	ch := uint32(channels)
	desc := &streamDescription{
		sampleRate:      float64(rate),
		formatID:        0x6c70636d, // 'lpcm'
		flags:           1 | 8,      // kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked
		bytesPerPacket:  4 * ch,
		framesPerPacket: 1,
		bytesPerFrame:   4 * ch,
		channels:        ch,
		bitsPerChannel:  32,
	}
	// A NULL run loop uses AudioQueue's internal threads. The only user data
	// retained by AudioToolbox is an integer token, never a Go pointer.
	var ref unsafe.Pointer
	out := &ref
	if err := q.call(&b.create, addr(&desc), addr(&b.callback), addr(&token),
		addr(&q.null), addr(&q.null), addr(&q.zero), addr(&out)); err != nil {
		return nil, err
	}
	if ref == nil {
		return nil, errors.New("AudioQueueNewOutput returned NULL")
	}
	q.ref = ref
	return q, nil
}

func (q *nativeQueue) id() uintptr { return uintptr(q.ref) }

func (q *nativeQueue) allocate(samples int) (uintptr, []float32, error) {
	if q.ref == nil || samples < 1 || samples > math.MaxUint32/4 || samples%q.channels != 0 {
		return 0, nil, errors.New("coreaudio: invalid buffer size")
	}
	size := uint32(samples) * 4
	var header *bufferHeader
	out := &header
	if err := q.call(&q.api.allocate, addr(&q.ref), addr(&size), addr(&out)); err != nil {
		return 0, nil, err
	}
	// AudioQueueDispose releases even a partially allocated set of buffers.
	return q.attach(header, size)
}

func (q *nativeQueue) attach(h *bufferHeader, size uint32) (uintptr, []float32, error) {
	id := uintptr(addr(h))
	if h == nil || id%unsafe.Alignof(*h) != 0 || h.capacity < size || h.data == nil || uintptr(addr(h.data))%unsafe.Alignof(*h.data) != 0 {
		return 0, nil, errors.New("coreaudio: malformed native buffer")
	}
	if _, ok := q.buffers[id]; ok {
		return 0, nil, errors.New("coreaudio: duplicate native buffer")
	}
	q.buffers[id] = nativeBuffer{header: h, size: size}
	return id, unsafe.Slice(h.data, size/4), nil // #nosec G103 -- capacity and alignment checked above. AudioQueue owns the storage until disposal.
}

func (q *nativeQueue) enqueue(id uintptr) error {
	buf, ok := q.buffers[id]
	if !ok {
		return errors.New("coreaudio: unknown buffer")
	}
	buf.header.size = buf.size
	q.buffer = buf.header
	return q.call(&q.api.enqueue, addr(&q.ref), addr(&q.buffer), addr(&q.zero), addr(&q.null))
}

func (q *nativeQueue) start() error {
	if q.ref == nil {
		return errors.New("coreaudio: queue disposed")
	}
	return q.call(&q.api.start, addr(&q.ref), addr(&q.null))
}

func (q *nativeQueue) stop() error {
	if q.ref == nil {
		return nil
	}
	immediate := uint8(1)
	return q.call(&q.api.stop, addr(&q.ref), addr(&immediate))
}

func (q *nativeQueue) dispose() error {
	if q.ref == nil {
		return nil
	}
	immediate := uint8(1)
	err := q.call(&q.api.dispose, addr(&q.ref), addr(&immediate))
	q.ref, q.buffer, q.buffers = nil, nil, nil
	return err
}
