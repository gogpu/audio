// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build darwin && !ios && (amd64 || arm64)

package audio

import (
	"math"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoreAudioDefault(t *testing.T) {
	if _, ok := defaultDriver().(*CoreAudioDriver); !ok {
		t.Fatal("expected Core Audio on macOS")
	}
}

type testTone struct {
	frames atomic.Int64
}

func (tone *testTone) ReadFloat32s(b []float32) (int, error) {
	first := tone.frames.Load()
	for i := 0; i < len(b); i += 2 {
		v := float32(.025 * math.Sin(2*math.Pi*440*float64(first+int64(i/2))/48000))
		b[i], b[i+1] = v, v
	}
	tone.frames.Add(int64(len(b) / 2))
	return len(b), nil
}

// The default device may be missing on CI. Explicitly opt into a quiet
// 440 Hz signal on the current macOS output, including a stop/start cycle.
func TestCoreAudioOutput(t *testing.T) {
	if os.Getenv("GOGPU_TEST_COREAUDIO") != "1" {
		t.Skip("set GOGPU_TEST_COREAUDIO=1 to play a test tone")
	}
	d := NewCoreAudioDriver()
	if err := d.Open(48000, 2, 100); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tone := new(testTone)
	d.SetSource(tone)
	for i := range 2 {
		first := tone.frames.Load()
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Second)
		for tone.frames.Load()-first < 48000 {
			if err := d.Err(); err != nil {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatal("timeout waiting for returned buffers")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		last := tone.frames.Load()
		time.Sleep(120 * time.Millisecond)
		if last != tone.frames.Load() {
			t.Fatal("read after Stop")
		}
		if err := d.Err(); err != nil {
			t.Fatal(err)
		}
		t.Logf("run %d submitted %d frames", i+1, last-first)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}
