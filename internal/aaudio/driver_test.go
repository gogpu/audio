// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package aaudio

import (
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

type fakeStream struct {
	starts, stops, closes       int
	startErr, stopErr, closeErr error
	writeBlock                  func([]float32) (int, error)
}

func (s *fakeStream) start() error { s.starts++; return s.startErr }
func (s *fakeStream) stop() error  { s.stops++; return s.stopErr }
func (s *fakeStream) close() error { s.closes++; return s.closeErr }
func (s *fakeStream) write(b []float32) (int, error) {
	if s.writeBlock == nil {
		return 0, nil
	}
	return s.writeBlock(b)
}
func (s *fakeStream) open(config) (stream, error) { return s, nil }

type sourceFunc func([]float32) (int, error)

func (f sourceFunc) ReadFloat32s(b []float32) (int, error) { return f(b) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPartialWritesAndRouteLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		lost := errors.New("route disconnected")
		reads, writes := 0, 0
		var backoff time.Time
		// Two 1 ms blocks. A short final source read must not repeat old samples.
		first := []float32{1, -1, 2, -2, 3, -3, 4, -4, 5, -5, 6, -6, 7, -7, 8, -8}
		second := make([]float32, len(first))
		second[0], second[1] = 9, -9
		s := &fakeStream{writeBlock: func(b []float32) (int, error) {
			writes++
			switch writes {
			case 1:
				if !slices.Equal(b, first) {
					t.Errorf("first block %v", b)
				}
				return 3, nil
			case 2, 3:
				if !slices.Equal(b, first[6:]) || reads != 1 {
					t.Errorf("tail %v after %d reads", b, reads)
				}
				if writes == 2 {
					backoff = time.Now()
					return 0, nil
				}
				if time.Since(backoff) != time.Millisecond {
					t.Error("zero progress should back off")
				}
				return 5, nil
			default:
				if !slices.Equal(b, second) {
					t.Errorf("short read %v", b)
				}
				return 0, lost
			}
		}}
		must(t, d.open(8000, 2, 1, s.open))
		d.SetSource(sourceFunc(func(b []float32) (int, error) {
			reads++
			if reads == 1 {
				return copy(b, first), nil
			}
			return copy(b, second[:2]), io.EOF
		}))
		must(t, d.Start())
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if !errors.Is(d.Err(), lost) || writes != 4 || reads != 2 || s.stops != 1 || s.closes != 1 {
			t.Fatalf("loss %v writes=%d reads=%d stream=%+v", d.Err(), writes, reads, s)
		}
		if !errors.Is(d.Start(), lost) {
			t.Fatal("restarted a failed route")
		}
		must(t, d.Close())
		if s.closes != 1 || !errors.Is(d.Err(), lost) {
			t.Fatal("duplicate cleanup or lost error")
		}
		next := new(fakeStream)
		must(t, d.open(8000, 2, 1, next.open))
		if d.Err() != nil {
			t.Fatal(d.Err())
		}
		must(t, d.Close())
		if next.starts != 0 || next.stops != 0 || next.closes != 1 {
			t.Fatal("close before start", next)
		}
	})
}

func TestStopAndRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		if d.Start() == nil {
			t.Fatal("start before open")
		}
		var streams []*fakeStream
		reads := 0
		create := func(c config) (stream, error) {
			if c != (config{48000, 2, 960}) {
				t.Fatal("configuration", c)
			}
			s := new(fakeStream)
			streams = append(streams, s)
			return s, nil
		}
		must(t, d.open(48000, 2, 20, create))
		if d.open(48000, 2, 20, create) == nil {
			t.Fatal("opened twice")
		}
		d.SetSource(sourceFunc(func(b []float32) (int, error) {
			if len(b) != 960 {
				t.Errorf("block size %d", len(b))
			}
			reads++
			return len(b), nil
		}))
		for i := range 2 {
			must(t, d.Start())
			must(t, d.Start())
			synctest.Wait()
			must(t, d.Stop())
			must(t, d.Stop())
			if len(streams) != i+1 || reads != i+1 {
				t.Fatal("source or route lost", reads, streams)
			}
			s := streams[i]
			if s.starts != 1 || s.stops != 1 || s.closes != 1 {
				t.Fatal(s)
			}
		}
		must(t, d.Close())
		must(t, d.Close())
	})
}

func TestStallAndSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		s := &fakeStream{writeBlock: func(b []float32) (int, error) {
			if len(b) != 441 || slices.ContainsFunc(b, func(x float32) bool { return x != 0 }) {
				t.Error("expected 10 ms mono silence")
			}
			return 0, nil
		}}
		must(t, d.open(44100, 1, 20, s.open))
		must(t, d.Start())
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if d.Err() != nil {
			t.Fatal("premature timeout", d.Err())
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if d.Err() == nil || s.stops != 1 || s.closes != 1 {
			t.Fatal("stall not reported and released")
		}
		must(t, d.Close())
	})
}

func TestOpenAndStartErrors(t *testing.T) {
	var d Driver
	s := new(fakeStream)
	for _, c := range [][3]int{{7999, 1, 10}, {384001, 1, 10}, {48000, 0, 1}, {48000, 33, 1}, {48000, 1, 0}, {48000, 1, 1001}} {
		if d.open(c[0], c[1], c[2], s.open) == nil {
			t.Fatal("invalid format accepted", c)
		}
	}
	if err := d.open(48000, 2, 20, func(config) (stream, error) { return nil, io.ErrUnexpectedEOF }); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	s.startErr, s.stopErr, s.closeErr = errors.New("start"), errors.New("stop"), errors.New("close")
	must(t, d.open(48000, 2, 20, s.open))
	err := d.Start()
	for _, want := range []error{s.startErr, s.stopErr, s.closeErr} {
		if !errors.Is(err, want) || !errors.Is(d.Err(), want) {
			t.Fatal("missing error", want, err, d.Err())
		}
	}
	must(t, d.Close())
	if s.closes != 1 || s.stops != 1 {
		t.Fatal("cleanup", s)
	}
}

func TestReadAndWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		read, written int
		err           error
	}{
		{-1, 0, nil}, {100, 0, nil}, {0, 0, io.ErrUnexpectedEOF}, {0, -1, nil}, {0, 9, nil},
	} {
		synctest.Test(t, func(t *testing.T) {
			var d Driver
			s := &fakeStream{writeBlock: func([]float32) (int, error) { return tc.written, nil }}
			must(t, d.open(8000, 2, 1, s.open))
			d.SetSource(sourceFunc(func([]float32) (int, error) { return tc.read, tc.err }))
			must(t, d.Start())
			synctest.Wait()
			if d.Err() == nil || (tc.err != nil && !errors.Is(d.Err(), tc.err)) || s.closes != 1 {
				t.Fatal(tc, d.Err())
			}
			must(t, d.Close())
		})
	}
}

func TestCloseFencesWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		writing, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		s := &fakeStream{writeBlock: func([]float32) (int, error) { close(writing); <-release; return 1, nil }}
		must(t, d.open(48000, 2, 20, s.open))
		must(t, d.Start())
		<-writing
		go func() { done <- d.Close() }()
		synctest.Wait()
		if s.closes != 0 || s.stops != 0 {
			t.Fatal("released stream during write")
		}
		close(release)
		must(t, <-done)
		if s.closes != 1 || s.stops != 1 {
			t.Fatal(s)
		}
	})
}

func TestFailedRouteReopenCanRetry(t *testing.T) {
	var d Driver
	first, next := new(fakeStream), new(fakeStream)
	attempts := 0
	create := func(config) (stream, error) {
		attempts++
		switch attempts {
		case 1:
			return first, nil
		case 2:
			return nil, io.ErrClosedPipe
		default:
			return next, nil
		}
	}
	must(t, d.open(44100, 2, 20, create))
	must(t, d.Stop())
	if !errors.Is(d.Start(), io.ErrClosedPipe) {
		t.Fatal("missing reopen failure")
	}
	must(t, d.Start())
	must(t, d.Close())
	if first.closes != 1 || next.closes != 1 || attempts != 3 {
		t.Fatal(first, next, attempts)
	}
}
