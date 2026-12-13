package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestEvalMigrateCellsDryRunMakesNoDiskChanges(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Dry run when eval/labels does not exist yet must not create any directory or file.
	labelDir := filepath.Join(stateDir, "eval", "labels")
	o, _ := mustCode(t, 0, "eval", "migrate-cells", "--dry-run", "--json")
	var emptyRes eval.CellMigrationResult
	if err := json.Unmarshal([]byte(o), &emptyRes); err != nil {
		t.Fatalf("json unmarshal: %v\n%s", err, o)
	}
	if !emptyRes.DryRun || emptyRes.Migrated != 0 || emptyRes.Total != 0 {
		t.Fatalf("empty dry-run = %+v", emptyRes)
	}
	if _, err := os.Stat(labelDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s: err=%v", labelDir, err)
	}

	// Populate a ledger record and a legacy label, then verify --dry-run leaves disk untouched.
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	k := posting.Key("gh:acme:ex1")
	p := posting.Posting{Key: k, ATS: "gh", Company: "Initech", Title: "Sales Rep", Description: "Sell."}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: jobsT0, Key: k, Status: posting.Dropped, Posting: &p,
		Annotations: map[string]string{
			"triage.backend":       eval.ExcludeBackend,
			eval.AnnExcludeMatched: `company is "Initech"`,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := eval.NewStore(labelDir, filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(eval.Entry{
		Key:     k,
		Labels:  map[string]string{eval.WouldApply: "no"},
		Source:  "dropped:model:other",
		PSelect: 0.25,
	}); err != nil {
		t.Fatal(err)
	}

	labelsPath := filepath.Join(labelDir, eval.LabelsFile)
	beforeBytes, err := os.ReadFile(labelsPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(labelsPath)
	if err != nil {
		t.Fatal(err)
	}

	o, _ = mustCode(t, 0, "eval", "migrate-cells", "--dry-run")
	if !strings.Contains(o, "dry run: 1 of 1 eval entries would be migrated") ||
		!strings.Contains(o, "dropped:model:other -> dropped:exclude:company") {
		t.Fatalf("unexpected dry-run text output:\n%s", o)
	}

	afterBytes, err := os.ReadFile(labelsPath)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(labelsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatalf("--dry-run modified %s", labelsPath)
	}
}

func TestEvalMigrateCellsFixesRankfitZeroPoolSkipped(t *testing.T) {
	_, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")

	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}

	// Seed 200 postings: 100 kept (decile:5) and 100 exclusion-dropped whose
	// historical eval entries still carry legacy source "dropped:model:other".
	const n = 200
	fits := []string{"strong_fit", "partial_fit", "adjacent"}
	rows := make([]feedback.Impression, 0, n)
	for i := range n {
		k := posting.Key(fmt.Sprintf("gh:mig:%04d", i))
		cov := float64((i * 37) % 101)
		fit := fits[(i*7)%3]
		in := jobinsight.Inputs{
			RoleFit:     jobinsight.Slot{Value: fit, Answered: true, HasP: true, P: 0.7},
			Coverage:    cov,
			HasCoverage: true,
			AgeKnown:    true,
			AgeDays:     i % 20,
		}
		v := "no"
		switch {
		case cov >= 66:
			v = "yes"
		case cov >= 33:
			v = "maybe"
		}
		p := posting.Posting{
			Key: k, ATS: "gh", Company: fmt.Sprintf("Co%d", i%20),
			Title: "Engineer", Description: "Build things.",
			PostedAt: jobsT0.Add(-time.Duration(i%20) * 24 * time.Hour),
		}
		var status posting.Status
		var ann map[string]string
		var src string
		var pSel float64
		if i%2 == 0 {
			status = posting.Explained
			ann = map[string]string{
				ledger.AnnCoverage:        fmt.Sprint(int(cov)),
				ledger.AnnRank:            fmt.Sprint(int(cov)),
				"triage.role_fit":         fit,
				"triage.role_fit.reading": "answered",
				"triage.role_fit.backend": "d1-ultra",
				"triage.role_fit.p":       "0.7",
			}
			src, pSel = "decile:5", 0.25
		} else {
			status = posting.Dropped
			ann = map[string]string{
				"triage.backend":       eval.ExcludeBackend,
				eval.AnnExcludeMatched: `company is "ExcludedCo"`,
			}
			// Pre-rename legacy drop cell name: pool has dropped:exclude:company, not dropped:model:other.
			src, pSel = "dropped:model:other", 0.5
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: jobsT0, Key: k, Status: status, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{
			Key:     k,
			Labels:  map[string]string{eval.WouldApply: v},
			Source:  src,
			PSelect: pSel,
		}); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, feedback.Impression{
			At: jobsT0, SlateID: "audit-mig", Surface: feedback.SurfaceAudit,
			Key: k, Position: i + 1, Source: src, PSelect: pSel,
			Scores: feedback.ScoresOf(jobinsight.Score(in)),
		})
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for len(rows) > 0 {
		m := min(len(rows), feedback.MaxAppend)
		if _, err := feedback.AppendImpressions(context.Background(), stateDir, rows[:m]); err != nil {
			t.Fatal(err)
		}
		rows = rows[m:]
	}

	// Before migration: rankfit warns about unmigrated legacy exclusion-drop labels
	// and skips the legacy-sourced items with ZeroPoolSkipped > 0.
	_, dryErr := mustCode(t, 0, "rankfit", "--part", "weights", "--dry-run")
	if !strings.Contains(dryErr, "100 eval label(s) use legacy drop-class cell names") ||
		!strings.Contains(dryErr, "vani eval migrate-cells") {
		t.Fatalf("expected legacy warning on stderr before migration, got: %q", dryErr)
	}

	beforeOut, beforeErr := runCode(t, "rankfit", "--part", "weights", "--json")
	if !strings.Contains(beforeErr, "100 eval label(s) use legacy drop-class cell names") {
		t.Fatalf("expected legacy warning on rankfit --part weights stderr, got: %q", beforeErr)
	}
	var beforeReply rankfitReply
	if err := json.Unmarshal([]byte(beforeOut), &beforeReply); err != nil {
		t.Fatalf("unmarshal before rankfit reply: %v\n%s", err, beforeOut)
	}
	if beforeReply.Report == nil || beforeReply.Report.Weights == nil {
		t.Fatalf("before rankfit missing weights report: %+v", beforeReply)
	}
	if beforeReply.Report.Weights.ZeroPoolSkipped == 0 {
		t.Fatalf("expected ZeroPoolSkipped > 0 before migration, got 0")
	}

	// Run migration.
	migOut, _ := mustCode(t, 0, "eval", "migrate-cells", "--json")
	var migRes eval.CellMigrationResult
	if err := json.Unmarshal([]byte(migOut), &migRes); err != nil {
		t.Fatalf("unmarshal migrate-cells reply: %v\n%s", err, migOut)
	}
	if migRes.DryRun || migRes.Migrated != 100 || migRes.Unchanged != 100 {
		t.Fatalf("unexpected migrate-cells result: %+v", migRes)
	}

	// Second run is strictly idempotent.
	migOut2, _ := mustCode(t, 0, "eval", "migrate-cells", "--json")
	var migRes2 eval.CellMigrationResult
	if err := json.Unmarshal([]byte(migOut2), &migRes2); err != nil {
		t.Fatalf("unmarshal second migrate-cells reply: %v\n%s", err, migOut2)
	}
	if migRes2.Migrated != 0 || len(migRes2.Changes) != 0 {
		t.Fatalf("second migrate-cells not idempotent: %+v", migRes2)
	}

	// After migration: no warning on stderr, and rankfit --part weights has ZeroPoolSkipped == 0.
	_, dryErrAfter := mustCode(t, 0, "rankfit", "--part", "weights", "--dry-run")
	if strings.Contains(dryErrAfter, "legacy drop-class") {
		t.Fatalf("unexpected legacy warning after migration: %q", dryErrAfter)
	}

	afterOut, afterErr := runCode(t, "rankfit", "--part", "weights", "--json")
	if strings.Contains(afterErr, "legacy drop-class") {
		t.Fatalf("unexpected legacy warning on rankfit stderr after migration: %q", afterErr)
	}
	var afterReply rankfitReply
	if err := json.Unmarshal([]byte(afterOut), &afterReply); err != nil {
		t.Fatalf("unmarshal after rankfit reply: %v\n%s", err, afterOut)
	}
	if afterReply.Report == nil || afterReply.Report.Weights == nil {
		t.Fatalf("after rankfit missing weights report: %+v", afterReply)
	}
	if afterReply.Report.Weights.ZeroPoolSkipped != 0 {
		t.Fatalf("expected ZeroPoolSkipped == 0 after migration, got %d", afterReply.Report.Weights.ZeroPoolSkipped)
	}
}

// runCode runs vani and returns stdout and stderr regardless of exit code (0 or 1),
// failing the test only on usage/crash exit codes.
func runCode(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := run(args, &o, &e)
	if code != exitOK && code != exitRuntime {
		t.Fatalf("vani %v: unexpected exit %d\nstdout: %s\nstderr: %s", args, code, o.String(), e.String())
	}
	return o.String(), e.String()
}
