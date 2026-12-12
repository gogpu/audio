// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package host_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gogpu/audio"
	"github.com/gogpu/audio/host"
)

type readFunc func([]float32) (int, error)

func (f readFunc) ReadFloat32s(p []float32) (int, error) { return f(p) }

func ExampleDriver_Callback() {
	output := host.New(48000, 2)
	ctx, err := audio.NewContext(audio.WithDriver(output), audio.WithSampleRate(48000), audio.WithChannels(2))
	if err != nil {
		panic(err)
	}
	defer ctx.Close()

	var pcm bytes.Buffer
	if err = binary.Write(&pcm, binary.LittleEndian, []float32{.5, -.25, .125, 1}); err != nil {
		panic(err)
	}
	ctx.NewPlayer(&pcm).Play()

	// Give this method value to the embedding application. Each call
	// renders directly into a buffer provided by that application.
	callback := output.Callback
	block := make([]float32, 4)
	n, err := callback(block)
	fmt.Println(n, block, err)
	// Output: 4 [0.5 -0.25 0.125 1] <nil>
}

func openDriver(t *testing.T) *host.Driver {
	t.Helper()
	d := host.New(48000, 2)
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d
}

func checkSilence(t *testing.T, d *host.Driver, samples int, want error) {
	t.Helper()
	p := make([]float32, samples)
	for i := range p {
		p[i] = 42
	}
	n, err := d.Callback(p)
	if n != 0 || !errors.Is(err, want) || !slices.Equal(p, make([]float32, len(p))) {
		t.Fatalf("got %d %v %v, want silence and %v", n, p, err, want)
	}
}

func TestFormat(t *testing.T) {
	d := host.New(48000, 2)
	if _, err := audio.NewContext(audio.WithDriver(d)); err == nil {
		t.Fatal("accepted implicit rate conversion")
	}
	for _, v := range [][3]int{{0, 2, 20}, {48000, 0, 20}, {48000, 1, 20}, {44100, 2, 20}, {48000, 2, 0}} {
		if err := d.Open(v[0], v[1], v[2]); !errors.Is(err, host.ErrFormat) {
			t.Fatalf("format %v: %v", v, err)
		}
	}
	if err := host.New(-1, 2).Open(-1, 2, 20); !errors.Is(err, host.ErrFormat) {
		t.Fatal(err)
	}
	checkSilence(t, &host.Driver{}, 2, host.ErrBuffer)
}

func TestLifecycle(t *testing.T) {
	d := host.New(48000, 2)
	if !errors.Is(d.Start(), host.ErrClosed) {
		t.Fatal("started before Open")
	}
	checkSilence(t, d, 4, nil)
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(d.Open(48000, 2, 20), host.ErrOpen) {
		t.Fatal("accepted double Open")
	}
	reads := 0
	d.SetSource(readFunc(func(p []float32) (int, error) {
		reads++
		for i := range p {
			p[i] = float32(reads)
		}
		return len(p), nil
	}))
	checkSilence(t, d, 4, nil)
	for i := 1; i <= 2; i++ {
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		checkSilence(t, d, 0, nil)
		checkSilence(t, d, 3, host.ErrBuffer)
		p := make([]float32, 2*i)
		if n, err := d.Callback(p); n != len(p) || err != nil || p[0] != float32(i) {
			t.Fatal(n, p, err)
		}
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		checkSilence(t, d, 4, nil)
	}
	if reads != 2 {
		t.Fatal("unexpected reads", reads)
	}
	for range 2 {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		checkSilence(t, d, 4, nil)
	}
	if !errors.Is(d.Start(), host.ErrClosed) {
		t.Fatal("started after Close")
	}
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	checkSilence(t, d, 4, nil)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOutputBoundaries(t *testing.T) {
	d := openDriver(t)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{-1, 1, 3, 6} {
		d.SetSource(readFunc(func(p []float32) (int, error) {
			p[0] = 123
			return bad, nil
		}))
		checkSilence(t, d, 4, host.ErrCount)
	}
	fault := errors.New("read failure")
	for _, want := range []error{nil, io.EOF, fault} {
		d.SetSource(readFunc(func(p []float32) (int, error) {
			if len(p) != 4 || cap(p) != len(p) {
				t.Fatal("exposed extra capacity", len(p), cap(p))
			}
			copy(p, []float32{1, -1, .5, .5})
			return 2, want
		}))
		p := []float32{9, 9, 9, 9, 9}
		n, err := d.Callback(p[:4])
		if n != 2 || !errors.Is(err, want) || !slices.Equal(p, []float32{1, -1, 0, 0, 9}) {
			t.Fatal(n, p, err)
		}
	}
	d.SetSource(nil)
	checkSilence(t, d, 2, nil)
}

func TestMixerCallback(t *testing.T) {
	d := host.New(48000, 2)
	ctx, err := audio.NewContext(audio.WithDriver(d), audio.WithSampleRate(48000))
	if err != nil {
		t.Fatal(err)
	}
	defer ctx.Close()
	for range 2 {
		var pcm bytes.Buffer
		if err := binary.Write(&pcm, binary.LittleEndian, []float32{.75, -.75, .25, -.125}); err != nil {
			t.Fatal(err)
		}
		ctx.NewPlayer(&pcm).Play()
	}
	callback := d.Callback
	p := []float32{9, 9, 9, 9, 9, 9}
	n, err := callback(p)
	if n != 6 || err != nil || !slices.Equal(p, []float32{1, -1, .5, -.25, 0, 0}) {
		t.Fatal(n, p, err)
	}
	if err := ctx.Close(); err != nil {
		t.Fatal(err)
	}
	checkSilence(t, d, 6, nil)
}

func TestCallbackAllocs(t *testing.T) {
	d := openDriver(t)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	d.SetSource(readFunc(func(p []float32) (int, error) { p[0] = .5; return 2, io.EOF }))
	buf := make([]float32, 960)
	callback := d.Callback
	if got := testing.AllocsPerRun(1000, func() {
		if n, err := callback(buf); n != 2 || !errors.Is(err, io.EOF) || buf[0] != .5 {
			panic("failed pull")
		}
		if n, err := callback(buf[:1]); n != 0 || !errors.Is(err, host.ErrBuffer) {
			panic("invalid buffer accepted")
		}
	}); got != 0 {
		t.Fatalf("got %.2f allocations per pair of callbacks", got)
	}
}

func TestWarmedMixerCallbackAllocs(t *testing.T) {
	d := host.New(48000, 2)
	ctx, err := audio.NewContext(audio.WithDriver(d), audio.WithSampleRate(48000))
	if err != nil {
		t.Fatal(err)
	}
	defer ctx.Close()
	const samples = 960
	const runs = 100
	// Include the warm-up pull in the stream to keep the player active.
	var pcm bytes.Buffer
	if err := binary.Write(&pcm, binary.LittleEndian, float32(.25)); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat(pcm.Bytes(), samples*(runs+1))
	ctx.NewPlayer(bytes.NewReader(data)).Play()
	out := make([]float32, samples)
	callback := d.Callback
	if got := testing.AllocsPerRun(runs, func() {
		n, err := callback(out)
		if n != samples || err != nil || out[samples-1] != .25 {
			panic("unexpected mixer output")
		}
	}); got != 0 {
		t.Fatalf("got %.2f allocations per warmed mixer pull", got)
	}
}

func TestShutdownFencesSource(t *testing.T) {
	for _, op := range []string{"Stop", "Close"} {
		t.Run(op, func(t *testing.T) {
			d := openDriver(t)
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var finished atomic.Bool
			d.SetSource(readFunc(func(p []float32) (int, error) {
				close(entered)
				<-release
				// Source changes are safe during an in-flight callback.
				d.SetSource(nil)
				finished.Store(true)
				return len(p), nil
			}))
			if err := d.Start(); err != nil {
				t.Fatal(err)
			}
			read := make(chan error, 1)
			go func() { _, err := d.Callback(make([]float32, 2)); read <- err }()
			<-entered
			checkSilence(t, d, 4, host.ErrBusy)
			stop := d.Stop
			if op == "Close" {
				stop = d.Close
			}
			stopping := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				close(stopping)
				err := stop()
				if !finished.Load() {
					err = errors.New("shutdown returned before read")
				}
				done <- err
			}()
			<-stopping
			select {
			case err := <-done:
				unblock()
				t.Fatal("early shutdown", err)
			case <-time.After(10 * time.Millisecond):
			}
			unblock()
			for _, result := range []chan error{read, done} {
				select {
				case err := <-result:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("shutdown deadlock")
				}
			}
			checkSilence(t, d, 2, nil)
		})
	}
}

func TestConcurrentCallbacks(t *testing.T) {
	d := openDriver(t)
	var active atomic.Bool
	src := readFunc(func(p []float32) (int, error) {
		if active.Swap(true) {
			t.Error("concurrent source reads")
		}
		defer active.Store(false)
		p[0], p[1] = 1, -1
		return 2, nil
	})
	d.SetSource(src)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() {
			p := make([]float32, 2)
			for range 1000 {
				n, err := d.Callback(p)
				if n == 0 && (err == nil || errors.Is(err, host.ErrBusy)) && p[0] == 0 && p[1] == 0 {
					continue
				}
				if n != 2 || err != nil || p[0] != 1 || p[1] != -1 {
					t.Error(n, p, err)
					return
				}
			}
		})
	}
	for range 500 {
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		d.SetSource(src)
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
	}
	group.Wait()
}
