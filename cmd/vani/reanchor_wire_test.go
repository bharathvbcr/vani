package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestProtectReconcilerWiresReanchorAndLogsNonFatalErrors(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	board := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	p := posting.Posting{
		Key:         "gh:acme:777",
		ATS:         posting.Greenhouse,
		Company:     "Acme",
		Title:       "Staff Engineer",
		Location:    "Remote",
		URL:         "https://boards.greenhouse.io/acme/jobs/777",
		Description: "Build distributed Go services for cloud infrastructure.",
	}

	t.Run("ReanchorsOnRefreshFields", func(t *testing.T) {
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		if _, err := pipeline.NewReconciler(led).Reconcile(ctx, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		mtDir := manualtriage.Dir(stateDir)
		if err := manualtriage.Set(mtDir, manualtriage.Reading{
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
		}); err != nil {
			t.Fatal(err)
		}

		rec := pipeline.NewReconciler(led)
		note := protectReconciler(rec, led, stateDir, nil, nil)

		refreshed := p
		refreshed.Location = "Remote; Austin, TX"
		s, err := rec.Reconcile(ctx, board, []posting.Posting{refreshed}, t0.Add(time.Hour))
		if err != nil || s.Refreshed != 1 {
			t.Fatalf("Reconcile refreshFields: s=%+v err=%v, want Refreshed=1", s, err)
		}
		if got := note(); got != "" {
			t.Fatalf("unexpected workedOn note: %q", got)
		}
		m, err := manualtriage.Read(mtDir)
		if err != nil {
			t.Fatal(err)
		}
		curRec, ok := led.Get(p.Key)
		if !ok {
			t.Fatal("missing ledger record")
		}
		if st := m[p.Key].StateOf(curRec.Posting, curRec.BodyEvicted); st != manualtriage.Current {
			t.Fatalf("StateOf after wired refreshFields = %q, want Current", st)
		}
	})

	t.Run("CorruptManualStoreLogsNonFatalNoteWithoutAbortingReconcile", func(t *testing.T) {
		stateDir := t.TempDir()
		led, err := ledger.Open(filepath.Join(stateDir, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer led.Close()

		if _, err := pipeline.NewReconciler(led).Reconcile(ctx, board, []posting.Posting{p}, t0); err != nil {
			t.Fatal(err)
		}
		mtDir := manualtriage.Dir(stateDir)
		if err := os.MkdirAll(mtDir, 0o700); err != nil {
			t.Fatal(err)
		}
		// Corrupt line before last causes manualtriage.Reanchor to fail closed with ErrCorrupt.
		if err := os.WriteFile(manualtriage.File(mtDir), []byte("{corrupt\n{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		rec := pipeline.NewReconciler(led)
		note := protectReconciler(rec, led, stateDir, nil, nil)

		refreshed := p
		refreshed.Location = "Remote; Seattle, WA"
		s, err := rec.Reconcile(ctx, board, []posting.Posting{refreshed}, t0.Add(time.Hour))
		if err != nil || s.Refreshed != 1 {
			t.Fatalf("Reconcile must not abort on manualtriage error: s=%+v err=%v", s, err)
		}
		gotNote := note()
		if !strings.Contains(gotNote, "manual triage re-anchor failed for 1 posting(s)") {
			t.Fatalf("workedOn note = %q, want re-anchor failure count", gotNote)
		}
		if strings.Contains(gotNote, string(p.Key)) {
			t.Errorf("workedOn note leaked posting key: %q", gotNote)
		}
	})
}
