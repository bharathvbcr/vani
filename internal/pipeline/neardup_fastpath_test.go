package pipeline

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/testutil/timelimit"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// referenceTitleMatches is an unoptimized brute-force reference implementation
// of titleMatchesBounded that scans every j < i without rank cutoffs,
// roleIndex fast paths, or scratch map reuse.
func referenceTitleMatches(a *dupRec, i int, recs []*dupRec, index map[titleToken][]int, roleIndex, normRoleIndex map[roleKey][]int) ([]dupMatch, bool) {
	count := func(words textsim.Set) map[int]int {
		shared := map[int]int{}
		for h := range words {
			for _, j := range index[titleToken{a.company, h}] {
				shared[j]++
			}
		}
		return shared
	}
	shared := count(a.title)
	var cut map[int]int
	if a.cutTitle != nil {
		cut = count(a.cutTitle)
		for j := range cut {
			if _, has := shared[j]; !has {
				shared[j] = 0
			}
		}
	}
	col := newCandidateCollector(a, recs, NearDupMaxCandidates, nil, false, true)
	for j, n := range shared {
		if j >= i || recs[j].rec.Key == a.rec.Key {
			continue
		}
		if a.subj == subjDigestedEmployer && (a.role != recs[j].role || a.loc != recs[j].loc) {
			continue
		}
		sim := 0.0
		if n > 0 {
			sim = float64(n) / float64(len(a.title)+len(recs[j].title)-n)
		}
		if cut != nil && (recs[j].tier == tierEmployer || isCrossBoard(a, recs[j])) {
			if cn := cut[j]; cn > 0 {
				sim = max(sim, float64(cn)/float64(len(a.cutTitle)+len(recs[j].title)-cn))
			}
		}
		if sim >= NearDupTitleMin {
			col.add(dupMatch{j: j, score: sim})
		}
	}
	if a.role != "" {
		for _, j := range roleIndex[roleKey{a.company, a.role}] {
			if j >= i {
				break
			}
			if _, exists := col.seen[j]; exists || recs[j].rec.Key == a.rec.Key {
				continue
			}
			if a.subj == subjDigestedEmployer && a.loc != recs[j].loc {
				continue
			}
			col.add(dupMatch{j: j, score: 0, exactRescue: true})
		}
	}
	if a.tier == tierJobBoard && a.normRole != "" {
		for _, j := range normRoleIndex[roleKey{a.company, a.normRole}] {
			if j >= i {
				break
			}
			if _, exists := col.seen[j]; exists || recs[j].rec.Key == a.rec.Key || recs[j].tier != tierEmployer {
				continue
			}
			col.add(dupMatch{j: j, score: 0})
		}
	}
	out, capped, _ := col.finish()
	return out, capped
}

func assertDupMatchesBitIdentical(t *testing.T, label string, got, want []dupMatch, gotCapped, wantCapped bool) {
	t.Helper()
	if gotCapped != wantCapped {
		t.Fatalf("%s: capped = %v, want %v", label, gotCapped, wantCapped)
	}
	if len(got) != len(want) {
		t.Fatalf("%s: len = %d, want %d\ngot:  %+v\nwant: %+v", label, len(got), len(want), got, want)
	}
	for k := range got {
		if got[k].j != want[k].j ||
			math.Float64bits(got[k].score) != math.Float64bits(want[k].score) ||
			got[k].exactRescue != want[k].exactRescue ||
			got[k].widen != want[k].widen ||
			got[k].excerpt != want[k].excerpt ||
			got[k].twoSided != want[k].twoSided {
			t.Fatalf("%s[%d]: got %+v (score bits %x), want %+v (score bits %x)",
				label, k, got[k], math.Float64bits(got[k].score), want[k], math.Float64bits(want[k].score))
		}
	}
}

func buildDupIndex(recs []*dupRec) (map[titleToken][]int, map[roleKey][]int, map[roleKey][]int) {
	index := map[titleToken][]int{}
	roleIndex := map[roleKey][]int{}
	normRoleIndex := map[roleKey][]int{}
	for i, a := range recs {
		if a.company == "" {
			continue
		}
		for h := range a.title {
			index[titleToken{a.company, h}] = append(index[titleToken{a.company, h}], i)
		}
		if a.role != "" {
			roleIndex[roleKey{a.company, a.role}] = append(roleIndex[roleKey{a.company, a.role}], i)
		}
		if a.tier == tierEmployer && a.normRole != "" {
			normRoleIndex[roleKey{a.company, a.normRole}] = append(normRoleIndex[roleKey{a.company, a.normRole}], i)
		}
	}
	return index, roleIndex, normRoleIndex
}

// TestTitleMatchesBruteForceParity compares the optimized titleMatchesBounded
// (both with reused titleMatchScratch and with nil scratch via titleMatches)
// against an unoptimized brute-force reference scan across subjOpen,
// subjDigestedBoard, and subjDigestedEmployer records, including duplicate
// keys, cutTitle, exactRescue, and NearDupMaxCandidates capping.
func TestTitleMatchesBruteForceParity(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	mkRec := func(k posting.Key, st posting.Status, co, title, loc string, at time.Time, cutTitleText string) *dupRec {
		p := posting.Posting{Key: k, ATS: k.ATS(), Company: co, Title: title, Location: loc}
		pl := parsePlace(p)
		tier := tierOfPosting(k, "")
		dr := &dupRec{
			rec:      ledger.Record{Key: k, Status: st, FirstSeen: at, Posting: p},
			company:  looseCompany(co),
			title:    textsim.TokenSet(looseTitleWords(title)),
			role:     roleTitle(title),
			normRole: normRoleTitle(title),
			loc:      pl.loose,
			pl:       pl,
			tier:     tier,
			subj:     subjectOf(st, tier),
		}
		if cutTitleText != "" {
			dr.cutTitle = textsim.TokenSet(looseTitleWords(cutTitleText))
		}
		return dr
	}

	var recs []*dupRec
	seq := 0
	nextTime := func() time.Time {
		seq++
		return base.Add(time.Duration(seq) * time.Minute)
	}

	// Create enough employer postings at Acme to trigger NearDupMaxCandidates capping
	// as well as exactRescue (both sub-threshold score and cap-rescued).
	for idx := range NearDupMaxCandidates + 15 {
		k := boardKey(t, "gh", fmt.Sprintf("emp-%d", idx))
		st := posting.Digested
		if idx%4 == 0 {
			st = posting.Live
		}
		loc := "Austin, TX"
		if idx%3 == 1 {
			loc = "Seattle, WA"
		}
		title := "Senior Software Engineer"
		if idx%5 == 0 {
			title = "Senior Software Engineer (Platform Team)"
		} else if idx%5 == 1 {
			title = "Senior Software Engineer II"
		} else if idx%5 == 2 {
			// Exact role match with different looseTitleWords due to bracketed content:
			// roleTitle keeps "(Cloud)" while looseTitleWords strips it.
			title = "Senior Software Engineer (Cloud Infrastructure)"
		}
		recs = append(recs, mkRec(k, st, "Acme", title, loc, nextTime(), ""))
	}

	// Add duplicate-key records (simulating a damaged ledger listing the same key twice).
	dupK := boardKey(t, "gh", "dup-key")
	recs = append(recs,
		mkRec(dupK, posting.Digested, "Acme", "Senior Software Engineer", "Austin, TX", nextTime(), ""),
		mkRec(dupK, posting.Digested, "Acme", "Senior Software Engineer", "Austin, TX", nextTime(), ""),
	)

	// Add records with cutTitle across employer and job board tiers.
	recs = append(recs,
		mkRec(boardKey(t, "gh", "cut-emp-1"), posting.Digested, "Acme", "Senior Software Engineer (Cloud Infrastructure", "Austin, TX", nextTime(), "Senior Software Engineer"),
		mkRec(boardKey(t, "gh", "cut-emp-2"), posting.Live, "Acme", "Senior Software Engineer (Platform", "Seattle, WA", nextTime(), "Senior Software Engineer"),
		mkRec(boardKey(t, "dc", "cut-board-1"), posting.Digested, "Acme", "Senior Software Engineer (Cloud", "Austin, TX", nextTime(), "Senior Software Engineer"),
		mkRec(boardKey(t, "dc", "board-open-1"), posting.Live, "Acme", "Sr. SWE", "United States", nextTime(), ""),
		mkRec(boardKey(t, "dc", "board-dig-1"), posting.Digested, "Acme", "Senior Software Engineer", "Austin, TX", nextTime(), ""),
	)

	// Add an employer posting whose roleTitle matches an earlier one with empty looseTitleWords
	// (only bracketed words) so sim == 0 < NearDupTitleMin triggers exactRescue via roleIndex.
	recs = append(recs,
		mkRec(boardKey(t, "gh", "bracket-1"), posting.Digested, "Acme", "(Principal Architect)", "Austin, TX", nextTime(), ""),
		mkRec(boardKey(t, "gh", "bracket-2"), posting.Digested, "Acme", "(Principal Architect)", "Austin, TX", nextTime(), ""),
		mkRec(boardKey(t, "gh", "bracket-3"), posting.Live, "Acme", "(Principal Architect)", "Austin, TX", nextTime(), ""),
	)

	slices.SortFunc(recs, nearDupRank)
	index, roleIndex, normRoleIndex := buildDupIndex(recs)

	var scratch titleMatchScratch
	for i, a := range recs {
		want, wantCapped := referenceTitleMatches(a, i, recs, index, roleIndex, normRoleIndex)

		// With reused scratch.
		gotScratch, cappedScratch, ok := titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, normRoleIndex, nil, &scratch)
		if !ok {
			t.Fatalf("i=%d (%v): unexpected abort with scratch", i, a.subj)
		}
		assertDupMatchesBitIdentical(t, fmt.Sprintf("scratch i=%d subj=%d", i, a.subj), gotScratch, want, cappedScratch, wantCapped)

		// With nil scratch via titleMatches helper.
		gotNil, cappedNil := titleMatches(a, i, recs, index, roleIndex, normRoleIndex)
		assertDupMatchesBitIdentical(t, fmt.Sprintf("nil-scratch i=%d subj=%d", i, a.subj), gotNil, want, cappedNil, wantCapped)
	}
}

// TestNearDupRandomizedParity generates multi-company ledgers with varied
// roles, locations, tiers, statuses, and timestamps and asserts:
//  1. Every record's titleMatchesBoundedWithScratch output is bit-identical to
//     the brute-force reference scan (both with reused scratch and nil scratch).
//  2. AnnotateNearDuplicates produces bit-identical ledger events, annotations,
//     and NearDupReport fields across single-worker (nearDup.titleScratch) and
//     multi-worker pre-warm (per-goroutine scratch) runs.
func TestNearDupRandomizedParity(t *testing.T) {
	r := rand.New(rand.NewPCG(42, 99))
	companies := []string{"Alpha", "Beta Corp", "Gamma Systems", "Delta Labs", "Epsilon"}
	roles := []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Sr. SWE",
		"Staff Engineer (Backend)",
		"Data Scientist",
		"Product Manager (Growth)",
		"Site Reliability Engineer",
		"ML Engineer - Remote",
		"(Principal Architect)",
	}
	locs := []string{"Austin, TX", "Seattle, WA", "New York, NY", "United States", "Remote", "San Francisco, CA"}
	descs := []string{
		strings.Repeat("distributed systems backend golang storage replication consensus ", 12),
		strings.Repeat("machine learning pytorch inference training embeddings ranking ", 12),
		strings.Repeat("frontend typescript react accessibility design systems ", 12),
		strings.Repeat("product strategy roadmap analytics customer growth ", 12),
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	var ledgerRecs []ledger.Record
	for idx := range 320 {
		co := companies[r.IntN(len(companies))]
		title := roles[r.IntN(len(roles))]
		loc := locs[r.IntN(len(locs))]
		desc := descs[r.IntN(len(descs))]
		at := base.Add(time.Duration(r.IntN(500)) * time.Minute)

		var k posting.Key
		var err error
		if idx%4 == 0 {
			k, err = posting.DiceKey("dice", fmt.Sprintf("rand-%d", idx))
		} else {
			k, err = posting.GreenhouseKey(strings.ToLower(strings.Fields(co)[0]), fmt.Sprintf("rand-%d", idx))
		}
		if err != nil {
			t.Fatal(err)
		}
		st := posting.Digested
		if r.IntN(3) == 0 {
			st = posting.Live
		}
		ledgerRecs = append(ledgerRecs, ledger.Record{
			Key:       k,
			Status:    st,
			FirstSeen: at,
			Posting: posting.Posting{
				Key:         k,
				ATS:         k.ATS(),
				Company:     co,
				Title:       title,
				Location:    loc,
				Description: desc,
			},
		})
	}

	// 1. Check bit-identical titleMatches parity across every record.
	dupRecs := make([]*dupRec, len(ledgerRecs))
	for i, lr := range ledgerRecs {
		tier := tierOfPosting(lr.Key, lr.Posting.SourceHost)
		pl := parsePlace(lr.Posting)
		dupRecs[i] = &dupRec{
			rec:      lr,
			company:  looseCompany(lr.Posting.Company),
			title:    textsim.TokenSet(looseTitleWords(lr.Posting.Title)),
			role:     roleTitle(lr.Posting.Title),
			normRole: normRoleTitle(lr.Posting.Title),
			loc:      pl.loose,
			pl:       pl,
			tier:     tier,
			subj:     subjectOf(lr.Status, tier),
		}
		if lk := cutTitleLookup(lr.Key, lr.Posting.Title); lk != lr.Posting.Title {
			dupRecs[i].cutTitle = textsim.TokenSet(looseTitleWords(lk))
		}
	}
	slices.SortFunc(dupRecs, nearDupRank)
	index, roleIndex, normRoleIndex := buildDupIndex(dupRecs)

	var scratch titleMatchScratch
	for i, a := range dupRecs {
		want, wantCapped := referenceTitleMatches(a, i, dupRecs, index, roleIndex, normRoleIndex)
		got, gotCapped, ok := titleMatchesBoundedWithScratch(a, i, dupRecs, index, roleIndex, normRoleIndex, nil, &scratch)
		if !ok {
			t.Fatalf("i=%d: unexpected abort", i)
		}
		assertDupMatchesBitIdentical(t, fmt.Sprintf("rand i=%d", i), got, want, gotCapped, wantCapped)
	}

	// 2. Run AnnotateNearDuplicates under GOMAXPROCS(1) (no pre-warm, uses
	// nearDup.titleScratch) and GOMAXPROCS(4) (pre-warm workers with per-goroutine
	// titleMatchScratch) and assert identical events and report counters.
	runOnce := func(procs int) (NearDupReport, []ledger.Event) {
		prev := runtime.GOMAXPROCS(procs)
		defer runtime.GOMAXPROCS(prev)
		l := &eventLedger{recs: slices.Clone(ledgerRecs)}
		now := base.Add(24 * time.Hour)
		rep, err := AnnotateNearDuplicates(ctx, l, now, NearDupOptions{
			Deadline: 10 * time.Second,
		})
		if err != nil {
			t.Fatalf("AnnotateNearDuplicates(procs=%d): %v", procs, err)
		}
		if rep.Partial {
			t.Fatalf("AnnotateNearDuplicates(procs=%d): unexpected Partial=true", procs)
		}
		rep.SetupTook = 0
		rep.CompareTook = 0
		rep.SimilarityTook = 0
		rep.DigestedSimilarityTook = 0
		return rep, l.evs
	}

	rep1, evs1 := runOnce(1)
	rep4, evs4 := runOnce(4)
	if rep1 != rep4 {
		t.Fatalf("NearDupReport mismatch between single-worker and multi-worker:\nsingle: %+v\nmulti:  %+v", rep1, rep4)
	}
	if !reflect.DeepEqual(evs1, evs4) {
		t.Fatalf("ledger events mismatch between single-worker (%d) and multi-worker (%d)", len(evs1), len(evs4))
	}
}

// TestDigestedEmployerFastPathSkipsTokenIndexAndRespectsStop verifies that:
//  1. subjDigestedEmployer scanning does not touch token posting lists in index.
//  2. stop() aborts cleanly in both the subjDigestedEmployer fast path (including
//     when skipping >256 non-matching locations) and the token-count path.
func TestDigestedEmployerFastPathSkipsTokenIndexAndRespectsStop(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	mkEmp := func(id, title, loc string, at time.Time) *dupRec {
		k := boardKey(t, "gh", id)
		p := posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: title, Location: loc}
		pl := parsePlace(p)
		return &dupRec{
			rec:      ledger.Record{Key: k, Status: posting.Digested, FirstSeen: at, Posting: p},
			company:  looseCompany("Acme"),
			title:    textsim.TokenSet(looseTitleWords(title)),
			role:     roleTitle(title),
			normRole: normRoleTitle(title),
			loc:      pl.loose,
			pl:       pl,
			tier:     tierEmployer,
			subj:     subjDigestedEmployer,
		}
	}

	t.Run("does_not_touch_token_index", func(t *testing.T) {
		r0 := mkEmp("0", "Backend Engineer", "Austin, TX", base)
		r1 := mkEmp("1", "Backend Engineer", "Seattle, WA", base.Add(time.Minute))
		r2 := mkEmp("2", "Backend Engineer", "Austin, TX", base.Add(2*time.Minute))
		recs := []*dupRec{r0, r1, r2}

		// Poison the token index with out-of-bounds indices: any access to
		// recs[j] from index would panic.
		poisonIndex := map[titleToken][]int{}
		for h := range r2.title {
			poisonIndex[titleToken{r2.company, h}] = []int{-1, 999999}
		}
		roleIndex := map[roleKey][]int{
			{r2.company, r2.role}: {0, 1, 2},
		}

		var scratch titleMatchScratch
		got, capped, ok := titleMatchesBoundedWithScratch(r2, 2, recs, poisonIndex, roleIndex, nil, nil, &scratch)
		if !ok || capped {
			t.Fatalf("got ok=%v capped=%v, want ok=true capped=false", ok, capped)
		}
		if len(got) != 1 || got[0].j != 0 || got[0].score != 1 || got[0].exactRescue {
			t.Fatalf("got %+v, want [{j:0 score:1 exactRescue:false}]", got)
		}
	})

	t.Run("respects_stop_on_immediate_abort", func(t *testing.T) {
		r0 := mkEmp("0", "Backend Engineer", "Austin, TX", base)
		recs := []*dupRec{r0}
		got, capped, ok := titleMatchesBoundedWithScratch(r0, 0, recs, nil, nil, nil, func() bool { return true }, nil)
		if ok || capped || got != nil {
			t.Fatalf("expected immediate abort, got=%v capped=%v ok=%v", got, capped, ok)
		}
	})

	t.Run("respects_stop_across_skipped_locations", func(t *testing.T) {
		var recs []*dupRec
		var roleList []int
		for idx := range 600 {
			// All earlier postings have a different location so every entry is
			// skipped before col.add; stop() must still fire via idx&255 == 255.
			recs = append(recs, mkEmp(fmt.Sprint(idx), "Backend Engineer", "Seattle, WA", base.Add(time.Duration(idx)*time.Minute)))
			roleList = append(roleList, idx)
		}
		subj := mkEmp("subj", "Backend Engineer", "Austin, TX", base.Add(601*time.Minute))
		recs = append(recs, subj)
		roleList = append(roleList, len(recs)-1)
		roleIndex := map[roleKey][]int{{subj.company, subj.role}: roleList}

		calls := 0
		stopAfter1 := func() bool {
			calls++
			return calls > 1
		}
		var scratch titleMatchScratch
		got, _, ok := titleMatchesBoundedWithScratch(subj, len(recs)-1, recs, nil, roleIndex, nil, stopAfter1, &scratch)
		if ok || got != nil {
			t.Fatalf("expected abort during roleIndex scan, got=%v ok=%v (calls=%d)", got, ok, calls)
		}
	})
}

// TestNearDupLargeEmployerStaysCheap verifies that a single large employer with
// thousands of open and digested postings is decided whole (Partial: false) and
// without the per-pair allocations the title fast path removed.
//
// The cost is read as bytes allocated, which does not depend on the machine:
// about 57 MB now, about 475 MB before the fast path. The race detector adds
// allocations of its own (about 350 MB with the fast path), so the bytes are
// held to the limit only without it. The time could not tell the two apart (0.4 s and 0.9 s of comparing on a developer Mac, both under
// NearDupDeadline) while a hosted runner overran that deadline with the fast
// code. The deadline here is only a stop for a runaway stage;
// BenchmarkNearDupStageLargeEmployer measures the stage against NearDupDeadline.
func TestNearDupLargeEmployerStaysCheap(t *testing.T) {
	const maxBytes = 200 << 20
	l := nearDupLargeEmployerLedger(t)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	rep, err := AnnotateNearDuplicates(ctx, l, time.Now(), NearDupOptions{Deadline: timelimit.Limit(5 * NearDupDeadline)})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("AnnotateNearDuplicates: %v", err)
	}
	if rep.Partial || rep.Subjects == 0 || rep.Examined != rep.Subjects {
		t.Fatalf("large-employer stage was not decided whole: Partial=%v CompareTook=%v Examined=%d/%d",
			rep.Partial, rep.CompareTook, rep.Examined, rep.Subjects)
	}
	got := after.TotalAlloc - before.TotalAlloc
	t.Logf("%d subjects: %d MB allocated, compared in %v", rep.Subjects, got>>20, rep.CompareTook)
	if !timelimit.RaceEnabled && got > maxBytes {
		t.Errorf("large-employer stage allocated %d MB, want at most %d MB", got>>20, uint64(maxBytes)>>20)
	}
}
