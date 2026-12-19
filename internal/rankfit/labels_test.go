package rankfit

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func rec(key string, ann map[string]string) ledger.Record {
	return ledger.Record{Key: posting.Key(key), Annotations: ann}
}

func TestPlattSamples(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.8000",
			"triage.work_mode": "remote", "triage.work_mode.reading": "answered", "triage.work_mode.backend": "claude",
		}),
		rec("gh:a:2", map[string]string{
			"triage.role_fit": "adjacent", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "NaN",
			"triage.work_mode": "remote", "triage.work_mode.reading": "unsure", "triage.work_mode.backend": "claude",
		}),
		rec("gh:a:3", map[string]string{"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered"}), // no backend
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1":    {Labels: map[string]string{"role_fit": "strong_fit", "work_mode": "onsite"}},
		"gh:a:2":    {Labels: map[string]string{"role_fit": "partial_fit", "work_mode": "remote"}},
		"gh:a:3":    {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:gone": {Labels: map[string]string{"role_fit": "strong_fit"}},
		"gh:a:skip": {Labels: map[string]string{"role_fit": eval.Skip}},
	}
	got := PlattSamples(recs, labels, eval.Names{})
	if got.Missing != 2 {
		t.Errorf("missing %d, want 2 (gone, skip)", got.Missing)
	}
	if got.Inherited != 0 {
		t.Errorf("inherited %d, want 0", got.Inherited)
	}
	d1 := got.ByBackend["d1-ultra"]
	if len(d1) != 2 || !d1[0].Correct || !d1[0].HasP || d1[0].P != 0.8 || d1[0].Slot != "role_fit" || d1[1].Correct {
		t.Errorf("d1-ultra samples %+v", d1)
	}
	// "NaN" parses as a float; FitPlatt treats it as no valid p.
	if cl := got.ByBackend["claude"]; len(cl) != 1 || cl[0].Correct || cl[0].HasP || cl[0].Slot != "work_mode" {
		t.Errorf("claude samples %+v (the unsure reading is not one)", cl)
	}
	if len(got.ByBackend) != 2 {
		t.Errorf("backends %v", got.ByBackend)
	}
	if len(got.BySlot["d1-ultra"]["role_fit"]) != 2 || len(got.BySlot["claude"]["work_mode"]) != 1 {
		t.Errorf("bySlot %+v", got.BySlot)
	}
}

func TestPlattSamplesExcludesInheritedAndPartitionsSlots(t *testing.T) {
	t.Parallel()
	recs := []ledger.Record{
		rec("gh:a:1", map[string]string{
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.9",
			"triage.sponsorship": "ok", "triage.sponsorship.reading": "answered", "triage.sponsorship.backend": "d1-ultra", "triage.sponsorship.p": "0.8",
		}),
		rec("gh:a:2", map[string]string{
			ledger.AnnTriageInheritedFrom: "gh:a:1",
			"triage.role_fit":             "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.9",
			"triage.sponsorship": "ok", "triage.sponsorship.reading": "answered", "triage.sponsorship.backend": "d1-ultra", "triage.sponsorship.p": "0.8",
		}),
		rec("gh:a:3", map[string]string{
			ledger.AnnTriageInheritedFrom: "gh:a:1",
			"triage.work_mode":            "remote", "triage.work_mode.reading": "answered", "triage.work_mode.backend": "d1-ultra", "triage.work_mode.p": "0.7",
		}),
	}
	labels := map[posting.Key]eval.Entry{
		"gh:a:1": {Labels: map[string]string{"role_fit": "strong_fit", "sponsorship": "ok"}},
		"gh:a:2": {Labels: map[string]string{"role_fit": "strong_fit", "sponsorship": "ok"}},
		"gh:a:3": {Labels: map[string]string{"work_mode": "remote"}},
	}
	got := PlattSamples(recs, labels, eval.Names{})
	if got.Inherited != 2 {
		t.Fatalf("inherited %d, want 2", got.Inherited)
	}
	if got.Missing != 0 {
		t.Fatalf("missing %d, want 0", got.Missing)
	}
	if len(got.ByBackend["d1-ultra"]) != 2 {
		t.Fatalf("pooled samples %d, want 2 (inherited excluded)", len(got.ByBackend["d1-ultra"]))
	}
	if len(got.BySlot["d1-ultra"]["role_fit"]) != 1 || len(got.BySlot["d1-ultra"]["sponsorship"]) != 1 || len(got.BySlot["d1-ultra"]["work_mode"]) != 0 {
		t.Fatalf("slot partition %+v", got.BySlot["d1-ultra"])
	}
}

// Historical Mac audit impressions logged the stratum only in Section with an
// empty Source. Targets must fall back to Section on feedback.SurfaceAudit rows
// so unanswered closed and overlay cards still trigger exclusions.
func TestTargetsAuditSectionFallbackExcludesHistoricalMacImpressions(t *testing.T) {
	t.Parallel()
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

	shown := []feedback.Impression{
		// Historical Mac audit cards (empty Source, stratum in Section).
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.ClosedPrefix + "dead", Key: "gh:a:closed_dead", Position: 1},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.ClosedPrefix + "duplicate", Key: "gh:a:closed_dup", Position: 2},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.CellTeacherWants, Key: "gh:a:disagree_post", Position: 3},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.CellYesNeighbour, Key: "gh:a:neighbour_pre", Position: 4},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.EngineeringKept, Key: "gh:a:eng_post", Position: 5},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: "decile:2", Key: "gh:a:rand_passed", Position: 6},
		// Explicit Source takes precedence over Section when populated.
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Section: eval.ClosedPrefix + "dead", Source: "decile:1", PSelect: 0.5, Key: "gh:a:src_wins", Position: 7},
		// Digest impressions so any unexcluded key would become a passed negative.
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:closed_dead", Position: 1},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:closed_dup", Position: 2},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:disagree_post", Position: 3},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:eng_post", Position: 4},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:rand_passed", Position: 5},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:src_wins", Position: 6},
	}

	m := map[posting.Key]marks.Entry{
		// Pre-audit mark on closed stratum: still unconditionally excluded.
		"gh:a:closed_dead": {Mark: marks.Saved, MarkedAt: day(1, 9)},
		// Post-audit marks on overlay strata: excluded.
		"gh:a:disagree_post": {Mark: marks.Saved, MarkedAt: day(5, 11)},
		"gh:a:eng_post":      {Mark: marks.Hidden, MarkedAt: day(5, 11)},
		// Pre-audit mark on overlay stratum: retained.
		"gh:a:neighbour_pre": {Mark: marks.Saved, MarkedAt: day(2, 9)},
	}

	got, c, err := Targets(nil, shown, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []posting.Key{"gh:a:closed_dead", "gh:a:closed_dup", "gh:a:disagree_post", "gh:a:eng_post"} {
		if tg, ok := got[k]; ok {
			t.Errorf("%s should be excluded via Section fallback, got %+v", k, tg)
		}
	}
	if tg, ok := got["gh:a:neighbour_pre"]; !ok || tg.Grade != GradeYes || tg.Signal != SignalMark {
		t.Errorf("pre-audit mark on overlay: got %+v, %v; want GradeYes mark", tg, ok)
	}
	if tg, ok := got["gh:a:rand_passed"]; !ok || tg.Grade != GradeNo || tg.Signal != SignalPassed {
		t.Errorf("unexcluded random audit card with digest impression: got %+v, %v; want passed GradeNo", tg, ok)
	}
	if tg, ok := got["gh:a:src_wins"]; !ok || tg.Grade != GradeNo || tg.Signal != SignalPassed {
		t.Errorf("explicit Source must take precedence over Section: got %+v, %v; want passed GradeNo", tg, ok)
	}
	if c.Saved != 1 || c.Passed != 2 || c.Hidden != 0 {
		t.Errorf("counts %+v; want 1 saved, 2 passed, 0 hidden", c)
	}
}
