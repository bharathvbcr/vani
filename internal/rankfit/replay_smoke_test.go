package rankfit

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/feedback"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestSyntheticReplaySmoke is a minimal offline CI smoke test that exercises
// the full replay pipeline end-to-end:
//
//	rankfit.Targets -> rankfit.Fit -> rankfit.File.Apply -> eval.BuildRelevance
//
// It uses strictly synthetic data (zero owner state or PII) to guard API wiring
// across internal/rankfit, internal/jobinsight, and internal/eval.
func TestSyntheticReplaySmoke(t *testing.T) {
	const total = 160 // >= MinJudged (150) so Fit runs without NotRunError
	base := jobinsight.DefaultWeights()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	labels := make(map[posting.Key]eval.Entry, total)
	recs := make([]ledger.Record, 0, total)
	inputsByKey := make(map[posting.Key]jobinsight.Inputs, total)
	var impressions []feedback.Impression
	marksMap := make(map[posting.Key]marks.Entry)

	for i := 0; i < total; i++ {
		key := posting.Key(fmt.Sprintf("syn:smoke:%03d", i))
		// Deterministic synthetic signal: high semantic + strong_fit correlates
		// with would_apply="yes"; weak signal correlates with "no".
		want := i%3 == 0
		maybe := i%3 == 1
		verdict := "no"
		fitVal := "adjacent"
		fitP := 0.35
		sem := 0.25
		cov := 35.0
		age := 18
		if want {
			verdict = "yes"
			fitVal = "strong_fit"
			fitP = 0.88
			sem = 0.86
			cov = 85.0
			age = 2
		} else if maybe {
			verdict = "maybe"
			fitVal = "partial_fit"
			fitP = 0.62
			sem = 0.58
			cov = 60.0
			age = 7
		}

		source := fmt.Sprintf("decile:%d", (i%10)+1)
		pSelect := 0.1
		if i%10 == 9 {
			source = "dropped:role_fit"
			pSelect = 0.05
		}
		labels[key] = eval.Entry{
			V:         eval.SchemaVersion,
			Key:       key,
			Labels:    map[string]string{eval.WouldApply: verdict},
			LabeledAt: now.Add(-time.Hour),
			Source:    source,
			PSelect:   pSelect,
		}

		in := jobinsight.Inputs{
			RoleFit: jobinsight.Slot{
				Value:    fitVal,
				Answered: true,
				P:        fitP,
				HasP:     true,
				Backend:  "synthetic-backend",
			},
			Coverage:    cov,
			HasCoverage: true,
			Semantic:    sem,
			HasSemantic: true,
			AgeKnown:    true,
			AgeDays:     age,
			Target:      true,
			TitleHits:   map[bool]int{true: 2, false: 0}[want],
			BodyHits:    map[bool]int{true: 5, false: 1}[want],
		}
		inputsByKey[key] = in
		recs = append(recs, ledger.Record{
			Key: key,
			Annotations: map[string]string{
				ledger.AnnTriagePrefix + "role_fit":                                 fitVal,
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend: "synthetic-backend",
				ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixP:       fmt.Sprintf("%.4f", fitP),
			},
		})
	}

	// Add one marked and one passed-impression posting to exercise all target branches.
	markKey := posting.Key("syn:smoke:mark01")
	marksMap[markKey] = marks.Entry{Mark: marks.Saved, MarkedAt: now.Add(-2 * time.Hour)}
	inputsByKey[markKey] = jobinsight.Inputs{
		RoleFit:     jobinsight.Slot{Value: "strong_fit", Answered: true, P: 0.90, HasP: true, Backend: "synthetic-backend"},
		HasSemantic: true, Semantic: 0.90, AgeKnown: true, AgeDays: 1,
	}
	passKey := posting.Key("syn:smoke:pass01")
	impressions = append(impressions, feedback.Impression{
		Key:     passKey,
		Surface: feedback.SurfaceDigest,
		At:      now.Add(-3 * time.Hour),
	})
	inputsByKey[passKey] = jobinsight.Inputs{
		RoleFit:     jobinsight.Slot{Value: "adjacent", Answered: true, P: 0.30, HasP: true, Backend: "synthetic-backend"},
		HasSemantic: true, Semantic: 0.20, AgeKnown: true, AgeDays: 15,
	}

	// 1. rankfit.Targets
	targets, tc, err := Targets(labels, impressions, marksMap)
	if err != nil {
		t.Fatalf("Targets: %v", err)
	}
	if tc.Judged() != total {
		t.Fatalf("Targets Judged = %d, want %d", tc.Judged(), total)
	}
	if tc.Saved != 1 || tc.Passed != 1 {
		t.Fatalf("Targets Saved=%d Passed=%d, want 1 and 1", tc.Saved, tc.Passed)
	}

	// 2. Build items and call rankfit.Fit
	items := make([]Item, 0, len(targets))
	for key, tgt := range targets {
		in := inputsByKey[key]
		res := jobinsight.ScoreWith(in, base)
		it, err := ItemFrom(string(key), res, tgt)
		if err != nil {
			t.Fatalf("ItemFrom(%s): %v", key, err)
		}
		items = append(items, it)
	}
	fitRes, err := Fit(items, base, Options{Seed: 1, HoldoutPct: 20})
	if err != nil {
		t.Fatalf("Fit: %v", err)
	}
	if fitRes.HeldOutPairs == 0 {
		t.Fatalf("Fit produced 0 held-out pairs")
	}

	// 3. Apply fitted shares through rankfit.File.Apply
	fittedShares := fitRes.Shares
	rfFile := File{
		V:        FileVersion,
		FittedAt: now,
		Shares:   &fittedShares,
	}
	applied := rfFile.Apply(base)
	if applied.Fit != fittedShares.Fit || applied.Semantic != fittedShares.Semantic {
		t.Fatalf("File.Apply did not overlay fitted shares: got fit=%v sem=%v, want fit=%v sem=%v",
			applied.Fit, applied.Semantic, fittedShares.Fit, fittedShares.Semantic)
	}

	// 4. Score with applied weights and evaluate via eval.BuildRelevance
	type scoredKey struct {
		key posting.Key
		pri float64
		rel float64
	}
	ranked := make([]scoredKey, 0, len(recs))
	for _, r := range recs {
		sc := jobinsight.ScoreWith(inputsByKey[r.Key], applied)
		ranked = append(ranked, scoredKey{key: r.Key, pri: sc.Score, rel: sc.Relevance})
	}
	slices.SortFunc(ranked, func(a, b scoredKey) int {
		if c := cmp.Compare(b.pri, a.pri); c != 0 {
			return c
		}
		if c := cmp.Compare(b.rel, a.rel); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	orderedKeys := make([]posting.Key, len(ranked))
	for i, rk := range ranked {
		orderedKeys[i] = rk.key
	}

	rel := eval.BuildRelevance(
		labels,
		recs,
		[]eval.Ordering{{Name: "Priority", Keys: orderedKeys}},
		eval.DefaultPrecisionKs,
		eval.Names{},
	)
	if rel.Judged != total {
		t.Fatalf("BuildRelevance Judged = %d, want %d", rel.Judged, total)
	}
	if len(rel.Precision) != len(eval.DefaultPrecisionKs) {
		t.Fatalf("BuildRelevance Precision rows = %d, want %d", len(rel.Precision), len(eval.DefaultPrecisionKs))
	}
	for _, pr := range rel.Precision {
		if pr.N == 0 {
			t.Errorf("Precision@%d has N=0", pr.K)
		}
	}
	if len(rel.Backends) != 1 {
		t.Fatalf("BuildRelevance Backends = %d, want 1", len(rel.Backends))
	}
	brier, ok := rel.Backends[0].Brier()
	if !ok || math.IsNaN(brier) || math.IsInf(brier, 0) || brier < 0 || brier > 1 {
		t.Fatalf("BuildRelevance Brier = (%v, %v), want finite in [0, 1]", brier, ok)
	}
}
