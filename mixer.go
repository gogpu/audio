// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package audio

import (
	"math"
	"slices"
	"sync"
)

// Mixer combines multiple audio sources into a single output stream.
// Each source has its own volume, and the mixer applies a master volume
// after summing. Output is clamped to [-1.0, 1.0].
type Mixer struct {
	mu      sync.Mutex
	sources []*Player
	master  float64

	// Only pulls use mixMu. Controls never wait on user-provided readers.
	mixMu  sync.Mutex
	active []*Player
	buf    []float32
}

// NewMixer creates a mixer with master volume set to 1.0.
func NewMixer() *Mixer {
	return &Mixer{master: 1.0}
}

// AddSource registers a player as a mix input.
func (m *Mixer) AddSource(p *Player) {
	if p == nil {
		return
	}
	m.mu.Lock()
	m.sources = append(m.sources, p)
	m.mu.Unlock()
}

// RemoveSource unregisters a player from the mixer. Changes to the source
// list during a pull take effect on the next block.
func (m *Mixer) RemoveSource(p *Player) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.Index(m.sources, p); i >= 0 {
		m.sources = slices.Delete(m.sources, i, i+1)
	}
}

func (m *Mixer) stopAll() {
	m.mu.Lock()
	players := m.sources
	m.sources = nil
	m.mu.Unlock()
	for _, p := range players {
		p.Stop()
	}
}

// Mix reads samples from all active sources, sums them with per-source
// volume, applies master volume, and writes the result into out.
// Inactive or finished sources contribute silence. Pulls are serialized;
// a source may use mixer controls but must not recursively pull the mixer.
func (m *Mixer) Mix(out []float32) {
	m.mixMu.Lock()
	defer m.mixMu.Unlock()

	m.mu.Lock()
	m.active = append(m.active[:0], m.sources...)
	masterVol := float32(m.master)
	m.mu.Unlock()
	defer clear(m.active)

	clear(out)
	if len(m.active) > 0 && len(m.buf) < len(out) {
		m.buf = make([]float32, len(out))
	}
	prune := false
	for _, p := range m.active {
		n := p.readSamples(m.buf[:len(out)])
		p.mu.Lock()
		vol := float32(p.volume)
		prune = prune || p.done
		p.mu.Unlock()
		for i, v := range m.buf[:n] {
			if mixed := out[i] + v*vol; mixed >= -math.MaxFloat32 && mixed <= math.MaxFloat32 {
				out[i] = mixed
			}
		}
	}
	if prune {
		m.mu.Lock()
		m.sources = slices.DeleteFunc(m.sources, func(p *Player) bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.done
		})
		m.mu.Unlock()
	}
	for i := range out {
		v := out[i] * masterVol
		if math.IsNaN(float64(v)) {
			v = 0
		}
		out[i] = min(max(v, -1), 1)
	}
}

func clampGain(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return min(max(v, 0), 1)
}

// SetMasterVolume sets the master output volume (0.0 to 1.0).
func (m *Mixer) SetMasterVolume(v float64) {
	m.mu.Lock()
	m.master = clampGain(v)
	m.mu.Unlock()
}

// MasterVolume returns the current master volume.
func (m *Mixer) MasterVolume() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.master
}

// ReadFloat32s fills buf with mixed audio from all active sources.
// It implements ReadFloat32er so the Mixer can be used as a Driver source.
func (m *Mixer) ReadFloat32s(buf []float32) (int, error) {
	m.Mix(buf)
	return len(buf), nil
}
