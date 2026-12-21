package eval_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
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
	"github.com/bharathvbcr/Vani/internal/eval/scorecard"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const digestRelevanceFixturePath = "testdata/digest_relevance_golden.json"

type relevanceFloors struct {
	P5     float64
	P10    float64
	P20    float64
	NDCG10 float64
	NDCG20 float64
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
	P5     float64
	P10    float64
	P20    float64
	NDCG10 float64
	NDCG20 float64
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
	opts := digest.Options{
		Semantic: func(r ledger.Record) (float64, bool) {
			if hasSemByKey[r.Key] {
				return semByKey[r.Key], true
			}
			return 0, false
		},
		Rules:          fx.DropRules,
		TitleRank:      fx.TitleSignals.Rank,
		Target:         matcher.HasTarget(),
		Hits:           matcher.Hits,
		Weights:        &defWeights,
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
		rc.Semantic = opts.Semantic
		rc.DropRules = opts.Rules
		rc.TitleRank = opts.TitleRank
		rc.Target = opts.Target
		rc.Hits = opts.Hits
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

		sc := scorecard.Scorecard{SuiteName: "digest_relevance"}
		for _, ord := range orderings {
			m, err := measureOrdering(rel, ord.Name, ord.Keys, grades)
			if err != nil {
				t.Fatalf("measureOrdering(%s): %v", ord.Name, err)
			}
			sc.Stages = append(sc.Stages, scorecard.StageResult{
				Name: ord.Name,
				Metrics: []scorecard.MetricResult{
					scorecard.NewFloorMetric(ord.Name, "precision_at_5", m.P5, digestRelevanceFloors.P5, ""),
					scorecard.NewFloorMetric(ord.Name, "precision_at_10", m.P10, digestRelevanceFloors.P10, ""),
					scorecard.NewFloorMetric(ord.Name, "precision_at_20", m.P20, digestRelevanceFloors.P20, ""),
					scorecard.NewFloorMetric(ord.Name, "ndcg_at_10", m.NDCG10, digestRelevanceFloors.NDCG10, ""),
					scorecard.NewFloorMetric(ord.Name, "ndcg_at_20", m.NDCG20, digestRelevanceFloors.NDCG20, ""),
				},
			})
			t.Logf("%-20s P@5=%.3f (floor %.2f) P@10=%.3f (floor %.2f) P@20=%.3f (floor %.2f) NDCG@10=%.4f (floor %.2f) NDCG@20=%.4f (floor %.2f)",
				ord.Name, m.P5, digestRelevanceFloors.P5, m.P10, digestRelevanceFloors.P10,
				m.P20, digestRelevanceFloors.P20, m.NDCG10, digestRelevanceFloors.NDCG10,
				m.NDCG20, digestRelevanceFloors.NDCG20)
			for _, f := range checkRelevanceFloors(ord.Name, m, digestRelevanceFloors) {
				t.Errorf("FAIL %s", f)
			}
		}
		sc.Finalize()
		if _, err := scorecard.ExportFromEnv(sc); err != nil {
			t.Fatalf("scorecard.ExportFromEnv: %v", err)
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
