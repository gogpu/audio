// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package coreaudio

import (
	"errors"
	"io"
	"math"
	"testing"
	"testing/synctest"
	"time"
)

var errDevice = errors.New("device failed")

type fakeQueue struct {
	token                    uintptr
	blocks                   [][]float32
	enqueued                 []uintptr
	starts, stops, disposals int
	fail                     string
}

func (q *fakeQueue) open(rate, channels int, token uintptr) (queue, error) {
	if q.fail == "open" || rate != 48000 || channels != 2 || token == 0 {
		return nil, errDevice
	}
	q.token = token
	return q, nil
}
func (q *fakeQueue) id() uintptr { return 123 } // Reuse the same native address across sessions.
func (q *fakeQueue) allocate(n int) (uintptr, []float32, error) {
	if q.fail == "allocate" && len(q.blocks) == 2 {
		return 0, nil, errDevice
	}
	data := make([]float32, n)
	q.blocks = append(q.blocks, data)
	return uintptr(len(q.blocks)), data, nil
}
func (q *fakeQueue) enqueue(id uintptr) error {
	if q.disposals > 0 {
		panic("enqueue after dispose")
	}
	if q.fail == "enqueue" {
		return errDevice
	}
	q.enqueued = append(q.enqueued, id)
	return nil
}
func (q *fakeQueue) start() error {
	q.starts++
	if q.fail == "start" || len(q.enqueued) != bufferCount {
		return errDevice
	}
	return nil
}
func (q *fakeQueue) stop() error {
	q.stops++
	completed(q.token, q.id(), 1)
	if q.fail == "stop" {
		return errDevice
	}
	return nil
}
func (q *fakeQueue) dispose() error {
	q.disposals++
	if q.fail == "dispose" {
		return errDevice
	}
	return nil
}

type sourceFunc func([]float32) (int, error)

func (f sourceFunc) ReadFloat32s(b []float32) (int, error) { return f(b) }

func TestPlayback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		q := new(fakeQueue)
		open := func(r, c int, token uintptr) (queue, error) { return q.open(r, c, token) }
		if d.Start() == nil || d.open(48000, 2, 20, open) != nil || d.open(48000, 2, 20, open) == nil {
			t.Fatal("lifecycle")
		}
		d.SetSource(sourceFunc(func(b []float32) (int, error) {
			if len(b) != 480 {
				t.Fatalf("sample count %d", len(b))
			}
			for i := range b {
				b[i] = .7
			}
			return len(b), nil
		}))
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		if d.Start() != nil || q.starts != 1 || len(q.enqueued) != 4 {
			t.Fatal("prime")
		}
		for _, b := range q.blocks {
			if b[0] != .7 || b[479] != .7 {
				t.Fatal("bad prime")
			}
		}
		d.SetSource(sourceFunc(func(b []float32) (int, error) { b[0], b[1] = .3, -.2; return 2, io.EOF }))
		completed(q.token, q.id(), 3)
		synctest.Wait()
		if len(q.enqueued) != 5 || q.enqueued[4] != 3 || q.blocks[2][0] != .3 || q.blocks[2][1] != -.2 || q.blocks[2][2] != 0 || q.blocks[2][479] != 0 {
			t.Fatal("short tail")
		}
		d.SetSource(nil)
		completed(q.token, q.id(), 1)
		synctest.Wait()
		if q.blocks[0][0] != 0 || q.blocks[0][479] != 0 {
			t.Fatal("nil source")
		}
		old := q
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		if d.Stop() != nil || old.stops != 1 || old.disposals != 1 {
			t.Fatal("stop")
		}
		q = new(fakeQueue)
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		completed(old.token, q.id(), 1)
		completed(q.token, 0, 2)
		synctest.Wait()
		if len(q.enqueued) != 4 || q.token == old.token {
			t.Fatal("accepted late callback")
		}
		completed(q.token, q.id(), 2)
		synctest.Wait()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if len(q.enqueued) != 5 || d.Err() != nil || d.Close() != nil || q.disposals != 1 {
			t.Fatal("close")
		}
		if _, ok := sessions.Load(q.token); ok {
			t.Fatal("leaked callback token")
		}
	})
}

func TestCloseFencesSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		q := new(fakeQueue)
		if d.open(48000, 2, 20, q.open) != nil || d.Start() != nil {
			t.Fatal("start")
		}
		gate := make(chan struct{})
		d.SetSource(sourceFunc(func(b []float32) (int, error) { <-gate; return 0, nil }))
		completed(q.token, q.id(), 1)
		synctest.Wait()
		closed := make(chan error, 1)
		go func() { closed <- d.Close() }()
		synctest.Wait()
		if q.disposals != 0 || len(closed) != 0 {
			t.Fatal("released native PCM while read pending")
		}
		close(gate)
		if err := <-closed; err != nil || q.disposals != 1 {
			t.Fatal(err)
		}
	})
}

func TestQueueFailures(t *testing.T) {
	for _, op := range []string{"open", "allocate", "start", "enqueue", "stop", "dispose"} {
		t.Run(op, func(t *testing.T) {
			q := &fakeQueue{fail: op}
			var d Driver
			err := d.open(48000, 2, 20, q.open)
			if err == nil {
				err = d.Start()
			}
			err = errors.Join(err, d.Close())
			if !errors.Is(err, errDevice) || (op != "open" && q.disposals != 1) {
				t.Fatal(err, q.disposals)
			}
			if _, ok := sessions.Load(q.token); ok {
				t.Fatal("leaked callback")
			}
		})
	}
	for _, bad := range [][3]int{{7999, 2, 20}, {384001, 2, 20}, {48000, 0, 20}, {48000, 33, 20}, {48000, 2, 0}, {48000, 2, 1001}, {math.MaxInt, 2, 1}} {
		var d Driver
		if d.open(bad[0], bad[1], bad[2], nil) == nil {
			t.Fatal(bad)
		}
	}
}

func TestAsyncFailure(t *testing.T) {
	for _, cause := range []string{"read", "negative", "excess", "unknown", "overflow", "enqueue", "startup stall", "stall"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var d Driver
				q := new(fakeQueue)
				if d.open(48000, 2, 20, q.open) != nil || d.Start() != nil {
					t.Fatal("start")
				}
				switch cause {
				case "startup stall":
					time.Sleep(2501 * time.Millisecond)
				case "stall":
					completed(q.token, q.id(), 1)
					synctest.Wait()
					time.Sleep(501 * time.Millisecond)
				case "unknown":
					completed(q.token, q.id(), 99)
				case "overflow":
					block := make(chan struct{})
					d.SetSource(sourceFunc(func([]float32) (int, error) { <-block; return 0, nil }))
					completed(q.token, q.id(), 1)
					synctest.Wait()
					for range bufferCount + 1 {
						completed(q.token, q.id(), 1)
					}
					close(block)
				default:
					q.fail = cause
					d.SetSource(sourceFunc(func(b []float32) (int, error) {
						switch cause {
						case "negative":
							return -1, nil
						case "excess":
							return len(b) + 1, nil
						case "read":
							return 0, errDevice
						default:
							return 0, nil
						}
					}))
					completed(q.token, q.id(), 1)
				}
				synctest.Wait()
				if d.Err() == nil || d.Start() == nil {
					t.Fatal("missing failure")
				}
				if d.Close() != nil || q.disposals != 1 {
					t.Fatal("close")
				}
				if d.open(48000, 2, 20, new(fakeQueue).open) != nil || d.Err() != nil || d.Close() != nil {
					t.Fatal("reopen")
				}
			})
		})
	}
}

// A host can stop for an AVAudioSession interruption, then fail to start
// while iOS still owns the route. Only an explicit retry should resume reads.
func TestInterruptedPlaybackRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var d Driver
		var first, retry fakeQueue
		rejected := fakeQueue{fail: "start"}
		current := &first
		if err := d.open(48000, 2, 100, func(r, c int, token uintptr) (queue, error) {
			return current.open(r, c, token)
		}); err != nil {
			t.Fatal(err)
		}
		reads := 0
		d.SetSource(sourceFunc(func(b []float32) (int, error) {
			reads++
			return len(b), nil
		}))
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		if err := d.Stop(); err != nil {
			t.Fatal(err)
		}
		current = &rejected
		if err := d.Start(); !errors.Is(err, errDevice) || rejected.disposals != 1 {
			t.Fatalf("rejected start: err=%v disposals=%d", err, rejected.disposals)
		}
		// Starting primes buffers, even if the OS rejects playback.
		paused := reads
		time.Sleep(5 * time.Second)
		if paused != 2*bufferCount || reads != paused || d.Err() != nil {
			t.Fatal("read or timed out while interrupted")
		}
		current = &retry
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		completed(first.token, retry.id(), 1)
		completed(rejected.token, retry.id(), 1)
		completed(retry.token, retry.id(), 1)
		synctest.Wait()
		if reads != paused+bufferCount+1 || len(retry.enqueued) != bufferCount+1 {
			t.Fatalf("expected only the new queue to refill, reads=%d enqueues=%d", reads, len(retry.enqueued))
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
