package main

import (
	"context"
	"io"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
	"github.com/bharathvbcr/Vani/internal/decide/kbmatch"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/manualtriage"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/rankfit"
)

// TestScoringParityCrossWorkflow feeds one shared fixture ledger exercising
// every RankContext signal (Target/Hits, BelowStaff, Semantic, KBMatch, Manual,
// DropRules, TitleRank, AgeNeutral, EscalateBelowP, HalfLifeDays, Weights, and
// Marks) through run-once, inbox, warm, digest, jobs list, and prefilter,
// asserting identical scores, identical advance ordering, and complete signal
// coverage across every workflow.
func TestScoringParityCrossWorkflow(t *testing.T) {
	fixedNow(t)

	cfgPath, state := semanticSetup(t)
	cfg := loadCfg(t, cfgPath)
	cfg.TargetSummary = "Staff Distributed Systems Engineer — Kubernetes, Go, consensus"
	cfg.AgeNeutralCompanies = []string{"EvergreenCo"}
	cfg.TitleSignals = config.TitleSignals{
		Include: []string{"Staff"},
		Exclude: []string{"Intern"},
	}
	cfg.DropRules = []config.DropRule{
		{Slot: "role_fit", Values: []string{"weak_fit"}, MinOpenRouterProb: 0.8},
	}
	belowP := 0.85
	cfg.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &belowP}

	shares := &rankfit.Shares{
		Fit: 0.30, Coverage: 0.15, Semantic: 0.20, Keyword: 0.10, Title: 0.10, Employer: 0.05, KBMatch: 0.10,
	}
	cal := map[string]jobinsight.Calibration{
		"d1-ultra": {A: 2.0, B: -0.2},
	}
	cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "weights.json", shares, cal)

	at := now()
	// Shared company boilerplate so TargetMatcher learns and strips it over the snapshot.
	boiler := "Equal opportunity employer committed to global inclusion and benefits."

	mkRec := func(key, company, title, desc string, status posting.Status, postedAgoDays int, ann map[string]string) ledger.Record {
		r := ledger.Record{
			Key:       posting.Key(key),
			Status:    status,
			FirstSeen: at.Add(-2 * time.Hour),
			Posting: posting.Posting{
				Key:         posting.Key(key),
				Company:     company,
				Title:       title,
				Location:    "San Francisco, CA",
				Description: desc + "\n" + boiler,
				URL:         "https://example.com/" + key,
			},
			Annotations: ann,
		}
		if postedAgoDays > 0 {
			r.Posting.PostedAt = at.AddDate(0, 0, -postedAgoDays)
		}
		return r
	}

	// 1. Strong distributed systems role (no "Staff" in title, high semantic + keyword + kb_match).
	rDist := mkRec("gh:acme:dist", "AcmeCo", "Distributed Systems Engineer",
		"Design distributed consensus and Kubernetes control planes in Go. 8+ years of experience building scalable services.",
		posting.Explained, 2, map[string]string{
			ledger.AnnCoverage:          "82",
			ledger.AnnRank:              "82",
			"triage.role_fit":           "strong_fit",
			"triage.role_fit.reading":   "answered",
			"triage.role_fit.p":         "0.92",
			"triage.role_fit.backend":   "d1-ultra",
			"triage.domain_fit":         "strong_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.p":       "0.90",
			"triage.domain_fit.backend": "d1-ultra",
		})

	// 2. Staff title role with BelowStaff contradiction ("2+ years" vs level=staff).
	rBelow := mkRec("gh:beta:below", "BetaCo", "Staff Platform Engineer",
		"Build internal tooling. Requirements: 2+ years of experience in Python and web apps.",
		posting.Explained, 2, map[string]string{
			ledger.AnnCoverage:        "60",
			ledger.AnnRank:            "60",
			"triage.role_fit":         "partial_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.88",
			"triage.role_fit.backend": "d1-ultra",
			"triage.level":            "staff",
			"triage.level.reading":    "answered",
			"triage.level.p":          "0.90",
			"triage.level.backend":    "d1-ultra",
		})

	// 3. Undated AgeNeutralCo role whose raw triage is weak_fit but Manual overrides to strong_fit.
	rManual := mkRec("gh:ever:manual", "EvergreenCo", "Principal Systems Engineer",
		"Own core Go and Kubernetes storage systems and consensus protocols.",
		posting.Explained, 0, map[string]string{
			ledger.AnnCoverage:        "75",
			ledger.AnnRank:            "75",
			"triage.role_fit":         "weak_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.91",
			"triage.role_fit.backend": "d1-ultra",
		})

	// 4. Saved sibling at AcmeCo so Marks / Company lift is active.
	rSaved := mkRec("gh:acme:saved", "AcmeCo", "Staff Infrastructure Engineer",
		"Operate Kubernetes clusters in production using Go.",
		posting.Digested, 4, map[string]string{
			ledger.AnnCoverage:        "70",
			ledger.AnnRank:            "70",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		})

	// 5. Excluded Intern role (rank < 0) with strong signals; must partition last in advance.
	rIntern := mkRec("gh:acme:intern", "AcmeCo", "Software Engineer Intern",
		"Kubernetes and Go distributed systems internship.",
		posting.Explained, 1, map[string]string{
			ledger.AnnCoverage:        "90",
			ledger.AnnRank:            "90",
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.95",
			"triage.role_fit.backend": "d1-ultra",
		})

	// 6-8. Prefilter false-drop candidates (excluded by title "Intern"):
	//   - rDropManual: raw weak_fit, Manual overrides role_fit -> strong_fit
	//   - rDropDomain: raw weak_fit, domain_fit -> strong_fit
	//   - rDropKB:     raw weak_fit, kb_match -> core
	//   - rDropTitle:  role_fit strong_fit from pipeline.TitleBackend (must NOT count as false drop)
	rDropManual := mkRec("gh:drop:manual", "DropCo", "Systems Intern",
		"Distributed systems and Go.",
		posting.Dropped, 2, map[string]string{
			"triage.role_fit":         "weak_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		})
	rDropDomain := mkRec("gh:drop:domain", "DropCo", "Kernel Intern",
		"Linux kernel and storage.",
		posting.Dropped, 2, map[string]string{
			"triage.role_fit":           "weak_fit",
			"triage.role_fit.reading":   "answered",
			"triage.role_fit.p":         "0.90",
			"triage.role_fit.backend":   "d1-ultra",
			"triage.domain_fit":         "strong_fit",
			"triage.domain_fit.reading": "answered",
			"triage.domain_fit.p":       "0.90",
			"triage.domain_fit.backend": "d1-ultra",
		})
	rDropKB := mkRec("gh:drop:kb", "DropCo", "Platform Intern",
		"Kubernetes operator development.",
		posting.Dropped, 2, map[string]string{
			"triage.role_fit":         "weak_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": "d1-ultra",
		})
	rDropTitle := mkRec("gh:drop:title", "DropCo", "Frontend Intern",
		"React UI components.",
		posting.Dropped, 2, map[string]string{
			"triage.role_fit":         "strong_fit",
			"triage.role_fit.reading": "answered",
			"triage.role_fit.p":       "0.90",
			"triage.role_fit.backend": pipeline.TitleBackend,
		})

	all := []ledger.Record{rDist, rBelow, rManual, rSaved, rIntern, rDropManual, rDropDomain, rDropKB, rDropTitle}

	// Seed Marks store.
	seedSavedCompanyMarks(t, state, rSaved.Key)
	mkEntries, err := marks.Read(marks.Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	mk := marksOnly(mkEntries)

	// Seed Semantic score cache.
	if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(all), len(all)+2); rep.Scored != len(all) {
		t.Fatalf("warmSemanticDocs scored=%d want %d (note=%q)", rep.Scored, len(all), rep.Note)
	}

	// Seed Manual readings store for rManual and rDropManual.
	for _, r := range []ledger.Record{rManual, rDropManual} {
		rd := manualtriage.Reading{
			Key:    r.Key,
			At:     at,
			Model:  "claude-sonnet-5-5",
			Text:   manualtriage.TextSHA256(r.Posting),
			Prompt: manualtriage.PromptSHA256("parity-test"),
			Slots: map[string]string{
				"role_fit":    "strong_fit",
				"seniority":   "mid",
				"sponsorship": "not_stated",
				"work_mode":   "remote",
			},
		}
		if err := manualtriage.Set(manualtriage.Dir(state), rd); err != nil {
			t.Fatalf("manualtriage.Set(%s): %v", r.Key, err)
		}
	}

	// Seed KBMatch store for rDist and rDropKB.
	prof, err := semanticProfile(context.Background(), cfg)
	if err != nil {
		t.Fatalf("semanticProfile: %v", err)
	}
	words, _, err := kbmatchWords(cfg, state, false, false)
	if err != nil {
		t.Fatalf("kbmatchWords: %v", err)
	}
	kbDig, err := kbmatch.DigestOf(prof, words)
	if err != nil {
		t.Fatalf("kbmatch.DigestOf: %v", err)
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		t.Fatalf("NormalizeSummary: %v", err)
	}
	kbStore := kbmatch.NewStore(filepath.Join(state, kbmatch.FileName))
	for _, r := range []ledger.Record{rDist, rDropKB} {
		if err := kbStore.Put(string(r.Key), kbmatch.Entry{
			Value: "core",
			P:     0.94,
			Model: "claude-sonnet-5-5",
			KB:    kbDig.SHA256,
			Text:  kbmatch.TextSHA256(r.Posting, summary, kbDig),
			At:    at,
		}); err != nil {
			t.Fatalf("kbStore.Put(%s): %v", r.Key, err)
		}
	}
	if err := kbStore.Save(); err != nil {
		t.Fatalf("kbStore.Save: %v", err)
	}

	// Reference RankContext from the unified scoringService.
	svc := newScoringService(cfg, state)
	ref := svc.rankContext(all, mk, rankContextOpts{IncludeSemantic: true})
	if ref.warningString() != "" {
		t.Fatalf("scoringService unexpected warning: %s", ref.warningString())
	}
	refNoSem := svc.rankContext(all, mk, rankContextOpts{IncludeSemantic: false})
	if refNoSem.warningString() != "" {
		t.Fatalf("scoringService(no-semantic) unexpected warning: %s", refNoSem.warningString())
	}

	// 1. `vani jobs` (newInsightFor) must match scoringService exactly.
	in, err := newInsightFor(cfg, nil, state, jobinsight.DefaultScoreHalfLifeDays, ledger.Snapshot{Records: all}, mkEntries)
	if err != nil {
		t.Fatalf("newInsightFor: %v", err)
	}
	for _, r := range []ledger.Record{rDist, rBelow, rManual, rSaved, rIntern} {
		got := in.rc.ScoreOf(r)
		want := ref.rc.ScoreOf(r)
		if math.Abs(got.Score-want.Score) > 1e-12 {
			t.Errorf("jobs list ScoreOf(%s) = %v, want %v (ref scoringService)", r.Key, got.Score, want.Score)
		}
		gotOrd := in.rc.OrderOf(r)
		wantOrd := ref.rc.OrderOf(r)
		if math.Abs(gotOrd.Score-wantOrd.Score) > 1e-12 {
			t.Errorf("jobs list OrderOf(%s) = %v, want %v (ref scoringService)", r.Key, gotOrd.Score, wantOrd.Score)
		}
	}

	// 2. `vani digest` (digestOptions + attachDigestTarget + RenderShown) must match scoringService exactly,
	// including BelowStaff on rBelow.
	digOpts, digWarn := digestOptions(cfg, state)
	if digWarn != "" {
		t.Fatalf("digestOptions warning: %s", digWarn)
	}
	if err := attachDigestTarget(&digOpts, cfg.TargetSummary, all, mk); err != nil {
		t.Fatalf("attachDigestTarget: %v", err)
	}
	if digOpts.RankContext == nil || digOpts.RankContext.BelowStaff == nil {
		t.Fatalf("digestOptions.RankContext missing BelowStaff")
	}
	_, _, shown := digest.RenderShown(all, mk, at, digest.Counts{}, digOpts)
	shownByKey := map[posting.Key]digest.Shown{}
	for _, sh := range shown {
		if sh.Section == digest.SectionRanked {
			shownByKey[sh.Key] = sh
		}
	}
	for _, r := range []ledger.Record{rDist, rBelow, rManual, rIntern} {
		sh, ok := shownByKey[r.Key]
		if !ok {
			t.Errorf("digest.RenderShown omitted expected ranked posting %s", r.Key)
			continue
		}
		want := ref.rc.ScoreOf(r)
		if math.Abs(sh.Result.Score-want.Score) > 1e-12 {
			t.Errorf("digest ScoreOf(%s) = %v, want %v (ref scoringService)", r.Key, sh.Result.Score, want.Score)
		}
	}

	// 3. `run-once` (kindRun) and `inbox` (kindInbox) must produce identical ordering
	// matching ref.rc.OrderOf(r).Score descending with excluded titles (rank < 0) partitioned last.
	liveSet := make([]ledger.Record, 0, 4)
	for _, r := range []ledger.Record{rIntern, rBelow, rManual, rDist} {
		cp := r
		cp.Status = posting.Live
		liveSet = append(liveSet, cp)
	}
	allLive := append(slices.Clone(liveSet), rSaved)
	// Recompute reference over allLive so FirstCrawl/Company/Target reflect the live snapshot.
	refLive := svc.rankContext(allLive, mk, rankContextOpts{IncludeSemantic: true})

	w := newWired(cfg, state, io.Discard)
	pol := dropPolicy(cfg, cfg.Decide.DecisionName())
	runPlan := w.advancePlan(kindRun, pol, nil)
	inboxPlan := w.advancePlan(kindInbox, pol, nil)

	todoRun := slices.Clone(liveSet)
	runPlan.Order(todoRun, allLive)
	todoInbox := slices.Clone(liveSet)
	inboxPlan.Order(todoInbox, allLive)

	runKeys := keysOf(todoRun)
	inboxKeys := keysOf(todoInbox)
	if !slices.Equal(runKeys, inboxKeys) {
		t.Fatalf("kindRun vs kindInbox order drift: run=%v inbox=%v", runKeys, inboxKeys)
	}
	// Excluded title (rIntern) must be last; non-excluded roles must be ordered by refLive.rc.OrderOf(r).Score descending.
	if runKeys[len(runKeys)-1] != string(rIntern.Key) {
		t.Errorf("excluded title %s should be partitioned last, got order %v", rIntern.Key, runKeys)
	}
	for i := 0; i < len(todoRun)-2; i++ {
		sa := refLive.rc.OrderOf(todoRun[i]).Score
		sb := refLive.rc.OrderOf(todoRun[i+1]).Score
		if sa < sb {
			t.Errorf("advance order not descending by ref OrderOf.Score: [%d]%s (%v) < [%d]%s (%v)",
				i, todoRun[i].Key, sa, i+1, todoRun[i+1].Key, sb)
		}
	}

	// 4. `warm` (warmOrderFor + warmRecords) must match scoringService(IncludeSemantic: false).
	warmTodo, warmScores := warmRecords(all, mk, warmOrderFor(cfg, state, all, mk, nil)...)
	if len(warmTodo) == 0 {
		t.Fatal("warmRecords returned empty slice")
	}
	for _, r := range []ledger.Record{rDist, rBelow, rManual, rSaved} {
		got, ok := warmScores[r.Key]
		if !ok {
			t.Errorf("warmRecords missing score for %s", r.Key)
			continue
		}
		want := refNoSem.rc.OrderOf(r).Score
		if math.Abs(got-want) > 1e-12 {
			t.Errorf("warm OrderOf(%s) = %v, want %v (ref scoringService no-semantic)", r.Key, got, want)
		}
	}

	// 5. `prefilter` (prefilterOf with shared RankContext) must report false drops from
	// role_fit (including Manual override), domain_fit, and kb_match, and ignore TitleBackend.
	prefilterPol := dropPolicy(config.Config{
		Exclude: config.Exclude{Titles: []string{"intern"}},
	}, cfg.Decide.DecisionName())
	rep := prefilterOf(all, prefilterPol, nil, pipeline.ReopenScope{}, &ref.rc)
	fitsByKey := map[posting.Key]prefilterRow{}
	for _, f := range rep.Fits {
		fitsByKey[f.Key] = f
	}
	if row, ok := fitsByKey[rDropManual.Key]; !ok || row.RoleFit != "strong_fit" {
		t.Errorf("prefilter missed manual role_fit false drop on %s: got %+v", rDropManual.Key, row)
	}
	if row, ok := fitsByKey[rDropDomain.Key]; !ok || row.DomainFit != "strong_fit" {
		t.Errorf("prefilter missed domain_fit false drop on %s: got %+v", rDropDomain.Key, row)
	}
	if row, ok := fitsByKey[rDropKB.Key]; !ok || row.KBMatch != "core" {
		t.Errorf("prefilter missed kb_match false drop on %s: got %+v", rDropKB.Key, row)
	}
	if _, ok := fitsByKey[rDropTitle.Key]; ok {
		t.Errorf("prefilter must not count TitleBackend reading as false drop on %s", rDropTitle.Key)
	}
	if rep.DomainFit["strong_fit"] < 1 {
		t.Errorf("prefilter DomainFit['strong_fit'] = %d, want >= 1", rep.DomainFit["strong_fit"])
	}
	if rep.KBMatch["core"] < 1 {
		t.Errorf("prefilter KBMatch['core'] = %d, want >= 1", rep.KBMatch["core"])
	}
}

// TestScoringParityNoTitleDoubleCounting verifies Requirement 5: when a
// RankContext is attached via withRankContext, orderAdvance counts TitleSignals
// once inside rc.OrderOf(r).Score (no duplicate cmp.Compare(y.rank, x.rank)
// bucketing), while keeping excluded titles (rank < 0) partitioned behind
// non-excluded postings.
func TestScoringParityNoTitleDoubleCounting(t *testing.T) {
	fixedNow(t)
	at := now()

	nonIncludeHigh := semRec("gh:a:noninc", "Distributed Systems Engineer", infraDesc)
	nonIncludeHigh.Annotations = map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		"triage.role_fit.backend": "d1-ultra",
	}
	includeLow := semRec("gh:a:inc", "Staff Engineer", salesDesc)
	includeLow.Annotations = map[string]string{
		"triage.role_fit":         "weak_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		"triage.role_fit.backend": "d1-ultra",
	}
	excludedHigh := semRec("gh:a:excl", "Software Engineer Intern", infraDesc)
	excludedHigh.Annotations = map[string]string{
		"triage.role_fit":         "strong_fit",
		"triage.role_fit.reading": "answered",
		"triage.role_fit.p":       "0.95",
		"triage.role_fit.backend": "d1-ultra",
	}
	all := []ledger.Record{includeLow, excludedHigh, nonIncludeHigh}

	titleRank := func(title string) int {
		low := strings.ToLower(title)
		if strings.Contains(low, "intern") {
			return -1
		}
		if strings.Contains(low, "staff") {
			return 1
		}
		return 0
	}
	postingRank := func(p posting.Posting) int { return titleRank(p.Title) }

	rc := jobinsight.NewRankContext(all, nil, at)
	rc.TitleRank = titleRank
	rc.Semantic = func(r ledger.Record) (float64, bool) {
		switch r.Key {
		case nonIncludeHigh.Key, excludedHigh.Key:
			return 0.92, true
		default:
			return 0.15, true
		}
	}

	if !(rc.OrderOf(nonIncludeHigh).Score > rc.OrderOf(includeLow).Score) {
		t.Fatalf("fixture sanity: nonIncludeHigh score (%v) must exceed includeLow score (%v)",
			rc.OrderOf(nonIncludeHigh).Score, rc.OrderOf(includeLow).Score)
	}

	todo := slices.Clone(all)
	orderAdvance(todo, all, postingRank, withRankContext(rc))
	want := []string{string(nonIncludeHigh.Key), string(includeLow.Key), string(excludedHigh.Key)}
	if got := keysOf(todo); !slices.Equal(got, want) {
		t.Fatalf("orderAdvance with RankContext = %v, want %v (no TitleSignals double-counting; excluded partitioned last)", got, want)
	}
}

// TestScoringParityNoDuplicatedRankContextFields enforces the structural
// contract that:
//  1. orderSettings and digest.Options carry *jobinsight.RankContext and
//     duplicate zero jobinsight.RankContext fields.
//  2. scoringService.rankContext populates every field of jobinsight.RankContext
//     when configured, so any future RankContext field omitted from the unified
//     scoring service fails CI immediately.
func TestScoringParityNoDuplicatedRankContextFields(t *testing.T) {
	fixedNow(t)

	rcType := reflect.TypeOf(jobinsight.RankContext{})
	rcPtrType := reflect.TypeOf((*jobinsight.RankContext)(nil))
	rcFields := map[string]bool{}
	for i := 0; i < rcType.NumField(); i++ {
		rcFields[strings.ToLower(rcType.Field(i).Name)] = true
	}

	checkNoDup := func(name string, typ reflect.Type) {
		t.Helper()
		hasCarrier := false
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if f.Type == rcPtrType {
				hasCarrier = true
				continue
			}
			if rcFields[strings.ToLower(f.Name)] {
				t.Errorf("%s duplicates jobinsight.RankContext field %q", name, f.Name)
			}
		}
		if !hasCarrier {
			t.Errorf("%s does not carry *jobinsight.RankContext", name)
		}
	}
	checkNoDup("orderSettings", reflect.TypeOf(orderSettings{}))
	checkNoDup("digest.Options", reflect.TypeOf(digest.Options{}))

	// Verify scoringService populates every single field of jobinsight.RankContext
	// when all signals are configured.
	cfgPath, state := semanticSetup(t)
	cfg := loadCfg(t, cfgPath)
	cfg.TargetSummary = "Staff Distributed Systems Engineer — Kubernetes, Go"
	cfg.AgeNeutralCompanies = []string{"EvergreenCo"}
	cfg.TitleSignals = config.TitleSignals{Include: []string{"Staff"}, Exclude: []string{"Intern"}}
	cfg.DropRules = []config.DropRule{{Slot: "role_fit", Values: []string{"weak_fit"}, MinOpenRouterProb: 0.8}}
	belowP := 0.85
	cfg.Decide.Escalate = &config.Escalate{Enabled: true, BelowP: &belowP}
	shares := &rankfit.Shares{
		Fit: 0.30, Coverage: 0.15, Semantic: 0.20, Keyword: 0.10, Title: 0.10, Employer: 0.05, KBMatch: 0.10,
	}
	cfg.RankWeightsFile = writeValidRankWeightsFile(t, t.TempDir(), "weights.json", shares, nil)

	at := now()
	r1 := semRec("gh:ever:1", "Staff Engineer", infraDesc)
	r1.Posting.Company = "EvergreenCo"
	r1.Posting.PostedAt = time.Time{} // undated so UndatedBoard is populated
	all := []ledger.Record{r1}
	for i := 2; i <= 10; i++ {
		r := semRec("gh:ever:"+string(rune('0'+i)), "Staff Engineer", infraDesc)
		r.Posting.Company = "EvergreenCo"
		r.Posting.PostedAt = time.Time{}
		all = append(all, r)
	}

	seedSavedCompanyMarks(t, state, r1.Key)
	mk := readMarksForRanking(state, nil)

	if rep := warmSemanticDocs(context.Background(), cfg, state, docsOf(all[:1]), 5); rep.Scored != 1 {
		t.Fatalf("warmSemanticDocs: %+v", rep)
	}
	if err := manualtriage.Set(manualtriage.Dir(state), manualtriage.Reading{
		Key: r1.Key, At: at, Model: "claude-sonnet-5-5",
		Text: manualtriage.TextSHA256(r1.Posting), Prompt: manualtriage.PromptSHA256("p"),
		Slots: map[string]string{"role_fit": "strong_fit", "seniority": "mid", "sponsorship": "not_stated", "work_mode": "remote"},
	}); err != nil {
		t.Fatal(err)
	}
	prof, err := semanticProfile(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	words, _, err := kbmatchWords(cfg, state, false, false)
	if err != nil {
		t.Fatal(err)
	}
	kbDig, err := kbmatch.DigestOf(prof, words)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := jdtriage.NormalizeSummary(cfg.TargetSummary)
	if err != nil {
		t.Fatal(err)
	}
	kbStore := kbmatch.NewStore(filepath.Join(state, kbmatch.FileName))
	if err := kbStore.Put(string(r1.Key), kbmatch.Entry{
		Value: "core", P: 0.9, Model: "claude-sonnet-5-5", KB: kbDig.SHA256,
		Text: kbmatch.TextSHA256(r1.Posting, summary, kbDig), At: at,
	}); err != nil {
		t.Fatal(err)
	}
	if err := kbStore.Save(); err != nil {
		t.Fatal(err)
	}

	built := newScoringService(cfg, state).rankContext(all, mk, rankContextOpts{IncludeSemantic: true})
	if built.warningString() != "" {
		t.Fatalf("scoringService warnings: %s", built.warningString())
	}

	v := reflect.ValueOf(built.rc)
	for i := 0; i < rcType.NumField(); i++ {
		f := rcType.Field(i)
		fv := v.Field(i)
		if fv.IsZero() {
			t.Errorf("scoringService.rankContext left jobinsight.RankContext.%s zero/nil", f.Name)
		}
	}
}
