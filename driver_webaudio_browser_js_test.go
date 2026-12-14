// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build js && wasm

package audio

import (
	"math"
	"syscall/js"
	"testing"
	"time"
)

// TestWebAudioBrowser runs in testdata/webaudio.html on a silent sink.
func TestWebAudioBrowser(t *testing.T) {
	if js.Global().Get("awaitClick").Type() != js.TypeFunction {
		t.Skip("requires the Web Audio browser fixture")
	}
	tone := make([]float32, defaultSampleRate*2*6)
	for i := range len(tone) / 2 {
		v := float32(.25 * math.Sin(2*math.Pi*440*float64(i)/defaultSampleRate))
		tone[2*i], tone[2*i+1] = v, v
	}
	reader := makePCMReader(tone)
	d := NewWebAudioDriver()
	ctx, err := NewContext(WithDriver(d))
	if err != nil {
		t.Fatal(err)
	}
	defer ctx.Close()
	native := js.Global().Get("testContext")
	if rate := native.Get("sampleRate").Int(); rate != ctx.SampleRate() {
		t.Fatalf("graph rate %d, want %d", rate, ctx.SampleRate())
	}
	t.Log("initial state:", native.Get("state").String(), "rate:", ctx.SampleRate())
	// Silent browser contexts can be exempt from autoplay restrictions.
	// Exercise the suspended path even on those implementations.
	if native.Get("state").String() == "running" {
		native.Call("suspend")
	}
	for range 30 {
		if native.Get("state").String() == "suspended" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if native.Get("state").String() != "suspended" || !d.Suspended() {
		t.Fatal("context did not suspend")
	}
	size := reader.Len()
	ctx.NewPlayer(reader).Play()
	time.Sleep(50 * time.Millisecond)
	if reader.Len() != size {
		t.Fatal("source read while suspended")
	}
	click := make(chan error, 1)
	start := js.FuncOf(func(js.Value, []js.Value) any { click <- d.Start(); return nil })
	defer start.Release()
	js.Global().Call("awaitClick", start)
	select {
	case err = <-click:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("missing user gesture")
	}

	webCheckSignal(t, d, true)
	if err = d.Stop(); err != nil {
		t.Fatal(err)
	}
	webCheckSignal(t, d, false)
	if err = d.Start(); err != nil {
		t.Fatal(err)
	}
	webCheckSignal(t, d, true)
	if err = ctx.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if state := js.Global().Get("testContext").Get("state").String(); state != "closed" || d.Err() != nil {
		t.Fatalf("close: state %s, error %v", state, d.Err())
	}
	t.Log("scheduler underruns:", d.Underruns())
}

func webCheckSignal(t *testing.T, d *WebAudioDriver, playing bool) {
	t.Helper()
	time.Sleep(180 * time.Millisecond)
	var hz, rms float64
	for range 20 {
		if err := d.Err(); err != nil {
			t.Fatal(err)
		}
		reading := js.Global().Call("testSignal")
		hz, rms = reading.Get("hz").Float(), reading.Get("rms").Float()
		if playing && math.Abs(hz-440) < 1 && math.Abs(rms-0.177) < 0.01 || !playing && rms == 0 {
			t.Logf("playing=%t %.2f Hz RMS %.4f", playing, hz, rms)
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("playing=%t %.2f Hz RMS %.4f", playing, hz, rms)
}
