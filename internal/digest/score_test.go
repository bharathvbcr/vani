package digest

import (
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// The digest orders by jobinsight.Score, the ranker the Jobs list sorts by: a
// fresh strong fit leads a stale, high-coverage domain mismatch, which the old
// rank-only order put first.
func TestDigestOrdersByScore(t *testing.T) {
	old := rec("gh:a:0", posting.Digested, "First crawl", nil)
	old.FirstSeen = day.Add(-60 * 24 * time.Hour)

	stale := rec("gh:a:1", posting.Explained, "Account Executive", map[string]string{
		ledger.AnnRank: "95", ledger.AnnCoverage: "95",
		"triage.role_fit": "mismatch_domain", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
	})
	stale.FirstSeen = day.Add(-50 * 24 * time.Hour)
	stale.Posting.PostedAt = day.Add(-50 * 24 * time.Hour)

	fresh := rec("gh:a:2", posting.Explained, "Inference Engineer", map[string]string{
		ledger.AnnRank: "60", ledger.AnnCoverage: "60",
		"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
	})
	fresh.FirstSeen = day.Add(-24 * time.Hour)
	fresh.Posting.PostedAt = day.Add(-24 * time.Hour)

	unscored := rec("gh:a:3", posting.Explained, "Unscored", nil)
	unscored.FirstSeen = day.Add(-time.Hour)

	recs := []ledger.Record{old, stale, fresh, unscored}
	md, keys := RenderWith(recs, nil, day, Counts{}, Options{NewRolesMaxAge: -time.Second})
	want := []posting.Key{"gh:a:2", "gh:a:1", "gh:a:3"}
	if len(keys) != len(want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys %v, want %v", keys, want)
		}
	}
	// A posting DevPrism did not score is still "Not ranked", whatever its score.
	if i, j := strings.Index(md, "## Ranked roles (2)"), strings.Index(md, "## Not ranked (1)"); i < 0 || j < i {
		t.Errorf("headings:\n%s", md)
	}
	if sel := Select(recs, nil); len(sel) != 3 || sel[0].Key != "gh:a:2" {
		t.Errorf("Select order %v", sel)
	}
}

func TestDigestOptionsTargetAndHits(t *testing.T) {
	baseAnn := func() map[string]string {
		return map[string]string{
			ledger.AnnRank: "65", ledger.AnnCoverage: "65",
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.9",
		}
	}
	a := rec("gh:a:1", posting.Explained, "Generalist Engineer", baseAnn())
	a.FirstSeen = day.Add(-24 * time.Hour)
	a.Posting.PostedAt = day.Add(-24 * time.Hour)
	a.Posting.Description = "Work on internal business workflows."

	b := rec("gh:a:2", posting.Explained, "Go Inference Engineer", baseAnn())
	b.FirstSeen = day.Add(-24 * time.Hour)
	b.Posting.PostedAt = day.Add(-24 * time.Hour)
	b.Posting.Description = "Build LLM inference systems in Go on Kubernetes."

	recs := []ledger.Record{a, b}

	// Zero-value Options keeps keyword unknown (tie breaks by key: gh:a:1 before gh:a:2).
	_, keysZero, shownZero := RenderShown(recs, nil, day, Counts{}, Options{})
	if len(keysZero) != 2 || keysZero[0] != "gh:a:1" {
		t.Fatalf("zero options keys = %v, want [gh:a:1 gh:a:2]", keysZero)
	}
	for _, s := range shownZero {
		for _, f := range s.Result.Factors {
			if f.Name == "keyword" && f.Known {
				t.Errorf("%s: zero options keyword factor should be unknown, got %+v", s.Key, f)
			}
		}
	}

	// With Target and Hits wired, b outranks a and both record known keyword factors
	// (changing KnownMatch shrinkage and RelevanceKnown).
	tm, err := jobinsight.NewTargetMatcher(nil, "Go Kubernetes LLM inference", recs, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, keysKw, shownKw := RenderShown(recs, nil, day, Counts{}, Options{
		RankContext: &jobinsight.RankContext{
			Target: tm.HasTarget(),
			Hits:   tm.Hits,
		},
	})
	if len(keysKw) != 2 || keysKw[0] != "gh:a:2" || keysKw[1] != "gh:a:1" {
		t.Fatalf("keyword options keys = %v, want [gh:a:2 gh:a:1]", keysKw)
	}
	byKeyZero := map[posting.Key]Shown{}
	for _, s := range shownZero {
		byKeyZero[s.Key] = s
	}
	for _, s := range shownKw {
		var kwFactor *jobinsight.Factor
		for i := range s.Result.Factors {
			if s.Result.Factors[i].Name == "keyword" {
				kwFactor = &s.Result.Factors[i]
				break
			}
		}
		if kwFactor == nil || !kwFactor.Known {
			t.Fatalf("%s: expected known keyword factor, got %+v", s.Key, s.Result.Factors)
		}
		if s.Result.RelevanceKnown <= byKeyZero[s.Key].Result.RelevanceKnown {
			t.Errorf("%s: RelevanceKnown did not increase with Target+Hits: zero=%v kw=%v",
				s.Key, byKeyZero[s.Key].Result.RelevanceKnown, s.Result.RelevanceKnown)
		}
	}
	if !(shownKw[0].Result.Score > shownKw[1].Result.Score) {
		t.Errorf("expected keyword-matching role to score higher: %v vs %v", shownKw[0].Result.Score, shownKw[1].Result.Score)
	}
}

func TestNewScorerAppliesBelowStaffToEvictedBody(t *testing.T) {
	day := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	rules := []jobinsight.DropRule{
		{Slot: "seniority", Values: []string{"staff_plus"}},
	}
	ann := map[string]string{
		ledger.AnnCoverage:         "75",
		ledger.AnnRank:             "75",
		"triage.role_fit":          "strong_fit",
		"triage.role_fit.reading":  "answered",
		"triage.role_fit.p":        "0.92",
		"triage.role_fit.backend":  "d1-ultra",
		"triage.seniority":         "staff_plus",
		"triage.seniority.reading": "answered",
		"triage.seniority.p":       "0.95",
		"triage.seniority.backend": "d1-ultra",
	}
	hydrated := ledger.Record{
		Key:       "gh:a:staff",
		Status:    posting.Explained,
		FirstSeen: day.AddDate(0, 0, -1),
		Posting: posting.Posting{
			Key:         "gh:a:staff",
			Company:     "Acme",
			Title:       "Staff Software Engineer",
			Description: "Requires 3+ years of experience in Go.",
			PostedAt:    day.AddDate(0, 0, -1),
		},
		Annotations: ann,
	}
	evicted := hydrated
	evicted.Posting.Description = ""
	evicted.BodyEvicted = true

	// Hydrated record triggers expyears.BelowStaff ("mid", true) and avoids the staff_plus penalty.
	want := newScorer([]ledger.Record{hydrated}, nil, day, Options{RankContext: &jobinsight.RankContext{DropRules: rules}}).score(hydrated)

	// Without BelowStaff, the evicted record cannot inspect its description and takes the penalty.
	withoutHook := newScorer([]ledger.Record{evicted}, nil, day, Options{RankContext: &jobinsight.RankContext{DropRules: rules}}).score(evicted)
	if !(want.Score > withoutHook.Score) {
		t.Fatalf("expected hydrated score (%v) > evicted without BelowStaff (%v)", want.Score, withoutHook.Score)
	}

	// With BelowStaff wired, the evicted record matches the hydrated score exactly.
	withHook := newScorer([]ledger.Record{evicted}, nil, day, Options{RankContext: &jobinsight.RankContext{
		DropRules: rules,
		BelowStaff: func(r ledger.Record) (string, bool) {
			if r.Key == evicted.Key {
				return "mid", true
			}
			return "", false
		},
	}}).score(evicted)
	if withHook.Score != want.Score || withHook.Relevance != want.Relevance {
		t.Fatalf("evicted with BelowStaff = (score=%v rel=%v), want hydrated (score=%v rel=%v)",
			withHook.Score, withHook.Relevance, want.Score, want.Relevance)
	}
}
