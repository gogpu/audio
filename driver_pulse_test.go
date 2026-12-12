// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build ((linux && !android) || (freebsd && gogpu_pulse)) && (amd64 || arm64)

package audio

import (
	"errors"
	"io"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type testPulse struct {
	closed, lost atomic.Bool
	blocks       chan []float32
}

func (s *testPulse) Poll() (int, bool, error) {
	if s.lost.Load() {
		return 0, false, io.ErrClosedPipe
	}
	return 19, true, nil // two complete stereo frames, three extra bytes
}

func (s *testPulse) Write(buf []float32) error {
	select {
	case s.blocks <- slices.Clone(buf):
	default:
	}
	return nil
}

func (s *testPulse) Close() { s.closed.Store(true) }

type pulseSource func([]float32) (int, error)

func (f pulseSource) ReadFloat32s(b []float32) (int, error) { return f(b) }

func TestPulseLifecycle(t *testing.T) {
	d, ok := defaultDriver().(*PulseDriver)
	if !ok {
		t.Fatal("missing PulseAudio output")
	}
	if d.Start() == nil {
		t.Fatal("start before open")
	}
	for _, spec := range [][3]int{{0, 1, 20}, {48000, 0, 20}, {48000, 33, 20}, {48000, 2, -1}, {48000, 2, 1001}} {
		if d.Open(spec[0], spec[1], spec[2]) == nil {
			t.Fatal(spec)
		}
	}
	var s *testPulse
	d.open = func(rate, ch, size int) (playbackSession, error) {
		if rate != 48000 || ch != 2 || size != 7680 {
			t.Fatal(rate, ch, size)
		}
		s = &testPulse{blocks: make(chan []float32, 1)}
		return s, nil
	}
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Open(48000, 2, 20) == nil {
		t.Fatal("duplicate open")
	}
	d.SetSource(pulseSource(func(b []float32) (int, error) {
		b[0], b[1], b[2], b[3] = .25, -.25, .5, -.5
		return 2, io.EOF
	}))
	for i := range 2 {
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		select {
		case block := <-s.blocks:
			if !slices.Equal(block, []float32{.25, -.25, 0, 0}) {
				t.Fatal(block)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no samples")
		}
		if i == 0 {
			if err := d.Stop(); err != nil || !s.closed.Load() {
				t.Fatal("stop", err)
			}
		}
	}
	s.lost.Store(true)
	select {
	case <-d.done:
	case <-time.After(time.Second):
		t.Fatal("server loss not detected")
	}
	if !errors.Is(d.Err(), io.ErrClosedPipe) || d.Underruns() < 2 {
		t.Fatal(d.Err(), d.Underruns())
	}
	if err := d.Close(); err != nil || !s.closed.Load() {
		t.Fatal(err)
	}
	if err := d.Open(48000, 2, 20); err != nil || d.Err() != nil || d.Underruns() != 0 {
		t.Fatal(err)
	}
}

func TestPulseCloseWaitsForRead(t *testing.T) {
	d := NewPulseDriver()
	s := new(testPulse)
	d.open = func(int, int, int) (playbackSession, error) { return s, nil }
	if err := d.Open(44100, 2, 20); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	d.SetSource(pulseSource(func(b []float32) (int, error) {
		entered <- struct{}{}
		<-release
		return len(b), nil
	}))
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- d.Close() }()
	select {
	case <-closed:
		t.Fatal("close returned during read")
	case <-time.After(10 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-closed:
		if err != nil || !s.closed.Load() {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("close blocked")
	}
}

func TestPulseSourceErrors(t *testing.T) {
	d := NewPulseDriver()
	d.block = make([]float32, 20)
	d.session = new(testPulse)
	for _, n := range []int{-1, 21} {
		d.SetSource(pulseSource(func([]float32) (int, error) { return n, nil }))
		if err := d.fill(20); err == nil {
			t.Fatal("accepted invalid length", n)
		}
	}
	d.SetSource(pulseSource(func([]float32) (int, error) { return 0, io.ErrUnexpectedEOF }))
	if err := d.fill(20); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}

// Opt in only on a test server. Ordinary tests never contact an audio sink.
func TestPulsePlayback(t *testing.T) {
	if os.Getenv("GOGPU_AUDIO_TEST_PULSE") != "1" || os.Getenv("PULSE_SERVER") == "" {
		t.Skip("set GOGPU_AUDIO_TEST_PULSE=1 and PULSE_SERVER to an isolated server")
	}
	d := NewPulseDriver()
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var frames atomic.Uint64
	d.SetSource(pulseSource(func(b []float32) (int, error) {
		clear(b)
		frames.Add(uint64(len(b) / 2))
		return len(b), nil
	}))
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := d.Stop(); err != nil {
		t.Fatal(err)
	}
	if d.Err() != nil || frames.Load() < 40000 || frames.Load() > 60000 {
		t.Fatalf("frames=%d error=%v", frames.Load(), d.Err())
	}
	t.Logf("frames=%d server underflows=%d", frames.Load(), d.Underruns())
}

func TestPulseNoServer(t *testing.T) {
	t.Setenv("PULSE_SERVER", "unix:"+t.TempDir()+"/missing")
	ctx, err := NewContext()
	if err == nil {
		ctx.Close()
		t.Fatal("missing server reported as working audio")
	}
	silent, err := NewContext(WithDriver(&NullDriver{}))
	if err != nil {
		t.Fatal("explicit null device", err)
	}
	silent.Close()
}

func TestPulsePlaybackWatch(t *testing.T) {
	now := time.Unix(0, 0)
	w := playbackWatch{last: now}
	check := func(timeout, want time.Duration) {
		t.Helper()
		if w.stalled(now.Add(want), timeout) || !w.stalled(now.Add(want+time.Nanosecond), timeout) {
			t.Fatalf("expected stall only after %s with %+v", want, w)
		}
	}
	const normal = 500 * time.Millisecond
	const starting = 2500 * time.Millisecond
	check(normal, starting)
	check(3*time.Second, 3*time.Second)
	// The server's initial grant may be larger than our per-poll bound.
	w.wrote(now, 12000, 7680)
	check(normal, starting)
	now = now.Add(time.Millisecond)
	w.wrote(now, 4320, 4320)
	check(normal, starting)
	// A fresh request proves consumption. Keep normal freeze detection
	// even when the next grant is split into multiple writes again.
	now = now.Add(2 * time.Second)
	w.wrote(now, 8192, 7680)
	check(normal, normal)
	now = now.Add(time.Millisecond)
	w.wrote(now, 512, 512)
	check(normal, normal)
	check(3*time.Second, 3*time.Second)
}
