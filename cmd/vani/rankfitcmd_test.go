package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

func weightsPath(stateDir string) string { return filepath.Join(stateDir, "rank", "weights.json") }

// Below every threshold rankfit exits 1, says "could not run" for each part,
// prints the counts and writes nothing: a refusal never reads as a result.
func TestRankfitRefusesBelowThresholds(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedEval(t, stateDir, 45)

	o, e := mustCode(t, 1, "rankfit")
	for _, want := range []string{
		"could not run: platt needs 100 judged postings for at least one backend, has 23",
		"could not run: weight fit needs 150 usable audit judgments, has 0",
		"nothing written",
	} {
		if !strings.Contains(e, want) {
			t.Errorf("stderr lacks %q:\n%s", want, e)
		}
	}
	if !strings.Contains(o, "slot labels: 45 eval entries") || strings.Contains(o, "accuracy") {
		t.Errorf("stdout should carry counts and no figures:\n%s", o)
	}
	if _, err := os.Stat(weightsPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("a refused run left a weights file: %v", err)
	}
	// Each part alone refuses alone.
	if _, e := mustCode(t, 1, "rankfit", "--part", "weights"); !strings.Contains(e, "weight fit needs 150 usable audit judgments") || strings.Contains(e, "platt") {
		t.Errorf("--part weights: %s", e)
	}
	if _, e := mustCode(t, 1, "rankfit", "--part", "platt"); !strings.Contains(e, "platt needs 100") || strings.Contains(e, "weight fit") {
		t.Errorf("--part platt: %s", e)
	}
}

func TestRankfitDryRunPrintsCounts(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedEval(t, stateDir, 45)
	o, _ := mustCode(t, 0, "rankfit", "--dry-run")
	for _, want := range []string{
		"platt d1-ultra: 22 judged postings (would refuse: 22 of 100)",
		"platt jev: 23 judged postings (would refuse: 23 of 100)",
		"weight fit: 0 usable audit judgments (would refuse: 0 of 150)",
		"dry run: nothing fitted or written",
	} {
		if !strings.Contains(o, want) {
			t.Errorf("dry run lacks %q:\n%s", want, o)
		}
	}
	if _, err := os.Stat(weightsPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote a file: %v", err)
	}
}

func TestRankfitFlagsAreChecked(t *testing.T) {
	setup(t)
	for _, args := range [][]string{
		{"--part", "everything"}, {"--holdout", "0"}, {"--holdout", "95"}, {"--lambda", "0"},
		{"--lambda", "NaN"}, {"--max-pairs", "0"}, {"--mark-weight", "0"}, {"--mark-weight", "-1"},
		{"--mark-weight", "NaN"}, {"--passed-weight", "0"}, {"--passed-weight", "-0.5"},
		{"--passed-weight", "NaN"}, {"stray"},
	} {
		mustCode(t, 2, append([]string{"rankfit"}, args...)...)
	}
}

// Above the per-backend threshold the calibration is fitted and written, and
// `vani jobs` then says it ranks by the fitted file.
func TestRankfitPlattWritesACalibrationAndJobsUsesIt(t *testing.T) {
	cfgPath, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")
	seedEval(t, stateDir, 220) // 110 readings per backend, p .9, 4 in 5 right

	o, _ := mustCode(t, 0, "rankfit", "--part", "platt")
	if !strings.Contains(o, "wrote "+weightsPath(stateDir)) {
		t.Fatalf("no file reported:\n%s", o)
	}
	f, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if f.Shares != nil || len(f.Calibration) != 2 {
		t.Fatalf("file %+v, want two calibrations and no shares", f)
	}
	for _, b := range []string{"d1-ultra", "jev"} {
		if f.Calibration[b].UsesP {
			t.Errorf("%s: every p is .9, yet the fit claims a slope on p", b)
		}
		c, ok := f.Calibration[b].Conf(0.9, true)
		if !ok || math.Abs(c-0.8) > 0.02 {
			t.Errorf("%s: a p of .9 that is right 4 times in 5 calibrates to %v (ok %v)", b, c, ok)
		}
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RankWeightsFile = weightsPath(stateDir)
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if l := listJSON(t, "--view", "all"); l.Insight.Weights != "fitted 2026-10-18" || strings.Contains(l.Insight.Warning, "rank_weights_file") {
		t.Errorf("insight %+v", l.Insight)
	}
}

// A configured file that is missing or broken means the hand weights, and
// the listing says so: never silently.
func TestJobsWarnWhenTheRankWeightsFileCannotBeUsed(t *testing.T) {
	cfgPath, stateDir := setup(t)
	fixedNow(t)
	cfg := config.Default()
	cfg.TargetSummary = "Go"
	broken := filepath.Join(filepath.Dir(cfgPath), "broken.json")
	if err := os.WriteFile(broken, []byte(`{"v":1,"fitted_at":"2026-10-20T00:00:00Z","shares":{"fit":-1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	seedScores(t, stateDir, scoreSeed{key: "gh:a:one", company: "Acme", title: "Engineer", fit: "adjacent", cov: "60", posted: day, seenAgo: day})
	for name, path := range map[string]string{"missing": filepath.Join(stateDir, "nope.json"), "broken": broken} {
		cfg.RankWeightsFile = path
		if err := config.Save(cfgPath, cfg); err != nil {
			t.Fatal(err)
		}
		l := listJSON(t)
		if l.Insight.Weights != "hand" || !strings.Contains(l.Insight.Warning, "rank_weights_file could not be used, so the hand weights rank") {
			t.Errorf("%s: insight %+v", name, l.Insight)
		}
		if o, _ := mustCode(t, 0, "jobs", "list"); !strings.Contains(o, "rank_weights_file could not be used") {
			t.Errorf("%s: the text listing does not show the warning:\n%s", name, o)
		}
		_, warn := digestOptions(cfg, stateDir)
		if !strings.Contains(warn, "rank_weights_file could not be used") {
			t.Errorf("%s: digest warning %q", name, warn)
		}
	}
	cfg.RankWeightsFile = ""
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if l := listJSON(t); l.Insight.Weights != "hand" || strings.Contains(l.Insight.Warning, "rank_weights_file") {
		t.Errorf("unset: insight %+v", l.Insight)
	}
}

// A relative rank_weights_file is refused by the config check, like every
// other path in the config.
func TestConfigRefusesARelativeRankWeightsFile(t *testing.T) {
	cfg := config.Default()
	cfg.RankWeightsFile = "rank/weights.json"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "rank_weights_file") {
		t.Fatalf("relative path: %v", err)
	}
}

// Labels with no recorded scores (a mark nothing showed) are scored now, by
// `vani jobs`'s own insight: labels that favour coverage over fit.
func TestRankfitWeightsScoresUnrecordedLabelsNow(t *testing.T) {
	cfgPath, stateDir := setup(t)
	fixedNow(t)
	if err := config.Save(cfgPath, config.Default()); err != nil {
		t.Fatal(err)
	}
	fits := []string{"strong_fit", "partial_fit", "adjacent"}
	var recs []ledger.Record
	targets := map[posting.Key]rankfit.Target{}
	for i := range 400 {
		k := posting.Key(fmt.Sprintf("gh:w:%04d", i))
		cov := (i * 37) % 101
		fit := fits[(i*7)%3]
		recs = append(recs, ledger.Record{Key: k, Status: posting.Explained, FirstSeen: jobsT0.Add(-48 * time.Hour),
			Posting: posting.Posting{Key: k, ATS: "gh", Company: fmt.Sprintf("Co%d", i%40), Title: "Engineer", Description: "Build things.", PostedAt: jobsT0.Add(-time.Duration(i%20) * 24 * time.Hour)},
			Annotations: map[string]string{ledger.AnnCoverage: fmt.Sprint(cov), ledger.AnnRank: fmt.Sprint(cov),
				"triage.role_fit": fit, "triage.role_fit.reading": "answered", "triage.role_fit.backend": "d1-ultra", "triage.role_fit.p": "0.7"}})
		// Judged on coverage, against what the hand weights' fit share says.
		g := rankfit.GradeNo
		if cov >= 50 {
			g = rankfit.GradeYes
		}
		targets[k] = rankfit.Target{Grade: g, Judged: i < 300}
	}
	var out bytes.Buffer
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &out, stderr: &out}
	res, err := e.rankfitWeights(ledger.Snapshot{Records: recs}, nil, targets, jobinsight.DefaultWeights(), rankfit.Options{Seed: 1}, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.Judged != 300 || !res.Beats() || !(res.Shares.Coverage/res.Shares.Fit > res.Hand.Coverage/res.Hand.Fit) {
		t.Errorf("fit %+v\n%s", res, out.String())
	}
	for _, want := range []string{"held-out pairwise accuracy: fitted", "coverage  hand 0.2000"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// seedJudgments writes n would_apply answers (as `vani audit answer` writes
// them) and the audit card's impression with the scores it showed, which
// favour coverage over fit: a yes has high coverage, a no low. Each carries a
// drop class naming a rule value, which must never be printed.
func seedJudgments(t *testing.T, stateDir string, n int) {
	t.Helper()
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	fits := []string{"strong_fit", "partial_fit", "adjacent"}
	rows := make([]feedback.Impression, 0, n)
	for i := range n {
		cov := float64((i * 37) % 101)
		in := jobinsight.Inputs{RoleFit: jobinsight.Slot{Value: fits[(i*7)%3], Answered: true, HasP: true, P: 0.7}, Coverage: cov, HasCoverage: true,
			AgeKnown: true, AgeDays: i % 20}
		v := "no"
		switch {
		case cov >= 66:
			v = "yes"
		case cov >= 33:
			v = "maybe"
		}
		k := posting.Key(fmt.Sprintf("gh:j:%04d", i))
		// Half from the dropped stratum (oversampled), half from a scored
		// decile: the held-out gain needs scored-stratum pairs.
		src, p := "dropped:d1-ultra:sponsorship", 0.5
		if i%2 == 1 {
			src, p = "decile:5", 0.25
		}
		if err := s.Put(eval.Entry{Key: k, Labels: map[string]string{eval.WouldApply: v}, Source: src, PSelect: p}); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, feedback.Impression{At: jobsT0, SlateID: "audit-seed", Surface: feedback.SurfaceAudit, Key: k, Position: i + 1,
			DropReason: "sponsorship=no_sponsorship", Source: src, PSelect: p,
			Scores: feedback.ScoresOf(jobinsight.Score(in))})
	}
	for len(rows) > 0 {
		m := min(len(rows), feedback.MaxAppend)
		if _, err := feedback.AppendImpressions(context.Background(), stateDir, rows[:m]); err != nil {
			t.Fatal(err)
		}
		rows = rows[m:]
	}
}

// The weight fit end to end: audit judgments in the feedback log, their
// recorded scores, a file written only above the threshold. Nothing about a
// drop class reaches the output or the file.
func TestRankfitWeightsFromAuditJudgments(t *testing.T) {
	_, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")
	seedJudgments(t, stateDir, rankfit.MinJudged-1)
	if _, e := mustCode(t, 1, "rankfit", "--part", "weights"); !strings.Contains(e, "weight fit needs 150 usable audit judgments, has 149") {
		t.Fatalf("149 judgments: %s", e)
	}
	if _, err := os.Stat(weightsPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("a refused run left a file: %v", err)
	}

	_, stateDir = setup(t)
	mustCode(t, 0, "init")
	seedJudgments(t, stateDir, 400)
	o, e := mustCode(t, 0, "rankfit", "--part", "weights")
	for _, want := range []string{"audit judgments: ", "400 labelled postings with the scores recorded when judged or shown, 0 scored now", "n_eff ", "held-out pairwise accuracy: fitted", "post-stratified stratum weights", "held-out pairs", "gain interval (95%, 1000 item resamples): [+", "stratum scored", "stratum dropped", "wrote "} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q:\n%s", want, o)
		}
	}
	b, err := os.ReadFile(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"sponsorship", "no_sponsorship", "dropped:"} {
		if strings.Contains(o+e+string(b), leak) {
			t.Errorf("%q reached the output or the file", leak)
		}
	}
	f, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if f.Shares == nil || f.Calibration != nil || f.Report.Weights == nil || !f.Report.Weights.Beats() || f.Report.Targets.Judged() != 400 {
		t.Fatalf("file %+v", f)
	}
	if s := f.Shares; !(s.Coverage/s.Fit > 0.2/0.3) {
		t.Errorf("coverage did not gain on fit: %+v", s)
	}
}

// rankfit passes full marks.Entry records (with MarkedAt) from marks.Read into
// rankfit.Targets: a pre-audit mark on an overlay posting is retained, a
// post-audit mark on an overlay posting and any mark on a closed posting are
// excluded, and a skipped posting with a digest impression is not counted as
// passed.
func TestRankfitPreservesPreAuditOverlayMarks(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return day(5, 12) }

	entries := []eval.Entry{
		{Key: "gh:a:eng_pre", Labels: map[string]string{eval.WouldApply: "no"}, Source: eval.EngineeringKept, PSelect: 0.1},
		{Key: "gh:a:cell_post", Labels: map[string]string{eval.WouldApply: "no"}, Source: eval.CellTeacherWants, PSelect: 0.4},
		{Key: "gh:a:closed_pre", Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.ClosedPrefix + "dead", PSelect: 0.01},
		{Key: "gh:a:rand_skip", Labels: map[string]string{eval.WouldApply: eval.Skip}, Source: "decile:3", PSelect: 0.05},
	}
	for _, en := range entries {
		if err := s.Put(en); err != nil {
			t.Fatal(err)
		}
	}

	mdir := marks.Dir(stateDir)
	if _, err := marks.SetMark(mdir, "gh:a:eng_pre", marks.Saved, day(1, 9)); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetMark(mdir, "gh:a:cell_post", marks.Hidden, day(6, 9)); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetMark(mdir, "gh:a:closed_pre", marks.Saved, day(1, 9)); err != nil {
		t.Fatal(err)
	}

	impressions := []feedback.Impression{
		{At: day(5, 10), SlateID: "audit-seed", Surface: feedback.SurfaceAudit, Key: "gh:a:eng_pre", Position: 1},
		{At: day(5, 10), SlateID: "audit-seed", Surface: feedback.SurfaceAudit, Key: "gh:a:cell_post", Position: 2},
		{At: day(1, 8), SlateID: "2026-11-01", Surface: feedback.SurfaceDigest, Key: "gh:a:rand_skip", Position: 1},
	}
	if _, err := feedback.AppendImpressions(context.Background(), stateDir, impressions); err != nil {
		t.Fatal(err)
	}

	o, _ := mustCode(t, 0, "rankfit", "--dry-run")
	want := "audit judgments: 0 yes, 0 maybe, 0 no (1 skipped); marks: 1 saved, 0 hidden; shown and left unmarked: 0"
	if !strings.Contains(o, want) {
		t.Errorf("dry-run output lacks %q:\n%s", want, o)
	}
}

func TestRankfitPoolCountsMatchesAuditCellModel(t *testing.T) {
	if got := rankfitPoolCounts(nil, nil); got != nil {
		t.Fatalf("empty ledger gave %v, want nil", got)
	}
	recs := []ledger.Record{
		{Key: "gh:a:1", Status: posting.Explained},
		{Key: "gh:a:2", Status: posting.Scored},
		{Key: "gh:a:1", Status: posting.Explained}, // duplicate key counted once
		{Key: "gh:a:3", Status: posting.Dropped, Annotations: map[string]string{"drop.reason": "title:exclude_title=intern"}},
		{Key: "gh:a:4", Status: posting.Dropped, Annotations: map[string]string{"drop.reason": "title:exclude_title=intern"}},
		{Key: "gh:a:5", Status: posting.Dead},
		{Key: "gh:a:6", Status: posting.Duplicate},
		{Key: "gh:a:7", Status: posting.Status("untriaged")},
	}
	got := rankfitPoolCounts(recs, nil)
	if got[eval.CellKept] != 2 {
		t.Errorf("kept count = %d, want 2 (got %v)", got[eval.CellKept], got)
	}
	droppedTotal := 0
	for k, v := range got {
		if strings.HasPrefix(k, eval.DroppedPrefix) {
			droppedTotal += v
		} else if k != eval.CellKept {
			t.Errorf("unexpected cell %q: %d", k, v)
		}
	}
	if droppedTotal != 2 {
		t.Errorf("dropped total = %d, want 2 (got %v)", droppedTotal, got)
	}
}

func TestRankfitHierarchicalSlotCalibrationFallbackPromotionAndFailClosed(t *testing.T) {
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

	// 120 non-inherited postings with role_fit (50% right at p=0.95),
	// 60 of which also have sponsorship (50% right at p=0.95), plus
	// 15 inherited postings that must be excluded and reported.
	for i := range 135 {
		key := posting.Key(fmt.Sprintf("gh:h:%03d", i))
		p := posting.Posting{Key: key, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}
		gotFit := "strong_fit"
		if i%2 == 0 {
			gotFit = "adjacent"
		}
		ann := map[string]string{
			"triage.role_fit":         gotFit,
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "d1-ultra",
			"triage.role_fit.p":       "0.9500",
		}
		lbl := map[string]string{"role_fit": "strong_fit"}
		if i < 60 {
			gotSp := "not_stated"
			if i%2 == 0 {
				gotSp = "sponsors_visa"
			}
			ann["triage.sponsorship"] = gotSp
			ann["triage.sponsorship.reading"] = "answered"
			ann["triage.sponsorship.backend"] = "d1-ultra"
			ann["triage.sponsorship.p"] = "0.9500"
			lbl["sponsorship"] = "not_stated"
		}
		if i >= 120 {
			ann[ledger.AnnTriageInheritedFrom] = "gh:h:000"
		}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{Key: key, Labels: lbl}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	o, _ := mustCode(t, 0, "rankfit", "--part", "platt")
	if !strings.Contains(o, "inherited triage readings excluded from calibration: 15") {
		t.Errorf("output missing inherited count:\n%s", o)
	}
	f, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if f.Report == nil || f.Report.PlattInherited != 15 {
		t.Fatalf("report platt_inherited %+v, want 15", f.Report)
	}
	if _, ok := f.SlotCalibration["d1-ultra"]["role_fit"]; !ok {
		t.Fatalf("expected dedicated role_fit slot calibration, got %+v", f.SlotCalibration)
	}
	if _, ok := f.SlotCalibration["d1-ultra"]["sponsorship"]; ok {
		t.Fatalf("sparse sponsorship should not have dedicated slot calibration yet: %+v", f.SlotCalibration)
	}
	if _, ok := f.Calibration["d1-ultra"]; !ok {
		t.Fatalf("expected gated backend fallback calibration, got %+v", f.Calibration)
	}
	if f.Report.PlattSlots["d1-ultra"]["role_fit"].Postings != 120 {
		t.Errorf("role_fit postings %d, want 120 (inherited excluded)", f.Report.PlattSlots["d1-ultra"]["role_fit"].Postings)
	}
	if f.Report.PlattSlotsRefused["d1-ultra"]["sponsorship"] != 60 {
		t.Errorf("sponsorship refused postings %d, want 60", f.Report.PlattSlotsRefused["d1-ultra"]["sponsorship"])
	}

	// Promote sponsorship once it reaches 100 non-inherited postings.
	l, err = ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 60; i < 110; i++ {
		key := posting.Key(fmt.Sprintf("gh:h:%03d", i))
		p := posting.Posting{Key: key, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}
		gotSp := "not_stated"
		if i%2 == 0 {
			gotSp = "sponsors_visa"
		}
		ann := map[string]string{
			"triage.sponsorship":         gotSp,
			"triage.sponsorship.reading": "answered",
			"triage.sponsorship.backend": "d1-ultra",
			"triage.sponsorship.p":       "0.9500",
		}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0.Add(time.Minute), Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{Key: key, Labels: map[string]string{"role_fit": "strong_fit", "sponsorship": "not_stated"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	mustCode(t, 0, "rankfit", "--part", "platt")
	f2, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f2.SlotCalibration["d1-ultra"]["sponsorship"]; !ok {
		t.Fatalf("sponsorship was not promoted to slot calibration: %+v", f2.SlotCalibration)
	}

	// Fail-closed: when no slot or fallback curve beats baseline on held-out
	// Brier and log-loss, rankfit exits 1 and writes nothing.
	_, stateDir2 := setup(t)
	mustCode(t, 0, "init")
	l2, err := ledger.Open(filepath.Join(stateDir2, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := eval.NewStore(filepath.Join(stateDir2, "eval", "labels"), filepath.Join(stateDir2, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 120 {
		key := posting.Key(fmt.Sprintf("gh:fc:%03d", i))
		p := posting.Posting{Key: key, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}
		gotFit := "strong_fit"
		if i%10 >= 7 {
			gotFit = "adjacent"
		}
		// No p, true accuracy 0.70 == AnsweredConf 0.70 -> calibration cannot beat baseline.
		ann := map[string]string{
			"triage.role_fit":         gotFit,
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "claude",
		}
		if err := l2.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
		if err := s2.Put(eval.Entry{Key: key, Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	_, errOut := mustCode(t, 1, "rankfit", "--part", "platt")
	if !strings.Contains(errOut, "nothing written") {
		t.Errorf("expected fail-closed refusal, got stderr:\n%s", errOut)
	}
	if _, err := os.Stat(weightsPath(stateDir2)); !os.IsNotExist(err) {
		t.Fatalf("fail-closed refusal left a weights file: %v", err)
	}
}

// With --part all, a calibration that fails its held-out gate leaves the
// calibration out; it must not stop the weight fit, which has its own gate
// (before slot calibration, a refused backend never blocked the shares).
func TestRankfitAllWritesSharesWhenCalibrationRefused(t *testing.T) {
	_, stateDir := setup(t)
	fixedNow(t)
	mustCode(t, 0, "init")
	seedJudgments(t, stateDir, 400)

	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.NewStore(filepath.Join(stateDir, "eval", "labels"), filepath.Join(stateDir, "eval", "text"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 120 {
		key := posting.Key(fmt.Sprintf("gh:fc:%03d", i))
		p := posting.Posting{Key: key, ATS: "gh", Company: "Acme", Title: "Engineer", Description: "Build things."}
		gotFit := "strong_fit"
		if i%10 >= 7 {
			gotFit = "adjacent"
		}
		// No p and a true accuracy of 0.70, AnsweredConf itself: no curve can
		// beat the uncalibrated baseline on held-out Brier and log-loss.
		ann := map[string]string{
			"triage.role_fit":         gotFit,
			"triage.role_fit.reading": "answered",
			"triage.role_fit.backend": "claude",
		}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: key, Status: posting.Triaged, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(eval.Entry{Key: key, Labels: map[string]string{"role_fit": "strong_fit"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	o, e := mustCode(t, 0, "rankfit")
	if !strings.Contains(o, "wrote ") {
		t.Errorf("rankfit (all) wrote nothing:\n%s\nstderr:\n%s", o, e)
	}
	f, err := rankfit.Load(weightsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if f.Shares == nil {
		t.Errorf("shares missing from the file: %+v", f)
	}
	if f.HasCalibration() {
		t.Errorf("a calibration that failed its gate was written: %+v %+v", f.Calibration, f.SlotCalibration)
	}
}
