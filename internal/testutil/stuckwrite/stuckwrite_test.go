package stuckwrite

import (
	"context"
	"errors"
	"io"
	"testing"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestStdinReportsOnlyTheLargeWriteWhileItIsInFlight(t *testing.T) {
	r, w := io.Pipe()
	s := Watch(w, 4)
	go func() { _, _ = io.ReadFull(r, make([]byte, 2)) }()
	if n, err := s.Write([]byte("ab")); n != 2 || err != nil || closed(s.Entered()) {
		t.Fatalf("small write: n=%d err=%v reported=%v", n, err, closed(s.Entered()))
	}
	go func() { _, _ = s.Write([]byte("abcd")) }()
	<-s.Entered()
	if closed(s.Returned()) {
		t.Fatal("a write nobody read was reported as returned")
	}
	_, _ = io.ReadFull(r, make([]byte, 4))
	<-s.Returned()
}

func TestDeadlineEndsOnlyByHand(t *testing.T) {
	d := NewDeadline()
	if d.Err() != nil || closed(d.Done()) {
		t.Fatal("a new deadline has already ended")
	}
	child, cancel := context.WithCancel(d)
	defer cancel()
	d.Expire()
	d.Expire()
	<-child.Done()
	if !errors.Is(d.Err(), context.DeadlineExceeded) || !errors.Is(child.Err(), context.DeadlineExceeded) {
		t.Fatalf("err = %v, child %v", d.Err(), child.Err())
	}
}
