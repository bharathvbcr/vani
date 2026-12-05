package jarvisio

import (
	"testing"
	"time"
)

func TestAttackGrandchildHoldingStderrSilent(t *testing.T) {
	c := modeJarvis(t, "grandchild sleep", 2*time.Second)
	d, err := elapsed(t, c, 6*time.Second)
	if err != nil || d > 4*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}

func TestAttackGrandchildHoldingStderrChatty(t *testing.T) {
	c := modeJarvis(t, "grandchild chatty", 2*time.Second)
	d, err := elapsed(t, c, 6*time.Second)
	if err != nil || d > 4*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}

func TestAttackInfiniteStderrNoReply(t *testing.T) {
	c := modeJarvis(t, "stderr-forever", 1*time.Second)
	d, err := elapsed(t, c, 6*time.Second)
	if err == nil || d > 4*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}

func TestAttackFloodAfterRepliesThenLingers(t *testing.T) {
	c := modeJarvis(t, "replies-then-flood", 3*time.Second)
	if d, err := elapsed(t, c, 8*time.Second); err != nil || d > 5*time.Second {
		t.Fatalf("call = %v after %s", err, d)
	}
}
