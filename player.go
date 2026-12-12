// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"encoding/binary"
	"io"
	"math"
	"sync"
)

// Player plays audio from an io.Reader source that provides float32 PCM
// samples encoded as little-endian bytes (4 bytes per sample).
type Player struct {
	mu      sync.Mutex
	ctx     *Context
	src     io.Reader
	volume  float64
	playing bool
	paused  bool
	done    bool
	// One player may be attached to more than one mixer. Protect the
	// reader and all staging buffers independently of player controls.
	readMu   sync.Mutex
	buf      []byte
	fragment int       // bytes of an incomplete float32 at the start of buf
	partial  []float32 // uncommitted channels of a starved frame
}

// Play starts playback. If the player is paused, it resumes.
// If playback already finished, this is a no-op.
func (p *Player) Play() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return
	}
	p.playing = true
	p.paused = false
}

// Pause suspends playback without losing position.
func (p *Player) Pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.playing && !p.done {
		p.paused = true
	}
}

// Resume continues playback after a pause.
func (p *Player) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.playing && p.paused && !p.done {
		p.paused = false
	}
}

// Stop ends playback permanently. The player cannot be restarted.
func (p *Player) Stop() {
	p.mu.Lock()
	p.finish()
	p.mu.Unlock()
	if p.ctx != nil {
		p.ctx.mixer.RemoveSource(p)
	}
}

// finish requires mu and does not close the caller's reader.
func (p *Player) finish() {
	p.playing = false
	p.paused = false
	p.done = true
	p.src = nil
}

// IsPlaying reports whether the player is actively producing audio
// (playing and not paused, not finished).
func (p *Player) IsPlaying() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.playing && !p.paused && !p.done
}

// SetVolume sets the playback volume. Values are clamped to [0.0, 1.0].
func (p *Player) SetVolume(v float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.volume = clampGain(v)
}

// Volume returns the current playback volume.
func (p *Player) Volume() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.volume
}

// readSamples serializes pulls, not controls. The reader can adjust the
// player or mixer without acquiring a lock held across its Read call.
func (p *Player) readSamples(dst []float32) int {
	if len(dst) == 0 {
		return 0
	}
	p.readMu.Lock()
	defer p.readMu.Unlock()

	p.mu.Lock()
	if p.done || !p.playing || p.paused || p.src == nil {
		p.mu.Unlock()
		return 0
	}
	src := p.src
	p.mu.Unlock()

	n := copy(dst, p.partial)
	left := copy(p.partial, p.partial[n:])
	p.partial = p.partial[:left]
	if n == len(dst) {
		return n
	}
	count, done := p.pull(src, dst[n:])
	n += count

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return 0
	} // Stop raced with the read.
	if done {
		p.finish()
	} else if n < len(dst) && p.ctx != nil && len(dst)%p.ctx.channels == 0 {
		// Never pan the second half of a split stereo frame to the left.
		complete := n - n%p.ctx.channels
		p.partial = append(p.partial[:0], dst[complete:n]...)
		n = complete
	}
	return n
}

func (p *Player) pull(src io.Reader, dst []float32) (int, bool) {
	if f, ok := src.(ReadFloat32er); ok {
		return fillSamples(dst, f.ReadFloat32s)
	}
	size := 4 * len(dst)
	if len(p.buf) < size {
		next := make([]byte, size)
		copy(next, p.buf[:p.fragment])
		p.buf = next
	}
	n, done := fillSamples(p.buf[p.fragment:size], src.Read)
	n += p.fragment
	for i := 0; i < n/4; i++ {
		dst[i] = math.Float32frombits(binary.LittleEndian.Uint32(p.buf[i*4:]))
	}
	p.fragment = copy(p.buf, p.buf[n-n%4:n])
	return n / 4, done
}

// Honor data and the terminal error even when they arrive together at a
// block boundary. No progress means silence for this pull, not a busy loop.
func fillSamples[T byte | float32](dst []T, read func([]T) (int, error)) (int, bool) {
	n := 0
	for n < len(dst) {
		k, err := read(dst[n:])
		if k < 0 || k > len(dst)-n {
			return n, true
		}
		n += k
		if err != nil || k == 0 {
			return n, err != nil
		}
	}
	return n, false
}
