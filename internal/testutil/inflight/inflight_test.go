package inflight

import (
	"sync"
	"testing"
	"time"
)

// run sends total requests through g from workers goroutines.
func run(g *Gate, workers, total int) {
	jobs := make(chan struct{}, total)
	for range total {
		jobs <- struct{}{}
	}
	close(jobs)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range jobs {
				g.Pass()
			}
		})
	}
	wg.Wait()
}

func TestGateAcceptsOnlyTheConcurrencyAskedFor(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		group, workers, total int
		ok                    bool
	}{
		{"one at a time", 1, 1, 6, true},
		{"four at a time", 4, 4, 12, true},
		{"one short", 4, 3, 12, false},
		{"sequential", 4, 1, 12, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := New(tc.group)
			if !tc.ok {
				g.patience = 20 * time.Millisecond
			}
			run(g, tc.workers, tc.total)
			if err := g.Check(tc.total); (err == nil) != tc.ok {
				t.Fatalf("Check = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// More than a group at once is a failure too: a limit that is not kept.
func TestGateRefusesMoreThanAGroup(t *testing.T) {
	g := New(2)
	g.peak = 3
	g.arrived = 4
	if g.Check(4) == nil {
		t.Fatal("three in flight passed for a group of two")
	}
}

func TestGateRefusesAWrongTotal(t *testing.T) {
	g := New(1)
	run(g, 1, 3)
	if g.Check(4) == nil || New(1).Check(0) == nil {
		t.Fatal("a missing request, or none at all, passed")
	}
}
