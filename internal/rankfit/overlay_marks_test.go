package rankfit

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestTargetsOverlayPreAuditMarks(t *testing.T) {
	t.Parallel()
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }
	sc := func(p float64) feedback.Scores {
		return feedback.Scores{Priority: p, Factors: map[string]float64{"gate": 1, "fresh": 1}}
	}
	wa := func(v, src string, p float64, labeledAt time.Time) eval.Entry {
		return eval.Entry{
			Labels:    map[string]string{eval.WouldApply: v},
			Source:    src,
			PSelect:   p,
			LabeledAt: labeledAt,
		}
	}

	labels := map[posting.Key]eval.Entry{
		// Pre-audit marks strictly before both LabeledAt and earliest SurfaceAudit: retained.
		"gh:a:eng_saved":   wa("no", eval.EngineeringKept, 0.1, day(5, 12)),
		"gh:a:rej_hidden":  wa("yes", eval.CellTeacherRejects, 0.4, day(5, 12)),
		"gh:a:want_staged": wa("no", eval.CellTeacherWants, 0.4, day(5, 12)),
		"gh:a:near_skip":   wa(eval.Skip, eval.CellYesNeighbour, 0.3, day(5, 12)),
		// Post-audit marks: excluded.
		"gh:a:after_label": wa("no", eval.CellTeacherWants, 0.4, day(5, 12)),
		"gh:a:after_card":  wa("no", eval.EngineeringDropped, 0.1, day(5, 12)),
		// Equal timestamps: excluded (strictly precedes required).
		"gh:a:eq_label": wa("no", eval.CellTeacherWants, 0.4, day(5, 12)),
		"gh:a:eq_card":  wa("no", eval.EngineeringKept, 0.1, day(5, 12)),
		// Missing timestamps: fail closed (excluded).
		"gh:a:zero_mark_at":  wa("no", eval.EngineeringKept, 0.1, day(5, 12)),
		"gh:a:no_audit_time": wa("no", eval.CellTeacherWants, 0.4, time.Time{}),
		// Closed strata: unconditionally excluded regardless of mark timing.
		"gh:a:closed_dead": wa("yes", eval.ClosedPrefix+"dead", 0.001, day(5, 12)),
		"gh:a:closed_dup":  wa("no", eval.ClosedPrefix+"duplicate", 0.05, day(5, 12)),
		// Random stratum skip with digest impression: never becomes a GradeNo passed negative.
		"gh:a:rand_skip": wa(eval.Skip, "decile:3", 0.05, day(5, 12)),
	}

	shown := []feedback.Impression{
		// Digest impression with scores for a pre-audit saved overlay posting.
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:eng_saved", Scores: sc(82)},
		// Audit cards logged before LabeledAt (including out-of-order cards to test min).
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:eng_saved"},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:rej_hidden"},
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:want_staged"},
		{At: day(4, 9), Surface: feedback.SurfaceAudit, Key: "gh:a:after_card"},
		{At: day(3, 9), Surface: feedback.SurfaceAudit, Key: "gh:a:after_card"}, // earlier than day(4,9)
		{At: day(4, 9), Surface: feedback.SurfaceAudit, Key: "gh:a:eq_card"},
		// Digest impressions on excluded / skipped postings must never turn into GradeNo passed.
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:after_label", Scores: sc(40)},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:after_card", Scores: sc(41)},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:closed_dead", Scores: sc(42)},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:rand_skip", Scores: sc(43)},
		{At: day(1, 8), Surface: feedback.SurfaceJobs, Key: "gh:a:rand_skip", Scores: sc(44)},
		// Zero-timestamp audit impression should not supply an audit exposure time.
		{At: time.Time{}, Surface: feedback.SurfaceAudit, Key: "gh:a:no_audit_time"},
	}

	m := map[posting.Key]marks.Entry{
		// Pre-audit marks: strictly before earliest audit exposure.
		"gh:a:eng_saved":  {Mark: marks.Saved, MarkedAt: day(1, 9)},
		"gh:a:rej_hidden": {Mark: marks.Hidden, MarkedAt: day(2, 9)},
		// MarkedAt is before audit exposure, StageAt is after: must still be retained.
		"gh:a:want_staged": {Mark: marks.Applied, MarkedAt: day(2, 9), Stage: marks.StageInterview, StageAt: day(6, 9)},
		"gh:a:near_skip":   {Mark: marks.Saved, MarkedAt: day(2, 9)},
		// Post-audit marks: excluded.
		"gh:a:after_label": {Mark: marks.Hidden, MarkedAt: day(5, 13)},
		"gh:a:after_card":  {Mark: marks.Saved, MarkedAt: day(3, 10)}, // before LabeledAt (day 5), after earliest card (day 3 09:00)
		// Equal to audit exposure: excluded.
		"gh:a:eq_label": {Mark: marks.Saved, MarkedAt: day(5, 12)},
		"gh:a:eq_card":  {Mark: marks.Hidden, MarkedAt: day(4, 9)},
		// Fail closed on missing timestamps.
		"gh:a:zero_mark_at":  {Mark: marks.Saved},
		"gh:a:no_audit_time": {Mark: marks.Saved, MarkedAt: day(1, 9)},
		// Closed strata with pre-audit marks: still unconditionally excluded.
		"gh:a:closed_dead": {Mark: marks.Saved, MarkedAt: day(1, 9)},
		"gh:a:closed_dup":  {Mark: marks.Hidden, MarkedAt: day(1, 9)},
	}

	got, c, err := Targets(labels, shown, m)
	if err != nil {
		t.Fatal(err)
	}

	type want struct {
		grade    int
		priority float64 // -1 means no scores
	}
	wants := map[posting.Key]want{
		"gh:a:eng_saved":   {GradeYes, 82},
		"gh:a:rej_hidden":  {GradeNo, -1},
		"gh:a:want_staged": {GradeYes, -1},
		"gh:a:near_skip":   {GradeYes, -1},
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d targets, want %d: %+v", len(got), len(wants), got)
	}
	for k, w := range wants {
		tg, ok := got[k]
		if !ok {
			t.Errorf("%s: missing from targets", k)
			continue
		}
		if tg.Judged {
			t.Errorf("%s: pre-audit mark became Judged=true", k)
		}
		if tg.Grade != w.grade {
			t.Errorf("%s: grade %d, want %d", k, tg.Grade, w.grade)
		}
		if tg.Source != "" || tg.PSelect != 0 {
			t.Errorf("%s: carried audit sampling (%q, %v)", k, tg.Source, tg.PSelect)
		}
		p := -1.0
		if tg.Scores != nil {
			p = tg.Scores.Priority
		}
		if p != w.priority {
			t.Errorf("%s: priority %v, want %v", k, p, w.priority)
		}
	}

	for _, excludedKey := range []posting.Key{
		"gh:a:after_label", "gh:a:after_card", "gh:a:eq_label", "gh:a:eq_card",
		"gh:a:zero_mark_at", "gh:a:no_audit_time",
		"gh:a:closed_dead", "gh:a:closed_dup", "gh:a:rand_skip",
	} {
		if tg, ok := got[excludedKey]; ok {
			t.Errorf("%s leaked into targets as %+v", excludedKey, tg)
		}
	}

	wantCounts := TargetCounts{
		Saved:       3,
		Hidden:      1,
		Passed:      0,
		Skipped:     2, // near_skip + rand_skip
		Closed:      2, // closed_dead + closed_dup
		Selected:    5, // rej_hidden, want_staged, after_label, eq_label, no_audit_time
		Engineering: 4, // eng_saved, after_card, eq_card, zero_mark_at
	}
	if c != wantCounts {
		t.Errorf("counts %+v, want %+v", c, wantCounts)
	}
}

func TestTargetsUnansweredOverlayAndClosedAuditCards(t *testing.T) {
	t.Parallel()
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }
	shown := []feedback.Impression{
		// Unanswered overlay card with a post-exposure mark and a digest impression: excluded.
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:unans_ov_post", Source: eval.CellTeacherWants},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:unans_ov_post"},
		// Unanswered overlay card with a pre-exposure mark: retained as non-judged.
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:unans_ov_pre", Source: eval.EngineeringKept},
		// Unanswered overlay card with only a digest impression (no mark): blocked from becoming Passed.
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:unans_ov_pass", Source: eval.CellTeacherRejects},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:unans_ov_pass"},
		// Unanswered closed card with a pre-exposure mark and digest impression: unconditionally excluded.
		{At: day(5, 10), Surface: feedback.SurfaceAudit, Key: "gh:a:unans_closed", Source: eval.ClosedPrefix + "dead"},
		{At: day(1, 8), Surface: feedback.SurfaceDigest, Key: "gh:a:unans_closed"},
	}
	m := map[posting.Key]marks.Entry{
		"gh:a:unans_ov_post": {Mark: marks.Hidden, MarkedAt: day(5, 11)},
		"gh:a:unans_ov_pre":  {Mark: marks.Saved, MarkedAt: day(2, 9)},
		"gh:a:unans_closed":  {Mark: marks.Saved, MarkedAt: day(1, 9)},
	}
	got, c, err := Targets(nil, shown, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d targets, want 1: %+v", len(got), got)
	}
	if tg, ok := got["gh:a:unans_ov_pre"]; !ok || tg.Grade != GradeYes || tg.Judged {
		t.Errorf("unans_ov_pre: %+v (ok %v), want non-judged GradeYes", tg, ok)
	}
	if c != (TargetCounts{Saved: 1}) {
		t.Errorf("counts %+v, want Saved=1 only", c)
	}
}
