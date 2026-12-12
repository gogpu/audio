// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package wasapi

import (
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sourceFunc func([]float32) (int, error)

func (read sourceFunc) ReadFloat32s(p []float32) (int, error) { return read(p) }

var errLost = errors.New("device invalidated")

type fakeEndpoint struct {
	fail   string
	check  func()
	calls  []string
	writes [][]float32
	padded uint32
}

func (f *fakeEndpoint) call(method string) error {
	if f.check != nil {
		f.check()
	}
	f.calls = append(f.calls, method)
	if method == f.fail {
		return errLost
	}
	return nil
}

func (f *fakeEndpoint) open(int, int) (uint32, error) { return 4, f.call("open") }
func (f *fakeEndpoint) start() error                  { return f.call("start") }
func (f *fakeEndpoint) stop() error                   { return f.call("stop") }
func (f *fakeEndpoint) close() error                  { return f.call("close") }
func (f *fakeEndpoint) padding() (uint32, error)      { return f.padded, f.call("padding") }
func (f *fakeEndpoint) wait() error {
	time.Sleep(time.Millisecond)
	return f.call("wait")
}
func (f *fakeEndpoint) write(p []float32) error {
	f.writes = append(f.writes, slices.Clone(p))
	return f.call("write")
}

func TestPlayback(t *testing.T) {
	var w worker
	d := &fakeEndpoint{padded: 1}
	if err := w.Start(); err == nil {
		t.Fatal("start before open")
	}
	if err := w.open(d, 48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.open(d, 48000, 2, 20); err == nil {
		t.Fatal("duplicate open")
	}
	if len(d.calls) != 1 {
		t.Fatal("endpoint accessed before Start", d.calls)
	}
	var reads atomic.Int32
	w.SetSource(sourceFunc(func(p []float32) (int, error) {
		reads.Add(1)
		for i := range p {
			p[i] = 1
		}
		p[0], p[1] = .2, -.2
		return 2, io.EOF
	}))
	for range 2 {
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
	}
	if reads.Load() == 0 {
		t.Fatal("not primed")
	}
	for range 2 {
		if err := w.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	n := reads.Load()
	w.SetSource(nil)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != n || w.Err() != nil {
		t.Fatal("stale read or terminal error")
	}
	if !slices.Equal(d.calls[:4], []string{"open", "padding", "write", "start"}) {
		t.Fatal(d.calls)
	}
	var starts, stops int
	for _, op := range d.calls {
		switch op {
		case "start":
			starts++
		case "stop":
			stops++
		}
	}
	if starts != 2 || stops != 2 || d.calls[len(d.calls)-1] != "close" {
		t.Fatal(d.calls)
	}
	if !slices.Equal(d.writes[0], []float32{.2, -.2, 0, 0, 0, 0}) || !slices.Equal(d.writes[len(d.writes)-1], make([]float32, 6)) {
		t.Fatal(d.writes)
	}
}

func TestEndpointFailures(t *testing.T) {
	for _, op := range []string{"open", "padding", "write", "start", "wait", "stop", "close"} {
		t.Run(op, func(t *testing.T) {
			var w worker
			d := &fakeEndpoint{fail: op}
			err := w.open(d, 48000, 2, 20)
			if err == nil {
				err = w.Start()
			}
			switch op {
			case "wait":
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-w.done:
				case <-time.After(time.Second):
					t.Fatal("lost device still polling")
				}
				err = w.Start()
			case "stop":
				err = w.Stop()
			case "close":
				err = w.Close()
			}
			if !errors.Is(err, errLost) {
				t.Fatalf("%s: %v", op, err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if op != "close" && !errors.Is(w.Err(), errLost) {
				t.Fatal("lost cause", w.Err())
			}
			if d.calls[len(d.calls)-1] != "close" {
				t.Fatal("leaked endpoint", d.calls)
			}
			if err := w.open(&fakeEndpoint{}, 48000, 2, 20); err != nil || w.Err() != nil {
				t.Fatal("reopen", err, w.Err())
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSourceFence(t *testing.T) {
	var w worker
	d := &fakeEndpoint{}
	if err := w.open(d, 48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	in, release := make(chan struct{}), make(chan struct{})
	var readDone atomic.Bool
	var reads atomic.Int32
	w.SetSource(sourceFunc(func(p []float32) (int, error) {
		if reads.Add(1) == 2 {
			close(in)
			<-release
			readDone.Store(true)
		}
		return len(p), nil
	}))
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-in:
	case <-time.After(time.Second):
		t.Fatal("no refill")
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				err = w.Stop()
			} else {
				err = w.Close()
			}
			if err != nil {
				t.Error(err)
			}
			if !readDone.Load() {
				t.Error("source still in use")
			}
		}()
	}
	joined := make(chan struct{})
	go func() { wg.Wait(); close(joined) }()
	select {
	case <-joined:
		t.Fatal("returned during source read")
	case <-time.After(10 * time.Millisecond):
	}
	w.SetSource(nil)
	close(release)
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("shutdown blocked")
	}
	if reads.Load() != 2 || d.calls[len(d.calls)-1] != "close" {
		t.Fatal(reads.Load(), d.calls)
	}
}

func TestInvalidAudio(t *testing.T) {
	var w worker
	w.SetSource(sourceFunc(func([]float32) (int, error) { return 0, io.EOF }))
	for _, cfg := range [][3]int{{0, 2, 20}, {48000, -1, 20}, {48000, 65536, 20}, {48000, 2, -1}} {
		if err := w.open(&fakeEndpoint{}, cfg[0], cfg[1], cfg[2]); err == nil {
			t.Fatal(cfg)
		}
	}
	if err := w.Close(); err != nil || w.source != nil {
		t.Fatal("source retained after open failure")
	}
	for _, read := range []sourceFunc{
		func([]float32) (int, error) { return -1, nil },
		func(p []float32) (int, error) { return len(p) + 1, nil },
		func([]float32) (int, error) { return 0, io.ErrUnexpectedEOF },
	} {
		if err := w.open(&fakeEndpoint{}, 48000, 2, 20); err != nil {
			t.Fatal(err)
		}
		w.SetSource(read)
		if err := w.Start(); err == nil || w.Err() == nil {
			t.Fatal("accepted bad source")
		}
		w.Close()
	}
	if err := w.open(&fakeEndpoint{padded: 5}, 48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err == nil {
		t.Fatal("invalid padding")
	}
	w.Close()
	full := &fakeEndpoint{padded: 4}
	last := time.Now().Add(-3 * time.Second)
	if err := w.fill(full, make([]float32, 8), 2, &last); err == nil {
		t.Fatal("stalled endpoint")
	}
}

type removedDevice struct {
	fakeEndpoint
	cleanupErr error
}

func (d *removedDevice) padding() (uint32, error) {
	if len(d.writes) > 0 {
		return 0, errLost
	}
	return d.fakeEndpoint.padding()
}

func (d *removedDevice) close() error { return d.cleanupErr }

func TestDeviceRemovalPreservesCause(t *testing.T) {
	var w worker
	d := &removedDevice{cleanupErr: errors.New("cleanup failure")}
	if err := w.open(d, 48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
	case <-time.After(time.Second):
		t.Fatal("removal did not terminate worker")
	}
	if !errors.Is(w.Err(), errLost) || !errors.Is(w.Close(), d.cleanupErr) || !errors.Is(w.Err(), errLost) {
		t.Fatal("device failure masked by cleanup")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
