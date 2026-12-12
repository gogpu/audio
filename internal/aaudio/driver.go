// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

// Package aaudio drives an Android AAudio output stream with bounded writes.
package aaudio

import (
	"errors"
	"io"
	"sync"
	"time"
)

// Source supplies interleaved float32 samples.
type Source interface{ ReadFloat32s([]float32) (int, error) }

type config struct{ rate, channels, frames int32 }
type stream interface {
	start() error
	write([]float32) (int, error) // frames, never samples
	stop() error
	close() error
}

type factory func(config) (stream, error)

// Driver serializes lifecycle operations. Only the playback worker uses a
// started stream, including its shutdown, since AAudio close is not thread safe.
type Driver struct {
	life    sync.Mutex
	create  factory
	cfg     config
	output  stream
	block   []float32
	timeout time.Duration
	stop    chan struct{}
	done    chan error

	state   sync.Mutex
	source  Source
	failure error
}

func (d *Driver) open(rate, channels, ms int, create factory) error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.create != nil {
		return errors.New("aaudio: driver already open")
	}
	if rate < 8000 || rate > 384000 || channels < 1 || channels > 32 || ms < 1 || ms > 1000 {
		return errors.New("aaudio: invalid format or buffer duration")
	}
	frames := (int32(rate)*int32(ms) + 999) / 1000
	cfg := config{rate: int32(rate), channels: int32(channels), frames: frames}
	output, err := create(cfg)
	if err != nil {
		return err
	}
	d.cfg, d.create, d.output = cfg, create, output
	d.block = make([]float32, min(int(frames), (rate+99)/100)*channels)
	d.timeout = max(500*time.Millisecond, 3*time.Duration(ms)*time.Millisecond)
	d.setError(nil)
	return nil
}

// SetSource changes the producer at a block boundary.
func (d *Driver) SetSource(src Source) {
	d.state.Lock()
	d.source = src
	d.state.Unlock()
}

// Err reports a playback failure until a successful Open.
func (d *Driver) Err() error {
	d.state.Lock()
	defer d.state.Unlock()
	return d.failure
}

func (d *Driver) setError(err error) {
	d.state.Lock()
	d.failure = err
	d.state.Unlock()
}

// Start requests playback on the open stream or a fresh route after Stop.
func (d *Driver) Start() error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.create == nil {
		return errors.New("aaudio: driver not open")
	}
	if err := d.Err(); err != nil {
		return err
	}
	if d.stop != nil {
		return nil
	}
	if d.output == nil {
		output, err := d.create(d.cfg)
		if err != nil {
			return err
		}
		d.output = output
	}
	if err := d.output.start(); err != nil {
		err = errors.Join(err, d.output.stop(), d.output.close())
		d.output = nil
		d.setError(err)
		return err
	}
	d.stop, d.done = make(chan struct{}), make(chan error, 1)
	go d.run()
	return nil
}

func (d *Driver) run() {
	err := d.play()
	// Also retire a disconnected route without waiting for a caller to poll Err.
	cleanup := errors.Join(d.output.stop(), d.output.close())
	if err != nil || cleanup != nil {
		d.setError(errors.Join(err, cleanup))
	}
	d.done <- cleanup
}

func (d *Driver) read() error {
	d.state.Lock()
	src := d.source
	d.state.Unlock()
	n := 0
	if src != nil {
		var err error
		n, err = src.ReadFloat32s(d.block)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n < 0 || n > len(d.block) {
			return errors.New("aaudio: invalid source sample count")
		}
	}
	clear(d.block[n:])
	return nil
}

func (d *Driver) play() error {
	channels := int(d.cfg.channels)
	var pending []float32
	retry := time.NewTimer(time.Millisecond)
	defer retry.Stop()
	last := time.Now()
	for {
		select {
		case <-d.stop:
			return nil
		default:
		}
		if len(pending) == 0 {
			if err := d.read(); err != nil {
				return err
			}
			pending = d.block
		}
		frames, err := d.output.write(pending)
		if err != nil {
			return err
		}
		if frames < 0 || frames > len(pending)/channels {
			return errors.New("aaudio: invalid frame count")
		}
		if frames > 0 {
			// Retain the unwritten tail. Do not advance the mixer again until
			// the device has consumed every frame in this block.
			pending = pending[frames*channels:]
			last = time.Now()
			continue
		}
		if time.Since(last) > d.timeout {
			return errors.New("aaudio: playback stalled")
		}
		retry.Reset(time.Millisecond)
		select {
		case <-d.stop:
			return nil
		case <-retry.C:
		}
	}
}

func (d *Driver) release() error {
	if d.output == nil {
		return nil
	}
	var err error
	if d.stop == nil {
		err = d.output.close()
	} else {
		close(d.stop)
		err = <-d.done
		d.stop, d.done = nil, nil
	}
	d.output = nil
	return err
}

// Stop waits for in-flight reads and writes and releases the current route.
func (d *Driver) Stop() error {
	d.life.Lock()
	defer d.life.Unlock()
	return d.release()
}

// Close stops playback and forgets the source and format.
func (d *Driver) Close() error {
	d.life.Lock()
	defer d.life.Unlock()
	err := d.release()
	d.create, d.block = nil, nil
	d.SetSource(nil)
	return err
}
