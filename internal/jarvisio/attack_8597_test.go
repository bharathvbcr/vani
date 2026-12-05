package jarvisio

import (
	"context"
	"testing"
	"time"
)

// modeJarvis is the Go fake jarvis (testdata/fake) playing the attack serve
// that mode names.
func modeJarvis(t *testing.T, mode string, timeout time.Duration) Client {
	t.Helper()
	c := client(t, mode)
	c.Timeout = timeout
	return c
}

// elapsed runs one call in a goroutine and fails if it has not returned within
// limit: a hang is reported, not waited out.
func elapsed(t *testing.T, c Client, limit time.Duration) (time.Duration, error) {
	t.Helper()
	type res struct{ err error }
	ch := make(chan res, 1)
	start := time.Now()
	go func() { ch <- res{c.call(context.Background(), "list", nil, nil, "")} }()
	select {
	case r := <-ch:
		return time.Since(start), r.err
	case <-time.After(limit):
		t.Fatalf("call still running after %s", limit)
		return 0, nil
	}
}

// A grandchild that inherits stderr and outlives the child must not hold the
// call: the replies are in, the child is stopped, the call returns.
// Same, with the grandchild writing to stderr steadily.
// A child that floods stderr forever and never replies: the call times out at
// its own bound and returns.
// stderr closed at once, replies still read.
func TestAttackStderrClosedEarly(t *testing.T) {
	c := modeJarvis(t, "close-stderr-replies", 3*time.Second)
	if d, err := elapsed(t, c, 6*time.Second); err != nil {
		t.Fatalf("call = %v after %s", err, d)
	}
}

// A child that writes its replies, floods stderr and keeps running after the
// replies: the reply is in hand, the call returns without waiting out the flood.
