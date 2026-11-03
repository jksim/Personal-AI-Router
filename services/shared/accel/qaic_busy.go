// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package accel

import (
	"sync"
	"time"
)

// The AI 100 has no busy counter. Its DRAM bandwidth is 0 when a loaded program
// is idle and at least 12 GB/s while it works, so a SoC is busy in a reading
// when its bandwidth is above the busy threshold. The card's utilization is the
// share of busy readings since the last sample, like NVIDIA's utilization.gpu.
const (
	// qaicBusyThresholdKBps marks a SoC busy. Idle reads 0; working never read below 12 GB/s.
	qaicBusyThresholdKBps = 1_000_000

	qaicReadInterval = 250 * time.Millisecond

	// qaicReaderIdleStop stops the reader when node-info stops sampling.
	qaicReaderIdleStop = 5 * time.Second
)

// qaicTick counts one card's readings between two samples.
type qaicTick struct {
	readings int
	busy     int
}

func (t *qaicTick) add(status qaicStatus) {
	t.readings++
	if status.DramBwKBps > qaicBusyThresholdKBps {
		t.busy++
	}
}

func (t qaicTick) load() Load {
	if t.readings == 0 {
		return Load{}
	}
	return Load{Fraction: float64(t.busy) / float64(t.readings), Valid: true}
}

type qaicClock interface {
	Now() time.Time
	Sleep(d time.Duration)
}

type systemClock struct{}

func (systemClock) Now() time.Time        { return time.Now() }
func (systemClock) Sleep(d time.Duration) { time.Sleep(d) }

// qaicReader reads each SoC's status every qaicReadInterval. Sample gives it
// the device paths of each card and takes the counts.
type qaicReader struct {
	query func(devicePath string) (qaicStatus, error)
	clock qaicClock
	start func()

	mu         sync.Mutex
	cards      map[string][]string // stats key to SoC device paths
	ticks      map[string]*qaicTick
	lastSample time.Time
	running    bool
}

func newQAICReader(query func(string) (qaicStatus, error), clock qaicClock) *qaicReader {
	r := &qaicReader{query: query, clock: clock, ticks: map[string]*qaicTick{}}
	r.start = func() { go r.run() }
	return r
}

// sample records a sample: it gives the reader the cards to read, starts it when
// it is stopped, and gives each card's load since the last sample.
func (r *qaicReader) sample(cards map[string][]string) map[string]Load {
	if r.setCards(cards, r.clock.Now()) {
		r.start()
	}
	return r.take()
}

// setCards reports true when the caller must call start.
func (r *qaicReader) setCards(cards map[string][]string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cards = cards
	r.lastSample = now
	if r.running {
		return false
	}
	r.running = true
	return true
}

// take gives each card's load since the last take and clears the counts.
func (r *qaicReader) take() map[string]Load {
	r.mu.Lock()
	defer r.mu.Unlock()
	loads := make(map[string]Load, len(r.ticks))
	for key, tick := range r.ticks {
		loads[key] = tick.load()
	}
	r.ticks = map[string]*qaicTick{}
	return loads
}

func (r *qaicReader) run() {
	for {
		r.clock.Sleep(qaicReadInterval)
		r.mu.Lock()
		if r.clock.Now().Sub(r.lastSample) > qaicReaderIdleStop {
			r.running = false
			r.ticks = map[string]*qaicTick{}
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		r.readOnce()
	}
}

func (r *qaicReader) readOnce() {
	r.mu.Lock()
	cards := r.cards
	r.mu.Unlock()

	read := make(map[string]qaicTick, len(cards))
	for key, paths := range cards {
		var tick qaicTick
		for _, path := range paths {
			if status, err := r.query(path); err == nil {
				tick.add(status)
			}
		}
		read[key] = tick
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for key, tick := range read {
		if tick.readings == 0 {
			continue
		}
		total := r.ticks[key]
		if total == nil {
			total = &qaicTick{}
			r.ticks[key] = total
		}
		total.readings += tick.readings
		total.busy += tick.busy
	}
}
