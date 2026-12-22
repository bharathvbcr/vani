// Package stuckwrite lets a test act on a write to a child's stdin while that
// write is in flight, instead of on a timer that a loaded machine can overrun
// before the write has even begun.
package stuckwrite

import (
	"context"
	"io"
	"sync"
)

// Stdin wraps a process's stdin and reports when a request of at least min
// bytes starts to be written, and when that write returns. Every write and
// Close goes to the real pipe.
type Stdin struct {
	io.WriteCloser
	min      int
	once     sync.Once
	entered  chan struct{}
	returned chan struct{}
}

// Watch wraps w. Only the first write of at least min bytes is reported.
func Watch(w io.WriteCloser, min int) *Stdin {
	return &Stdin{WriteCloser: w, min: min, entered: make(chan struct{}), returned: make(chan struct{})}
}

// Entered is closed when the reported write starts, Returned when it returns.
func (s *Stdin) Entered() <-chan struct{}  { return s.entered }
func (s *Stdin) Returned() <-chan struct{} { return s.returned }

func (s *Stdin) Write(b []byte) (int, error) {
	if len(b) < s.min {
		return s.WriteCloser.Write(b)
	}
	first := false
	s.once.Do(func() { first = true; close(s.entered) })
	n, err := s.WriteCloser.Write(b)
	if first {
		close(s.returned)
	}
	return n, err
}

// Deadline is a context whose deadline the test ends by hand: Done closes on
// Expire and Err is then context.DeadlineExceeded, so a call bounded by a
// deadline can be ended at a chosen moment, not a raced one.
type Deadline struct {
	context.Context // Background: no values and no real deadline
	done            chan struct{}
	once            sync.Once
}

// NewDeadline returns a Deadline that has not expired.
func NewDeadline() *Deadline {
	return &Deadline{Context: context.Background(), done: make(chan struct{})}
}

func (d *Deadline) Done() <-chan struct{} { return d.done }

func (d *Deadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// Expire ends the deadline. Safe to call more than once.
func (d *Deadline) Expire() { d.once.Do(func() { close(d.done) }) }
