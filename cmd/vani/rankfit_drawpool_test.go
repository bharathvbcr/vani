package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// Legacy audit labels (dropped:model:other) whose postings later closed (Dead,
// Duplicate), reopened (Explained), or left the ledger must resolve to
// canonical cells so ZeroPoolSkipped stays 0 when dropped:model:other has zero
// pool in the current ledger.
func TestRankfitLegacyCellsClosedReopenedEvictedZeroSkipped(t *testing.T) {
	cfgPath, stateDir := setup(t)
	fixedNow(t)
	if err := config.Save(cfgPath, config.Default()); err != nil {
		t.Fatal(err)
	}

	in := jobinsight.Inputs{
		RoleFit:     jobinsight.Slot{Value: "strong_fit", Answered: true, HasP: true, P: 0.7},
		Coverage:    60,
		HasCoverage: true,
		AgeKnown:    true,
		AgeDays:     2,
	}
	recScores := feedback.ScoresOf(jobinsight.Score(in))
	base := jobinsight.DefaultWeights()
	rules := []eval.DropRule{{Slot: "role_fit", Values: []string{"mismatch_domain"}}}

	// Current ledger has kept postings and canonical dropped:exclude:company
	// postings, and NO dropped:model:other postings.
	var recs []ledger.Record
	targets := map[posting.Key]rankfit.Target{}
	for i := range 150 {
		k := posting.Key(fmt.Sprintf("gh:leg:kept:%03d", i))
		recs = append(recs, ledger.Record{
			Key: k, Status: posting.Explained, FirstSeen: jobsT0.Add(-24 * time.Hour),
			Posting: posting.Posting{Key: k, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build."},
		})
		grade := rankfit.GradeNo
		if i%2 == 0 {
			grade = rankfit.GradeYes
		}
		targets[k] = rankfit.Target{
			Grade: grade, Judged: true, Signal: rankfit.SignalJudged,
			Source: "decile:5", PSelect: 0.1, Scores: &recScores,
		}
	}
	for i := range 20 {
		k := posting.Key(fmt.Sprintf("gh:leg:excl:%03d", i))
		recs = append(recs, ledger.Record{
			Key: k, Status: posting.Dropped, FirstSeen: jobsT0.Add(-24 * time.Hour),
			Posting:     posting.Posting{Key: k, ATS: "gh", Company: "Initech", Title: "Engineer", Description: "Build."},
			Annotations: map[string]string{"triage.backend": eval.ExcludeBackend, eval.AnnExcludeMatched: `company is "Initech"`},
		})
	}
	recs = append(recs,
		ledger.Record{
			Key: "gh:leg:dead", Status: posting.Dead, FirstSeen: jobsT0.Add(-48 * time.Hour),
			Posting:     posting.Posting{Key: "gh:leg:dead", ATS: "gh", Company: "Initech", Title: "Engineer", Description: "Build."},
			Annotations: map[string]string{"triage.backend": eval.ExcludeBackend, eval.AnnExcludeMatched: `company is "Initech"`},
		},
		ledger.Record{
			Key: "gh:leg:dup", Status: posting.Duplicate, FirstSeen: jobsT0.Add(-48 * time.Hour),
			Posting:     posting.Posting{Key: "gh:leg:dup", ATS: "gh", Company: "Initech", Title: "Engineer", Description: "Build."},
			Annotations: map[string]string{"triage.backend": eval.ExcludeBackend, eval.AnnExcludeMatched: `company is "Initech"`},
		},
		ledger.Record{
			Key: "gh:leg:reopened", Status: posting.Explained, FirstSeen: jobsT0.Add(-48 * time.Hour),
			Posting:     posting.Posting{Key: "gh:leg:reopened", ATS: "gh", Company: "Beta", Title: "Engineer", Description: "Build."},
			Annotations: map[string]string{"triage.backend": "d1-ultra"},
		},
	)
	for _, k := range []posting.Key{"gh:leg:dead", "gh:leg:dup", "gh:leg:reopened", "gh:leg:evicted"} {
		targets[k] = rankfit.Target{
			Grade: rankfit.GradeNo, Judged: true, Signal: rankfit.SignalJudged,
			Source: "dropped:model:other", PSelect: 0.5, Scores: &recScores,
		}
	}

	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: io.Discard, stderr: io.Discard}
	_, _, absent, renamed, err := e.rankfitItems(ledger.Snapshot{Records: recs}, nil, targets, base, rules)
	if err != nil {
		t.Fatal(err)
	}
	if absent != 0 {
		t.Fatalf("absent = %d, want 0 (all have recorded scores)", absent)
	}
	if renamed != 4 {
		t.Errorf("renamed = %d, want 4 (dead, dup, reopened, evicted)", renamed)
	}
	var out bytes.Buffer
	res, _, err := e.rankfitWeights(ledger.Snapshot{Records: recs}, nil, targets, base, rules, rankfit.Options{
		Seed:       1,
		PoolCounts: rankfitPoolCounts(recs, rules),
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if res.ZeroPoolSkipped != 0 {
		t.Fatalf("ZeroPoolSkipped = %d, want 0", res.ZeroPoolSkipped)
	}
	// Verify rankfitWeights prints 95% bootstrap CIs for non-empty strata.
	if !strings.Contains(out.String(), "gain 95% CI [") {
		t.Errorf("rankfitWeights output missing per-stratum bootstrap CI:\n%s", out.String())
	}
}

// Audit draw (--json) and audit answer (both draw-backed and explicit
// --draw-pool) must persist DrawPool into eval labels.jsonl with SchemaVersion 1.
func TestAuditDrawAndAnswerPersistDrawPool(t *testing.T) {
	_, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")

	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		k := posting.Key(fmt.Sprintf("gh:dp:%03d", i))
		p := posting.Posting{Key: k, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build distributed systems."}
		if err := l.Append(context.Background(), ledger.Event{
			V: 1, At: jobsT0, Key: k, Status: posting.Explained, Posting: &p,
			Annotations: map[string]string{ledger.AnnCoverage: "70", ledger.AnnRank: "70"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	out, _ := mustCode(t, 0, "audit", "--json", "--seed", "2026-W43", "--scored", "4", "--dropped", "0", "--closed", "0",
		"--disagree", "0", "--disagree-rejects", "0", "--yes-neighbours", "0", "--engineering", "0")
	var drawn auditJSON
	if err := json.Unmarshal([]byte(out), &drawn); err != nil {
		t.Fatalf("unmarshal audit --json: %v\n%s", err, out)
	}
	if len(drawn.Picks) < 2 {
		t.Fatalf("expected at least 2 picks, got %d", len(drawn.Picks))
	}
	poolByStratum := map[string]int{}
	for _, st := range drawn.Strata {
		poolByStratum[st.Stratum] = st.Pool
	}
	for _, pk := range drawn.Picks {
		if pk.DrawPool <= 0 || pk.DrawPool != poolByStratum[pk.Stratum] {
			t.Errorf("audit --json pick %s (%s): draw_pool=%d, want %d", pk.Key, pk.Stratum, pk.DrawPool, poolByStratum[pk.Stratum])
		}
	}

	// Answer first pick via draw lookup (no explicit --source/--p-select).
	p0 := drawn.Picks[0]
	ans0Out, _ := mustCode(t, 0, "audit", "answer", "--json", "--key", string(p0.Key), "--verdict", "yes",
		"--seed", "2026-W43", "--scored", "4", "--dropped", "0", "--closed", "0",
		"--disagree", "0", "--disagree-rejects", "0", "--yes-neighbours", "0", "--engineering", "0")
	var ans0 auditAnswerJSON
	if err := json.Unmarshal([]byte(ans0Out), &ans0); err != nil {
		t.Fatalf("unmarshal audit answer 0: %v\n%s", err, ans0Out)
	}
	if ans0.DrawPool != p0.DrawPool {
		t.Errorf("audit answer (draw) draw_pool=%d, want %d", ans0.DrawPool, p0.DrawPool)
	}

	// Answer second pick via explicit --source, --p-select, --draw-pool.
	p1 := drawn.Picks[1]
	ans1Out, _ := mustCode(t, 0, "audit", "answer", "--json", "--key", string(p1.Key), "--verdict", "no",
		"--source", p1.Stratum, "--p-select", fmt.Sprintf("%g", p1.PSelect), "--draw-pool", fmt.Sprintf("%d", p1.DrawPool))
	var ans1 auditAnswerJSON
	if err := json.Unmarshal([]byte(ans1Out), &ans1); err != nil {
		t.Fatalf("unmarshal audit answer 1: %v\n%s", err, ans1Out)
	}
	if ans1.DrawPool != p1.DrawPool {
		t.Errorf("audit answer (explicit) draw_pool=%d, want %d", ans1.DrawPool, p1.DrawPool)
	}

	// Verify both entries persisted in labels.jsonl with SchemaVersion 1.
	labels, bad, err := eval.LabelsAt(filepath.Join(stateDir, "eval", "labels"))
	if err != nil || bad != 0 {
		t.Fatalf("LabelsAt bad=%d err=%v", bad, err)
	}
	for _, pk := range []auditPickJSON{p0, p1} {
		e := labels[pk.Key]
		if e.V != 1 || e.DrawPool != pk.DrawPool {
			t.Errorf("persisted entry %s: V=%d DrawPool=%d, want V=1 DrawPool=%d", pk.Key, e.V, e.DrawPool, pk.DrawPool)
		}
	}
}
