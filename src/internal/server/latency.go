// Latency events for LATENCY LATEST, HISTORY and RESET. DistCache records
// one event, loop-stall: a command that held up its event loop (net-mode
// epoll) for longer than loop-slow-handoff-us. Without such stalls the
// replies are Redis's with no events recorded.

package server

import (
	"slices"
	"sync"
	"time"
)

// latencyHistoryLen is how many samples an event keeps, as Redis's
// LATENCY_TS_LEN.
const latencyHistoryLen = 160

// latencySample is one event sample: a Unix time in seconds and a latency
// in milliseconds.
type latencySample struct {
	time, ms int64
}

// latencySeries is the history of one event.
type latencySeries struct {
	samples []latencySample // oldest first, at most latencyHistoryLen
	max     int64           // largest latency ever recorded, in ms
}

// latencyEvents holds the history of every event that has occurred. It is
// written only when an event occurs, never on the request path otherwise.
type latencyEvents struct {
	mu     sync.Mutex
	events map[string]*latencySeries
}

// add records a sample of event that took d. Samples in the same second
// merge into one holding the largest latency, as in Redis.
func (l *latencyEvents) add(event string, now time.Time, d time.Duration) {
	ms := d.Milliseconds()
	sec := now.Unix()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.events == nil {
		l.events = map[string]*latencySeries{}
	}
	ts := l.events[event]
	if ts == nil {
		ts = &latencySeries{}
		l.events[event] = ts
	}
	ts.max = max(ts.max, ms)
	if n := len(ts.samples); n > 0 && ts.samples[n-1].time == sec {
		ts.samples[n-1].ms = max(ts.samples[n-1].ms, ms)
		return
	}
	if len(ts.samples) == latencyHistoryLen {
		ts.samples = append(ts.samples[:0], ts.samples[1:]...)
	}
	ts.samples = append(ts.samples, latencySample{time: sec, ms: ms})
}

// latestEntry is one LATENCY LATEST row.
type latestEntry struct {
	event         string
	time, ms, max int64
}

// latest returns each event's last sample and maximum, by event name.
func (l *latencyEvents) latest() []latestEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]latestEntry, 0, len(l.events))
	for name, ts := range l.events {
		last := ts.samples[len(ts.samples)-1]
		out = append(out, latestEntry{event: name, time: last.time, ms: last.ms, max: ts.max})
	}
	slices.SortFunc(out, func(a, b latestEntry) int {
		if a.event < b.event {
			return -1
		}
		if a.event > b.event {
			return 1
		}
		return 0
	})
	return out
}

// history returns a copy of event's samples, oldest first.
func (l *latencyEvents) history(event string) []latencySample {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ts := l.events[event]; ts != nil {
		return slices.Clone(ts.samples)
	}
	return nil
}

// reset forgets the named events, or every event when none is named, and
// returns how many it forgot.
func (l *latencyEvents) reset(events ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(events) == 0 {
		n := len(l.events)
		clear(l.events)
		return n
	}
	n := 0
	for _, e := range events {
		if _, ok := l.events[e]; ok {
			delete(l.events, e)
			n++
		}
	}
	return n
}
