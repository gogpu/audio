// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build js && wasm

package audio

import (
	"errors"
	"io"
	"slices"
	"strings"
	"syscall/js"
	"testing"
	"time"
)

type webRead func([]float32) (int, error)

func (f webRead) ReadFloat32s(p []float32) (int, error) { return f(p) }

func TestWebAudioPull(t *testing.T) {
	d := &WebAudioDriver{channels: 2, samples: make([]float32, 8)}
	d.SetSource(webRead(func(p []float32) (int, error) {
		copy(p, []float32{1, -1, .25, .75})
		return 2, io.EOF
	}))
	if err := d.pull(); err != nil || !slices.Equal(d.samples, []float32{1, -1, 0, 0, 0, 0, 0, 0}) {
		t.Fatal(err, d.samples)
	}
	if err := d.pull(); err != nil || !slices.Equal(d.samples, make([]float32, 8)) {
		t.Fatal("expected silence", err, d.samples)
	}
	for _, bad := range []int{-1, 1, 10} {
		d.SetSource(webRead(func([]float32) (int, error) { return bad, nil }))
		if err := d.pull(); err == nil {
			t.Fatal("accepted invalid sample count", bad)
		}
	}
	fault := errors.New("read failed")
	d.SetSource(webRead(func([]float32) (int, error) { return 0, fault }))
	if !errors.Is(d.pull(), fault) {
		t.Fatal("missing source error")
	}
}

type webFixture struct {
	ctx                js.Value
	starts             []float64
	planes             [][]float32
	stops, disconnects int
}

func webFunc(t *testing.T, fn func(js.Value, []js.Value) any) js.Func {
	f := js.FuncOf(fn)
	t.Cleanup(f.Release)
	return f
}

func webMock(t *testing.T) *webFixture {
	t.Helper()
	f := &webFixture{ctx: js.Global().Get("Object").New()}
	f.ctx.Set("currentTime", 0)
	f.ctx.Set("state", "running")
	f.ctx.Set("destination", js.Global().Get("Object").New())
	success := webFunc(t, func(js.Value, []js.Value) any { return js.Global().Get("Promise").Call("resolve") })
	f.ctx.Set("resume", success)
	f.ctx.Set("close", success)
	push := webFunc(t, func(_ js.Value, args []js.Value) any {
		plane := args[0]
		f.planes = append(f.planes, []float32{float32(plane.Index(0).Float()), float32(plane.Index(1).Float())})
		return nil
	})
	f.ctx.Set("createBuffer", webFunc(t, func(js.Value, []js.Value) any {
		return map[string]any{"copyToChannel": push}
	}))
	connect := webFunc(t, func(js.Value, []js.Value) any { return nil })
	disconnect := webFunc(t, func(js.Value, []js.Value) any { f.disconnects++; return nil })
	start := webFunc(t, func(_ js.Value, args []js.Value) any { f.starts = append(f.starts, args[0].Float()); return nil })
	stop := webFunc(t, func(js.Value, []js.Value) any { f.stops++; return nil })
	f.ctx.Set("createBufferSource", webFunc(t, func(js.Value, []js.Value) any {
		return map[string]any{"connect": connect, "disconnect": disconnect, "start": start, "stop": stop}
	}))
	old := js.Global().Get("AudioContext")
	t.Cleanup(func() { js.Global().Set("AudioContext", old) })
	js.Global().Set("AudioContext", webFunc(t, func(js.Value, []js.Value) any { return f.ctx }))
	return f
}

func TestWebAudioScheduling(t *testing.T) {
	f := webMock(t)
	d := NewWebAudioDriver()
	defer d.Close()
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	d.SetSource(webRead(func(p []float32) (int, error) { copy(p, []float32{.5, -.5, .25, -.25}); return 4, nil }))
	r := &webAudioRun{timer: time.NewTimer(time.Hour)}
	defer r.timer.Stop()
	d.run = r
	pump := func() {
		if err := d.pump(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{"suspended", "interrupted"} {
		f.ctx.Set("state", state)
		pump()
		if r.count != 0 || !d.Suspended() {
			t.Fatal("enqueued audio without an active clock")
		}
	}
	f.ctx.Set("state", "running")
	pump()
	pump()
	if d.Suspended() || r.count != 4 || len(f.starts) != 4 || d.frames != 240 {
		t.Fatal(r.count, f.starts, d.frames)
	}
	if !slices.Equal(f.planes[0], []float32{.5, .25}) || !slices.Equal(f.planes[1], []float32{-.5, -.25}) {
		t.Fatal(f.planes)
	}
	for i, at := range f.starts {
		if at != float64(i+1)/200 {
			t.Fatal("non-contiguous starts", f.starts)
		}
	}
	f.ctx.Set("currentTime", .011)
	pump()
	if r.count != 4 || len(f.starts) != 5 || f.disconnects != 1 {
		t.Fatal(f.starts, f.disconnects)
	}
	f.ctx.Set("currentTime", 500)
	pump()
	if len(f.starts) != 9 || f.starts[5] != 500.005 || d.Underruns() != 1 {
		t.Fatal("unbounded catchup", f.starts, d.Underruns())
	}
	if err := d.Stop(); err != nil || d.Suspended() || f.stops != 4 || f.disconnects != 9 {
		t.Fatal(err, f.stops, f.disconnects)
	}
	d.tick(r)
	if len(f.starts) != 9 {
		t.Fatal("stale timer pulled new audio")
	}
	if err := d.Stop(); err != nil || f.stops != 4 {
		t.Fatal("double stop", err)
	}
}

func TestWebAudioOpenClose(t *testing.T) {
	f := webMock(t)
	d, ok := defaultDriver().(*WebAudioDriver)
	if !ok {
		t.Fatal("browser default is not Web Audio")
	}
	defer d.Close()
	if d.Start() == nil {
		t.Fatal("start before Open")
	}
	for _, v := range [][3]int{{0, 1, 20}, {48000, 3, 20}, {48000, 2, 0}, {96001, 2, 10}, {48000, 2, 1001}} {
		if d.Open(v[0], v[1], v[2]) == nil {
			t.Fatal("accepted invalid format", v)
		}
	}
	for range 2 {
		if err := d.Open(44100, 1, 1); err != nil || d.frames != 128 {
			t.Fatal("open", err, d.frames)
		}
		if d.Open(48000, 2, 20) == nil {
			t.Fatal("double open")
		}
		f.ctx.Set("state", "suspended")
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil || d.run != nil || d.context.Truthy() {
			t.Fatal("residual state", err)
		}
	}
	js.Global().Set("AudioContext", js.Undefined())
	if d.Open(48000, 2, 20) == nil {
		t.Fatal("accepted missing Web Audio")
	}
}

func TestWebAudioFailures(t *testing.T) {
	for _, scenario := range []string{"resume", "close", "render", "lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := webMock(t)
			d := NewWebAudioDriver()
			defer d.Close()
			if err := d.Open(48000, 2, 20); err != nil {
				t.Fatal(err)
			}
			expected := "context unavailable"
			switch scenario {
			case "resume", "close":
				expected = "request denied"
				f.ctx.Set("state", "suspended")
				f.ctx.Set(scenario, webFunc(t, func(js.Value, []js.Value) any {
					return js.Global().Get("Promise").Call("reject", expected)
				}))
			case "render":
				expected = "Web Audio"
				f.ctx.Set("createBuffer", js.Global().Get("JSON").Get("parse").Call("bind", js.Null(), "{"))
			case "lost":
				f.ctx.Set("state", "suspended")
			}
			if err := d.Start(); err != nil {
				t.Fatal(err)
			}
			if scenario == "lost" {
				f.ctx.Set("state", "closed")
			}
			if scenario == "close" {
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for range 100 {
				if err := d.Err(); err != nil {
					if !strings.Contains(err.Error(), expected) {
						t.Fatal(err)
					}
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			t.Fatal("no asynchronous failure")
		})
	}
}

// A silent Chromium sink on a 44.1 kHz graph advances 1,792 or 1,920
// frames at once. A 20 ms default queue previously drained on every step.
func TestWebAudioCoarseClock(t *testing.T) {
	f := webMock(t)
	f.ctx.Set("baseLatency", .042675736961451244)
	d := NewWebAudioDriver()
	if err := d.Open(44100, 2, 20); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r := &webAudioRun{timer: time.NewTimer(time.Hour)}
	d.run = r
	frames := 0
	for i := range 24 {
		f.ctx.Set("currentTime", float64(frames)/44100)
		if err := d.pump(r); err != nil {
			t.Fatal(err)
		}
		if i%3 == 2 {
			frames += 1792
		} else {
			frames += 1920
		}
	}
	if d.Underruns() != 0 {
		t.Fatalf("queue drained %d times with %d frames per node", d.Underruns(), d.frames)
	}
	if len(f.starts) <= webQueueSize {
		t.Fatal("no refills")
	}
	for i := 1; i < len(f.starts); i++ {
		delta := (f.starts[i]-f.starts[i-1])*44100 - float64(d.frames)
		if delta < -1e-7 || delta > 1e-7 {
			t.Fatalf("noncontiguous schedule at %d", i)
		}
	}
}
