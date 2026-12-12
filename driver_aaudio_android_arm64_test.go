// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build android && arm64

package audio

import (
	"os"
	"sync/atomic"
	"testing"
	"time"
)

type silenceProbe struct{ frames atomic.Uint64 }

func (p *silenceProbe) ReadFloat32s(b []float32) (int, error) {
	clear(b)
	p.frames.Add(uint64(len(b) / 2))
	return len(b), nil
}

// TestAAudioPlayback opens the real default output only on explicit opt-in.
// This exercises writes and reopening. A silent source cannot prove audibility.
func TestAAudioPlayback(t *testing.T) {
	d, ok := defaultDriver().(*AAudioDriver)
	if !ok {
		t.Fatal("missing Android arm64 driver")
	}
	if os.Getenv("GOGPU_AUDIO_TEST_AAUDIO") != "1" {
		t.Skip("set GOGPU_AUDIO_TEST_AAUDIO=1 on a test device")
	}
	if err := d.Open(48000, 2, 20); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var source silenceProbe
	d.SetSource(&source)
	for range 2 {
		before := source.frames.Load()
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		frames := source.frames.Load() - before
		if d.Err() != nil || frames < 24000 || frames > 96000 {
			t.Fatalf("frames pulled=%d playback error=%v", frames, d.Err())
		}
		t.Logf("frames pulled=%d", frames)
	}
}
