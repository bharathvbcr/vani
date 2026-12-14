package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestDigestOptionsPropagatesTargetHitsAndBelowStaff(t *testing.T) {
	cfg := config.Config{
		TargetSummary: "Distributed systems backend engineer working with Go and Kubernetes",
		DropRules: []config.DropRule{
			{Slot: "seniority", Values: []string{"mid"}, MinOpenRouterProb: 0.9},
		},
	}
	state := t.TempDir()
	opts, warn := digestOptions(cfg, state)
	if warn != "" {
		t.Fatalf("digestOptions warning = %q", warn)
	}
	if !opts.Target || opts.Hits == nil {
		t.Fatalf("digestOptions did not propagate Target/Hits: Target=%v Hits=%v", opts.Target, opts.Hits != nil)
	}
	if opts.BelowStaff == nil {
		t.Fatalf("digestOptions did not propagate BelowStaff")
	}

	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	recs := []ledger.Record{
		{
			Key:       "gh:alpha:1",
			Status:    posting.Explained,
			FirstSeen: at.Add(-24 * time.Hour),
			Posting: posting.Posting{
				Key:         "gh:alpha:1",
				Company:     "Alpha",
				Title:       "Backend Go Engineer",
				Description: "Build distributed systems with Kubernetes. 3+ years of experience required.",
				PostedAt:    at.Add(-24 * time.Hour),
			},
			Annotations: map[string]string{
				ledger.AnnRank:                                "75",
				ledger.AnnCoverage:                            "75",
				ledger.AnnTriagePrefix + "role_fit":           "strong_fit",
				ledger.AnnTriagePrefix + "role_fit.reading":   "answered",
				ledger.AnnTriagePrefix + "role_fit.p":         "0.90",
				ledger.AnnTriagePrefix + "seniority":          "staff_plus",
				ledger.AnnTriagePrefix + "seniority.reading":  "answered",
				ledger.AnnTriagePrefix + "seniority.p":        "0.85",
			},
		},
		{
			Key:       "gh:beta:2",
			Status:    posting.Explained,
			FirstSeen: at.Add(-24 * time.Hour),
			Posting: posting.Posting{
				Key:         "gh:beta:2",
				Company:     "Beta",
				Title:       "Software Engineer",
				Description: "General application development.",
				PostedAt:    at.Add(-24 * time.Hour),
			},
			Annotations: map[string]string{
				ledger.AnnRank:                              "75",
				ledger.AnnCoverage:                          "75",
				ledger.AnnTriagePrefix + "role_fit":         "strong_fit",
				ledger.AnnTriagePrefix + "role_fit.reading": "answered",
				ledger.AnnTriagePrefix + "role_fit.p":       "0.90",
			},
		},
	}

	// Verify BelowStaff catches "3+ years of experience" on gh:alpha:1.
	if lvl, ok := opts.BelowStaff(recs[0]); !ok || lvl != "mid" {
		t.Fatalf("BelowStaff(recs[0]) = (%q, %v), want (\"mid\", true)", lvl, ok)
	}
	// Verify Hits finds Go/Kubernetes/distributed terms on gh:alpha:1.
	th, bh := opts.Hits(recs[0])
	if th+bh == 0 {
		t.Fatalf("Hits(recs[0]) = (%d, %d), want > 0", th, bh)
	}

	// Verify digest.RenderShown scores match vani jobs (newInsightFor) scores.
	prevNow := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = prevNow })

	in, err := newInsightFor(cfg, nil, state, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: recs}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, shown := digest.RenderShown(recs, nil, at, digest.Counts{}, opts)
	if len(shown) != 2 {
		t.Fatalf("shown len = %d, want 2", len(shown))
	}
	byKey := map[posting.Key]ledger.Record{"gh:alpha:1": recs[0], "gh:beta:2": recs[1]}
	for _, s := range shown {
		want := in.rc.ScoreOf(byKey[s.Key])
		if math.Abs(s.Result.Score-want.Score) > 1e-6 || math.Abs(s.Result.Relevance-want.Relevance) > 1e-6 {
			t.Errorf("%s: digest score/rel=(%.4f, %.4f) != jobs (%.4f, %.4f)",
				s.Key, s.Result.Score, s.Result.Relevance, want.Score, want.Relevance)
		}
	}
}

func seedDigestGateState(t *testing.T, x *isoEnv, inverted bool) {
	t.Helper()
	x.mustCode(t, exitOK, "init")
	// Add target_summary to config so Target/Hits are exercised.
	rawCfg, err := os.ReadFile(x.ev.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["target_summary"] = "Distributed systems backend engineer working with Go and Kubernetes"
	cfg["drop_rules"] = []map[string]any{
		{"slot": "sponsorship", "values": []string{"no_sponsorship"}, "min_openrouter_prob": 0.9},
	}
	updated, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(x.ev.configPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}

	l, err := ledger.Open(filepath.Join(x.stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.NewStore(filepath.Join(x.stateDir, "eval", "labels"), filepath.Join(x.stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	at := now()

	for i := 0; i < 8; i++ {
		good := i < 4
		verdict := "yes"
		if !good {
			verdict = "no"
		}
		if inverted {
			if good {
				verdict = "no"
			} else {
				verdict = "yes"
			}
		}

		status := posting.Explained
		if i == 3 || i == 7 {
			status = posting.Digested
		}
		key := posting.Key(fmt.Sprintf("gh:corp%d:%03d", i%3, i))
		title := "Backend Go Kubernetes Engineer"
		desc := "Build distributed systems with Go and Kubernetes. Email jobs@secret.example or https://secret.example/apply"
		fit := "strong_fit"
		rank := "85"
		if !good {
			title = "Marketing Coordinator"
			desc = "Social media campaigns. No sponsorship."
			fit = "mismatch_domain"
			rank = "25"
		}
		p := posting.Posting{
			Key:         key,
			ATS:         "gh",
			Company:     fmt.Sprintf("SecretCorp%d", i%3),
			Title:       title,
			Description: desc,
			URL:         fmt.Sprintf("https://boards.greenhouse.io/secretcorp%d/jobs/%03d", i%3, i),
			PostedAt:    at.Add(-time.Duration(i+1) * 24 * time.Hour),
		}
		ann := map[string]string{
			ledger.AnnRank:                                 rank,
			ledger.AnnCoverage:                             rank,
			ledger.AnnTriagePrefix + "role_fit":            fit,
			ledger.AnnTriagePrefix + "role_fit.reading":    "answered",
			ledger.AnnTriagePrefix + "role_fit.p":          "0.90",
			ledger.AnnTriagePrefix + "sponsorship":         "no_sponsorship",
			ledger.AnnTriagePrefix + "sponsorship.reading": "answered",
			ledger.AnnTriagePrefix + "sponsorship.p":       "0.60",
		}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: at.Add(-time.Duration(i+1) * 24 * time.Hour),
			Key: key, Status: status, Posting: &p, Annotations: ann,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{
			Key:     key,
			Labels:  map[string]string{eval.WouldApply: verdict},
			Source:  fmt.Sprintf("decile:%d", 10-i),
			PSelect: 0.05,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEvalExportSnapshotCLI(t *testing.T) {
	x := newIsoEnv(t)
	seedDigestGateState(t, x, false)

	outPath := filepath.Join(t.TempDir(), "owner_features.jsonl")
	stdout, _ := x.mustCode(t, exitOK, "eval", "export-snapshot", "--out", outPath, "--json")

	var rep evalExportSnapshotReply
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("unmarshal reply: %v\n%s", err, stdout)
	}
	if rep.Rows != 8 || rep.Missing != 0 {
		t.Fatalf("unexpected reply: %+v", rep)
	}
	if rep.Redaction.KeysHashed != 8 || rep.Redaction.PenaltiesValuesStripped != 8 {
		t.Fatalf("unexpected redaction summary: %+v", rep.Redaction)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := eval.ParseFeatureSnapshot(raw)
	if err != nil {
		t.Fatalf("exported snapshot failed validation: %v", err)
	}
	if len(rows) != 8 {
		t.Fatalf("parsed rows = %d, want 8", len(rows))
	}
	for _, bad := range []string{"SecretCorp", "jobs@secret", "https://", "no_sponsorship", "Marketing Coordinator", "gh:corp"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("exported snapshot leaked %q", bad)
		}
	}
}

func TestEvalDigestGateCLI(t *testing.T) {
	t.Run("insufficient below floor fails closed", func(t *testing.T) {
		x := newIsoEnv(t)
		seedDigestGateState(t, x, false)

		// Default --min-judged is rankfit.MinJudged (150); 8 labels must fail closed as insufficient.
		stdout, _ := x.mustCode(t, exitRuntime, "eval", "digest-gate", "--json")
		var rep digestGateReply
		if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
			t.Fatalf("unmarshal reply: %v\n%s", err, stdout)
		}
		if rep.Status != digestGateInsufficient {
			t.Fatalf("status = %q, want %q", rep.Status, digestGateInsufficient)
		}
		if rep.Judged != 8 || rep.MinJudged != 150 {
			t.Fatalf("counts = %d/%d, want 8/150", rep.Judged, rep.MinJudged)
		}
		if rep.Parity.Mismatches != 0 {
			t.Fatalf("expected 0 parity mismatches, got %+v", rep.Parity)
		}
	})

	t.Run("passes when labels clear floor and parity holds", func(t *testing.T) {
		x := newIsoEnv(t)
		seedDigestGateState(t, x, false)

		stdout, _ := x.mustCode(t, exitOK, "eval", "digest-gate", "--min-judged", "8", "--json")
		var rep digestGateReply
		if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
			t.Fatalf("unmarshal reply: %v\n%s", err, stdout)
		}
		if rep.Status != digestGatePass {
			t.Fatalf("status = %q, want %q (reasons=%v)", rep.Status, digestGatePass, rep.Reasons)
		}
		if rep.Parity.Checked == 0 || rep.Parity.Mismatches != 0 {
			t.Fatalf("parity = %+v, want checked>0 and mismatches=0", rep.Parity)
		}
		if !rep.Invariants.BucketOrderOK || !rep.Invariants.TopOpenOrderOK || !rep.Invariants.CompanyCapOK {
			t.Fatalf("invariants failed: %+v", rep.Invariants)
		}
	})

	t.Run("fails on inverted ranking regression", func(t *testing.T) {
		x := newIsoEnv(t)
		seedDigestGateState(t, x, true)

		stdout, _ := x.mustCode(t, exitRuntime, "eval", "digest-gate", "--min-judged", "8", "--json")
		var rep digestGateReply
		if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
			t.Fatalf("unmarshal reply: %v\n%s", err, stdout)
		}
		if rep.Status != digestGateFail {
			t.Fatalf("status = %q, want %q", rep.Status, digestGateFail)
		}
	})
}
