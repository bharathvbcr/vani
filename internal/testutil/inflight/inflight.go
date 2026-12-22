// Package inflight tests that work meant to run several at a time really does,
// by counting instead of by timing it against a one-at-a-time run. That ratio
// depends on the machine: on a busy CI runner, code that overlapped correctly
// came out just under the 3x a test asked of it.
package inflight

import (
	"fmt"
	"sync"
	"time"
)

// patience is how long a request waits for the rest of its group. It is only
// spent when the group never fills, which is the failure the gate looks for.
const patience = 30 * time.Second

// Gate holds each request until group of them are in flight together, then lets
// that group go. Use New.
type Gate struct {
	group    int
	patience time.Duration
	broken   chan struct{} // closed once a group did not fill: nobody waits after that

	mu       sync.Mutex
	full     chan struct{} // closed when the group now arriving is complete
	waiting  int           // how many of that group have arrived
	arrived  int
	inFlight int
	peak     int
	short    bool
}

// New returns a gate for work that should keep group requests in flight. The
// total number of requests must be a multiple of group.
func New(group int) *Gate {
	if group < 1 {
		panic("inflight: group must be at least 1")
	}
	return &Gate{group: group, patience: patience, broken: make(chan struct{}), full: make(chan struct{})}
}

// Pass counts one request in, holds it until its group is complete, and counts
// it out. Call it where the request is served, before answering it.
func (g *Gate) Pass() {
	g.mu.Lock()
	full := g.full
	g.arrived++
	g.waiting++
	g.inFlight++
	g.peak = max(g.peak, g.inFlight)
	if g.waiting == g.group {
		close(full)
		g.full, g.waiting = make(chan struct{}), 0
	}
	g.mu.Unlock()

	timer := time.NewTimer(g.patience)
	defer timer.Stop()
	select {
	case <-full:
	case <-g.broken:
	case <-timer.C:
		g.mu.Lock()
		if !g.short {
			g.short = true
			close(g.broken)
		}
		g.mu.Unlock()
	}

	g.mu.Lock()
	g.inFlight--
	g.mu.Unlock()
}

// Check reports whether exactly total requests passed, every one of them in a
// full group, and never more than a group at once.
func (g *Gate) Check(total int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.arrived != total || g.peak != g.group || g.short || g.inFlight != 0 {
		return fmt.Errorf("%d requests, at most %d in flight (a group did not fill: %v, still held: %d); want %d requests, %d at a time throughout",
			g.arrived, g.peak, g.short, g.inFlight, total, g.group)
	}
	return nil
}
