package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func distinctJD(topic string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s_tok_%03d ", topic, i)
	}
	return strings.TrimSpace(b.String())
}

// TestSanitizeLedgerForReplayStripsPIIAndIsDeterministic verifies that
// SanitizeLedgerForReplay strips personal notes, triage/gap annotations,
// ApplyForm, emails, phones, local paths, URL query tokens, and produces
// byte-identical output across runs.
func TestSanitizeLedgerForReplayStripsPIIAndIsDeterministic(t *testing.T) {
	kEmp, err := posting.GreenhouseKey("realcorp", "987654")
	if err != nil {
		t.Fatal(err)
	}
	kBoard, err := posting.DiceKey("dice", "guid-secret-42")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 10, 14, 30, 0, 0, time.UTC)
	jd := "Contact jane.doe@realcorp.com or 415-555-0199. Resume at /Users/bharath/private/cv.pdf token sk-secret1234567890. " +
		"Apply https://boards.greenhouse.io/realcorp/jobs/987654?utm_source=private&token=abc " + distinctJD("san", 90)

	empP := posting.Posting{
		Key:         kEmp,
		ATS:         posting.Greenhouse,
		Company:     "RealCorp Inc.",
		Title:       "Senior Backend Engineer",
		Location:    "Seattle, WA",
		Department:  "Confidential Org",
		URL:         "https://boards.greenhouse.io/realcorp/jobs/987654?gh_src=secret",
		ApplyURL:    "https://boards.greenhouse.io/realcorp/jobs/987654#app",
		Description: jd,
		Form:        &posting.ApplyForm{V: posting.ApplyFormVersion, Questions: 3, Required: 2},
		SeenAt:      base,
	}
	boardP := posting.Posting{
		Key:         kBoard,
		ATS:         posting.Dice,
		Company:     "RealCorp Staffing Agency",
		Title:       "Senior Backend Engineer",
		Location:    "Seattle, WA",
		URL:         "https://www.dice.com/job-detail/guid-secret-42?user=me",
		ApplyURL:    "https://boards.greenhouse.io/realcorp/jobs/987654?ref=dice",
		Description: jd,
		SeenAt:      base.Add(26 * time.Hour),
	}

	events := []ledger.Event{
		{
			V: ledger.SchemaVersion, At: base, Key: kEmp, Status: posting.Live, Posting: &empP,
			Annotations: map[string]string{
				ledger.AnnExplanation: "Owner private note: strong fit for visa",
				"triage.role_fit":     "strong_fit",
				"gap.missing":         "personal gap note",
			},
			Reason: "private triage reason",
		},
		{
			V: ledger.SchemaVersion, At: base.Add(26 * time.Hour), Key: kBoard, Status: posting.Live, Posting: &boardP,
		},
		{
			V: ledger.SchemaVersion, At: base.Add(27 * time.Hour), Key: kBoard, Status: posting.Duplicate,
			Annotations: map[string]string{
				DuplicateOfKey: string(kEmp),
				AnnDupMethod:   DupMethodBoardTextFit,
				AnnDupWidened:  "agency",
			},
		},
	}

	opts := SanitizeReplayOptions{
		Salt:               "test-salt",
		Description:        "test export",
		AnonymizeCompanies: true,
		Protected:          map[posting.Key]bool{kEmp: true},
	}
	a1, err := SanitizeLedgerForReplay(events, opts)
	if err != nil {
		t.Fatalf("SanitizeLedgerForReplay: %v", err)
	}
	a2, err := SanitizeLedgerForReplay(events, opts)
	if err != nil {
		t.Fatalf("second SanitizeLedgerForReplay: %v", err)
	}
	b1, err := json.Marshal(a1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(a2)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("sanitizer output is not deterministic:\n%s\nvs\n%s", b1, b2)
	}

	serialized := string(b1)
	for _, forbidden := range []string{
		"jane.doe@realcorp.com",
		"415-555-0199",
		"/Users/bharath",
		"sk-secret1234567890",
		"utm_source=private",
		"gh_src=secret",
		"Owner private note",
		"Confidential Org",
		"visa status",
		"RealCorp",
		"realcorp",
		"987654",
		"guid-secret-42",
		"2026-11-10",
	} {
		if strings.Contains(serialized, forbidden) {
			t.Errorf("sanitized archive leaked forbidden string %q", forbidden)
		}
	}

	if len(a1.Days) != 2 {
		t.Fatalf("got %d days, want 2", len(a1.Days))
	}
	if len(a1.GroundTruth) != 2 {
		t.Fatalf("got %d ground truth labels, want 2", len(a1.GroundTruth))
	}
	if a1.GroundTruth[0].ClusterID != a1.GroundTruth[1].ClusterID {
		t.Errorf("expected duplicate pair to share cluster ID, got %+v", a1.GroundTruth)
	}
	if a1.GroundTruth[0].Category != "agency_repost" {
		t.Errorf("expected inferred category agency_repost, got %q", a1.GroundTruth[0].Category)
	}
	// Verify ATS board URL was preserved in anonymized form so agency ATS evidence still matches.
	var empKey, boardApplyURL string
	for _, d := range a1.Days {
		for _, ev := range d.Events {
			if ev.Posting != nil && ev.Posting.ATS == posting.Greenhouse {
				empKey = string(ev.Key)
			}
			if ev.Posting != nil && ev.Posting.ATS == posting.Dice {
				boardApplyURL = ev.Posting.ApplyURL
			}
		}
	}
	empBoard := strings.Split(empKey, ":")[1]
	if !strings.Contains(boardApplyURL, "boards.greenhouse.io/"+empBoard+"/") {
		t.Errorf("anonymized ApplyURL %q does not match anonymized employer board %q", boardApplyURL, empBoard)
	}

	// Verify the sanitized archive replays cleanly through ReplayDedupArchive.
	res, err := ReplayDedupArchive(context.Background(), a1)
	if err != nil {
		t.Fatalf("ReplayDedupArchive on sanitized archive: %v", err)
	}
	if res.Metrics.Overall.TP != 1 || res.Metrics.Overall.FP != 0 {
		t.Errorf("unexpected replay metrics on sanitized archive: %+v", res.Metrics.Overall)
	}
}

func TestSanitizeLedgerForReplayAdversarialInputs(t *testing.T) {
	if _, err := SanitizeLedgerForReplay(nil, SanitizeReplayOptions{}); err == nil {
		t.Fatal("expected error for empty events")
	}
	// Only Duplicate events -> nothing replayable.
	k, _ := posting.GreenhouseKey("acme", "1")
	if _, err := SanitizeLedgerForReplay([]ledger.Event{{
		V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Duplicate,
	}}, SanitizeReplayOptions{}); err == nil {
		t.Fatal("expected error when only duplicate events exist")
	}
	// Invalid archive validation.
	if err := (&DedupReplayArchive{Version: "wrong"}).Validate(); err == nil {
		t.Fatal("expected version error")
	}
	if _, err := LoadDedupReplayArchive(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("expected missing file error")
	}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDedupReplayArchive(badPath); err == nil {
		t.Fatal("expected decode error for malformed JSON")
	}
}

func TestCompareDedupBaselineDetectsRegressionsAndFormatsMarkdown(t *testing.T) {
	base := DedupEvalBaseline{
		Schema: DedupEvalBaselineSchema,
		Tolerances: DedupEvalTolerances{
			PrecisionDrop:          0.01,
			RecallDrop:             0.01,
			F1Drop:                 0.01,
			FalseMergeRateIncrease: 0.005,
		},
		Metrics: DedupEvalMetrics{
			Schema:           DedupEvalMetricsSchema,
			ArchiveVersion:   DedupReplayArchiveVersion,
			Days:             5,
			Postings:         50,
			SurvivorAccuracy: 1.0,
			Overall: DedupCategoryMetrics{
				Pairs: 100, TP: 20, FP: 0, TN: 80, FN: 0,
				Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0,
			},
			Categories: map[string]DedupCategoryMetrics{
				"agency_repost": {Pairs: 10, TP: 3, FP: 0, TN: 7, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0},
				"cut_title":     {Pairs: 10, TP: 2, FP: 0, TN: 8, FN: 0, Precision: 1.0, Recall: 1.0, F1: 1.0, FalseMergeRate: 0.0},
			},
			DupMethods:   map[string]int{"shingle": 5, "board-text-fit": 3},
			WidenedGates: map[string]int{"agency": 3},
		},
	}

	// Identical metrics pass.
	okDiff := CompareDedupBaseline(base, base.Metrics)
	if !okDiff.Passed || len(okDiff.Regressions) != 0 {
		t.Fatalf("identical metrics should pass, got %+v", okDiff)
	}
	md := FormatDedupDiffMarkdown(okDiff)
	if !strings.Contains(md, "PASS") || !strings.Contains(md, "`overall`") || !strings.Contains(md, "`agency_repost`") {
		t.Errorf("unexpected markdown summary:\n%s", md)
	}

	// False merge increase beyond tolerance fails.
	regressed := base.Metrics
	regressed.Overall.FalseMergeRate = 0.02
	regressed.Overall.Precision = 0.95
	regressed.Overall.F1 = 0.9744
	regressed.Categories = map[string]DedupCategoryMetrics{
		"agency_repost": {Pairs: 10, TP: 3, FP: 1, TN: 6, FN: 0, Precision: 0.75, Recall: 1.0, F1: 0.8571, FalseMergeRate: 0.1429},
		"cut_title":     base.Metrics.Categories["cut_title"],
	}
	failDiff := CompareDedupBaseline(base, regressed)
	if failDiff.Passed || len(failDiff.Regressions) == 0 {
		t.Fatalf("expected regression failure, got %+v", failDiff)
	}
	failMD := FormatDedupDiffMarkdown(failDiff)
	if !strings.Contains(failMD, "FAIL") || !strings.Contains(failMD, "REGRESSED") {
		t.Errorf("expected FAIL and REGRESSED in markdown:\n%s", failMD)
	}

	// Missing category fails.
	missingCat := base.Metrics
	missingCat.Categories = map[string]DedupCategoryMetrics{
		"agency_repost": base.Metrics.Categories["agency_repost"],
	}
	missDiff := CompareDedupBaseline(base, missingCat)
	if missDiff.Passed {
		t.Fatal("expected missing category to fail diff")
	}
}
