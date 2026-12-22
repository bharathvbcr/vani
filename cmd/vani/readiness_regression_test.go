package main

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// defaultBackend is the name the default config's decision model answers under.
func defaultBackend() string { return config.Default().Decide.DecisionName() }

// Regression test: a configured backend with zero judged postings (the default
// config's decision model) must appear in `vani rankfit --dry-run` with 0/100
// (deficit 100) rather than being hidden.
func TestRankfitDryRunShowsZeroLabelConfiguredBackend(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedEval(t, stateDir, 10)

	o, _ := mustCode(t, 0, "rankfit", "--dry-run")
	if !strings.Contains(o, defaultBackend()) {
		t.Fatalf("configured zero-label backend %s missing from rankfit --dry-run:\n%s", defaultBackend(), o)
	}
	if !strings.Contains(o, "0/100") && !strings.Contains(o, "0 of 100") {
		t.Fatalf("expected 0/100 or 0 of 100 deficit for %s:\n%s", defaultBackend(), o)
	}
	for _, sl := range jdtriage.AllSlots() {
		want := fmt.Sprintf("slot %s: 0/100 judged postings (would refuse: 0/100, deficit 100)", sl.Name)
		if !strings.Contains(o, want) {
			t.Errorf("rankfit --dry-run missing per-slot line %q:\n%s", want, o)
		}
	}
}

// All four CLI commands (rankfit, eval, relevance, audit) must report identical
// per-backend, per-slot, legacy-normalized, and weight-fit readiness counts
// from one shared evaluator in both JSON and text outputs.
func TestSharedReadinessConsistentAcrossCLI(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	// Seed 45 eval entries (23 jev + 22 d1-ultra on work_mode -> 45 merged d1-ultra)
	// plus 4 judged would_apply audit postings (and 10 unlabelled open postings so audit draws picks).
	seedEval(t, stateDir, 45)
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 14; i++ {
		key := posting.Key(fmt.Sprintf("gh:audit:%03d", i))
		p := posting.Posting{Key: key, ATS: "gh", Company: "Beta", Title: "Software Engineer", Description: "Build distributed systems."}
		ann := map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "d1-3-ultra",
			"triage.role_fit.p":       "0.8500",
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: jobsT0, Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		if i < 4 {
			if err := s.Put(eval.Entry{
				Key:     key,
				Labels:  map[string]string{eval.WouldApply: "yes", "role_fit": "strong_fit"},
				Source:  "decile:1",
				PSelect: 0.5,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. rankfit --dry-run --json
	rfOut, _ := mustCode(t, 0, "--json", "rankfit", "--dry-run")
	var rfReply rankfitReply
	decodeOne(t, rfOut, &rfReply)
	if rfReply.Readiness == nil {
		t.Fatalf("rankfit --dry-run --json missing readiness:\n%s", rfOut)
	}

	// 2. eval --json
	evOut, _ := mustCode(t, 0, "--json", "eval")
	var evReply evalReply
	decodeOne(t, evOut, &evReply)
	if evReply.Readiness == nil {
		t.Fatalf("eval --json missing readiness:\n%s", evOut)
	}

	// 3. relevance --json
	relOut, _ := mustCode(t, 0, "--json", "relevance")
	var relReply relevanceReply
	decodeOne(t, relOut, &relReply)
	if relReply.Readiness == nil {
		t.Fatalf("relevance --json missing readiness:\n%s", relOut)
	}

	// 4. audit --json (non-blind)
	audOut, _ := mustCode(t, 0, append([]string{"--json", "audit"}, withNoOverlays("--seed", "w1")...)...)
	var audReply auditJSON
	decodeOne(t, audOut, &audReply)
	if audReply.Readiness == nil {
		t.Fatalf("audit --json missing readiness:\n%s", audOut)
	}

	want := *rfReply.Readiness
	if want.LegacyPrimary != 23 {
		t.Errorf("LegacyPrimary = %d, want 23", want.LegacyPrimary)
	}
	if want.WeightFit.Have != 4 || want.WeightFit.Need != rankfit.MinJudged || want.WeightFit.Deficit != rankfit.MinJudged-4 {
		t.Errorf("WeightFit = %+v, want 4/%d deficit %d", want.WeightFit, rankfit.MinJudged, rankfit.MinJudged-4)
	}
	if !reflect.DeepEqual(*evReply.Readiness, want) {
		t.Errorf("eval readiness differs from rankfit:\neval:    %+v\nrankfit: %+v", *evReply.Readiness, want)
	}
	if !reflect.DeepEqual(*relReply.Readiness, want) {
		t.Errorf("relevance readiness differs from rankfit:\nrelevance: %+v\nrankfit:   %+v", *relReply.Readiness, want)
	}
	if !reflect.DeepEqual(*audReply.Readiness, want) {
		t.Errorf("audit readiness differs from rankfit:\naudit:   %+v\nrankfit: %+v", *audReply.Readiness, want)
	}

	// Verify text outputs of eval, relevance, and audit all include readiness.
	evText, _ := mustCode(t, 0, "eval")
	relText, _ := mustCode(t, 0, "relevance")
	audText, _ := mustCode(t, 0, append([]string{"audit", "--list"}, withNoOverlays("--seed", "w1")...)...)
	for name, out := range map[string]string{
		"eval":      evText,
		"relevance": relText,
		"audit":     audText,
	} {
		for _, frag := range []string{"4/150", defaultBackend(), "d1-3-ultra", "d1-ultra", "45/100"} {
			if !strings.Contains(out, frag) {
				t.Errorf("%s text output missing %q:\n%s", name, frag, out)
			}
		}
	}

	// Verify blind-audit isolation in both text and --json.
	blindText, _ := mustCode(t, 0, append([]string{"audit", "--list", "--blind"}, withNoOverlays("--seed", "w1")...)...)
	if !strings.Contains(blindText, "readiness (blind): weight fit 4/150 usable audit judgments (deficit 146)") {
		t.Errorf("audit --blind text missing blind weight-fit readiness:\n%s", blindText)
	}
	for _, forbidden := range []string{defaultBackend(), "d1-3-ultra", "d1-ultra", "jev", "role_fit", "work_mode", "sponsorship", "seniority", "domain_fit"} {
		if strings.Contains(blindText, forbidden) {
			t.Errorf("audit --blind text leaked %q:\n%s", forbidden, blindText)
		}
	}

	blindJSON, _ := mustCode(t, 0, append([]string{"--json", "audit", "--blind"}, withNoOverlays("--seed", "w1")...)...)
	var blindReply auditJSON
	decodeOne(t, blindJSON, &blindReply)
	if blindReply.Readiness == nil || !blindReply.Readiness.Blind || len(blindReply.Readiness.Backends) != 0 || blindReply.Readiness.LegacyPrimary != 0 {
		t.Fatalf("audit --blind --json readiness leaked details: %+v", blindReply.Readiness)
	}
	if blindReply.Readiness.WeightFit != want.WeightFit {
		t.Errorf("audit --blind --json weight_fit = %+v, want %+v", blindReply.Readiness.WeightFit, want.WeightFit)
	}
	for _, forbidden := range []string{defaultBackend(), "d1-3-ultra", "d1-ultra", "role_fit", "work_mode", "legacy_primary"} {
		if strings.Contains(blindJSON, forbidden) {
			t.Errorf("audit --blind --json raw output leaked %q:\n%s", forbidden, blindJSON)
		}
	}
}
