// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package plan9audio

import (
	"bytes"
	"errors"
	"io"
	"math"
	"testing"
	"testing/synctest"
)

type sourceFunc func([]float32) (int, error)

func (f sourceFunc) ReadFloat32s(b []float32) (int, error) { return f(b) }

type device struct {
	write    func([]byte) (int, error)
	closed   int
	closeErr error
}

func (d *device) open() (io.WriteCloser, error) { return d, nil }
func (d *device) Write(p []byte) (int, error)   { return d.write(p) }
func (d *device) Close() error                  { d.closed++; return d.closeErr }

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPCMAndShortWrites(t *testing.T) {
	var d Driver
	var output bytes.Buffer
	dev := &device{write: func(b []byte) (int, error) {
		// Deliberately split frames and individual samples.
		if len(b) > 7 {
			n, _ := output.Write(b[:7])
			return n, io.ErrShortWrite
		}
		return output.Write(b)
	}}
	check(t, d.Open(44100, 2, 1, dev.open))
	defer d.Close()
	d.SetSource(sourceFunc(func(b []float32) (int, error) {
		for i := range b {
			b[i] = 1
		}
		return len(b), nil
	}))
	check(t, d.transfer())
	output.Reset()
	d.SetSource(sourceFunc(func(b []float32) (int, error) {
		return copy(b, []float32{1, -1, .5, -.5, 1.5, -1.5, float32(math.NaN()), float32(math.Inf(-1)), 1.0 / 32768, -1.0 / 32768}), io.EOF
	}))
	check(t, d.transfer())
	want := make([]byte, 45*4)
	copy(want, []byte{0xff, 0x7f, 0, 0x80, 0, 0x40, 0, 0xc0, 0xff, 0x7f, 0, 0x80, 0, 0, 0, 0x80, 1, 0, 0xff, 0xff})
	if !bytes.Equal(output.Bytes(), want) {
		t.Fatalf("PCM %x, want %x", output.Bytes(), want)
	}
	d.SetSource(nil)
	output.Reset()
	check(t, d.transfer())
	if !bytes.Equal(output.Bytes(), make([]byte, len(want))) {
		t.Fatal("nil source did not clear previous PCM")
	}
}

func TestWriteProgress(t *testing.T) {
	for _, tc := range []struct {
		count     int
		err, want error
	}{
		{-1, nil, io.ErrShortWrite}, {5, nil, io.ErrShortWrite}, {0, nil, io.ErrNoProgress}, {0, io.ErrShortWrite, io.ErrShortWrite}, {1, io.ErrClosedPipe, io.ErrClosedPipe},
	} {
		dev := &device{write: func([]byte) (int, error) { return tc.count, tc.err }}
		if err := writeBlock(dev, make([]byte, 4)); !errors.Is(err, tc.want) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestFormatAndOpen(t *testing.T) {
	var d Driver
	if d.Start() == nil {
		t.Fatal("start before open")
	}
	check(t, d.Stop())
	check(t, d.Close())
	attempts := 0
	missing := func() (io.WriteCloser, error) { attempts++; return nil, io.ErrClosedPipe }
	for _, c := range [][3]int{{48000, 2, 20}, {44100, 1, 20}, {44100, 2, 0}, {44100, 2, 1001}} {
		if err := d.Open(c[0], c[1], c[2], missing); err == nil || attempts != 0 {
			t.Fatal("invalid configuration opened the device", c)
		}
	}
	if !errors.Is(d.Open(44100, 2, 20, missing), io.ErrClosedPipe) || attempts != 1 {
		t.Fatal("lost open error")
	}
	dev := new(device)
	check(t, d.Open(44100, 2, 1000, dev.open))
	if len(d.pcm) != 882*4 || d.Open(44100, 2, 1, missing) == nil || attempts != 1 {
		t.Fatal("block cap or duplicate open")
	}
	check(t, d.Close())
	check(t, d.Close())
	if dev.closed != 1 {
		t.Fatal("close count", dev.closed)
	}
}

func TestDeviceFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		dev := &device{write: func([]byte) (int, error) { return 4, io.ErrClosedPipe }, closeErr: io.ErrUnexpectedEOF}
		check(t, d.Open(44100, 2, 20, dev.open))
		check(t, d.Start())
		synctest.Wait()
		for _, err := range []error{d.Err(), d.Start(), d.Stop()} {
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatal(err)
			}
		}
		if err := d.Close(); !errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
		if dev.closed != 1 {
			t.Fatal("close count", dev.closed)
		}
		check(t, d.Open(44100, 2, 20, new(device).open))
		check(t, d.Err())
		check(t, d.Close())
	})
}

func TestSourceErrors(t *testing.T) {
	var d Driver
	check(t, d.Open(44100, 2, 20, new(device).open))
	defer d.Close()
	for _, n := range []int{-1, len(d.samples) + 1} {
		d.SetSource(sourceFunc(func([]float32) (int, error) { return n, nil }))
		if err := d.transfer(); err == nil {
			t.Fatal("accepted invalid count", n)
		}
	}
	d.SetSource(sourceFunc(func([]float32) (int, error) { return 0, io.ErrUnexpectedEOF }))
	if !errors.Is(d.transfer(), io.ErrUnexpectedEOF) {
		t.Fatal("lost read error")
	}
}

func TestStopWaitsForReadAndRetainsSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		dev := &device{write: func([]byte) (int, error) { t.Error("write started after stop"); return 0, io.ErrClosedPipe }}
		check(t, d.Open(44100, 2, 20, dev.open))
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		d.SetSource(sourceFunc(func(b []float32) (int, error) { entered <- struct{}{}; <-release; return len(b), nil }))
		for range 2 {
			check(t, d.Start())
			check(t, d.Start())
			<-entered
			go func() { done <- d.Stop() }()
			synctest.Wait()
			if len(done) != 0 || dev.closed != 0 {
				t.Fatal("stop returned during read or closed device")
			}
			release <- struct{}{}
			check(t, <-done)
		}
		check(t, d.Close())
		if dev.closed != 1 {
			t.Fatal(dev.closed)
		}
	})
}

func TestCloseFencesPartialWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var output bytes.Buffer
		dev := &device{write: func(b []byte) (int, error) {
			if output.Len() == 0 {
				close(entered)
				<-release
				return output.Write(b[:1])
			}
			return output.Write(b)
		}}
		check(t, d.Open(44100, 2, 20, dev.open))
		check(t, d.Start())
		<-entered
		go func() { done <- d.Close() }()
		synctest.Wait()
		if len(done) != 0 || dev.closed != 0 {
			t.Fatal("device closed during write")
		}
		close(release)
		check(t, <-done)
		if output.Len() != 882*4 || dev.closed != 1 {
			t.Fatal("incomplete block or duplicate close", output.Len(), dev.closed)
		}
	})
}
