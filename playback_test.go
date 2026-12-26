// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"bytes"
	"errors"
	"io"
	"math"
	"slices"
	"sync"
	"testing"
	"time"
)

type pcmRead func([]byte) (int, error)

func (f pcmRead) Read(dst []byte) (int, error) { return f(dst) }

func playbackContext(t testing.TB) (*Context, ReadFloat32er) {
	t.Helper()
	d := new(recordingDriver)
	c, err := NewContext(WithDriver(d))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c, d.source
}

func checkPull(t *testing.T, src ReadFloat32er, want ...float32) {
	t.Helper()
	dst := make([]float32, len(want))
	for i := range dst {
		dst[i] = 123
	}
	n, err := src.ReadFloat32s(dst)
	if n != len(dst) || err != nil || !slices.Equal(dst, want) {
		t.Fatalf("pull = %v, %d, %v; want %v", dst, n, err, want)
	}
}

func TestPlaybackFinalRead(t *testing.T) {
	c, src := playbackContext(t)
	input := makePCMReader([]float32{.5, -.25})
	p := c.NewPlayer(pcmRead(func(dst []byte) (int, error) {
		n, _ := input.Read(dst)
		return n, io.EOF
	}))
	p.Play()
	checkPull(t, src, .5, -.25)
	if p.IsPlaying() {
		t.Fatal("lost EOF returned with an exact block")
	}
	checkPull(t, src, 0, 0)
}

func TestPlaybackStarvation(t *testing.T) {
	c, src := playbackContext(t)
	// Split the second channel after its first byte, then report no
	// progress. The player must yield and retain the entire split frame.
	input := makePCMReader([]float32{.25, -.25, .5, -.5})
	calls := 0
	p := c.NewPlayer(pcmRead(func(dst []byte) (int, error) {
		calls++
		switch calls {
		case 1:
			return input.Read(dst[:5])
		case 2:
			return 0, nil
		default:
			return input.Read(dst[:min(1, len(dst))])
		}
	}))
	p.Play()
	other := c.NewPlayer(makePCMReader([]float32{.125, .125}))
	other.Play()
	checkPull(t, src, .125, .125, 0, 0)
	if calls != 2 || !p.IsPlaying() {
		t.Fatal("empty read must yield", calls)
	}
	checkPull(t, src, .25, -.25, .5, -.5, 0, 0)
	if p.IsPlaying() {
		t.Fatal("missing terminal read")
	}
}

func TestPlaybackControlDuringRead(t *testing.T) {
	c, src := playbackContext(t)
	started, release := make(chan struct{}), make(chan struct{})
	p := c.NewPlayer(pcmRead(func(dst []byte) (int, error) {
		close(started)
		<-release
		return makePCMReader([]float32{.5, .25}).Read(dst)
	}))
	p.Play()
	out := make([]float32, 2)
	done := make(chan struct{})
	go func() { c.mixer.Mix(out); close(done) }()
	<-started
	controls := make(chan struct{})
	go func() {
		p.Stop()
		c.mixer.SetMasterVolume(.5)
		c.NewPlayer(makePCMReader([]float32{1, -1})).Play()
		close(controls)
	}()
	select {
	case <-controls:
	case <-time.After(time.Second):
		t.Error("source read blocked mixer controls")
	}
	close(release)
	<-done
	<-controls
	if out[0] != 0 || out[1] != 0 {
		t.Fatal("stopped player leaked into output", out)
	}
	checkPull(t, src, .5, -.5)
}

func TestPlaybackClose(t *testing.T) {
	c, src := playbackContext(t)
	p := c.NewPlayer(makePCMReader([]float32{.75, .25}))
	p.Play()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	q := c.NewPlayer(bytes.NewReader(nil))
	q.Play()
	if p.IsPlaying() || q.IsPlaying() {
		t.Fatal("active player on a closed context")
	}
	checkPull(t, src, 0, 0)
}

func TestPlaybackFinite(t *testing.T) {
	c, src := playbackContext(t)
	p := c.NewPlayer(makePCMReader([]float32{float32(math.NaN()), float32(math.Inf(1))}))
	p.Play()
	q := c.NewPlayer(makePCMReader([]float32{.5, -.5}))
	q.Play()
	checkPull(t, src, .5, -.5)
	p.SetVolume(math.NaN())
	c.mixer.SetMasterVolume(math.NaN())
	if p.Volume() != 0 || c.mixer.MasterVolume() != 0 {
		t.Fatal("invalid gain escaped clamp")
	}
}

func TestPlaybackInvalidSamples(t *testing.T) {
	// Invalid samples are skipped one by one; one bad source never affects
	// the others.
	c, src := playbackContext(t)
	bad := c.NewPlayer(makePCMReader([]float32{
		float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)),
		float32(math.NaN()), float32(math.Inf(-1)), float32(math.Inf(1)),
	}))
	bad.Play()
	good := c.NewPlayer(makePCMReader([]float32{.5, -.5, .25, -.25, .125, -.125}))
	good.Play()
	checkPull(t, src, .5, -.5, .25, -.25, .125, -.125)

	// A single source mixing invalid and valid samples: only the invalid
	// samples are dropped.
	c2, src2 := playbackContext(t)
	mixed := c2.NewPlayer(makePCMReader([]float32{
		float32(math.NaN()), .25, float32(math.Inf(1)), -.5, float32(math.Inf(-1)), .75,
	}))
	mixed.Play()
	checkPull(t, src2, 0, .25, 0, -.5, 0, .75)

	// Values at the float32 range limits, zero and subnormals are finite and
	// must pass through.
	c3, src3 := playbackContext(t)
	edge := c3.NewPlayer(makePCMReader([]float32{
		math.MaxFloat32, -math.MaxFloat32,
		math.SmallestNonzeroFloat32, -math.SmallestNonzeroFloat32,
		0, float32(math.Copysign(0, -1)),
	}))
	edge.Play()
	checkPull(t, src3, 1, -1, math.SmallestNonzeroFloat32, -math.SmallestNonzeroFloat32, 0, 0)
}

func TestPlaybackAccumulatorOverflow(t *testing.T) {
	// A finite sum that overflows float32 skips only that contribution and
	// keeps the previous accumulator value; a later sample can recover it.
	c, src := playbackContext(t)
	a := c.NewPlayer(makePCMReader([]float32{
		math.MaxFloat32, math.MaxFloat32, -math.MaxFloat32, -math.MaxFloat32,
	}))
	a.Play()
	b := c.NewPlayer(makePCMReader([]float32{
		math.MaxFloat32, math.MaxFloat32, -math.MaxFloat32, -math.MaxFloat32,
	}))
	b.Play()
	d := c.NewPlayer(makePCMReader([]float32{0, -math.MaxFloat32, 0, math.MaxFloat32}))
	d.Play()
	checkPull(t, src, 1, 0, -1, 0)
}

func TestPlaybackConcurrentMixers(t *testing.T) {
	c, _ := playbackContext(t)
	p := c.NewPlayer(makePCMReader(make([]float32, 1024*32)))
	p.Play()
	other := NewMixer()
	other.AddSource(p)
	var wg sync.WaitGroup
	for i, m := range []*Mixer{other, c.mixer} {
		wg.Go(func() {
			dst := make([]float32, 16+i*16)
			for range 500 {
				m.Mix(dst)
				p.SetVolume(.75)
			}
		})
	}
	wg.Wait()
}

// The optional float path shares the same data/error and starvation
// semantics as the byte stream, without an intermediate PCM byte buffer.
type floatRead func([]float32) (int, error)

func (f floatRead) ReadFloat32s(dst []float32) (int, error) { return f(dst) }
func (f floatRead) Read([]byte) (int, error)                { panic("unexpected byte conversion") }

func TestPlaybackShortFloatReads(t *testing.T) {
	c, src := playbackContext(t)
	calls := 0
	p := c.NewPlayer(floatRead(func(dst []float32) (int, error) {
		calls++
		switch calls {
		case 1:
			dst[0] = .5
		case 2:
			return 0, nil
		case 3:
			dst[0] = -.25
		case 4:
			dst[0], dst[1] = .75, -.75
			return 2, io.EOF
		default:
			t.Fatal("read past EOF")
		}
		return 1, nil
	}))
	p.Play()
	checkPull(t, src, 0, 0)
	p.Pause()
	checkPull(t, src, 0, 0)
	p.Resume()
	checkPull(t, src, .5, -.25, .75, -.75)
	if p.IsPlaying() || len(p.buf) != 0 || len(c.mixer.sources) != 0 {
		t.Fatal("float reader retained after EOF")
	}
	checkPull(t, src, 0, 0)
}

func TestPlaybackTruncatedPCM(t *testing.T) {
	c, src := playbackContext(t)
	p := c.NewPlayer(io.MultiReader(makePCMReader([]float32{.5, -.25}), bytes.NewReader([]byte{1, 2, 3})))
	p.Play()
	checkPull(t, src, .5, -.25, 0, 0)
	if p.IsPlaying() {
		t.Fatal("truncated stream remained active")
	}
}

func TestPlaybackSourceLifecycle(t *testing.T) {
	c, src := playbackContext(t)
	for range 50 {
		p := c.NewPlayer(makePCMReader([]float32{.25, -.5}))
		p.Play()
		q := c.NewPlayer(bytes.NewReader(nil))
		q.Stop()
		checkPull(t, src, .25, -.5, 0, 0)
	}
	if len(c.mixer.sources) != 0 {
		t.Fatalf("retained %d retired players", len(c.mixer.sources))
	}
	for _, p := range c.mixer.active {
		if p != nil {
			t.Fatal("snapshot retained player")
		}
	}
}

type closingDriver struct {
	recordingDriver
	startedClose chan struct{}
	finishClose  chan struct{}
}

func (d *closingDriver) Close() error {
	close(d.startedClose)
	<-d.finishClose
	return io.ErrClosedPipe
}

func TestPlaybackConcurrentClose(t *testing.T) {
	d := &closingDriver{startedClose: make(chan struct{}), finishClose: make(chan struct{})}
	c, err := NewContext(WithDriver(d))
	if err != nil {
		t.Fatal(err)
	}
	p := c.NewPlayer(makePCMReader([]float32{.75, .25}))
	p.Play()
	done := make(chan error, 2)
	go func() { done <- c.Close() }()
	<-d.startedClose
	go func() { done <- c.Close() }()
	close(d.finishClose)
	for range 2 {
		if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("Close = %v", err)
		}
	}
	if p.IsPlaying() {
		t.Fatal("closed player still active")
	}
	if _, err := c.PlayWAV(buildWAV(wavFormatPCM, 2, 44100, 16, []byte{0, 0, 0, 0})); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("PlayWAV after Close", err)
	}
}

func TestPlaybackConcurrentControls(t *testing.T) {
	c, _ := playbackContext(t)
	var wg sync.WaitGroup
	wg.Go(func() {
		dst := make([]float32, 32)
		for range 500 {
			c.mixer.Mix(dst)
		}
	})
	for range 2 {
		wg.Go(func() {
			for range 100 {
				p := c.NewPlayer(makePCMReader([]float32{.5, -.5}))
				p.Play()
				p.SetVolume(.8)
				p.Pause()
				p.Resume()
				p.Stop()
			}
		})
	}
	wg.Go(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if len(c.mixer.sources) != 0 {
		t.Fatal("sources registered during shutdown")
	}
}

func continuousSource(floats bool) io.Reader {
	if floats {
		return floatRead(func(dst []float32) (int, error) {
			for i := range dst {
				dst[i] = .25
			}
			return len(dst), nil
		})
	}
	return pcmRead(func(dst []byte) (int, error) {
		clear(dst)
		return len(dst), nil
	})
}

func TestPlaybackSteadyAllocs(t *testing.T) {
	c, _ := playbackContext(t)
	for _, floats := range []bool{true, false} {
		c.NewPlayer(continuousSource(floats)).Play()
	}
	dst := make([]float32, 512)
	if got := testing.AllocsPerRun(100, func() { c.mixer.Mix(dst) }); got != 0 {
		t.Fatalf("%g allocations per warmed callback", got)
	}
}

func BenchmarkPlayback(b *testing.B) {
	for _, floats := range []bool{false, true} {
		name := "PCM"
		if floats {
			name = "Float"
		}
		b.Run(name, func(b *testing.B) {
			c, _ := playbackContext(b)
			for range 8 {
				c.NewPlayer(continuousSource(floats)).Play()
			}
			dst := make([]float32, 512)
			c.mixer.Mix(dst)
			b.ReportAllocs()
			for b.Loop() {
				c.mixer.Mix(dst)
			}
		})
	}
}
