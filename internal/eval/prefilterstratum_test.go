package eval

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A row dropped at listing time is a dropped candidate of the class
// "prefilter:<rule>", drawn as the stratum "dropped:prefilter:<rule>" with its
// own inclusion probability.
func TestAuditDrawsAPrefilterClassAsItsOwnStratum(t *testing.T) {
	var cands []AuditCandidate
	for i, k := range []posting.Key{"x:aa01", "x:aa02", "x:aa03", "x:aa04"} {
		class := "prefilter:exclude_title"
		if i == 3 {
			class = "prefilter:exclude_location_unrecognised"
		}
		cands = append(cands, AuditCandidate{Key: k, Dropped: true, Class: class})
	}
	plan := AuditDraw(cands, nil, "2026-W46", AuditQuotas{Dropped: 2})
	got := map[string]int{}
	for _, p := range plan.Picks {
		if !strings.HasPrefix(p.Source, PrefilterStratumPrefix) {
			t.Errorf("stratum %q", p.Source)
		}
		got[p.Source]++
	}
	if len(plan.Picks) != 2 || got["dropped:prefilter:exclude_title"] != 1 || got["dropped:prefilter:exclude_location_unrecognised"] != 1 {
		t.Errorf("picks %+v", plan.Picks)
	}
	if AuditCell(cands[3]) != "dropped:prefilter:exclude_location_unrecognised" {
		t.Errorf("cell %q", AuditCell(cands[3]))
	}
}

// Labels on pre-ledger rows are counted apart: their pool is a capped sample
// of an uncounted population, so they must not move any cell or be called
// "no longer in the pool".
func TestDropRecallCountsPrefilterLabelsApart(t *testing.T) {
	labels := map[posting.Key]Entry{
		"x:aa01": {Key: "x:aa01", Labels: map[string]string{WouldApply: "yes"}, Source: "dropped:prefilter:exclude_title", PSelect: 0.5},
		"x:aa02": {Key: "x:aa02", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:prefilter:exclude_title", PSelect: 0.5},
	}
	members := []RecallMember{{Key: "gh:k:1", Cell: CellKept}, {Key: "gh:d:1", Cell: "dropped:title:other"}}
	out := BuildDropRecall(labels, members)
	if out.Prefilter != 2 || out.OutOfPool != 0 {
		t.Errorf("prefilter %d out of pool %d", out.Prefilter, out.OutOfPool)
	}
	for _, c := range out.Cells {
		if c.Judged != 0 {
			t.Errorf("cell %s judged %d from pre-ledger labels", c.Cell, c.Judged)
		}
	}
	if !strings.Contains(out.Markdown(), "dropped at listing time") {
		t.Errorf("the report does not say they are left out:\n%s", out.Markdown())
	}
}

// When known prefilter stratum populations are supplied via
// BuildDropRecallWithPrefilter, pre-ledger drop strata enter the unified
// post-stratified recall cells and posterior intervals.
func TestBuildDropRecallWithPrefilterIncludesKnownStrata(t *testing.T) {
	labels := map[posting.Key]Entry{
		"gh:k:1": {Key: "gh:k:1", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:10", PSelect: 0.5},
		"gh:k:2": {Key: "gh:k:2", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:10", PSelect: 0.5},
		"gh:k:3": {Key: "gh:k:3", Labels: map[string]string{WouldApply: "yes"}, Source: "decile:10", PSelect: 0.5},
		"gh:d:1": {Key: "gh:d:1", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:title:other", PSelect: 0.5},
		"gh:d:2": {Key: "gh:d:2", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:title:other", PSelect: 0.5},
		"gh:d:3": {Key: "gh:d:3", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:title:other", PSelect: 0.5},
		"x:pf01": {Key: "x:pf01", Labels: map[string]string{WouldApply: "yes"}, Source: "dropped:prefilter:exclude_title", PSelect: 0.5},
		"x:pf02": {Key: "x:pf02", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:prefilter:exclude_title", PSelect: 0.5},
		"x:pf03": {Key: "x:pf03", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:prefilter:exclude_title", PSelect: 0.5},
		"x:pf04": {Key: "x:pf04", Labels: map[string]string{WouldApply: "no"}, Source: "dropped:prefilter:exclude_location", PSelect: 0.5},
	}
	members := []RecallMember{
		{Key: "gh:k:1", Cell: CellKept},
		{Key: "gh:k:2", Cell: CellKept},
		{Key: "gh:k:3", Cell: CellKept},
		{Key: "gh:d:1", Cell: "dropped:title:other"},
		{Key: "gh:d:2", Cell: "dropped:title:other"},
		{Key: "gh:d:3", Cell: "dropped:title:other"},
	}
	prefilterPop := map[string]int{
		"dropped:prefilter:exclude_title": 3,
		"not_a_prefilter_stratum":         5, // must be ignored
		"dropped:prefilter:zero_pop":      0, // must be ignored
	}
	out := BuildDropRecallWithPrefilter(labels, members, prefilterPop)
	if out.Status != RecallEstimated {
		t.Fatalf("status = %q (%s), want %q", out.Status, out.Reason, RecallEstimated)
	}
	// exclude_location had no population entry, so its 1 label stays excluded in out.Prefilter.
	if out.Prefilter != 1 {
		t.Errorf("out.Prefilter = %d, want 1 (uncounted prefilter stratum)", out.Prefilter)
	}
	if out.Missed == nil {
		t.Fatal("out.Missed = nil")
	}
	// 1 false drop in exclude_title out of (3 kept wanted + 1 dropped wanted = 4) => observed missed = 0.25.
	if diff := out.Missed.Observed - 0.25; diff < -1e-9 || diff > 1e-9 {
		t.Errorf("out.Missed.Observed = %.4f, want 0.2500", out.Missed.Observed)
	}
	foundPF := false
	for _, c := range out.ByClass {
		if c.Cell == "dropped:prefilter:exclude_title" {
			foundPF = true
			if diff := c.Observed - 0.25; diff < -1e-9 || diff > 1e-9 {
				t.Errorf("ByClass[exclude_title].Observed = %.4f, want 0.2500", c.Observed)
			}
		}
	}
	if !foundPF {
		t.Errorf("ByClass %+v missing dropped:prefilter:exclude_title", out.ByClass)
	}
}
