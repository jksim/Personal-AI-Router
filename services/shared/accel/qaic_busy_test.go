// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package accel

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestQAICTickThreshold(t *testing.T) {
	cases := []struct {
		kbps uint32
		busy bool
	}{
		{0, false},         // model loaded, idle
		{153_000, false},   // no program
		{1_000_000, false}, // the threshold itself
		{12_000_000, true}, // the lowest reading seen while generating
	}
	for _, c := range cases {
		var tick qaicTick
		tick.add(qaicStatus{DramBwKBps: c.kbps})
		if got := tick.busy == 1; got != c.busy {
			t.Fatalf("%d KB/s: busy = %v, want %v", c.kbps, got, c.busy)
		}
	}
}

func TestQAICTickLoad(t *testing.T) {
	cases := []struct {
		busy, readings int
		want           float64
	}{
		{16, 16, 1.0}, // 4 SoCs busy for the full second
		{8, 16, 0.5},  // finished halfway through the second
		{4, 16, 0.25}, // a 1-SoC QPC on a 4-SoC card
	}
	for _, c := range cases {
		tick := qaicTick{busy: c.busy, readings: c.readings}
		load := tick.load()
		if !load.Valid || load.Fraction != c.want {
			t.Fatalf("%d of %d: load = %+v, want %v", c.busy, c.readings, load, c.want)
		}
	}
}

func TestQAICTickWithNoReadingGivesNoLoad(t *testing.T) {
	var tick qaicTick
	if load := tick.load(); load.Valid {
		t.Fatalf("load = %+v, want none", load)
	}
}

// fakeClock advances only when the reader sleeps.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func busyQuery(kbps uint32) func(string) (qaicStatus, error) {
	return func(string) (qaicStatus, error) { return qaicStatus{DramBwKBps: kbps}, nil }
}

func TestQAICReaderReadsEveryPathEachInterval(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	reader := newQAICReader(busyQuery(16_000_000), clock)
	reader.setCards(map[string][]string{"card": {"/dev/accel/accel0", "/dev/accel/accel1"}}, clock.Now())

	for i := 0; i < 4; i++ {
		reader.readOnce()
		clock.Sleep(qaicReadInterval)
	}

	loads := reader.take()
	tick := reader.ticks["card"]
	if tick != nil {
		t.Fatalf("counts left after take: %+v", tick)
	}
	if load := loads["card"]; !load.Valid || load.Fraction != 1 {
		t.Fatalf("load = %+v, want 8 of 8 busy", load)
	}
}

func TestQAICReaderLeavesOutAFailedQuery(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	query := func(path string) (qaicStatus, error) {
		if path == "/dev/accel/accel1" {
			return qaicStatus{}, errors.New("no such device")
		}
		return qaicStatus{DramBwKBps: 0}, nil
	}
	reader := newQAICReader(query, clock)
	reader.setCards(map[string][]string{"card": {"/dev/accel/accel0", "/dev/accel/accel1"}}, clock.Now())

	reader.readOnce()

	tick := reader.ticks["card"]
	if tick == nil || tick.readings != 1 || tick.busy != 0 {
		t.Fatalf("tick = %+v, want 1 reading, 0 busy", tick)
	}
}

func TestQAICReaderStopsAfterTheLastSample(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	reads := 0
	query := func(string) (qaicStatus, error) {
		reads++
		return qaicStatus{}, nil
	}
	reader := newQAICReader(query, clock)
	reader.setCards(map[string][]string{"card": {"/dev/accel/accel0"}}, clock.Now())

	reader.run() // returns only when the reader stops

	if want := int(qaicReaderIdleStop / qaicReadInterval); reads != want {
		t.Fatalf("reads = %d, want %d in the %v after the last sample", reads, want, qaicReaderIdleStop)
	}
	if reader.running {
		t.Fatal("the reader says it is running after it stopped")
	}
}

func TestQAICReaderSampleStartsItAgain(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	reader := newQAICReader(busyQuery(0), clock)
	reader.setCards(map[string][]string{"card": {"/dev/accel/accel0"}}, clock.Now())
	reader.run()

	started := reader.setCards(map[string][]string{"card": {"/dev/accel/accel0"}}, clock.Now())

	if !started {
		t.Fatal("a sample after the reader stopped did not start it again")
	}
	if again := reader.setCards(map[string][]string{"card": {"/dev/accel/accel0"}}, clock.Now()); again {
		t.Fatal("a sample started a second reader")
	}
}

func TestQAICReaderClearsCountsWhenItStops(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	reader := newQAICReader(busyQuery(16_000_000), clock)
	reader.setCards(map[string][]string{"card": {"/dev/accel/accel0"}}, clock.Now())

	reader.run()

	if loads := reader.take(); len(loads) != 0 {
		t.Fatalf("loads = %+v, want none from before the reader stopped", loads)
	}
}

// TestQAICReaderRunsWhileSampled runs the reader goroutine against Sample's
// calls, so that -race checks the lock.
func TestQAICReaderRunsWhileSampled(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	reader := newQAICReader(busyQuery(16_000_000), clock)
	var readers sync.WaitGroup
	reader.start = func() {
		readers.Add(1)
		go func() {
			defer readers.Done()
			reader.run()
		}()
	}
	cards := map[string][]string{"card": {"/dev/accel/accel0"}}

	busy := 0
	for i := 0; i < 200 || (busy == 0 && i < 1_000_000); i++ {
		if load := reader.sample(cards)["card"]; load.Valid && load.Fraction == 1 {
			busy++
		}
	}
	readers.Wait() // each reader stops after the fake clock passes qaicReaderIdleStop

	if busy == 0 {
		t.Fatal("no sample got a load from the reader goroutine")
	}
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if reader.running {
		t.Fatal("the reader says it is running after it stopped")
	}
}
