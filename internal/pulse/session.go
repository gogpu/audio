// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

// Package pulse drives the asynchronous libpulse API using a nonblocking
// main loop. Each Session has one owner and no callbacks from C into Go.
package pulse

import (
	"errors"
	"fmt"
	"time"
	"unsafe"
)

const (
	contextReady   = 4 // PA_CONTEXT_READY
	streamReady    = 2 // PA_STREAM_READY
	connectTimeout = time.Second
)

// Session owns the event loop, server connection and playback stream.
type Session struct {
	api               *native
	loop, ctx, stream unsafe.Pointer
	lastIndex         int64
}

// Open connects to the selected PulseAudio server and waits for the stream
// to become writable. Creating a connection never starts a system daemon.
func Open(rate, channels, targetBytes int) (*Session, error) {
	api, err := loadNative()
	if err != nil {
		return nil, err
	}
	s := &Session{api: api, lastIndex: -1}
	if err := s.connect(rate, channels, targetBytes); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) connect(rate, channels, targetBytes int) error {
	var err error
	if s.loop, err = s.api.loopNew(); err != nil {
		return err
	}
	if s.ctx, err = s.api.contextNew(s.loop); err != nil {
		return err
	}
	if err := s.api.contextConnect(s.ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(connectTimeout)
	if err = s.waitReady(s.api.contextState, s.ctx, contextReady, deadline); err != nil {
		return fmt.Errorf("pulse: connect: %w", err)
	}
	if s.stream, err = s.api.streamNew(s.ctx, rate, channels); err != nil {
		return err
	}
	if err := s.api.streamConnect(s.stream, targetBytes); err != nil {
		return err
	}
	if err = s.waitReady(s.api.streamState, s.stream, streamReady, deadline); err != nil {
		return fmt.Errorf("pulse: playback: %w", err)
	}
	return nil
}

func (s *Session) waitReady(state func(unsafe.Pointer) int, object unsafe.Pointer, ready int, deadline time.Time) error {
	for time.Now().Before(deadline) {
		if err := s.api.iterate(s.loop); err != nil {
			return err
		}
		status := state(object)
		if status == ready {
			return nil
		}
		if status < 0 || status > ready {
			return fmt.Errorf("unexpected state %d", status)
		}
		time.Sleep(time.Millisecond)
	}
	return errors.New("server timed out")
}

// Poll dispatches pending messages, then returns writable bytes and whether
// the server reported a new underflow position since the preceding poll.
func (s *Session) Poll() (int, bool, error) {
	if s.stream == nil {
		return 0, false, errors.New("pulse: session closed")
	}
	if err := s.api.iterate(s.loop); err != nil {
		return 0, false, err
	}
	if s.api.contextState(s.ctx) != contextReady || s.api.streamState(s.stream) != streamReady {
		return 0, false, errors.New("pulse: playback connection lost")
	}
	index, err := s.api.underflowIndex(s.stream)
	if err != nil {
		return 0, false, err
	}
	changed := index >= 0 && index != s.lastIndex
	if changed {
		s.lastIndex = index
	}
	n, err := s.api.writable(s.stream)
	return n, changed, err
}

// Write copies one interleaved floating-point block into the server queue.
func (s *Session) Write(samples []float32) error {
	if s.stream == nil {
		return errors.New("pulse: session closed")
	}
	if err := s.api.write(s.stream, samples); err != nil {
		return err
	}
	// Flush pending writes now instead of spending another polling
	// period with data queued only on the client.
	return s.api.iterate(s.loop)
}

// Close disconnects without waiting for the server to drain queued samples.
func (s *Session) Close() {
	if s.stream != nil {
		s.api.streamFree(s.stream)
		s.stream = nil
	}
	if s.ctx != nil {
		s.api.contextFree(s.ctx)
		s.ctx = nil
	}
	if s.loop != nil {
		s.api.loopFree(s.loop)
		s.loop = nil
	}
}
