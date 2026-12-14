// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

// wavPlayback converts frames on demand. Cursor and phase describe an
// exact source position of frame + phase/rate, independent of pull size.
type wavPlayback struct {
	dec                  *WAVDecoder
	rate, channels       int
	frames, frame, phase int
	right                float32
	pending              bool

	phases int
	coeff  []float32
	window [][2]float32
	head   int
}

func newWAVPlayback(d *WAVDecoder, rate, channels int) (io.Reader, error) {
	frameBytes := d.channels * (d.bitsPerSample / 8)
	size := d.dataEnd - d.dataStart
	if size%frameBytes != 0 {
		return nil, fmt.Errorf("audio: incomplete WAV frame")
	}
	if d.channels == channels && d.sampleRate == rate {
		return d, nil
	}
	if d.channels > 2 || channels > 2 {
		return nil, fmt.Errorf("audio: WAV conversion requires mono or stereo, got %d to %d channels", d.channels, channels)
	}
	s := &wavPlayback{dec: d, rate: rate, channels: channels, frames: size / frameBytes}
	if d.sampleRate == rate {
		return s, nil
	}
	if min(d.sampleRate, rate) < 8000 || max(d.sampleRate, rate) > 192000 {
		return nil, fmt.Errorf("audio: WAV rate conversion requires 8000 to 192000 Hz, got %d to %d Hz", d.sampleRate, rate)
	}
	if s.frames > 0 {
		s.initFilter()
	}
	return s, nil
}

// Use the lower Nyquist frequency as the cutoff. Widen the kernel on
// decimation so that even 192 kHz to 8 kHz retains twelve lobes per side.
// Common rational ratios use their exact phases. Bound the table for
// unusual or coprime rates, interpolating adjacent rows during playback.
func (s *wavPlayback) initFilter() {
	a, b := s.rate, s.dec.sampleRate
	for b != 0 {
		a, b = b, a%b
	}
	s.phases = min(256, s.rate/a)
	cutoff := min(1, float64(s.rate)/float64(s.dec.sampleRate))
	radius := int(math.Ceil(12 / cutoff))
	taps := 2 * radius
	s.coeff = make([]float32, (s.phases+1)*taps)
	for row := 0; row <= s.phases; row++ {
		frac := float64(row) / float64(s.phases)
		kernel := s.coeff[row*taps : (row+1)*taps]
		var sum float64
		for i := range kernel {
			x := float64(i-radius+1) - frac
			theta := math.Pi * x / float64(radius)
			// Blackman window on the centered sinc.
			w := .42 + .5*math.Cos(theta) + .08*math.Cos(2*theta)
			if z := math.Pi * cutoff * x; z != 0 {
				w *= math.Sin(z) / z
			}
			sum += w
			kernel[i] = float32(w)
		}
		for i := range kernel {
			kernel[i] /= float32(sum)
		}
	}
	// Mirror the ring so each convolution sees one contiguous window.
	s.window = make([][2]float32, 2*taps)
	for i := 1 - radius; i <= radius; i++ {
		s.push(s.decode(i))
	}
}

func (s *wavPlayback) push(frame [2]float32) {
	taps := len(s.window) / 2
	s.window[s.head] = frame
	s.window[s.head+taps] = frame
	s.head++
	if s.head == taps {
		s.head = 0
	}
}

// Extend the first and last frame at the edges, preserving DC gain
// even for clips shorter than one filter window.
func (s *wavPlayback) decode(i int) [2]float32 {
	d := s.dec
	size := d.bitsPerSample / 8
	start := d.dataStart + min(max(i, 0), s.frames-1)*size*d.channels
	left := finiteSample(d.convertSample(d.data[start:]))
	right := left
	if d.channels == 2 {
		right = finiteSample(d.convertSample(d.data[start+size:]))
		if s.channels == 1 {
			left = .5*left + .5*right
		}
	}
	return [2]float32{left, right}
}

// A non-finite float sample must not poison an entire filter window.
func finiteSample(v float32) float32 {
	if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
		return 0
	}
	return v
}

func (s *wavPlayback) next() [2]float32 {
	if s.window == nil {
		v := s.decode(s.frame)
		s.frame++
		return v
	}
	taps := len(s.window) / 2
	scaled := s.phase * s.phases
	offset := (scaled / s.rate) * taps
	mix := float32(scaled%s.rate) / float32(s.rate)
	a := s.coeff[offset : offset+taps]
	b := s.coeff[offset+taps : offset+2*taps]
	var v [2]float32
	for i, f := range s.window[s.head : s.head+taps] {
		w := a[i] + mix*(b[i]-a[i])
		v[0] += w * f[0]
		v[1] += w * f[1]
	}
	s.phase += s.dec.sampleRate
	for s.phase >= s.rate && s.frame < s.frames {
		s.phase -= s.rate
		s.frame++
		s.push(s.decode(s.frame + min(taps/2, s.frames-s.frame)))
	}
	return v
}

// Read preserves a pending right channel across odd-sized sample pulls.
func (s *wavPlayback) Read(dst []byte) (int, error) {
	n := 0
	for len(dst)-n >= 4 {
		var sample float32
		switch {
		case s.pending:
			sample = s.right
			s.pending = false
		case s.frame == s.frames:
			return n, io.EOF
		default:
			v := s.next()
			sample, s.right = v[0], v[1]
			s.pending = s.channels == 2
		}
		binary.LittleEndian.PutUint32(dst[n:], math.Float32bits(sample))
		n += 4
	}
	if s.frame == s.frames && !s.pending {
		return n, io.EOF
	}
	return n, nil
}
