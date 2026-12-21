package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func reanchorBaseDesc(extra string) string {
	return strings.Join([]string{
		"We are building distributed inference infrastructure and high-throughput serving pipelines for production models.",
		"You will design low-latency services in Go and Python, collaborate across research and platform engineering, and own reliability.",
		"The team values clear observability, deterministic testing, incremental rollouts, and thoughtful documentation across services.",
		"You will partner with product engineers to profile bottlenecks, improve throughput, and maintain clean deployment workflows.",
		extra,
	}, " ")
}

type failingSyncLedger struct {
	ledger.Ledger
	syncErr error
}

func (f failingSyncLedger) Group(ctx context.Context, fn func(ledger.Ledger) error) error {
	if err := fn(f.Ledger); err != nil {
		return err
	}
	return f.syncErr
}

func TestReconcileReanchorHookBranches(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	openLed := func(t *testing.T) ledger.Ledger {
		t.Helper()
		l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}

	seedDigested := func(t *testing.T, l ledger.Ledger, p posting.Posting) {
		t.Helper()
		if _, err := Reconcile(ctx, l, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p.Key, Status: posting.Digested,
			Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "strong_fit"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("keepAcrossEdit", func(t *testing.T) {
		l := openLed(t)
		p1 := posting.Posting{
			Key: "gh:acme:1", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorBaseDesc("Benefits include health coverage and commuter stipends."),
		}
		seedDigested(t, l, p1)

		p2 := p1
		p2.Description = reanchorBaseDesc("Benefits include health coverage and generous commuter stipends.")

		var calls []reanchorUpdate
		rc := NewReconciler(l)
		rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
			calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
		})
		sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Kept != 1 || sum.Changed != 0 {
			t.Fatalf("summary = %+v, want Kept=1 Changed=0", sum)
		}
		if len(calls) != 1 || calls[0].key != p1.Key || calls[0].old.Description != p1.Description || calls[0].cur.Description != p2.Description {
			t.Fatalf("reanchor calls = %+v, want 1 call for %s", calls, p1.Key)
		}
	})

	t.Run("rendered", func(t *testing.T) {
		l := openLed(t)
		p1 := posting.Posting{
			Key: "gh:acme:2", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: "Pay range: USD 180000 – 210000 per year\n\n" + reanchorBaseDesc("Core platform role."),
		}
		seedDigested(t, l, p1)

		p2 := p1
		p2.Description = "Pay range: USD 190000 – 220000 per year\n\n" + reanchorBaseDesc("Core platform role.")

		var calls []reanchorUpdate
		rc := NewReconciler(l)
		rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
			calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
		})
		sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Rerendered != 1 {
			t.Fatalf("summary = %+v, want Rerendered=1", sum)
		}
		if len(calls) != 1 || calls[0].key != p1.Key || calls[0].cur.Description != p2.Description {
			t.Fatalf("reanchor calls = %+v, want 1 call for %s", calls, p1.Key)
		}
	})

	t.Run("refreshFields", func(t *testing.T) {
		l := openLed(t)
		p1 := posting.Posting{
			Key: "gh:acme:3", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorBaseDesc("Core platform role."),
		}
		seedDigested(t, l, p1)

		p2 := p1
		p2.Title = "Staff ML Engineer" // refreshFields keeps stored Title
		p2.Location = "San Francisco, CA; New York, NY"

		var calls []reanchorUpdate
		rc := NewReconciler(l)
		rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
			calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
		})
		sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Refreshed != 1 {
			t.Fatalf("summary = %+v, want Refreshed=1", sum)
		}
		if len(calls) != 1 || calls[0].key != p1.Key || calls[0].cur.Location != p2.Location || calls[0].cur.Title != p1.Title {
			t.Fatalf("reanchor calls = %+v, want 1 call with updated Location and preserved Title", calls)
		}
	})

	t.Run("reappeared_after_miss_and_dead", func(t *testing.T) {
		l := openLed(t)
		p1 := posting.Posting{
			Key: "gh:acme:4", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorBaseDesc("Core platform role."),
		}
		pDead := posting.Posting{
			Key: "gh:acme:5", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "Seattle, WA",
			Description: reanchorBaseDesc("Inference role."),
		}
		seedDigested(t, l, p1)
		seedDigested(t, l, pDead)

		// Record one miss on p1 via an absence pass and mark pDead as Dead with died_from=digested.
		if _, err := Reconcile(ctx, l, board, []posting.Posting{pDead}, t0.Add(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: t0.Add(35 * time.Minute), Key: pDead.Key, Status: posting.Dead,
			Annotations: map[string]string{DiedFromKey: string(posting.Digested)},
		}); err != nil {
			t.Fatal(err)
		}

		p1Upd := p1
		p1Upd.Location = "San Francisco, CA; Remote"
		pDeadUpd := pDead
		pDeadUpd.Location = "Seattle, WA; Bellevue, WA"

		var calls []reanchorUpdate
		rc := NewReconciler(l)
		rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
			calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
		})
		sum, err := rc.Reconcile(ctx, board, []posting.Posting{p1Upd, pDeadUpd}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Reappeared != 2 {
			t.Fatalf("summary = %+v, want Reappeared=2", sum)
		}
		if len(calls) != 2 {
			t.Fatalf("reanchor calls = %d, want 2: %+v", len(calls), calls)
		}
	})

	t.Run("substantive_changed_does_not_reanchor", func(t *testing.T) {
		l := openLed(t)
		p1 := posting.Posting{
			Key: "gh:acme:6", ATS: posting.Greenhouse, Company: "Acme",
			Title: "Senior ML Engineer", Location: "San Francisco, CA",
			Description: reanchorBaseDesc("This is a remote role and we sponsor visa transfers."),
		}
		seedDigested(t, l, p1)

		p2 := p1
		p2.Description = reanchorBaseDesc("This is an onsite role and we do not sponsor visa transfers.")

		var calls []reanchorUpdate
		rc := NewReconciler(l)
		rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
			calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
		})
		sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if sum.Changed != 1 || sum.Kept != 0 {
			t.Fatalf("summary = %+v, want Changed=1 Kept=0", sum)
		}
		if len(calls) != 0 {
			t.Fatalf("substantive changed unexpectedly invoked reanchor: %+v", calls)
		}
	})
}

func TestReconcileReanchorAnnTriageBasisHashContinuity(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	p0 := posting.Posting{
		Key: "gh:acme:basis", ATS: posting.Greenhouse, Company: "Acme",
		Title: "Senior ML Engineer", Location: "San Francisco, CA",
		Description: reanchorBaseDesc("Initial version of the role."),
	}
	basis0 := p0.DescriptionHash()
	if _, err := Reconcile(ctx, l, board, []posting.Posting{p0}, t0); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p0.Key, Status: posting.Digested,
		Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "strong_fit"},
	}); err != nil {
		t.Fatal(err)
	}

	var calls []reanchorUpdate
	rc := NewReconciler(l)
	rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
		calls = append(calls, reanchorUpdate{key: key, old: old, cur: cur})
	})

	// Minor edit 1: establishes AnnTriageBasisHash == basis0 and fires reanchor.
	p1 := p0
	p1.Description = reanchorBaseDesc("Initial version of the role with perk details.")
	if sum, err := rc.Reconcile(ctx, board, []posting.Posting{p1}, t0.Add(time.Hour)); err != nil || sum.Kept != 1 {
		t.Fatalf("minor edit 1: sum=%+v err=%v", sum, err)
	}
	rec1, _ := l.Get(p0.Key)
	if rec1.Annotations[ledger.AnnTriageBasisHash] != basis0 {
		t.Fatalf("basis after edit 1 = %q, want %q", rec1.Annotations[ledger.AnnTriageBasisHash], basis0)
	}
	if len(calls) != 1 {
		t.Fatalf("calls after edit 1 = %d, want 1", len(calls))
	}

	// Substantive edit: clears triage annotations including AnnTriageBasisHash and does not reanchor.
	p2 := p1
	p2.Description = reanchorBaseDesc("Onsite required; no visa sponsorship available for this role.")
	if sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(2*time.Hour)); err != nil || sum.Changed != 1 {
		t.Fatalf("substantive edit: sum=%+v err=%v", sum, err)
	}
	rec2, _ := l.Get(p0.Key)
	if rec2.Annotations[ledger.AnnTriageBasisHash] != "" {
		t.Fatalf("basis not cleared on substantive edit: %q", rec2.Annotations[ledger.AnnTriageBasisHash])
	}
	if len(calls) != 1 {
		t.Fatalf("calls after substantive edit = %d, want 1", len(calls))
	}

	// Minor edit right after substantive change (before re-triage): has no triage annotations,
	// so keepAcrossEdit refuses and reanchor does not run.
	p3 := p2
	p3.Description = reanchorBaseDesc("Onsite required; no visa sponsorship available for this role today.")
	if sum, err := rc.Reconcile(ctx, board, []posting.Posting{p3}, t0.Add(3*time.Hour)); err != nil || sum.Changed != 1 || sum.Kept != 0 {
		t.Fatalf("post-change minor edit before retriage: sum=%+v err=%v", sum, err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls after untriaged minor edit = %d, want 1", len(calls))
	}
}

func TestReconcileReanchorSkippedOnFailedSync(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}

	base, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = base.Close() }()

	p1 := posting.Posting{
		Key: "gh:acme:syncfail", ATS: posting.Greenhouse, Company: "Acme",
		Title: "Senior ML Engineer", Location: "San Francisco, CA",
		Description: reanchorBaseDesc("Sync failure test role."),
	}
	if _, err := Reconcile(ctx, base, board, []posting.Posting{p1}, t0); err != nil {
		t.Fatal(err)
	}
	if err := base.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: t0.Add(time.Minute), Key: p1.Key, Status: posting.Digested,
		Annotations: map[string]string{ledger.AnnTriagePrefix + "role_fit": "strong_fit"},
	}); err != nil {
		t.Fatal(err)
	}

	p2 := p1
	p2.Location = "San Francisco, CA; Remote"

	syncErr := errors.New("simulated fsync failure")
	rc := NewReconciler(failingSyncLedger{Ledger: base, syncErr: syncErr})
	called := 0
	rc.Reanchor(func(key posting.Key, old, cur posting.Posting) {
		called++
	})
	sum, err := rc.Reconcile(ctx, board, []posting.Posting{p2}, t0.Add(time.Hour))
	if !errors.Is(err, syncErr) {
		t.Fatalf("err = %v, want %v", err, syncErr)
	}
	if sum != (Summary{}) {
		t.Fatalf("summary = %+v, want zero Summary on failed sync", sum)
	}
	if called != 0 {
		t.Fatalf("reanchor called %d times on failed sync, want 0", called)
	}
}
