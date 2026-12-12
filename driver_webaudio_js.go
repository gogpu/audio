// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build js && wasm

package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"syscall/js"
	"time"
)

const (
	webQueueSize   = 4
	webInterrupted = "interrupted"
	webClosed      = "closed"
	webRunning     = "running"
	webSuspended   = "suspended"
)

// WebAudioDriver schedules short PCM buffers on the browser's audio clock.
// Call Start from a user gesture if playback is suspended by autoplay policy.
// The source must return promptly and must not call back into the driver.
type WebAudioDriver struct {
	mu                     sync.Mutex
	context                js.Value
	source                 ReadFloat32er
	rate, channels, frames int
	samples                []float32
	scratch                []byte
	bytes, plane           js.Value
	run                    *webAudioRun
	failure                error
	closeErrors            js.Value
	underruns              uint64
}

type webAudioRun struct {
	timer       *time.Timer
	interval    time.Duration
	rejections  js.Value
	next        float64
	nodes       [webQueueSize]js.Value
	ends        [webQueueSize]float64
	head, count int
}

func defaultDriver() Driver { return NewWebAudioDriver() }

// NewWebAudioDriver returns an unopened browser audio driver.
func NewWebAudioDriver() *WebAudioDriver { return &WebAudioDriver{} }

// Open creates a dedicated AudioContext. The browser may keep it suspended
// until Start is called from an activation event.
func (d *WebAudioDriver) Open(sampleRate, channels, bufferSizeMs int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.context.Truthy() {
		return errors.New("audio: Web Audio driver already open")
	}
	if sampleRate < 8000 || sampleRate > 96000 || channels < 1 || channels > 2 || bufferSizeMs < 1 || bufferSizeMs > 1000 {
		return errors.New("audio: invalid Web Audio format or buffer size")
	}
	ctor := js.Global().Get("AudioContext")
	if ctor.Type() != js.TypeFunction {
		return errors.New("audio: Web Audio unavailable")
	}
	// Match the browser graph to the source rate so consecutive buffers
	// do not need independent resampling. Keep at least 128 frames per block.
	frames := max(128, (sampleRate*bufferSizeMs+1000*webQueueSize-1)/(1000*webQueueSize))
	err := webCall(func() {
		d.context = ctor.New(map[string]any{"sampleRate": sampleRate})
		// The graph clock may advance by an output period at a time.
		// Cover two such periods so one coarse update cannot exhaust the
		// entire queue. Bound the extra latency to the 1 s request limit.
		if base := d.context.Get("baseLatency"); base.Type() == js.TypeNumber {
			if seconds := base.Float(); seconds > 0 && !math.IsInf(seconds, 1) {
				frames = max(frames, int(math.Ceil(min(1., 2*seconds)*float64(sampleRate)/webQueueSize)))
			}
		}
		d.plane = js.Global().Get("Float32Array").New(frames)
		d.bytes = js.Global().Get("Uint8Array").New(d.plane.Get("buffer"))
	})
	if err != nil {
		if d.context.Truthy() {
			_ = webCall(func() { webPromise(d.context, "close") })
			d.context = js.Undefined()
		}
		return err
	}
	d.rate, d.channels, d.frames = sampleRate, channels, frames
	d.samples = make([]float32, frames*channels)
	d.scratch = make([]byte, 4*frames)
	d.failure, d.closeErrors, d.underruns = nil, js.Undefined(), 0
	return nil
}

// SetSource changes the input for future pulls. A nil source yields silence.
func (d *WebAudioDriver) SetSource(src ReadFloat32er) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.source = src
}

// Start enables playback or requests a resume after a browser suspension.
// It never waits for a browser promise on the JavaScript event loop.
func (d *WebAudioDriver) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.context.Truthy() {
		return errors.New("audio: Web Audio driver not open")
	}
	if d.failure != nil {
		return d.failure
	}
	state := d.context.Get("state").String()
	if state == webClosed {
		d.failure = errors.New("audio: Web Audio context unavailable")
		return errors.Join(d.failure, d.stop())
	}
	if d.run == nil {
		period := time.Second * time.Duration(d.frames) / time.Duration(d.rate)
		r := &webAudioRun{interval: max(2*time.Millisecond, period/2)}
		d.run = r
		r.timer = time.AfterFunc(0, func() { d.tick(r) })
	} else if state != webRunning && d.run.timer.Stop() {
		// Wake a suspended scheduler promptly on an activation event.
		d.run.timer.Reset(2 * time.Millisecond)
	}
	if state == webRunning {
		return nil
	}
	if err := webCall(func() { d.run.rejections = webPromise(d.context, "resume") }); err != nil {
		d.failure = err
		return errors.Join(err, d.stop())
	}
	return nil
}

// A browser can leave resume pending indefinitely. A bound JS method keeps
// a rejected promise observable without retaining a Go callback or driver.
func webPromise(ctx js.Value, method string) js.Value {
	failures := js.Global().Get("Array").New()
	ctx.Call(method).Call("catch", failures.Get("push").Call("bind", failures))
	return failures
}

func webRejection(failures js.Value) error {
	if failures.Truthy() && failures.Length() != 0 {
		return fmt.Errorf("audio: Web Audio rejected request: %s", js.Global().Get("String").Invoke(failures.Index(0)).String())
	}
	return nil
}

func webCall(call func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			switch e := p.(type) {
			case js.Error:
				err = fmt.Errorf("audio: Web Audio: %s", js.Global().Get("String").Invoke(e.Value).String())
			default:
				panic(p)
			}
		}
	}()
	call()
	return nil
}

// Suspended reports a started stream waiting on browser activation or
// interrupted by the browser. Call Start in a user gesture to request resume.
func (d *WebAudioDriver) Suspended() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run == nil {
		return false
	}
	state := d.context.Get("state").String()
	return state == webSuspended || state == webInterrupted
}

// Err reports playback failures, including JavaScript exceptions and
// rejected resume or close requests, until the next successful Open.
func (d *WebAudioDriver) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failure != nil {
		return d.failure
	}
	if d.run != nil {
		return webRejection(d.run.rejections)
	}
	return webRejection(d.closeErrors)
}

// Underruns counts times the scheduler found the entire queue exhausted
// after playback had begun. This does not measure downstream hardware loss.
func (d *WebAudioDriver) Underruns() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.underruns
}

func (d *WebAudioDriver) tick(r *webAudioRun) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run != r {
		return
	}
	var failure error
	if err := webCall(func() { failure = d.pump(r) }); err != nil {
		failure = err
	}
	if failure != nil {
		d.failure = errors.Join(failure, d.stop())
		return
	}
	interval := r.interval
	if d.context.Get("state").String() != webRunning {
		// Avoid waking up at the audio cadence while blocked on a gesture.
		interval = 100 * time.Millisecond
	}
	r.timer.Reset(interval)
}

func (d *WebAudioDriver) pump(r *webAudioRun) error {
	if err := webRejection(r.rejections); err != nil {
		return err
	}
	switch d.context.Get("state").String() {
	case webSuspended, webInterrupted:
		return nil
	case webRunning:
	default:
		return errors.New("audio: Web Audio context unavailable")
	}
	now := d.context.Get("currentTime").Float()
	for r.count > 0 && r.ends[r.head] <= now {
		r.nodes[r.head].Call("disconnect")
		r.nodes[r.head] = js.Undefined()
		r.head = (r.head + 1) % webQueueSize
		r.count--
	}
	if r.count == 0 && r.next > 0 {
		d.underruns++
	}
	for r.count < webQueueSize {
		if err := d.pull(); err != nil {
			return err
		}
		d.schedule(r)
	}
	return nil
}

func (d *WebAudioDriver) pull() error {
	clear(d.samples)
	if d.source == nil {
		return nil
	}
	n, err := d.source.ReadFloat32s(d.samples)
	if n < 0 || n > len(d.samples) || n%d.channels != 0 {
		return errors.New("audio: invalid Web Audio source count")
	}
	clear(d.samples[n:])
	if errors.Is(err, io.EOF) {
		d.source = nil
		return nil
	}
	return err
}

func (d *WebAudioDriver) schedule(r *webAudioRun) {
	b := d.context.Call("createBuffer", d.channels, d.frames, d.rate)
	for ch := range d.channels {
		for frame := range d.frames {
			v := d.samples[frame*d.channels+ch]
			binary.LittleEndian.PutUint32(d.scratch[4*frame:], math.Float32bits(v))
		}
		js.CopyBytesToJS(d.bytes, d.scratch)
		b.Call("copyToChannel", d.plane, ch)
	}
	node := d.context.Call("createBufferSource")
	node.Set("buffer", b)
	i := (r.head + r.count) % webQueueSize
	r.nodes[i] = node
	r.count++
	node.Call("connect", d.context.Get("destination"))
	if r.count == 1 {
		// Rebase on the audio clock after a stall. Never mix a backlog
		// of elapsed wall time. Leave a short lead after the first pull.
		r.next = d.context.Get("currentTime").Float() + 0.005
	}
	node.Call("start", r.next)
	r.next += float64(d.frames) / float64(d.rate)
	r.ends[i] = r.next
}

// Stop cancels queued playback and fences source reads. Start can be used
// to schedule a fresh queue without reopening the context.
func (d *WebAudioDriver) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stop()
}

func (d *WebAudioDriver) stop() error {
	r := d.run
	if r == nil {
		return nil
	}
	d.run = nil
	r.timer.Stop()
	var err error
	for _, node := range r.nodes {
		if node.Truthy() {
			err = errors.Join(err, webCall(func() { node.Call("disconnect") }), webCall(func() { node.Call("stop") }))
		}
	}
	return err
}

// Close stops playback and requests release of the browser's audio resources.
// A later promise rejection is available through Err.
func (d *WebAudioDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.context.Truthy() {
		return nil
	}
	err := d.stop()
	if d.context.Get("state").String() != webClosed {
		err = errors.Join(err, webCall(func() { d.closeErrors = webPromise(d.context, "close") }))
	}
	d.source, d.samples, d.scratch = nil, nil, nil
	d.context, d.plane, d.bytes = js.Undefined(), js.Undefined(), js.Undefined()
	return err
}
