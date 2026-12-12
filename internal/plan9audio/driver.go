// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

// Package plan9audio converts interleaved floats for a Plan 9 audio device.
// The platform wrapper supplies the file, so tests need no device namespace.
package plan9audio

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
)

// Source produces interleaved samples, left channel first.
type Source interface{ ReadFloat32s([]float32) (int, error) }

// Driver gives a single worker exclusive use of the device until Stop.
type Driver struct {
	life       sync.Mutex
	device     io.WriteCloser
	samples    []float32
	pcm        []byte
	stop, done chan struct{}

	state   sync.Mutex
	source  Source
	failure error
}

// Open accepts the standard audio(3) format. Device writes pace playback.
func (d *Driver) Open(rate, channels, ms int, open func() (io.WriteCloser, error)) error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.device != nil {
		return errors.New("plan9audio: already open")
	}
	if rate != 44100 || channels != 2 {
		return errors.New("plan9audio: expected 44100 Hz stereo")
	}
	if ms < 1 || ms > 1000 {
		return errors.New("plan9audio: invalid buffer duration")
	}
	device, err := open()
	if err != nil {
		return err
	}
	// Limit each transfer to 20 ms even if the caller asks for a large buffer.
	frames := (rate*min(ms, 20) + 999) / 1000
	d.device = device
	d.samples = make([]float32, frames*channels)
	d.pcm = make([]byte, 2*len(d.samples))
	d.state.Lock()
	d.failure = nil
	d.state.Unlock()
	return nil
}

// SetSource changes the producer at a block boundary.
func (d *Driver) SetSource(src Source) {
	d.state.Lock()
	d.source = src
	d.state.Unlock()
}

// Err reports the first failed read or write until a successful Open.
func (d *Driver) Err() error {
	d.state.Lock()
	defer d.state.Unlock()
	return d.failure
}

// Start runs one worker for all writes until Stop or a playback failure.
func (d *Driver) Start() error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.device == nil {
		return errors.New("plan9audio: device not open")
	}
	if err := d.Err(); err != nil {
		return err
	}
	if d.stop == nil {
		d.stop, d.done = make(chan struct{}), make(chan struct{})
		go d.run()
	}
	return nil
}

func (d *Driver) run() {
	defer close(d.done)
	for {
		select {
		case <-d.stop:
			return
		default:
		}
		if err := d.transfer(); err != nil {
			d.state.Lock()
			d.failure = err
			d.state.Unlock()
			return
		}
	}
}

func (d *Driver) transfer() error {
	d.state.Lock()
	source := d.source
	d.state.Unlock()
	n := 0
	if source != nil {
		var err error
		n, err = source.ReadFloat32s(d.samples)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n < 0 || n > len(d.samples) {
			return errors.New("plan9audio: invalid source sample count")
		}
	}
	for i, x := range d.samples[:n] {
		binary.LittleEndian.PutUint16(d.pcm[2*i:], pcm16(x))
	}
	clear(d.pcm[2*n:])
	// A stop during a source read need not start a blocking device write.
	select {
	case <-d.stop:
		return nil
	default:
	}
	return writeBlock(d.device, d.pcm)
}

func pcm16(x float32) uint16 {
	if math.IsNaN(float64(x)) {
		return 0
	}
	v := math.Round(float64(x) * 32768)
	return uint16(int32(max(-32768, min(32767, v))) & 0xffff)
}

// Finish even a partial frame before honoring Stop. os.File.Write may report
// io.ErrShortWrite along with the number of bytes accepted by the device.
func writeBlock(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if n < 0 || n > len(b) {
			return io.ErrShortWrite
		}
		if err != nil && (n == 0 || n == len(b) || !errors.Is(err, io.ErrShortWrite)) {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
		b = b[n:]
	}
	return nil
}

func (d *Driver) stopLocked() {
	if d.stop != nil {
		close(d.stop)
		<-d.done
		d.stop, d.done = nil, nil
	}
}

// Stop waits for an in-progress transfer without closing the file.
func (d *Driver) Stop() error {
	d.life.Lock()
	defer d.life.Unlock()
	d.stopLocked()
	return d.Err()
}

// Close waits for the worker before closing the file. Plan 9 cannot
// reliably interrupt an in-progress file write by closing the descriptor.
func (d *Driver) Close() error {
	d.life.Lock()
	defer d.life.Unlock()
	d.stopLocked()
	d.SetSource(nil)
	if d.device == nil {
		return nil
	}
	err := errors.Join(d.Err(), d.device.Close())
	d.device, d.samples, d.pcm = nil, nil, nil
	return err
}
