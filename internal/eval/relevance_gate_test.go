package eval_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	digestRelevanceFixturePath  = "testdata/digest_relevance_golden.json"
	digestRelevanceBaselinePath = "testdata/digest_relevance_baseline.json"
	relevanceBaselineSchema     = "digest-relevance-eval-baseline.v1"
	relevanceScorecardSchema    = "digest-relevance-eval-scorecard.v1"
	relevanceFloatEps           = 1e-9
)

type relevanceFloors struct {
	P5     float64 `json:"p5"`
	P10    float64 `json:"p10"`
	P20    float64 `json:"p20"`
	NDCG10 float64 `json:"ndcg10"`
	NDCG20 float64 `json:"ndcg20"`
}

// Explicit relevance floors for digest_relevance_golden.json under
// jobinsight.DefaultWeights(). Any regression that drops precision@k or
// NDCG@k below these floors fails CI with per-metric deltas.
var digestRelevanceFloors = relevanceFloors{
	P5:     0.80,
	P10:    0.80,
	P20:    0.80,
	NDCG10: 0.85,
	NDCG20: 0.85,
}

type relevanceFixture struct {
	SchemaVersion   int                       `json:"schema_version"`
	Description     string                    `json:"description"`
	PrimaryBackend  string                    `json:"primary_backend"`
	TargetSummary   string                    `json:"target_summary"`
	TitleSignals    config.TitleSignals       `json:"title_signals"`
	DropRules       []jobinsight.DropRule     `json:"drop_rules"`
	AuxiliaryMarked []auxiliaryMarkedPosting  `json:"auxiliary_marked"`
	Postings        []relevancePostingFixture `json:"postings"`
}

type auxiliaryMarkedPosting struct {
	Key     posting.Key    `json:"key"`
	Company string         `json:"company"`
	Title   string         `json:"title"`
	Status  posting.Status `json:"status"`
	Mark    marks.Mark     `json:"mark"`
	AgeDays int            `json:"age_days"`
}

type relevancePostingFixture struct {
	Key               posting.Key    `json:"key"`
	Company           string         `json:"company"`
	Title             string         `json:"title"`
	Location          string         `json:"location"`
	Remote            bool           `json:"remote,omitempty"`
	Description       string         `json:"description"`
	Status            posting.Status `json:"status"`
	Unsure            bool           `json:"unsure,omitempty"`
	WouldApply        string         `json:"would_apply"`
	Grade             int            `json:"grade"`
	Source            string         `json:"source"`
	AgeDays           int            `json:"age_days"`
	Undated           bool           `json:"undated,omitempty"`
	SeenDays          int            `json:"seen_days,omitempty"`
	RoleFit           string         `json:"role_fit"`
	RoleFitP          float64        `json:"role_fit_p"`
	DomainFit         string         `json:"domain_fit"`
	DomainFitP        float64        `json:"domain_fit_p"`
	Seniority         string         `json:"seniority"`
	SeniorityP        float64        `json:"seniority_p"`
	WorkMode          string         `json:"work_mode"`
	WorkModeP         float64        `json:"work_mode_p"`
	Coverage          float64        `json:"coverage,omitempty"`
	CoverageUnknown   bool           `json:"coverage_unknown,omitempty"`
	PreferredEmployer bool           `json:"preferred_employer,omitempty"`
	HasSemantic       bool           `json:"has_semantic,omitempty"`
	Semantic          float64        `json:"semantic,omitempty"`
}

func (g relevancePostingFixture) toEvent(now time.Time, primaryBackend string) ledger.Event {
	var postedAt time.Time
	seenAt := now
	if g.Undated {
		seenAt = now.Add(-time.Duration(g.SeenDays) * 24 * time.Hour)
	} else {
		postedAt = now.Add(-time.Duration(g.AgeDays) * 24 * time.Hour)
	}
	p := posting.Posting{
		Key:         g.Key,
		ATS:         posting.Greenhouse,
		Company:     g.Company,
		Title:       g.Title,
		Location:    g.Location,
		Remote:      g.Remote,
		URL:         "https://example.invalid/jobs/" + string(g.Key),
		Description: g.Description,
		PostedAt:    postedAt,
		SeenAt:      seenAt,
	}
	ann := map[string]string{}
	addSlot := func(slot, val string, prob float64) {
		if val == "" {
			return
		}
		pre := ledger.AnnTriagePrefix + slot
		ann[pre] = val
		ann[pre+ledger.AnnTriageSuffixReading] = "answered"
		ann[pre+ledger.AnnTriageSuffixBackend] = primaryBackend
		if prob > 0 {
			ann[pre+ledger.AnnTriageSuffixP] = strconv.FormatFloat(prob, 'f', 4, 64)
		}
	}
	addSlot("role_fit", g.RoleFit, g.RoleFitP)
	addSlot(jdtriage.SlotDomainFit, g.DomainFit, g.DomainFitP)
	addSlot("seniority", g.Seniority, g.SeniorityP)
	addSlot("work_mode", g.WorkMode, g.WorkModeP)

	if g.Unsure {
		ann[ledger.AnnTriageUnsure] = "low_confidence"
	}
	if g.CoverageUnknown {
		ann[ledger.AnnCoverageUnknown] = ledger.CoverageNoMustHaves
	} else if g.Coverage > 0 {
		ann[ledger.AnnCoverage] = strconv.FormatFloat(g.Coverage, 'f', 2, 64)
		rank := g.Coverage
		if g.PreferredEmployer {
			rank += ledger.EmployerRankBoost
		}
		ann[ledger.AnnRank] = strconv.FormatFloat(rank, 'f', 2, 64)
	}

	return ledger.Event{
		V:           ledger.SchemaVersion,
		At:          seenAt,
		SeenAt:      seenAt,
		Key:         g.Key,
		Status:      g.Status,
		Posting:     &p,
		Annotations: ann,
		Reason:      "synthetic relevance fixture ingest",
	}
}

func (a auxiliaryMarkedPosting) toEvent(now time.Time) ledger.Event {
	postedAt := now.Add(-time.Duration(a.AgeDays) * 24 * time.Hour)
	p := posting.Posting{
		Key:         a.Key,
		ATS:         posting.Greenhouse,
		Company:     a.Company,
		Title:       a.Title,
		Location:    "Remote, US",
		Remote:      true,
		URL:         "https://example.invalid/jobs/" + string(a.Key),
		Description: "Synthetic previously digested role used to exercise company marks.",
		PostedAt:    postedAt,
		SeenAt:      postedAt,
	}
	return ledger.Event{
		V:       ledger.SchemaVersion,
		At:      postedAt,
		SeenAt:  postedAt,
		Key:     a.Key,
		Status:  a.Status,
		Posting: &p,
		Reason:  "synthetic auxiliary mark fixture",
	}
}

func loadRelevanceFixture(t *testing.T) (relevanceFixture, []byte) {
	t.Helper()
	raw, err := os.ReadFile(digestRelevanceFixturePath)
	if err != nil {
		t.Fatalf("read relevance fixture %s: %v", digestRelevanceFixturePath, err)
	}
	var fx relevanceFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse relevance fixture %s: %v", digestRelevanceFixturePath, err)
	}
	if fx.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", fx.SchemaVersion)
	}
	if fx.PrimaryBackend == "" || fx.TargetSummary == "" {
		t.Fatalf("fixture must set primary_backend and target_summary")
	}
	if len(fx.Postings) < 60 {
		t.Fatalf("fixture has %d kept postings, want at least 60", len(fx.Postings))
	}

	seen := make(map[posting.Key]bool, len(fx.Postings)+len(fx.AuxiliaryMarked))
	for i, a := range fx.AuxiliaryMarked {
		if a.Key == "" {
			t.Fatalf("auxiliary_marked[%d] has empty key", i)
		}
		if seen[a.Key] {
			t.Fatalf("duplicate posting key %q", a.Key)
		}
		seen[a.Key] = true
	}

	wouldApplyCounts := map[string]int{}
	gradeCounts := map[int]int{}
	seniorities := map[string]bool{}
	domainFits := map[string]bool{}
	hasSemanticCount, noSemanticCount, undatedCount := 0, 0, 0

	for i, p := range fx.Postings {
		if p.Key == "" {
			t.Fatalf("postings[%d] has empty key", i)
		}
		if seen[p.Key] {
			t.Fatalf("duplicate posting key %q", p.Key)
		}
		seen[p.Key] = true
		if p.Status != posting.Explained && p.Status != posting.Unsure {
			t.Fatalf("posting %s has status %q, want kept status explained or unsure", p.Key, p.Status)
		}
		if !slices.Contains([]string{"yes", "maybe", "no"}, p.WouldApply) {
			t.Fatalf("posting %s has invalid would_apply %q", p.Key, p.WouldApply)
		}
		if p.Grade < 0 || p.Grade > 3 {
			t.Fatalf("posting %s has grade %d, want 0..3", p.Key, p.Grade)
		}
		wouldApplyCounts[p.WouldApply]++
		gradeCounts[p.Grade]++
		seniorities[p.Seniority] = true
		domainFits[p.DomainFit] = true
		if p.HasSemantic {
			hasSemanticCount++
		} else {
			noSemanticCount++
		}
		if p.Undated {
			undatedCount++
		}
	}

	for _, wa := range []string{"yes", "maybe", "no"} {
		if wouldApplyCounts[wa] == 0 {
			t.Fatalf("fixture missing would_apply=%q postings", wa)
		}
	}
	for gr := 0; gr <= 3; gr++ {
		if gradeCounts[gr] == 0 {
			t.Fatalf("fixture missing grade=%d postings", gr)
		}
	}
	if len(seniorities) < 4 || len(domainFits) < 3 || hasSemanticCount == 0 || noSemanticCount == 0 || undatedCount == 0 || len(fx.AuxiliaryMarked) == 0 {
		t.Fatalf("fixture lacks profile diversity: seniorities=%d domainFits=%d hasSem=%d noSem=%d undated=%d auxMarked=%d",
			len(seniorities), len(domainFits), hasSemanticCount, noSemanticCount, undatedCount, len(fx.AuxiliaryMarked))
	}
	return fx, raw
}

func ndcgAtK(keys []posting.Key, grades map[posting.Key]int, k int) float64 {
	var cnt [4]int
	for _, g := range grades {
		if g >= 0 && g <= 3 {
			cnt[g]++
		}
	}
	idcg, pos := 0.0, 0
	for gr := 3; gr >= 1 && pos < k; gr-- {
		for ; cnt[gr] > 0 && pos < k; cnt[gr]-- {
			idcg += (math.Exp2(float64(gr)) - 1) / math.Log2(float64(pos)+2)
			pos++
		}
	}
	if idcg == 0 {
		return 0
	}
	dcg := 0.0
	for i := 0; i < k && i < len(keys); i++ {
		g := grades[keys[i]]
		dcg += (math.Exp2(float64(g)) - 1) / math.Log2(float64(i)+2)
	}
	return dcg / idcg
}

type relevanceMetrics struct {
	P5     float64 `json:"p5"`
	P10    float64 `json:"p10"`
	P20    float64 `json:"p20"`
	NDCG10 float64 `json:"ndcg10"`
	NDCG20 float64 `json:"ndcg20"`
}

type relevanceTolerances struct {
	P5Drop     float64 `json:"p5_drop"`
	P10Drop    float64 `json:"p10_drop"`
	P20Drop    float64 `json:"p20_drop"`
	NDCG10Drop float64 `json:"ndcg10_drop"`
	NDCG20Drop float64 `json:"ndcg20_drop"`
}

type relevanceBaseline struct {
	Schema         string                      `json:"schema"`
	FixtureVersion int                         `json:"fixture_version"`
	Tolerances     relevanceTolerances         `json:"tolerances"`
	Orderings      map[string]relevanceMetrics `json:"orderings"`
}

type relevanceOrderingDiff struct {
	Ordering          string           `json:"ordering"`
	Current           relevanceMetrics `json:"current"`
	Baseline          relevanceMetrics `json:"baseline"`
	Delta             relevanceMetrics `json:"delta"`
	New               bool             `json:"new,omitempty"`
	Missing           bool             `json:"missing,omitempty"`
	Regressed         bool             `json:"regressed"`
	RegressionReasons []string         `json:"regression_reasons,omitempty"`
}

type relevanceBaselineDiff struct {
	Schema      string                  `json:"schema"`
	Passed      bool                    `json:"passed"`
	Tolerances  relevanceTolerances     `json:"tolerances"`
	Rows        []relevanceOrderingDiff `json:"rows"`
	Regressions []string                `json:"regressions,omitempty"`
}

type relevanceScorecard struct {
	Schema         string                `json:"schema"`
	FixtureVersion int                   `json:"fixture_version"`
	Passed         bool                  `json:"passed"`
	StaticPassed   bool                  `json:"static_passed"`
	BaselinePassed bool                  `json:"baseline_passed"`
	Floors         relevanceFloors       `json:"floors"`
	StaticFailures []string              `json:"static_failures,omitempty"`
	Baseline       relevanceBaselineDiff `json:"baseline"`
}

func loadRelevanceBaseline(path string) (relevanceBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return relevanceBaseline{}, err
	}
	var b relevanceBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return relevanceBaseline{}, fmt.Errorf("parse relevance baseline %s: %w", path, err)
	}
	if b.Schema != relevanceBaselineSchema {
		return relevanceBaseline{}, fmt.Errorf("relevance baseline %s schema = %q, want %q", path, b.Schema, relevanceBaselineSchema)
	}
	if len(b.Orderings) == 0 {
		return relevanceBaseline{}, fmt.Errorf("relevance baseline %s has no orderings", path)
	}
	return b, nil
}

func saveRelevanceBaseline(path string, fixtureVersion int, measured map[string]relevanceMetrics) (relevanceBaseline, error) {
	var tol relevanceTolerances
	if existing, err := loadRelevanceBaseline(path); err == nil {
		tol = existing.Tolerances
	}
	updated := relevanceBaseline{
		Schema:         relevanceBaselineSchema,
		FixtureVersion: fixtureVersion,
		Tolerances:     tol,
		Orderings:      measured,
	}
	out, err := json.MarshalIndent(updated, "", "  ")
	if err != nil {
		return relevanceBaseline{}, err
	}
	out = append(out, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return relevanceBaseline{}, err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return relevanceBaseline{}, err
	}
	return updated, nil
}

func compareRelevanceBaseline(base relevanceBaseline, orderNames []string, measured map[string]relevanceMetrics) relevanceBaselineDiff {
	diff := relevanceBaselineDiff{
		Schema:     base.Schema,
		Passed:     true,
		Tolerances: base.Tolerances,
	}
	seen := make(map[string]bool, len(orderNames))
	for _, name := range orderNames {
		seen[name] = true
		curr := measured[name]
		bm, inBase := base.Orderings[name]
		if !inBase {
			diff.Rows = append(diff.Rows, relevanceOrderingDiff{
				Ordering: name,
				Current:  curr,
				New:      true,
			})
			continue
		}
		row := relevanceOrderingDiff{
			Ordering: name,
			Current:  curr,
			Baseline: bm,
			Delta: relevanceMetrics{
				P5:     curr.P5 - bm.P5,
				P10:    curr.P10 - bm.P10,
				P20:    curr.P20 - bm.P20,
				NDCG10: curr.NDCG10 - bm.NDCG10,
				NDCG20: curr.NDCG20 - bm.NDCG20,
			},
		}
		check := func(metric string, got, want, tol float64) {
			if got < want-tol-relevanceFloatEps {
				msg := fmt.Sprintf("%s %s dropped from %.4f to %.4f (delta %+.4f, max drop %.4f)",
					name, metric, want, got, got-want, tol)
				row.Regressed = true
				row.RegressionReasons = append(row.RegressionReasons, msg)
				diff.Passed = false
				diff.Regressions = append(diff.Regressions, msg)
			}
		}
		check("P@5", curr.P5, bm.P5, base.Tolerances.P5Drop)
		check("P@10", curr.P10, bm.P10, base.Tolerances.P10Drop)
		check("P@20", curr.P20, bm.P20, base.Tolerances.P20Drop)
		check("NDCG@10", curr.NDCG10, bm.NDCG10, base.Tolerances.NDCG10Drop)
		check("NDCG@20", curr.NDCG20, bm.NDCG20, base.Tolerances.NDCG20Drop)
		diff.Rows = append(diff.Rows, row)
	}

	var missing []string
	for name := range base.Orderings {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	for _, name := range missing {
		bm := base.Orderings[name]
		msg := fmt.Sprintf("ordering %s missing from current relevance metrics", name)
		diff.Passed = false
		diff.Regressions = append(diff.Regressions, msg)
		diff.Rows = append(diff.Rows, relevanceOrderingDiff{
			Ordering:          name,
			Baseline:          bm,
			Missing:           true,
			Regressed:         true,
			RegressionReasons: []string{msg},
		})
	}
	return diff
}

func fmtRelDelta(d float64) string {
	if math.Abs(d) < relevanceFloatEps {
		return "0.0000"
	}
	return fmt.Sprintf("%+.4f", d)
}

func formatRelevanceMarkdown(sc relevanceScorecard) string {
	var b strings.Builder
	status := "PASS"
	if !sc.Passed {
		status = "FAIL"
	}
	staticStatus := "PASS"
	if !sc.StaticPassed {
		staticStatus = "FAIL"
	}
	baseStatus := "PASS"
	if !sc.BaselinePassed {
		baseStatus = "FAIL (regression detected)"
	}
	fmt.Fprintf(&b, "## Digest Relevance Evaluation — %s\n\n", status)
	fmt.Fprintf(&b, "- **Fixture**: `digest_relevance_golden.json` (schema v%d)\n", sc.FixtureVersion)
	fmt.Fprintf(&b, "- **Static floors**: %s (`P@5 >= %.2f`, `P@10 >= %.2f`, `P@20 >= %.2f`, `NDCG@10 >= %.2f`, `NDCG@20 >= %.2f`)\n",
		staticStatus, sc.Floors.P5, sc.Floors.P10, sc.Floors.P20, sc.Floors.NDCG10, sc.Floors.NDCG20)
	fmt.Fprintf(&b, "- **Baseline delta gate**: %s (%d regressions)\n\n", baseStatus, len(sc.Baseline.Regressions))

	b.WriteString("| Ordering | P@5 (Δ) | P@10 (Δ) | P@20 (Δ) | NDCG@10 (Δ) | NDCG@20 (Δ) | Status |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---|\n")
	for _, r := range sc.Baseline.Rows {
		rowStatus := "PASS"
		switch {
		case r.Missing:
			rowStatus = "**MISSING**"
		case r.Regressed:
			rowStatus = "**REGRESSED**"
		case r.New:
			rowStatus = "PASS (new)"
		}
		if r.Missing {
			fmt.Fprintf(&b, "| `%s` | — | — | — | — | — | %s |\n", r.Ordering, rowStatus)
			continue
		}
		if r.New {
			fmt.Fprintf(&b, "| `%s` | %.4f (new) | %.4f (new) | %.4f (new) | %.4f (new) | %.4f (new) | %s |\n",
				r.Ordering, r.Current.P5, r.Current.P10, r.Current.P20, r.Current.NDCG10, r.Current.NDCG20, rowStatus)
			continue
		}
		fmt.Fprintf(&b, "| `%s` | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %.4f (%s) | %s |\n",
			r.Ordering,
			r.Current.P5, fmtRelDelta(r.Delta.P5),
			r.Current.P10, fmtRelDelta(r.Delta.P10),
			r.Current.P20, fmtRelDelta(r.Delta.P20),
			r.Current.NDCG10, fmtRelDelta(r.Delta.NDCG10),
			r.Current.NDCG20, fmtRelDelta(r.Delta.NDCG20),
			rowStatus,
		)
	}

	if len(sc.StaticFailures) > 0 {
		b.WriteString("\n### Static Floor Failures\n\n")
		for _, f := range sc.StaticFailures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	if len(sc.Baseline.Regressions) > 0 {
		b.WriteString("\n### Baseline Regressions\n\n")
		for _, r := range sc.Baseline.Regressions {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	}
	return b.String()
}

func measureOrdering(rel eval.Relevance, orderingName string, keys []posting.Key, grades map[posting.Key]int) (relevanceMetrics, error) {
	var m relevanceMetrics
	found := map[int]bool{}
	for _, row := range rel.Precision {
		if row.Ordering != orderingName {
			continue
		}
		if row.N == 0 {
			return m, fmt.Errorf("ordering %s @%d has n=0 judged postings", orderingName, row.K)
		}
		p := float64(row.Wanted) / float64(row.N)
		switch row.K {
		case 5:
			m.P5 = p
			found[5] = true
		case 10:
			m.P10 = p
			found[10] = true
		case 20:
			m.P20 = p
			found[20] = true
		}
	}
	for _, k := range []int{5, 10, 20} {
		if !found[k] {
			return m, fmt.Errorf("ordering %s missing precision@%d row from eval.BuildRelevance", orderingName, k)
		}
	}
	m.NDCG10 = ndcgAtK(keys, grades, 10)
	m.NDCG20 = ndcgAtK(keys, grades, 20)
	return m, nil
}

func checkRelevanceFloors(orderingName string, got relevanceMetrics, floors relevanceFloors) []string {
	var fails []string
	check := func(metric string, val, floor float64) {
		if val < floor {
			fails = append(fails, fmt.Sprintf("%s %s = %.4f, below floor %.4f (delta %.4f)",
				orderingName, metric, val, floor, val-floor))
		}
	}
	check("precision@5", got.P5, floors.P5)
	check("precision@10", got.P10, floors.P10)
	check("precision@20", got.P20, floors.P20)
	check("NDCG@10", got.NDCG10, floors.NDCG10)
	check("NDCG@20", got.NDCG20, floors.NDCG20)
	return fails
}

func buildFixtureLedger(t *testing.T, fx relevanceFixture, now time.Time) ([]ledger.Record, map[posting.Key]marks.Mark) {
	t.Helper()
	l, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })

	ctx := context.Background()
	marksMap := make(map[posting.Key]marks.Mark, len(fx.AuxiliaryMarked))
	for _, a := range fx.AuxiliaryMarked {
		if err := l.Append(ctx, a.toEvent(now)); err != nil {
			t.Fatalf("ledger.Append(%s): %v", a.Key, err)
		}
		if a.Mark != "" {
			marksMap[a.Key] = a.Mark
		}
	}
	for _, g := range fx.Postings {
		if err := l.Append(ctx, g.toEvent(now, fx.PrimaryBackend)); err != nil {
			t.Fatalf("ledger.Append(%s): %v", g.Key, err)
		}
	}
	return l.All(), marksMap
}

func TestDigestRelevanceGate(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")

	fx, raw := loadRelevanceFixture(t)
	fixedNow := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

	t.Run("PersonalDataHygiene", func(t *testing.T) {
		text := string(raw)
		emailRE := regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
		if m := emailRE.FindString(text); m != "" {
			t.Errorf("fixture contains email-like string %q", m)
		}
		phoneRE := regexp.MustCompile(`(?:\+?1[\s.\-]?)?\(?\d{3}\)?[\s.\-]\d{3}[\s.\-]\d{4}`)
		if m := phoneRE.FindString(text); m != "" {
			t.Errorf("fixture contains phone-like string %q", m)
		}
		ssnRE := regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
		if m := ssnRE.FindString(text); m != "" {
			t.Errorf("fixture contains SSN-like string %q", m)
		}
		urlRE := regexp.MustCompile(`https?://[^\s"'<>]+`)
		for _, rawURL := range urlRE.FindAllString(text, -1) {
			u, err := url.Parse(rawURL)
			if err != nil || !strings.EqualFold(u.Hostname(), "example.invalid") {
				t.Errorf("fixture contains non-synthetic URL %q", rawURL)
			}
		}
		lower := strings.ToLower(text)
		forbiddenHosts := []string{
			"greenhouse.io", "lever.co", "ashbyhq.com", "myworkdayjobs.com",
			"linkedin.com", "indeed.com", "glassdoor.com",
		}
		for _, host := range forbiddenHosts {
			if strings.Contains(lower, host) {
				t.Errorf("fixture contains real employer/ATS host %q", host)
			}
		}
		forbiddenFields := []string{
			`"email"`, `"phone"`, `"ssn"`, `"passport"`, `"home_address"`,
			`"street_address"`, `"full_name"`, `"first_name"`, `"last_name"`,
			`"applicant_name"`, `"candidate_name"`, `"date_of_birth"`,
			`"work_authorization_status"`, `"visa_status"`,
		}
		for _, field := range forbiddenFields {
			if strings.Contains(lower, field) {
				t.Errorf("fixture contains forbidden personal field %s", field)
			}
		}
	})

	recs, marksMap := buildFixtureLedger(t, fx, fixedNow)

	labels := make(map[posting.Key]eval.Entry, len(fx.Postings))
	grades := make(map[posting.Key]int, len(fx.Postings))
	semByKey := make(map[posting.Key]float64, len(fx.Postings))
	hasSemByKey := make(map[posting.Key]bool, len(fx.Postings))
	ageByKey := make(map[posting.Key]int, len(fx.Postings))
	keptKeys := make([]posting.Key, 0, len(fx.Postings))

	for _, g := range fx.Postings {
		keptKeys = append(keptKeys, g.Key)
		grades[g.Key] = g.Grade
		if g.HasSemantic {
			semByKey[g.Key] = g.Semantic
			hasSemByKey[g.Key] = true
		}
		if g.Undated {
			ageByKey[g.Key] = g.SeenDays
		} else {
			ageByKey[g.Key] = g.AgeDays
		}
		labels[g.Key] = eval.Entry{
			V:       eval.SchemaVersion,
			Key:     g.Key,
			Labels:  map[string]string{eval.WouldApply: g.WouldApply},
			Source:  g.Source,
			PSelect: 0.5,
		}
	}

	matcher, err := jobinsight.NewTargetMatcher(nil, fx.TargetSummary, recs, nil)
	if err != nil {
		t.Fatalf("jobinsight.NewTargetMatcher: %v", err)
	}
	if !matcher.HasTarget() {
		t.Fatal("target matcher did not parse target_summary")
	}

	defWeights := jobinsight.DefaultWeights()
	optsRC := &jobinsight.RankContext{
		Semantic: func(r ledger.Record) (float64, bool) {
			if hasSemByKey[r.Key] {
				return semByKey[r.Key], true
			}
			return 0, false
		},
		DropRules: fx.DropRules,
		TitleRank: fx.TitleSignals.Rank,
		Target:    matcher.HasTarget(),
		Hits:      matcher.Hits,
		Weights:   &defWeights,
	}
	opts := digest.Options{
		RankContext:    optsRC,
		NewRolesMaxAge: -time.Second,
	}

	// digest.Select measures posting ages against time.Now(). Anchor a copy of
	// the fixture ledger to (time.Now().UTC() - 1h) so AgeDays(posted, time.Now())
	// evaluates to exact fixture age_days deterministically on every machine and date.
	selectNow := time.Now().UTC().Add(-time.Hour)
	selectRecs, selectMarks := buildFixtureLedger(t, fx, selectNow)

	t.Run("DefaultWeightsDigestRelevance", func(t *testing.T) {
		_, renderedKeys, shown := digest.RenderShown(recs, marksMap, fixedNow, digest.Counts{}, opts)
		if len(renderedKeys) != len(fx.Postings) {
			t.Fatalf("digest.RenderShown returned %d keys, want %d", len(renderedKeys), len(fx.Postings))
		}
		newShown := 0
		for _, s := range shown {
			if s.Section != digest.SectionSaved {
				newShown++
			}
		}
		if newShown != len(fx.Postings) {
			t.Fatalf("digest.RenderShown returned %d non-saved shown rows (total %d), want %d", newShown, len(shown), len(fx.Postings))
		}

		// Verify jobinsight.Score / RankContext.ScoreOf matches Shown scores.
		rc := jobinsight.NewRankContext(recs, marksMap, fixedNow)
		rc.Semantic = optsRC.Semantic
		rc.DropRules = optsRC.DropRules
		rc.TitleRank = optsRC.TitleRank
		rc.Target = optsRC.Target
		rc.Hits = optsRC.Hits
		rc.Weights = &defWeights

		recByKey := make(map[posting.Key]ledger.Record, len(recs))
		for _, r := range recs {
			recByKey[r.Key] = r
		}
		for _, s := range shown {
			direct := rc.ScoreOf(recByKey[s.Key])
			if math.Abs(direct.Score-s.Result.Score) > 1e-9 {
				t.Fatalf("key %s: RenderShown score %.6f != RankContext.ScoreOf %.6f", s.Key, s.Result.Score, direct.Score)
			}
			// Exercise jobinsight.Score directly on the constructed Inputs.
			baseScore := jobinsight.Score(jobinsight.InputsFor(recByKey[s.Key], rc))
			if math.Abs(baseScore.Score-s.Result.Score) > 1e-9 {
				t.Fatalf("key %s: jobinsight.Score %.6f != RenderShown score %.6f", s.Key, baseScore.Score, s.Result.Score)
			}
		}

		selected := digest.Select(selectRecs, selectMarks)
		if len(selected) != len(fx.Postings) {
			t.Fatalf("digest.Select returned %d records, want %d", len(selected), len(fx.Postings))
		}
		selectKeys := make([]posting.Key, len(selected))
		for i, r := range selected {
			selectKeys[i] = r.Key
		}

		orderings := []eval.Ordering{
			{Name: "digest_render_shown", Keys: renderedKeys},
			{Name: "digest_select", Keys: selectKeys},
		}
		rel := eval.BuildRelevance(labels, recs, orderings, eval.DefaultPrecisionKs, eval.Names{OpenRouter: fx.PrimaryBackend})
		if rel.Judged != len(fx.Postings) {
			t.Fatalf("eval.BuildRelevance judged = %d, want %d", rel.Judged, len(fx.Postings))
		}

		measured := make(map[string]relevanceMetrics, len(orderings))
		orderNames := make([]string, 0, len(orderings))
		var staticFails []string
		for _, ord := range orderings {
			m, err := measureOrdering(rel, ord.Name, ord.Keys, grades)
			if err != nil {
				t.Fatalf("measureOrdering(%s): %v", ord.Name, err)
			}
			measured[ord.Name] = m
			orderNames = append(orderNames, ord.Name)
			t.Logf("%-20s P@5=%.3f (floor %.2f) P@10=%.3f (floor %.2f) P@20=%.3f (floor %.2f) NDCG@10=%.4f (floor %.2f) NDCG@20=%.4f (floor %.2f)",
				ord.Name, m.P5, digestRelevanceFloors.P5, m.P10, digestRelevanceFloors.P10,
				m.P20, digestRelevanceFloors.P20, m.NDCG10, digestRelevanceFloors.NDCG10,
				m.NDCG20, digestRelevanceFloors.NDCG20)
			staticFails = append(staticFails, checkRelevanceFloors(ord.Name, m, digestRelevanceFloors)...)
		}

		if os.Getenv("VANI_UPDATE_RELEVANCE_BASELINE") == "1" {
			if _, err := saveRelevanceBaseline(digestRelevanceBaselinePath, fx.SchemaVersion, measured); err != nil {
				t.Fatalf("saveRelevanceBaseline(%s): %v", digestRelevanceBaselinePath, err)
			}
			t.Logf("updated digest relevance baseline at %s", digestRelevanceBaselinePath)
		}

		baseline, err := loadRelevanceBaseline(digestRelevanceBaselinePath)
		if err != nil {
			t.Fatalf("loadRelevanceBaseline(%s): %v", digestRelevanceBaselinePath, err)
		}
		diff := compareRelevanceBaseline(baseline, orderNames, measured)
		sc := relevanceScorecard{
			Schema:         relevanceScorecardSchema,
			FixtureVersion: fx.SchemaVersion,
			Passed:         len(staticFails) == 0 && diff.Passed,
			StaticPassed:   len(staticFails) == 0,
			BaselinePassed: diff.Passed,
			Floors:         digestRelevanceFloors,
			StaticFailures: staticFails,
			Baseline:       diff,
		}
		md := formatRelevanceMarkdown(sc)
		t.Log("\n" + md)

		if summaryPath := os.Getenv("VANI_RELEVANCE_EVAL_SUMMARY"); summaryPath != "" {
			if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
				t.Fatalf("mkdir relevance summary dir: %v", err)
			}
			if err := os.WriteFile(summaryPath, []byte(md), 0o644); err != nil {
				t.Fatalf("write relevance summary %s: %v", summaryPath, err)
			}
		}
		if jsonPath := os.Getenv("VANI_RELEVANCE_EVAL_JSON"); jsonPath != "" {
			rawJSON, err := json.MarshalIndent(sc, "", "  ")
			if err != nil {
				t.Fatalf("marshal relevance scorecard: %v", err)
			}
			rawJSON = append(rawJSON, '\n')
			if err := os.MkdirAll(filepath.Dir(jsonPath), 0o755); err != nil {
				t.Fatalf("mkdir relevance scorecard dir: %v", err)
			}
			if err := os.WriteFile(jsonPath, rawJSON, 0o644); err != nil {
				t.Fatalf("write relevance scorecard %s: %v", jsonPath, err)
			}
		}

		for _, f := range staticFails {
			t.Errorf("FAIL %s", f)
		}
		if !diff.Passed {
			for _, r := range diff.Regressions {
				t.Errorf("BASELINE REGRESSION: %s", r)
			}
		}

		// Verify determinism on repeated RenderShown + BuildRelevance calls.
		_, renderedKeys2, _ := digest.RenderShown(recs, marksMap, fixedNow, digest.Counts{}, opts)
		if !reflect.DeepEqual(renderedKeys, renderedKeys2) {
			t.Error("digest.RenderShown ordering is not deterministic across repeated calls")
		}
	})

	t.Run("SensitivityDegradedRankers", func(t *testing.T) {
		// 1. Zero-score ranker: every posting gets score 0, tie-broken by key.
		zeroKeys := append([]posting.Key(nil), keptKeys...)
		slices.SortFunc(zeroKeys, func(a, b posting.Key) int {
			return cmp.Compare(string(a), string(b))
		})

		// 2. Inverted-recency ranker: oldest postings ranked first, tie-broken by key.
		invRecencyKeys := append([]posting.Key(nil), keptKeys...)
		slices.SortFunc(invRecencyKeys, func(a, b posting.Key) int {
			if c := cmp.Compare(ageByKey[b], ageByKey[a]); c != 0 {
				return c
			}
			return cmp.Compare(string(a), string(b))
		})

		degraded := []eval.Ordering{
			{Name: "zero_score", Keys: zeroKeys},
			{Name: "inverted_recency", Keys: invRecencyKeys},
		}
		rel := eval.BuildRelevance(labels, recs, degraded, eval.DefaultPrecisionKs, eval.Names{OpenRouter: fx.PrimaryBackend})
		for _, ord := range degraded {
			m, err := measureOrdering(rel, ord.Name, ord.Keys, grades)
			if err != nil {
				t.Fatalf("measureOrdering(%s): %v", ord.Name, err)
			}
			fails := checkRelevanceFloors(ord.Name, m, digestRelevanceFloors)
			t.Logf("%-20s P@5=%.3f P@10=%.3f P@20=%.3f NDCG@10=%.4f NDCG@20=%.4f -> %d floor failures",
				ord.Name, m.P5, m.P10, m.P20, m.NDCG10, m.NDCG20, len(fails))
			if len(fails) == 0 {
				t.Errorf("degraded ranker %s unexpectedly passed all relevance floors (P@5=%.3f P@10=%.3f P@20=%.3f NDCG@10=%.4f NDCG@20=%.4f)",
					ord.Name, m.P5, m.P10, m.P20, m.NDCG10, m.NDCG20)
			}
		}
	})
}

func TestCompareRelevanceBaselineDetectsRegressionsAboveStaticFloors(t *testing.T) {
	baseMetrics := relevanceMetrics{P5: 1.0, P10: 1.0, P20: 1.0, NDCG10: 1.0, NDCG20: 0.9992}
	base := relevanceBaseline{
		Schema:         relevanceBaselineSchema,
		FixtureVersion: 1,
		Tolerances:     relevanceTolerances{},
		Orderings: map[string]relevanceMetrics{
			"digest_render_shown": baseMetrics,
			"digest_select":       baseMetrics,
		},
	}
	orderNames := []string{"digest_render_shown", "digest_select"}

	// Identical metrics pass.
	if diff := compareRelevanceBaseline(base, orderNames, base.Orderings); !diff.Passed {
		t.Fatalf("identical relevance metrics should pass, got %v", diff.Regressions)
	}

	// Degrade P@10 from 1.00 to 0.90 (still above 0.80 static floor).
	p10Degraded := baseMetrics
	p10Degraded.P10 = 0.90
	if fails := checkRelevanceFloors("digest_render_shown", p10Degraded, digestRelevanceFloors); len(fails) != 0 {
		t.Fatalf("expected P@10=0.90 to remain above static floors, got %v", fails)
	}
	diffP10 := compareRelevanceBaseline(base, orderNames, map[string]relevanceMetrics{
		"digest_render_shown": p10Degraded,
		"digest_select":       baseMetrics,
	})
	if diffP10.Passed {
		t.Fatal("P@10 drop beyond baseline tolerance must fail delta gate")
	}

	// Degrade NDCG@10 from 1.00 to 0.92 (still above 0.85 static floor).
	ndcgDegraded := baseMetrics
	ndcgDegraded.NDCG10 = 0.92
	if fails := checkRelevanceFloors("digest_render_shown", ndcgDegraded, digestRelevanceFloors); len(fails) != 0 {
		t.Fatalf("expected NDCG@10=0.92 to remain above static floors, got %v", fails)
	}
	diffNDCG := compareRelevanceBaseline(base, orderNames, map[string]relevanceMetrics{
		"digest_render_shown": ndcgDegraded,
		"digest_select":       baseMetrics,
	})
	if diffNDCG.Passed {
		t.Fatal("NDCG@10 drop beyond baseline tolerance must fail delta gate")
	}

	// Configured tolerances permit bounded drops.
	relaxed := base
	relaxed.Tolerances.P10Drop = 0.10
	relaxed.Tolerances.NDCG10Drop = 0.08
	if diff := compareRelevanceBaseline(relaxed, orderNames, map[string]relevanceMetrics{
		"digest_render_shown": p10Degraded,
		"digest_select":       ndcgDegraded,
	}); !diff.Passed {
		t.Fatalf("expected configured tolerances to allow bounded drop, got %v", diff.Regressions)
	}
}

func TestSaveRelevanceBaselinePreservesTolerancesDeterministically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "digest_relevance_baseline.json")
	metrics := map[string]relevanceMetrics{
		"digest_render_shown": {P5: 1, P10: 1, P20: 1, NDCG10: 1, NDCG20: 0.9992},
		"digest_select":       {P5: 1, P10: 1, P20: 1, NDCG10: 1, NDCG20: 0.9992},
	}
	seed := relevanceBaseline{
		Schema:         relevanceBaselineSchema,
		FixtureVersion: 1,
		Tolerances:     relevanceTolerances{P10Drop: 0.02, NDCG10Drop: 0.01},
		Orderings:      metrics,
	}
	raw, err := json.MarshalIndent(seed, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	saved, err := saveRelevanceBaseline(path, 1, metrics)
	if err != nil {
		t.Fatalf("saveRelevanceBaseline(1): %v", err)
	}
	if saved.Tolerances.P10Drop != 0.02 || saved.Tolerances.NDCG10Drop != 0.01 {
		t.Fatalf("saveRelevanceBaseline did not preserve tolerances: %+v", saved.Tolerances)
	}
	b1, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := saveRelevanceBaseline(path, 1, metrics); err != nil {
		t.Fatalf("saveRelevanceBaseline(2): %v", err)
	}
	b2, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b1) != string(b2) {
		t.Fatal("saveRelevanceBaseline output is not byte-for-byte deterministic")
	}
}
