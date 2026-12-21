package main

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobfacts"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestAdvancePlanKindInboxMatchesKindRun verifies that kindInbox and kindRun
// produce identical queue order when given identical records, marks, semantic
// scores, target summary, age-neutral employers, and advance_us_first setting.
func TestAdvancePlanKindInboxMatchesKindRun(t *testing.T) {
	fixedNow(t)
	for _, usFirst := range []bool{false, true} {
		name := "us_first_off"
		if usFirst {
			name = "us_first_on"
		}
		t.Run(name, func(t *testing.T) {
			cfgPath, state := semanticSetup(t)
			cfg := loadCfg(t, cfgPath)
			cfg.AdvanceUSFirst = usFirst
			cfg.TargetSummary = "Senior Go Kubernetes LLM inference engineer"
			cfg.AgeNeutralCompanies = []string{"NeutralCo"}
			cfg.TitleSignals = config.TitleSignals{
				Include: []string{"Inference"},
				Exclude: []string{"Sales"},
			}

			r1 := semRec("gh:a:1-plain", "Software Engineer", salesDesc)
			r1.Posting.Company = "BetaCo"
			r1.Posting.Location = "San Francisco, CA, US"

			r2 := semRec("gh:a:2-kw-sem", "Systems Engineer", "Build Go Kubernetes LLM inference runtime services in production.")
			r2.Posting.Company = "LikedCo"
			r2.Posting.Location = "London, UK"

			r3 := semRec("gh:a:3-neutral", "Backend Engineer", infraDesc+" Undated.")
			r3.Posting.Company = "NeutralCo"
			r3.Posting.Location = "New York, NY, US"
			r3.Posting.PostedAt = time.Time{}

			r4 := semRec("gh:a:4-excl", "Sales Engineer", infraDesc+" Sales.")
			r4.Posting.Company = "Acme"
			r4.Posting.Location = "Seattle, WA, US"

			all := []ledger.Record{r1, r2, r3, r4}
			var savedKeys []posting.Key
			for i := 0; i < 4; i++ {
				h := semRec("gh:liked:hist"+string(rune('0'+i)), "Prior Role", "Prior.")
				h.Status = posting.Dead
				h.Posting.Company = "LikedCo"
				all = append(all, h)
				savedKeys = append(savedKeys, h.Key)
			}
			seedSavedCompanyMarks(t, state, savedKeys...)
			if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(all[:4]), 10); rep.Scored != 4 {
				t.Fatalf("warm setup: %+v", rep)
			}

			w := newWired(cfg, state, io.Discard)
			runPlan := w.advancePlan(kindRun, pipeline.DropPolicy{}, nil)
			inboxPlan := w.advancePlan(kindInbox, pipeline.DropPolicy{}, nil)

			todoRun := slices.Clone(all[:4])
			todoInbox := slices.Clone(all[:4])
			runPlan.Order(todoRun, all)
			inboxPlan.Order(todoInbox, all)

			gotRun := keysOf(todoRun)
			gotInbox := keysOf(todoInbox)
			if !slices.Equal(gotInbox, gotRun) {
				t.Fatalf("kindInbox order %v != kindRun order %v", gotInbox, gotRun)
			}
			// Verify kindInbox actually used RankContext signals rather than plain arrival/title order.
			if !usFirst && gotInbox[0] != "gh:a:2-kw-sem" {
				t.Errorf("expected strong semantic+keyword+liked posting first when usFirst=false, got %v", gotInbox)
			}
			if usFirst && gotInbox[len(gotInbox)-1] != "gh:a:4-excl" {
				t.Errorf("expected excluded title last when usFirst=true, got %v", gotInbox)
			}
		})
	}
}

// TestOrderAdvanceDoesNotDoubleCountTitleSignals verifies that when scoreOrder
// is active via withRankContext, orderAdvance orders by rc.OrderOf(r).Score
// without sorting by a separate TitleSignals bucket ahead of Score, while
// retaining rank sorting when scoreOrder is false and keeping the x.rank < 0
// excluded-title partition when usFirst is true.
func TestOrderAdvanceDoesNotDoubleCountTitleSignals(t *testing.T) {
	fixedNow(t)
	cfg := config.Config{
		TitleSignals: config.TitleSignals{
			Include: []string{"Inference"},
			Exclude: []string{"Sales"},
		},
	}
	w := &wired{cfg: cfg, stateDir: t.TempDir()}
	titleRank := w.titleRank()

	// titleMatch has a +1 TitleSignals match but weak coverage and poor role_fit.
	titleMatch := semRec("gh:a:title-match", "Inference Engineer", "Generic description.")
	titleMatch.Status = posting.Scored
	titleMatch.Posting.Location = "San Francisco, CA, US"
	titleMatch.Annotations = map[string]string{
		ledger.AnnCoverage:        "15",
		"triage.role_fit":         "adjacent",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		"triage.role_fit.backend": "d1-ultra",
	}

	// strongScore has neutral title rank (0) but strong role_fit and high coverage,
	// so rc.OrderOf(strongScore).Score > rc.OrderOf(titleMatch).Score.
	strongScore := semRec("gh:a:strong-score", "Software Engineer", infraDesc)
	strongScore.Status = posting.Scored
	strongScore.Posting.Location = "New York, NY, US"
	strongScore.Annotations = map[string]string{
		ledger.AnnCoverage:        "95",
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		"triage.role_fit.backend": "d1-ultra",
	}

	// excluded has rank < 0 and US location.
	excluded := semRec("gh:a:excluded", "Sales Engineer", infraDesc)
	excluded.Status = posting.Scored
	excluded.Posting.Location = "Seattle, WA, US"
	excluded.Annotations = strongScore.Annotations

	recs := []ledger.Record{titleMatch, strongScore}
	built := newRankContext(cfg, w.stateDir, recs, nil, rankContextOpts{})
	if !(built.rc.OrderOf(strongScore).Score > built.rc.OrderOf(titleMatch).Score) {
		t.Fatalf("precondition failed: strongScore (%v) must outscore titleMatch (%v)",
			built.rc.OrderOf(strongScore).Score, built.rc.OrderOf(titleMatch).Score)
	}

	// With withRankContext (scoreOrder == true), strongScore leads despite lower title rank.
	todoScored := slices.Clone(recs)
	orderAdvance(todoScored, recs, titleRank, withRankContext(built.rc))
	if got := keysOf(todoScored); !slices.Equal(got, []string{"gh:a:strong-score", "gh:a:title-match"}) {
		t.Fatalf("scoreOrder=true double-counted TitleSignals: got %v, want [gh:a:strong-score gh:a:title-match]", got)
	}

	// Without scoreOrder, titleRank still leads.
	todoPlain := slices.Clone(recs)
	orderAdvance(todoPlain, recs, titleRank)
	if got := keysOf(todoPlain); !slices.Equal(got, []string{"gh:a:title-match", "gh:a:strong-score"}) {
		t.Fatalf("scoreOrder=false should still sort by title rank: got %v", got)
	}

	// With usFirst=true and scoreOrder=true, excluded title (rank < 0) still goes last
	// even if it has US location and high Score, while non-excluded US postings order by Score.
	nonUS := strongScore
	nonUS.Key = "gh:a:non-us"
	nonUS.Posting.Key = nonUS.Key
	nonUS.Posting.Location = "London, UK"

	allUS := []ledger.Record{excluded, titleMatch, nonUS, strongScore}
	todoUS := slices.Clone(allUS)
	orderAdvance(todoUS, allUS, titleRank, withRankContext(built.rc), withUSFirst(true))
	wantUS := []string{"gh:a:strong-score", "gh:a:title-match", "gh:a:non-us", "gh:a:excluded"}
	if got := keysOf(todoUS); !slices.Equal(got, wantUS) {
		t.Fatalf("usFirst+scoreOrder = %v, want %v", got, wantUS)
	}
}

// TestAdvanceOrderAndWarmOrderForPopulateTargetHitsAndBelowStaff verifies that
// advanceOrder and warmOrderFor populate Target, Hits, and BelowStaff via
// newRankContext when cfg.TargetSummary is configured.
func TestAdvanceOrderAndWarmOrderForPopulateTargetHitsAndBelowStaff(t *testing.T) {
	fixedNow(t)
	state := t.TempDir()
	cfg := config.Default()
	cfg.TargetSummary = "Senior Go Kubernetes LLM inference engineer"

	matchRec := semRec("gh:a:match", "Go Inference Engineer", "Build Kubernetes LLM services. Requires 3+ years of experience in Go.")
	matchRec.Posting.Company = "Acme"
	otherRec := semRec("gh:a:other", "Product Designer", "Design mobile workflows and Figma prototypes.")
	otherRec.Posting.Company = "Beta"
	all := []ledger.Record{otherRec, matchRec}

	w := newWired(cfg, state, io.Discard)
	advSet := settingsOf([]orderOption{w.advanceOrderFor(all)})
	warmSet := settingsOf(warmOrderFor(cfg, state, all, nil, nil))

	for name, set := range map[string]orderSettings{"advanceOrder": advSet, "warmOrderFor": warmSet} {
		if !set.target {
			t.Errorf("%s: Target = false, want true", name)
		}
		if set.hits == nil {
			t.Fatalf("%s: Hits = nil, want non-nil", name)
		}
		th, bh := set.hits(matchRec)
		if th == 0 || bh == 0 {
			t.Errorf("%s: Hits(matchRec) = (%d, %d), want both > 0", name, th, bh)
		}
		if set.belowStaff == nil {
			t.Fatalf("%s: BelowStaff = nil, want non-nil", name)
		}
		if lvl, ok := set.belowStaff(matchRec); !ok || lvl == "" {
			t.Errorf("%s: BelowStaff(matchRec) = (%q, %v), want non-empty true", name, lvl, ok)
		}
	}

	// Blank TargetSummary leaves Target=false and Hits=nil while still wiring BelowStaff.
	blankCfg := config.Default()
	blankCfg.TargetSummary = "   "
	blankSet := settingsOf(warmOrderFor(blankCfg, state, all, nil, nil))
	if blankSet.target || blankSet.hits != nil {
		t.Errorf("blank TargetSummary: Target=%v Hits!=nil=%v, want false/nil", blankSet.target, blankSet.hits != nil)
	}
	if blankSet.belowStaff == nil {
		t.Error("blank TargetSummary: BelowStaff = nil, want non-nil")
	}
}

// TestDigestOptionsBelowStaffMatchesVaniJobsForEvictedBodies verifies that
// digestOptions wires BelowStaff from stored jobfacts so evicted-body records
// receive the exact same score in the digest as in `vani jobs`.
func TestDigestOptionsBelowStaffMatchesVaniJobsForEvictedBodies(t *testing.T) {
	fixedNow(t)
	state := t.TempDir()
	cfg := config.Default()
	cfg.TargetSummary = "Senior Go Kubernetes engineer"
	cfg.DropRules = []config.DropRule{
		{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9},
	}

	at := now()
	p := posting.Posting{
		Key:         "gh:acme:staff1",
		ATS:         "gh",
		Company:     "Acme",
		Title:       "Staff Go Engineer",
		Description: "Build Kubernetes systems in Go. Requires 3+ years of experience in Go.",
		PostedAt:    at.AddDate(0, 0, -1),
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

	// Write the posting to a real ledger and persist its jobfacts store.
	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(context.Background(), ledger.Event{
		V: 1, At: at.Add(-time.Hour), Key: p.Key, Status: posting.Explained, Posting: &p, Annotations: ann,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	v, err := jobinsight.Default()
	if err != nil {
		t.Fatal(err)
	}
	rd, err := ledger.OpenReader(filepath.Join(state, "ledger"), ledger.ReaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	fp, ok := rd.BodyFP(p.Key)
	if !ok {
		t.Fatal("missing BodyFP in ledger reader")
	}
	store := jobfacts.Open(filepath.Join(state, "readmodel", "jobfacts"), jobfacts.Version(v))
	facts := jobfacts.Derive(v, p)
	if facts.StaffLevel == "" {
		t.Fatal("expected non-empty StaffLevel from jobfacts.Derive")
	}
	store.Put(p.Key, jobfacts.InputOf(p, fp), facts)
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}

	// Build an evicted-body record as the lean reader returns.
	evicted := ledger.Record{
		Key:         p.Key,
		Status:      posting.Explained,
		FirstSeen:   at.Add(-time.Hour),
		Posting:     p,
		Annotations: ann,
		BodyEvicted: true,
	}
	evicted.Posting.Description = ""

	// 1. Score via `vani jobs` (newInsightWith with stored textFacts).
	tf := &textFacts{m: map[posting.Key]jobfacts.Facts{p.Key: facts}}
	in, err := newInsightWith(cfg, nil, state, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: []ledger.Record{evicted}}, nil, map[posting.Key]marks.Entry{}, "", tf, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	jobsRes := in.rc.ScoreOf(evicted)

	// 2. Score via digestOptions (matching what digest.newScorer builds) and verify
	//    it matches `vani jobs` exactly on the evicted-body record.
	dopts, warn := digestOptions(cfg, state)
	if warn != "" {
		t.Fatalf("digestOptions warning: %s", warn)
	}
	if dopts.BelowStaff == nil {
		t.Fatal("digestOptions.BelowStaff is nil")
	}
	if lvl, ok := dopts.BelowStaff(evicted); !ok || lvl != facts.StaffLevel {
		t.Fatalf("digestOptions.BelowStaff(evicted) = (%q, %v), want (%q, true)", lvl, ok, facts.StaffLevel)
	}
	dopts.Target = in.rc.Target
	dopts.Hits = in.rc.Hits

	digRC := jobinsight.NewRankContext([]ledger.Record{evicted}, nil, at)
	digRC.Semantic, digRC.DropRules, digRC.TitleRank = dopts.Semantic, dopts.Rules, dopts.TitleRank
	digRC.AgeNeutral, digRC.KBMatch = dopts.AgeNeutral, dopts.KBMatch
	digRC.Target, digRC.Hits = dopts.Target, dopts.Hits
	digRC.BelowStaff = dopts.BelowStaff
	digRC.HalfLifeDays, digRC.Weights = dopts.HalfLifeDays, dopts.Weights
	digRC.EscalateBelowP, digRC.Manual = dopts.EscalateBelowP, dopts.Manual

	digRes := digRC.ScoreOf(evicted)
	if digRes.Score != jobsRes.Score || digRes.Relevance != jobsRes.Relevance {
		t.Fatalf("digest score/relevance (%v, %v) != vani jobs (%v, %v)",
			digRes.Score, digRes.Relevance, jobsRes.Score, jobsRes.Relevance)
	}

	// Verify digest.RenderShown orders an evicted below-staff-spared posting ahead
	// of an otherwise identical evicted posting that keeps the staff_plus penalty.
	penalized := evicted
	penalized.Key = "gh:acme:staff2"
	penalized.Posting.Key = penalized.Key
	_, keys, _ := digest.RenderShown([]ledger.Record{penalized, evicted}, nil, at, digest.Counts{}, dopts)
	if !slices.Equal(keys, []posting.Key{evicted.Key, penalized.Key}) {
		t.Fatalf("digest.RenderShown order = %v, want [%s %s]", keys, evicted.Key, penalized.Key)
	}
}
