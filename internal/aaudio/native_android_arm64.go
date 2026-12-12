// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build android && arm64

package aaudio

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"unsafe"

	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
)

const pcmFloat int32 = 2 // AAUDIO_FORMAT_PCM_FLOAT

type function struct {
	name    string
	address unsafe.Pointer
	cif     types.CallInterface
}

type bindings struct {
	create, release, open              function
	setRate, setChannels, setFormat    function
	rate, channels, format, bufferSize function
	start, write, stop, close          function
}

// Use the NDK's public library, retaining a single reference for all streams.
var load = sync.OnceValues(func() (*bindings, error) {
	h, err := ffi.LoadLibrary("libaaudio.so")
	if err != nil {
		return nil, err
	}
	b := new(bindings)
	if err := b.bind(h); err != nil {
		return nil, errors.Join(err, ffi.FreeLibrary(h))
	}
	return b, nil
})

func (b *bindings) bind(h unsafe.Pointer) error {
	var err error
	bind := func(fn *function, name string, result *types.TypeDescriptor, args ...*types.TypeDescriptor) {
		if err != nil {
			return
		}
		fn.name = name
		fn.address, err = ffi.GetSymbol(h, name)
		if err == nil {
			err = ffi.PrepareCallInterface(&fn.cif, types.DefaultCall, result, args)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
	}
	ptr, i32, void := types.PointerTypeDescriptor, types.SInt32TypeDescriptor, types.VoidTypeDescriptor
	bind(&b.create, "AAudio_createStreamBuilder", i32, ptr)
	bind(&b.release, "AAudioStreamBuilder_delete", i32, ptr)
	bind(&b.setRate, "AAudioStreamBuilder_setSampleRate", void, ptr, i32)
	bind(&b.setChannels, "AAudioStreamBuilder_setChannelCount", void, ptr, i32)
	bind(&b.setFormat, "AAudioStreamBuilder_setFormat", void, ptr, i32)
	bind(&b.open, "AAudioStreamBuilder_openStream", i32, ptr, ptr)
	bind(&b.rate, "AAudioStream_getSampleRate", i32, ptr)
	bind(&b.channels, "AAudioStream_getChannelCount", i32, ptr)
	bind(&b.format, "AAudioStream_getFormat", i32, ptr)
	bind(&b.bufferSize, "AAudioStream_setBufferSizeInFrames", i32, ptr, i32)
	bind(&b.start, "AAudioStream_requestStart", i32, ptr)
	bind(&b.write, "AAudioStream_write", i32, ptr, ptr, i32, types.SInt64TypeDescriptor)
	bind(&b.stop, "AAudioStream_requestStop", i32, ptr)
	bind(&b.close, "AAudioStream_close", i32, ptr)
	return err
}

// Open requests a shared output on Android's current default route.
func (d *Driver) Open(rate, channels, ms int) error { return d.open(rate, channels, ms, openNative) }

// Reuse the goffi argument vector on the serialized write path. Pointer
// arguments live in pointer-typed slots until the synchronous call returns.
type native struct {
	api                      *bindings
	ref                      unsafe.Pointer
	data                     *float32
	args                     [4]unsafe.Pointer
	timeout                  int64 // Zero makes AAudioStream_write nonblocking.
	frames, result, channels int32
}

func addr[T any](v *T) unsafe.Pointer {
	return unsafe.Pointer(v) // #nosec G103 -- goffi requires the address of each typed argument slot.
}

// AAudio returns negative status codes on error, nonnegative counts or
// AAUDIO_OK otherwise. The builder setters return void.
func (s *native) call(fn *function, args ...unsafe.Pointer) error {
	argv := s.args[:len(args)]
	copy(argv, args)
	s.result = 0
	var out unsafe.Pointer
	if fn.cif.ReturnType != types.VoidTypeDescriptor {
		out = addr(&s.result)
	}
	_, err := ffi.CallFunction(&fn.cif, fn.address, out, argv)
	clear(argv)
	if err != nil {
		return fmt.Errorf("%s: %w", fn.name, err)
	}
	if s.result < 0 {
		return fmt.Errorf("%s: AAudio error %d", fn.name, s.result)
	}
	return nil
}

func openNative(cfg config) (stream, error) {
	b, err := load()
	if err != nil {
		return nil, err
	}
	s := &native{api: b, channels: cfg.channels}
	var builder unsafe.Pointer
	out := &builder
	if err := s.call(&b.create, addr(&out)); err != nil {
		return nil, err
	}
	if builder == nil {
		return nil, errors.New("aaudio: missing stream builder")
	}
	err = s.build(builder, cfg)
	err = errors.Join(err, s.call(&b.release, addr(&builder)))
	if err == nil {
		err = s.configure(cfg)
	}
	if err != nil {
		if s.ref != nil {
			err = errors.Join(err, s.close())
		}
		return nil, err
	}
	return s, nil
}

func (s *native) build(builder unsafe.Pointer, cfg config) error {
	// The NDK builder defaults to shared output on the system-selected device.
	format := pcmFloat
	if err := s.call(&s.api.setRate, addr(&builder), addr(&cfg.rate)); err != nil {
		return err
	}
	if err := s.call(&s.api.setChannels, addr(&builder), addr(&cfg.channels)); err != nil {
		return err
	}
	if err := s.call(&s.api.setFormat, addr(&builder), addr(&format)); err != nil {
		return err
	}
	var ref unsafe.Pointer
	out := &ref
	if err := s.call(&s.api.open, addr(&builder), addr(&out)); err != nil {
		return err
	}
	if ref == nil {
		return errors.New("aaudio: missing output stream")
	}
	s.ref = ref
	return nil
}

func (s *native) configure(cfg config) error {
	for _, check := range []struct {
		fn   *function
		want int32
	}{
		{&s.api.rate, cfg.rate}, {&s.api.channels, cfg.channels}, {&s.api.format, pcmFloat},
	} {
		if err := s.call(check.fn, addr(&s.ref)); err != nil {
			return err
		}
		if s.result != check.want {
			return fmt.Errorf("%s: got %d, requested %d", check.fn.name, s.result, check.want)
		}
	}
	// A route may round the requested buffer to a supported size.
	if err := s.call(&s.api.bufferSize, addr(&s.ref), addr(&cfg.frames)); err != nil {
		return err
	}
	if s.result == 0 {
		return errors.New("aaudio: empty output buffer")
	}
	return nil
}

func (s *native) start() error { return s.call(&s.api.start, addr(&s.ref)) }

func (s *native) write(samples []float32) (int, error) {
	// Driver.play passes at most ten milliseconds of whole frames.
	n := len(samples)
	if n < 1 || n > math.MaxInt32 || n%int(s.channels) != 0 {
		return 0, errors.New("aaudio: invalid write length")
	}
	s.frames = int32(n) / s.channels
	s.data = &samples[0]
	err := s.call(&s.api.write, addr(&s.ref), addr(&s.data), addr(&s.frames), addr(&s.timeout))
	s.data = nil
	return int(s.result), err
}

func (s *native) stop() error { return s.call(&s.api.stop, addr(&s.ref)) }

func (s *native) close() error {
	err := s.call(&s.api.close, addr(&s.ref))
	s.ref = nil
	return err
}
