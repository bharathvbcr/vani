package pipeline

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestReconcileReanchorsNonSubstantiveRefreshesAndInvalidatesChanged(t *testing.T) {
	ctx := context.Background()
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	baseDesc := "Build distributed Go services for cloud infrastructure and developer tooling across multiple regions. " +
		"Design resilient storage engines, high-throughput messaging queues, and clear operational dashboards for internal customers. " +
		"Collaborate closely with product partners on API design, schema evolution, latency budgets, and incident reviews. " +
		"Write thorough automated tests, mentor teammates through code reviews, and continuously improve build and deployment pipelines for everyday reliability."

	seedReading := func(t *testing.T, mtDir string, p posting.Posting) {
		t.Helper()
		err := manualtriage.Set(mtDir, manualtriage.Reading{
			Key: p.Key,
			Slots: map[string]string{
				"role_fit":    "strong_fit",
				"seniority":   "staff_plus",
				"sponsorship": "not_stated",
				"work_mode":   "remote",
			},
			Model:      "claude-sonnet-5-5",
			At:         t0,
			Text:       manualtriage.TextSHA256(p),
			Prompt:     strings.Repeat("b", 64),
			TextSHA256: posting.RawSHA256(p.Description),
		})
		if err != nil {
			t.Fatalf("manualtriage.Set: %v", err)
		}
	}

	setup := func(t *testing.T) (ledger.Ledger, string, *Reconciler, posting.Posting, *int) {
		t.Helper()
		l := openLedger(t)
		mtDir := filepath.Join(t.TempDir(), "retriage")
		p := posting.Posting{
			Key:         "gh:acme:101",
			ATS:         posting.Greenhouse,
			Company:     "Acme",
			Title:       "Staff Engineer",
			Location:    "Remote",
			URL:         "https://boards.greenhouse.io/acme/jobs/101",
			Description: baseDesc,
		}
		if _, err := NewReconciler(l).Reconcile(ctx, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		// Mark triaged so keepAcrossEdit has derived results to keep.
		if err := l.Append(ctx, ledger.Event{
			V:           ledger.SchemaVersion,
			At:          t0.Add(time.Minute),
			Key:         p.Key,
			Status:      posting.Triaged,
			Annotations: map[string]string{"triage.role_fit": "strong_fit"},
		}); err != nil {
			t.Fatal(err)
		}
		seedReading(t, mtDir, p)

		calls := 0
		rc := NewReconciler(l)
		rc.Reanchor(func(prev, next posting.Posting) {
			calls++
			if _, err := manualtriage.Reanchor(mtDir, prev, next); err != nil {
				t.Errorf("manualtriage.Reanchor: %v", err)
			}
		})
		return l, mtDir, rc, p, &calls
	}

	t.Run("KeepAcrossEdit", func(t *testing.T) {
		l, mtDir, rc, p, calls := setup(t)
		edited := p
		edited.Description = p.Description + " Apply online."
		s, err := rc.Reconcile(ctx, board, []posting.Posting{edited}, t0.Add(24*time.Hour))
		if err != nil || s.Kept != 1 {
			t.Fatalf("Reconcile keepAcrossEdit: s=%+v err=%v, want Kept=1", s, err)
		}
		if *calls != 1 {
			t.Fatalf("reanchor calls = %d, want 1", *calls)
		}
		m, err := manualtriage.Read(mtDir)
		if err != nil {
			t.Fatal(err)
		}
		r := rec(t, l, p.Key)
		if st := m[p.Key].StateOf(r.Posting, r.BodyEvicted); st != manualtriage.Current {
			t.Fatalf("StateOf after keepAcrossEdit = %q, want Current", st)
		}
	})

	t.Run("Rerendered", func(t *testing.T) {
		l, mtDir, rc, p, calls := setup(t)
		rerendered := p
		rerendered.Description = "Pay range: USD 200000 - 250000 per year\n\n" + p.Description
		s, err := rc.Reconcile(ctx, board, []posting.Posting{rerendered}, t0.Add(24*time.Hour))
		if err != nil || s.Rerendered != 1 {
			t.Fatalf("Reconcile re-rendered: s=%+v err=%v, want Rerendered=1", s, err)
		}
		if *calls != 1 {
			t.Fatalf("reanchor calls = %d, want 1", *calls)
		}
		m, err := manualtriage.Read(mtDir)
		if err != nil {
			t.Fatal(err)
		}
		r := rec(t, l, p.Key)
		if st := m[p.Key].StateOf(r.Posting, r.BodyEvicted); st != manualtriage.Current {
			t.Fatalf("StateOf after re-rendered = %q, want Current", st)
		}
	})

	t.Run("RefreshFields", func(t *testing.T) {
		l, mtDir, rc, p, calls := setup(t)
		refreshed := p
		refreshed.Location = "San Francisco, CA; Remote"
		s, err := rc.Reconcile(ctx, board, []posting.Posting{refreshed}, t0.Add(24*time.Hour))
		if err != nil || s.Refreshed != 1 {
			t.Fatalf("Reconcile refreshFields: s=%+v err=%v, want Refreshed=1", s, err)
		}
		if *calls != 1 {
			t.Fatalf("reanchor calls = %d, want 1", *calls)
		}
		m, err := manualtriage.Read(mtDir)
		if err != nil {
			t.Fatal(err)
		}
		r := rec(t, l, p.Key)
		if st := m[p.Key].StateOf(r.Posting, r.BodyEvicted); st != manualtriage.Current {
			t.Fatalf("StateOf after refreshFields = %q, want Current", st)
		}
	})

	t.Run("SubstantiveChangedDoesNotReanchor", func(t *testing.T) {
		l, mtDir, rc, p, calls := setup(t)
		changed := p
		changed.Description = "Completely rewritten role for a hardware robotics engineer working onsite in Munich."
		s, err := rc.Reconcile(ctx, board, []posting.Posting{changed}, t0.Add(24*time.Hour))
		if err != nil || s.Changed != 1 {
			t.Fatalf("Reconcile changed: s=%+v err=%v, want Changed=1", s, err)
		}
		if *calls != 0 {
			t.Fatalf("reanchor calls on substantive change = %d, want 0", *calls)
		}
		m, err := manualtriage.Read(mtDir)
		if err != nil {
			t.Fatal(err)
		}
		r := rec(t, l, p.Key)
		if st := m[p.Key].StateOf(r.Posting, r.BodyEvicted); st != manualtriage.TextChanged {
			t.Fatalf("StateOf after substantive changed = %q, want TextChanged", st)
		}
	})
}
