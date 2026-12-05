package jarvisio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// bigGet answers hello and then a get reply whose text is n bytes, then exits
// at once (stdin is never read), optionally with stderr output.
func bigGet(t *testing.T, n int, stderr bool) Client {
	mode := fmt.Sprintf("bigget %d", n)
	if stderr {
		mode += " stderr"
	}
	return modeJarvis(t, mode, 10*time.Second)
}

func TestAttackLargeFinalReplyThenImmediateExit(t *testing.T) {
	for _, stderr := range []bool{false, true} {
		for _, n := range []int{1000, 500000, maxReplyBytes - 200} {
			c := bigGet(t, n, stderr)
			for i := range 20 {
				got, err := c.Get(context.Background(), "k")
				if err != nil || len(got) != n {
					t.Fatalf("stderr=%v n=%d iter %d: len=%d err=%v", stderr, n, i, len(got), err)
				}
			}
		}
	}
}

func TestAttackGrandchildHoldsStdoutAfterReplies(t *testing.T) {
	c := modeJarvis(t, "grandchild sleep-stdout", 2*time.Second)
	d, err := elapsed(t, c, 6*time.Second)
	if err != nil || d > 4*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}

func TestAttackCancelMidReply(t *testing.T) {
	c := modeJarvis(t, "partial-sleep", 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	err := c.call(ctx, "list", nil, nil, "")
	if err == nil || time.Since(start) > 4*time.Second {
		t.Fatalf("call = %v after %s", err, time.Since(start))
	}
}

func TestAttackChildClosesStdoutKeepsRunning(t *testing.T) {
	c := modeJarvis(t, "close-stdout-sleep", 10*time.Second)
	d, err := elapsed(t, c, 6*time.Second)
	if err == nil || d > 4*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}

func TestAttackTruncatedLargeReplyIsAnError(t *testing.T) {
	c := bigGet(t, maxReplyBytes+10, false)
	if _, err := c.Get(context.Background(), "k"); err == nil {
		t.Fatal("oversized reply read as success")
	}
}

func TestAttackRepliesThenExitWithoutReadingStdin(t *testing.T) {
	c := modeJarvis(t, "replies-exit", 5*time.Second)
	for i := range 300 {
		if err := c.call(context.Background(), "list", nil, nil, ""); err != nil {
			t.Fatalf("iter %d: %v", i, err)
		}
	}
}

// Replies already written are used even when the request write failed; anything
// short of two complete valid replies is still "did not start" or "did not
// answer", an Unavailable error either way.
func TestWriteErrorKeepsCompleteRepliesOnly(t *testing.T) {
	cases := map[string]string{
		"no output":      "no-output",
		"hello only":     "hello-only",
		"garbage":        "garbage",
		"wrong call id":  "wrong-call-id",
		"truncated call": "truncated-call",
	}
	for name, canned := range cases {
		t.Run(name, func(t *testing.T) {
			c := modeJarvis(t, "canned "+canned, 5*time.Second)
			for i := range 20 {
				err := c.call(context.Background(), "list", nil, nil, "")
				if !Unavailable(err) {
					t.Fatalf("iter %d: err = %v, want unavailable", i, err)
				}
			}
		})
	}
}

// A refusal the child wrote before exiting unread is reported as the refusal.
func TestWriteErrorKeepsRefusalReply(t *testing.T) {
	c := modeJarvis(t, "canned refusal", 5*time.Second)
	for i := range 50 {
		err := c.call(context.Background(), "list", nil, nil, "")
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeJarvis || e.Message != "refused" {
			t.Fatalf("iter %d: err = %v", i, err)
		}
	}
}

// The request is larger than the pipe holds and the child closes stdin without
// reading it, so the write fails with EPIPE every time, not by a race: the
// replies the child wrote are still used.
func TestWriteErrorFromLargeRequestKeepsReplies(t *testing.T) {
	c := modeJarvis(t, "close-stdin stored", 10*time.Second)
	big := strings.Repeat("x", 4<<20)
	if err := c.Put(context.Background(), "k", big); err == nil {
		t.Fatal("put without a stored reply read as success")
	} else if !strings.Contains(err.Error(), "did not store") {
		t.Fatalf("err = %v, want the child's reply used", err)
	}
	c = modeJarvis(t, "close-stdin", 10*time.Second)
	err := c.Put(context.Background(), "k", big)
	if !Unavailable(err) || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("err = %v, want unavailable: did not start", err)
	}
}
