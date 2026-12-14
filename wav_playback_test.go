// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"encoding/binary"
	"math"
	"testing"
)

func wavOutput(t testing.TB, rate, channels int) (*Context, ReadFloat32er) {
	t.Helper()
	d := new(recordingDriver)
	c, err := NewContext(WithDriver(d), WithSampleRate(rate), WithChannels(channels))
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

func TestWAVPlaybackChannels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in, out int
		want    []float32
	}{
		{"mono-to-stereo", 1, 2, []float32{.5, .5, -.25, -.25, 0, 0}},
		{"stereo-to-mono", 2, 1, []float32{.125, 0, 0}},
		{"stereo", 2, 2, []float32{.5, -.25, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, src := wavOutput(t, 44100, tc.out)
			wav := buildWAV(wavFormatPCM, tc.in, 44100, 16, []byte{0, 0x40, 0, 0xe0})
			p, err := c.PlayWAV(wav)
			if err != nil {
				t.Fatal(err)
			}
			checkPull(t, src, tc.want...)
			if p.IsPlaying() {
				t.Fatal("playing past end")
			}
		})
	}
}

func waveTone(rate, frames, channels, freq int) []byte {
	pcm := make([]byte, frames*channels*4)
	for i := range frames {
		v := float32(.5 * math.Sin(2*math.Pi*float64(freq)*float64(i)/float64(rate)))
		binary.LittleEndian.PutUint32(pcm[i*channels*4:], math.Float32bits(v))
		if channels == 2 {
			binary.LittleEndian.PutUint32(pcm[(2*i+1)*4:], math.Float32bits(-v))
		}
	}
	return buildWAV(wavFormatFloat, channels, rate, 32, pcm)
}

func TestWAVPlaybackTiming(t *testing.T) {
	for _, tc := range []struct {
		name              string
		in, out, channels int
	}{
		{"up", 44100, 48000, 2},
		{"down", 48000, 44100, 2},
		{"low-to-high", 8000, 192000, 1},
		{"high-to-low", 192000, 8000, 2},
		{"coprime", 44101, 48000, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const freq = 500
			frames := tc.in/4 + 1
			want := int((int64(frames)*int64(tc.out) + int64(tc.in) - 1) / int64(tc.in))
			c, _ := wavOutput(t, tc.out, tc.channels)
			p, err := c.PlayWAV(waveTone(tc.in, frames, tc.channels, freq))
			if err != nil {
				t.Fatal(err)
			}
			// Odd pulls force a stereo frame to straddle callbacks.
			var dst [257]float32
			var samples int
			var squared float64
			for p.IsPlaying() {
				n := p.readSamples(dst[:])
				if n == 0 && p.IsPlaying() {
					t.Fatal("no progress")
				}
				for _, v := range dst[:n] {
					frame := samples / tc.channels
					if frame > tc.out/100 && frame < want-tc.out/100 {
						ideal := .5 * math.Sin(2*math.Pi*freq*float64(frame)/float64(tc.out))
						if samples%tc.channels == 1 {
							ideal = -ideal
						}
						err := float64(v) - ideal
						squared += err * err
					}
					samples++
				}
			}
			if samples != want*tc.channels {
				t.Fatalf("got %d samples; want %d", samples, want*tc.channels)
			}
			// Compare phase as well as frequency. Counting zero crossings
			// alone would miss progressive timing errors and channel swaps.
			rms := math.Sqrt(squared / float64(samples))
			t.Logf("%d frames, tone residual RMS %.7f", want, rms)
			if !(rms < .001) {
				t.Fatalf("tone residual RMS %.7f", rms)
			}
		})
	}
}

func TestWAVPlaybackRejectsAliasing(t *testing.T) {
	c, _ := wavOutput(t, 8000, 1)
	p, err := c.PlayWAV(waveTone(192000, 19200, 1, 11000))
	if err != nil {
		t.Fatal(err)
	}
	// Sampling this directly at 8 kHz folds 11 kHz down to 3 kHz.
	dst := make([]float32, 800)
	if n := p.readSamples(dst); n != len(dst) {
		t.Fatal(n)
	}
	var sum float64
	for _, v := range dst[32:768] {
		sum += float64(v) * float64(v)
	}
	rms := math.Sqrt(sum / 736)
	t.Logf("out-of-band residual RMS %.8f", rms)
	if !(rms < .001) {
		t.Fatal("audible alias", rms)
	}
}

func TestWAVPlaybackSingleFrame(t *testing.T) {
	// One negative 24-bit mono sample lasts exactly 24 stereo frames.
	c, src := wavOutput(t, 192000, 2)
	p, err := c.PlayWAV(buildWAV(wavFormatPCM, 1, 8000, 24, []byte{0, 0, 0xc0}))
	if err != nil {
		t.Fatal(err)
	}
	pull := func(n int) {
		t.Helper()
		dst := make([]float32, n)
		if got, err := src.ReadFloat32s(dst); err != nil || got != n {
			t.Fatal(got, err)
		}
		for _, v := range dst {
			if !(math.Abs(float64(v+.5)) < 1e-6) {
				t.Fatalf("sample %v", v)
			}
		}
	}
	pull(3)
	p.Pause()
	checkPull(t, src, 0, 0)
	p.Resume()
	pull(45)
	if p.IsPlaying() {
		t.Fatal("did not finish on the final right channel")
	}
	checkPull(t, src, 0, 0)
}

func TestWAVPlaybackRejectsUnsupportedConversion(t *testing.T) {
	for _, tc := range []struct{ from, to, in, out, size int }{
		{7999, 48000, 1, 2, 2},
		{192001, 44100, 1, 2, 2},
		{44100, 192001, 2, 1, 4},
		{44100, 48000, 3, 2, 6},
		{44100, 44100, 2, 6, 4},
		{44100, 44100, 2, 2, 2},
	} {
		c, _ := wavOutput(t, tc.to, tc.out)
		wav := buildWAV(wavFormatPCM, tc.in, tc.from, 16, make([]byte, tc.size))
		if p, err := c.PlayWAV(wav); err == nil || p != nil || len(c.mixer.sources) != 0 {
			t.Fatalf("accepted invalid conversion %+v", tc)
		}
	}
}

func TestWAVPlaybackSteadyAllocs(t *testing.T) {
	c, _ := wavOutput(t, 48000, 2)
	p, err := c.PlayWAV(waveTone(44100, 44100, 2, 500))
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]float32, 512)
	if got := testing.AllocsPerRun(100, func() { c.mixer.Mix(dst) }); got != 0 {
		t.Fatalf("%g allocations per warmed callback", got)
	}
	if !p.IsPlaying() {
		t.Fatal("voice not active throughout allocation test")
	}
}

func BenchmarkWAVPlayback(b *testing.B) {
	for _, tc := range []struct {
		name     string
		from, to int
	}{
		{"44100-to-48000", 44100, 48000},
		{"192000-to-8000", 192000, 8000},
		{"8000-to-192000", 8000, 192000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c, _ := wavOutput(b, tc.to, 2)
			wav := waveTone(tc.from, tc.from, 2, 500)
			dst := make([]float32, 512)
			start := func() *Player {
				p, err := c.PlayWAV(wav)
				if err != nil {
					b.Fatal(err)
				}
				c.mixer.Mix(dst)
				return p
			}
			p := start()
			b.ReportAllocs()
			for b.Loop() {
				if !p.IsPlaying() {
					b.StopTimer()
					p = start()
					b.StartTimer()
				}
				c.mixer.Mix(dst)
			}
		})
	}
}
