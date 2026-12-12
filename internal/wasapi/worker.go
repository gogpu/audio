// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

// Package wasapi provides event-driven Windows audio playback.
package wasapi

import (
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"sync"
	"time"
)

// Source provides interleaved float32 PCM samples.
type Source interface {
	ReadFloat32s([]float32) (int, error)
}

// All calls, including release after a partial open, run on the owner thread.
type endpoint interface {
	open(rate, channels int) (uint32, error)
	start() error
	stop() error
	wait() error
	padding() (uint32, error)
	write(samples []float32) error
	close() error
}

type operation uint8

const (
	stop operation = iota
	start
	refill
)

type worker struct {
	// Only lifecycle calls take control. The audio thread never needs it,
	// even when the caller is waiting for a source read to finish.
	control   sync.Mutex
	play      chan operation
	ack, done chan struct{}
	closeErr  error // read after done

	mu     sync.Mutex
	source Source
	err    error
}

// SetSource replaces the source for subsequent reads.
func (w *worker) SetSource(src Source) {
	w.mu.Lock()
	w.source = src
	w.mu.Unlock()
}

// Err reports the terminal error of the last open or playback attempt.
func (w *worker) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *worker) setError(err error) {
	w.mu.Lock()
	w.err = err
	w.mu.Unlock()
}

func (w *worker) open(dev endpoint, rate, channels, bufferSizeMs int) error {
	w.control.Lock()
	defer w.control.Unlock()
	if w.play != nil {
		return errors.New("wasapi: driver already open")
	}
	if rate <= 0 || channels <= 0 || channels > math.MaxUint16/4 ||
		int64(rate) > math.MaxUint32/int64(4*channels) || bufferSizeMs < 0 {
		err := errors.New("wasapi: invalid format or buffer duration")
		w.setError(err)
		return err
	}
	w.setError(nil)
	w.closeErr = nil
	w.play = make(chan operation)
	w.ack = make(chan struct{})
	w.done = make(chan struct{})
	go func() {
		runtime.LockOSThread()
		err := w.run(dev, rate, channels)
		w.setError(err)
		w.closeErr = errors.Join(w.closeErr, dev.close())
		runtime.UnlockOSThread()
		close(w.done)
	}()
	if err := w.result(); err != nil {
		w.play = nil
		return err
	}
	return nil
}

// Start primes the endpoint before starting the stream.
func (w *worker) Start() error { return w.command(start) }

// Stop waits for any in-flight source read and stops the stream.
func (w *worker) Stop() error { return w.command(stop) }

func (w *worker) command(play operation) error {
	w.control.Lock()
	defer w.control.Unlock()
	if w.play == nil {
		if play == stop {
			return nil
		}
		return errors.New("wasapi: driver not open")
	}
	select {
	case w.play <- play:
		return w.result()
	case <-w.done:
		return w.Err()
	}
}

func (w *worker) result() error {
	select {
	case <-w.ack:
		return nil
	case <-w.done:
		return w.Err()
	}
}

// Close fences playback and teardown, including after a device failure.
func (w *worker) Close() error {
	w.control.Lock()
	defer w.control.Unlock()
	if w.play == nil {
		w.SetSource(nil)
		return nil
	}
	close(w.play)
	<-w.done
	w.play = nil
	w.SetSource(nil)
	return w.closeErr
}

// Sleep while stopped. While playing, prioritize lifecycle requests
// before each bounded event wait.
func (w *worker) next(playing bool) (operation, bool) {
	if playing {
		select {
		case op, ok := <-w.play:
			return op, ok
		default:
			return refill, true
		}
	}
	op, ok := <-w.play
	return op, ok
}

func (w *worker) run(dev endpoint, rate, channels int) error {
	frames, err := dev.open(rate, channels)
	if err != nil {
		return err
	}
	// Bound the scratch buffer before converting the device's frame count.
	if frames == 0 || int64(frames)*int64(channels) > 1<<22 {
		return errors.New("wasapi: invalid endpoint buffer size")
	}
	buf := make([]float32, int(frames)*channels)
	w.ack <- struct{}{}
	playing := false
	defer func() {
		if playing {
			w.closeErr = dev.stop()
		}
	}()
	var lastWrite time.Time
	for {
		op, ok := w.next(playing)
		if !ok {
			return nil
		}
		switch {
		case op == refill:
			if err := dev.wait(); err != nil {
				return err
			}
			if err := w.fill(dev, buf, channels, &lastWrite); err != nil {
				return err
			}
			continue
		case op == start && !playing:
			lastWrite = time.Now()
			if err := w.fill(dev, buf, channels, &lastWrite); err != nil {
				return err
			}
			if err := dev.start(); err != nil {
				return err
			}
			playing = true
		case op == stop && playing:
			playing = false
			if err := dev.stop(); err != nil {
				return err
			}
		}
		w.ack <- struct{}{}
	}
}

func (w *worker) fill(dev endpoint, buf []float32, channels int, lastWrite *time.Time) error {
	padding, err := dev.padding()
	if err != nil {
		return err
	}
	if int64(padding) > int64(len(buf)/channels) {
		return errors.New("wasapi: padding exceeds endpoint buffer")
	}
	samples := buf[:len(buf)-int(padding)*channels]
	if len(samples) == 0 {
		if time.Since(*lastWrite) > 2*time.Second {
			return errors.New("wasapi: endpoint stopped consuming frames")
		}
		return nil
	}
	w.mu.Lock()
	src := w.source
	w.mu.Unlock()
	n := 0
	if src != nil {
		n, err = src.ReadFloat32s(samples)
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("wasapi: read source: %w", err)
		}
		if n < 0 || n > len(samples) {
			return errors.New("wasapi: invalid sample count")
		}
	}
	clear(samples[n:])
	if err := dev.write(samples); err != nil {
		return err
	}
	*lastWrite = time.Now()
	return nil
}
