package main

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestPartialTTLDefaultAgreesWithPipeline(t *testing.T) {
	if got, want := (config.Liveness{}).PartialTTL(), pipeline.DefaultPartialTTL; got != want {
		t.Fatalf("config default PartialTTL %s != pipeline.DefaultPartialTTL %s", got, want)
	}
}

// Adversarial test: debounce against flapping boards (a single transient failure
// past 36h does not flip postings to Held; 2+ consecutive failures past 36h
// does; repeated stale sweeps are idempotent; a clean read resets health and
// Reconcile restores held_from).
func TestStaleBoardSweepDebounceIdempotencyAndRecovery(t *testing.T) {
	ctx := context.Background()
	l := newTestLedger(t)
	b := sources.Board{ATS: posting.Workday, Token: "acme/Search", Company: "Acme"}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	k1, err := posting.WorkdayKey("acme", "Search", "req-1")
	if err != nil {
		t.Fatal(err)
	}
	p1 := posting.Posting{Key: k1, ATS: posting.Workday, Company: "Acme", Title: "Staff ML", Description: "Build systems."}
	if _, err := pipeline.Reconcile(ctx, l, b, []posting.Posting{p1}, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: k1, Status: posting.Digested,
		Annotations: map[string]string{"triage.role_fit": "strong_fit"},
	}); err != nil {
		t.Fatal(err)
	}

	h := openBoardHealth(t.TempDir(), func(string, ...any) {})
	watched := []sources.Board{b}

	// Initial good read at t0.
	h.record(watched, []boardReport{{ATS: string(b.ATS), Token: b.Token, Outcome: boardRead}}, true, t0, func(string, ...any) {})
	if ps := h.stalePrefixesForHold(watched, t0.Add(time.Hour)); len(ps) != 0 {
		t.Fatalf("fresh board should not be held: %v", ps)
	}

	// Single transient 429 after 40h (e.g. laptop slept 40h then hit one 429):
	// board is stale (> 36h) for reporting, but debounced (< staleHoldMinFails) so NOT held yet!
	t1 := t0.Add(40 * time.Hour)
	h.record(watched, []boardReport{{ATS: string(b.ATS), Token: b.Token, Outcome: boardRateLimited, Error: "HTTP 429"}}, true, t1, func(string, ...any) {})
	if ps := h.stalePrefixesForHold(watched, t1); len(ps) != 0 {
		t.Fatalf("single transient 429 must be debounced (staleHoldMinFails=%d): got %v", staleHoldMinFails, ps)
	}

	// Second consecutive failure at 48h -> qualifies for stale hold!
	t2 := t0.Add(48 * time.Hour)
	h.record(watched, []boardReport{{ATS: string(b.ATS), Token: b.Token, Outcome: boardRateLimited, Error: "HTTP 429"}}, true, t2, func(string, ...any) {})
	prefixes := h.stalePrefixesForHold(watched, t2)
	if len(prefixes) != 1 || prefixes[0] != b.KeyPrefix() {
		t.Fatalf("expected stale prefix %q after %d failures, got %v", b.KeyPrefix(), staleHoldMinFails, prefixes)
	}

	rep, err := pipeline.HoldStaleBoards(ctx, l, prefixes, t2)
	if err != nil || rep.Held != 1 || rep.Boards != 1 {
		t.Fatalf("stale sweep: %+v %v", rep, err)
	}
	r, _ := l.Get(k1)
	if r.Status != posting.Held || r.Annotations[pipeline.HeldFromKey] != string(posting.Digested) {
		t.Fatalf("after stale hold: %+v", r)
	}

	// Repeated stale sweep at 60h is idempotent (0 writes).
	t3 := t0.Add(60 * time.Hour)
	h.record(watched, []boardReport{{ATS: string(b.ATS), Token: b.Token, Outcome: boardRateLimited, Error: "HTTP 429"}}, true, t3, func(string, ...any) {})
	rep2, err := pipeline.HoldStaleBoards(ctx, l, h.stalePrefixesForHold(watched, t3), t3)
	if err != nil || rep2.Held != 0 {
		t.Fatalf("repeated stale sweep not idempotent: %+v %v", rep2, err)
	}

	// Board reads cleanly at 72h: Reconcile restores Digested and preserves triage, health resets.
	t4 := t0.Add(72 * time.Hour)
	if _, err := pipeline.Reconcile(ctx, l, b, []posting.Posting{p1}, t4); err != nil {
		t.Fatal(err)
	}
	h.record(watched, []boardReport{{ATS: string(b.ATS), Token: b.Token, Outcome: boardRead}}, true, t4, func(string, ...any) {})
	if ps := h.stalePrefixesForHold(watched, t4); len(ps) != 0 {
		t.Fatalf("recovered board should not be stale: %v", ps)
	}
	r, _ = l.Get(k1)
	if r.Status != posting.Digested || r.Annotations["triage.role_fit"] != "strong_fit" || r.Annotations[pipeline.HeldFromKey] != "" {
		t.Fatalf("after recovery: %+v", r)
	}
}
