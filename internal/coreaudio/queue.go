// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

// Package coreaudio feeds interleaved float PCM to an Audio Queue.
package coreaudio

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Source supplies interleaved samples to the playback worker.
type Source interface {
	ReadFloat32s([]float32) (int, error)
}

type queue interface {
	id() uintptr
	allocate(samples int) (id uintptr, data []float32, err error)
	enqueue(id uintptr) error
	start() error
	stop() error
	dispose() error
}

type factory func(rate, channels int, token uintptr) (queue, error)

const bufferCount = 4

type buffer struct {
	id   uintptr
	data []float32
}

type session struct {
	q              queue
	token, queueID uintptr
	buffers        [bufferCount]buffer
	returns        chan uintptr
	overflow       atomic.Bool
	stop, done     chan struct{}
}

// Route completions by generation, even if Core Audio reuses an address.
// No Go object is passed to the OS. An in-flight callback may still have
// a reference to the old session, so returns is deliberately never closed.
var (
	nextToken atomic.Uint64
	sessions  sync.Map
)

func completed(token, queueID, bufferID uintptr) {
	v, ok := sessions.Load(token)
	if !ok {
		return
	}
	s := v.(*session)
	if s.queueID != queueID {
		return
	}
	select {
	case s.returns <- bufferID:
	default:
		s.overflow.Store(true)
	}
}

// Driver serializes Open/Start/Stop/Close separately from source updates.
// The completion callback never touches PCM or waits for a source read.
type Driver struct {
	life                    sync.Mutex
	create                  factory
	rate, channels, samples int
	timeout                 time.Duration
	active                  *session

	state   sync.Mutex
	source  Source
	failure error
}

func (d *Driver) open(rate, channels, ms int, create factory) error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.create != nil {
		return errors.New("coreaudio: already open")
	}
	if rate < 8000 || rate > 384000 || channels < 1 || channels > 32 || ms < 1 || ms > 1000 {
		return errors.New("coreaudio: invalid playback format or duration")
	}
	d.rate, d.channels = rate, channels
	frames := (rate*ms + 1000*bufferCount - 1) / (1000 * bufferCount)
	d.samples = frames * channels
	d.timeout = max(500*time.Millisecond, 3*time.Duration(ms)*time.Millisecond)
	s, err := d.newSession(create)
	if err != nil {
		return err
	}
	d.active, d.create = s, create
	d.setError(nil)
	return nil
}

func (d *Driver) newSession(create factory) (*session, error) {
	token := uintptr(nextToken.Add(1))
	q, err := create(d.rate, d.channels, token)
	if err != nil {
		return nil, err
	}
	s := &session{q: q, token: token, queueID: q.id(), returns: make(chan uintptr, bufferCount)}
	for i := range s.buffers {
		id, data, allocErr := q.allocate(d.samples)
		if allocErr != nil {
			return nil, errors.Join(allocErr, q.dispose())
		}
		s.buffers[i] = buffer{id: id, data: data}
	}
	return s, nil
}

// SetSource replaces the producer for subsequent reads. Nil selects silence.
func (d *Driver) SetSource(src Source) {
	d.state.Lock()
	d.source = src
	d.state.Unlock()
}

// Err reports asynchronous playback failures until the next successful Open.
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

func (d *Driver) fill(s *session, b buffer) error {
	d.state.Lock()
	src := d.source
	d.state.Unlock()
	n := 0
	if src != nil {
		var err error
		n, err = src.ReadFloat32s(b.data)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n < 0 || n > len(b.data) {
			return errors.New("coreaudio: invalid sample count")
		}
	}
	clear(b.data[n:])
	return s.q.enqueue(b.id)
}

// Start primes all buffers before playback and recreates a stopped queue.
func (d *Driver) Start() error {
	d.life.Lock()
	defer d.life.Unlock()
	if d.create == nil {
		return errors.New("coreaudio: not open")
	}
	if err := d.Err(); err != nil {
		return err
	}
	if d.active == nil {
		s, err := d.newSession(d.create)
		if err != nil {
			return err
		}
		d.active = s
	}
	s := d.active
	if s.done != nil {
		return nil
	}
	for _, b := range s.buffers {
		if err := d.fill(s, b); err != nil {
			return errors.Join(err, d.release())
		}
	}
	sessions.Store(s.token, s)
	if err := s.q.start(); err != nil {
		return errors.Join(err, d.release())
	}
	s.stop, s.done = make(chan struct{}), make(chan struct{})
	go d.run(s)
	return nil
}

func (d *Driver) run(s *session) {
	defer close(s.done)
	timer := time.NewTimer(max(2500*time.Millisecond, d.timeout))
	defer timer.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-timer.C:
			d.setError(errors.New("coreaudio: playback stalled"))
			return
		case id := <-s.returns:
			select {
			case <-s.stop:
				return
			default:
			}
			if err := d.refill(s, id); err != nil {
				d.setError(err)
				return
			}
			timer.Reset(d.timeout)
		}
	}
}

func (d *Driver) refill(s *session, id uintptr) error {
	if s.overflow.Load() {
		return errors.New("coreaudio: excess buffer returns")
	}
	for _, b := range s.buffers {
		if b.id == id {
			return d.fill(s, b)
		}
	}
	return errors.New("coreaudio: unknown buffer")
}

func (d *Driver) release() error {
	s := d.active
	if s == nil {
		return nil
	}
	d.active = nil
	sessions.Delete(s.token)
	var err error
	if s.done != nil {
		close(s.stop)
		<-s.done
		err = s.q.stop()
	}
	return errors.Join(err, s.q.dispose())
}

// Stop fences reads and disposes the queue, retaining the source and format.
func (d *Driver) Stop() error {
	d.life.Lock()
	defer d.life.Unlock()
	return d.release()
}

// Close releases the queue and source, allowing a fresh Open.
func (d *Driver) Close() error {
	d.life.Lock()
	defer d.life.Unlock()
	err := d.release()
	d.create = nil
	d.SetSource(nil)
	return err
}
