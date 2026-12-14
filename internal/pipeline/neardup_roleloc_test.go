package pipeline

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// titleMatchesBruteForce is a reference oracle that scans every j < i directly
// with no inverted index, roleLocIndex, or scratch buffer, matching the exact
// semantics of titleMatchesBounded.
func titleMatchesBruteForce(a *dupRec, i int, recs []*dupRec) ([]dupMatch, bool) {
	col := newCandidateCollector(a, recs, NearDupMaxCandidates, nil, false, true)
	// Pass 1: title / cutTitle Jaccard >= NearDupTitleMin.
	for j := range i {
		b := recs[j]
		if b.company != a.company || b.rec.Key == a.rec.Key {
			continue
		}
		if a.subj == subjDigestedEmployer && (a.role != b.role || a.loc != b.loc) {
			continue
		}
		sim := textsim.Jaccard(a.title, b.title)
		if a.cutTitle != nil && (b.tier == tierEmployer || a.tier == tierJobBoard && b.tier == tierJobBoard && a.rec.Key.ATS() != b.rec.Key.ATS()) {
			sim = max(sim, textsim.Jaccard(a.cutTitle, b.title))
		}
		if sim >= NearDupTitleMin {
			col.add(dupMatch{j: j, score: sim})
		}
	}
	// Pass 2: exact role lookup.
	if a.role != "" {
		for j := range i {
			b := recs[j]
			if b.company != a.company || b.role != a.role {
				continue
			}
			if _, exists := col.seen[j]; exists || b.rec.Key == a.rec.Key {
				continue
			}
			if a.subj == subjDigestedEmployer && a.loc != b.loc {
				continue
			}
			col.add(dupMatch{j: j, score: 0, exactRescue: true})
		}
	}
	// Pass 3: normalized role lookup for job-board copies onto employer postings.
	if a.tier == tierJobBoard && a.normRole != "" {
		for j := range i {
			b := recs[j]
			if b.company != a.company || b.tier != tierEmployer || b.normRole != a.normRole {
				continue
			}
			if _, exists := col.seen[j]; exists || b.rec.Key == a.rec.Key {
				continue
			}
			col.add(dupMatch{j: j, score: 0})
		}
	}
	out, capped, _ := col.finish()
	return out, capped
}

func buildTestTitleIndexes(recs []*dupRec) (map[titleToken][]int, map[roleKey][]int, map[roleLocKey][]int, map[roleKey][]int) {
	index := map[titleToken][]int{}
	roleIndex := map[roleKey][]int{}
	roleLocIndex := map[roleLocKey][]int{}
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
			roleLocIndex[roleLocKey{a.company, a.role, a.loc}] = append(roleLocIndex[roleLocKey{a.company, a.role, a.loc}], i)
		}
		if a.tier == tierEmployer && a.normRole != "" {
			normRoleIndex[roleKey{a.company, a.normRole}] = append(normRoleIndex[roleKey{a.company, a.normRole}], i)
		}
	}
	return index, roleIndex, roleLocIndex, normRoleIndex
}

func makeTestDupRec(k posting.Key, status posting.Status, company, title, loc string, subj subjKind) *dupRec {
	p := posting.Posting{Key: k, ATS: k.ATS(), Company: company, Title: title, Location: loc}
	pl := parsePlace(p)
	r := &dupRec{
		rec:      ledger.Record{Key: k, Status: status, Posting: p},
		company:  looseCompany(company),
		title:    textsim.TokenSet(looseTitleWords(title)),
		role:     roleTitle(title),
		normRole: normRoleTitle(title),
		loc:      pl.loose,
		pl:       pl,
		tier:     tierOf(k),
		subj:     subj,
	}
	if lk := cutTitleLookup(k, title); lk != title {
		r.cutTitle = textsim.TokenSet(looseTitleWords(lk))
	}
	return r
}

func TestTitleMatchesBruteForceParity(t *testing.T) {
	var recs []*dupRec
	add := func(ats, id string, status posting.Status, company, title, loc string, subj subjKind) {
		k := boardKey(t, ats, id)
		recs = append(recs, makeTestDupRec(k, status, company, title, loc, subj))
	}

	// Employer postings across multiple cities, including same-role/same-loc,
	// same-role/diff-loc, bracketed/cut titles, and enough postings to exceed
	// NearDupMaxCandidates to exercise capping and ExactRoleRescued.
	cities := []string{"Austin, TX", "Seattle, WA", "New York, NY", "Denver, CO", "Remote"}
	for i := range NearDupMaxCandidates + 15 {
		loc := cities[i%len(cities)]
		title := "Software Engineer"
		if i%4 == 1 {
			title = "Senior Software Engineer"
		} else if i%4 == 2 {
			title = "Software Engineer (Platform)"
		} else if i%4 == 3 {
			title = "Staff Software Engineer - Core"
		}
		st := posting.Digested
		subj := subjDigestedEmployer
		if i%5 == 0 {
			st = posting.Live
			subj = subjOpen
		}
		add("gh", fmt.Sprintf("emp-%d", i), st, "Acme", title, loc, subj)
	}

	// Duplicate key (damaged ledger) for subjDigestedEmployer and subjOpen.
	add("gh", "emp-0", posting.Digested, "Acme", "Software Engineer", "Austin, TX", subjDigestedEmployer)

	// Cut title (>80 chars with open bracket) on both job-board and employer.
	cutTitle := strings.Repeat("Senior Distributed Systems Software Engineer Platform ", 2) + "(Austin"
	add("gh", "emp-cut-1", posting.Digested, "Acme", cutTitle+" TX)", "Austin, TX", subjDigestedEmployer)
	add("gh", "emp-cut-2", posting.Digested, "Acme", cutTitle, "Austin, TX", subjDigestedEmployer)
	add("dc", "dc-cut-1", posting.Digested, "Acme", cutTitle, "Austin, TX", subjDigestedBoard)
	add("dc", "dc-norm-1", posting.Digested, "Acme", "Software Engineer II", "United States", subjDigestedBoard)
	add("dc", "dc-open-1", posting.Live, "Acme", "Senior Software Engineer", "Seattle, WA", subjOpen)

	// Record with empty title tokens but non-empty role (bracket-only title) to
	// exercise exactRescue when title Jaccard is 0 (< NearDupTitleMin).
	add("gh", "emp-br-1", posting.Digested, "Acme", "(Staff Backend)", "Austin, TX", subjDigestedEmployer)
	add("gh", "emp-br-2", posting.Digested, "Acme", "(Staff Backend)", "Austin, TX", subjDigestedEmployer)
	add("gh", "emp-br-3", posting.Live, "Acme", "(Staff Backend)", "Austin, TX", subjOpen)

	// Record with empty role and non-empty synthetic title on subjDigestedEmployer.
	synth := makeTestDupRec(boardKey(t, "gh", "emp-empty-role-1"), posting.Digested, "Acme", "Software Engineer", "Austin, TX", subjDigestedEmployer)
	synth.role = ""
	recs = append(recs, synth)
	synth2 := makeTestDupRec(boardKey(t, "gh", "emp-empty-role-2"), posting.Digested, "Acme", "Software Engineer", "Austin, TX", subjDigestedEmployer)
	synth2.role = ""
	recs = append(recs, synth2)

	index, roleIndex, roleLocIndex, normRoleIndex := buildTestTitleIndexes(recs)
	scratch := newTitleMatchScratch(len(recs))

	for i, a := range recs {
		want, wantCapped := titleMatchesBruteForce(a, i, recs)

		// 1. Optimized path with roleLocIndex and reused scratch.
		got, gotCapped, ok := titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, nil)
		if !ok {
			t.Fatalf("i=%d (%s): unexpected ok=false", i, a.rec.Key)
		}
		if gotCapped != wantCapped || !reflect.DeepEqual(got, want) {
			t.Fatalf("i=%d (%s, subj=%d): scratch+roleLocIndex mismatch\ngot  (capped=%v): %+v\nwant (capped=%v): %+v",
				i, a.rec.Key, a.subj, gotCapped, got, wantCapped, want)
		}

		// 2. Direct titleMatches fallback (roleLocIndex=nil, scratch=nil).
		fbGot, fbCapped := titleMatches(a, i, recs, index, roleIndex, normRoleIndex)
		if fbCapped != wantCapped || !reflect.DeepEqual(fbGot, want) {
			t.Fatalf("i=%d (%s, subj=%d): titleMatches fallback mismatch\ngot  (capped=%v): %+v\nwant (capped=%v): %+v",
				i, a.rec.Key, a.subj, fbCapped, fbGot, wantCapped, want)
		}
	}
}

func TestTitleMatchesRandomizedMultiCompanyParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	companies := []string{"Acme", "BetaCorp", "Gamma Labs", "Delta Systems", "Epsilon"}
	roles := []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Staff Software Engineer",
		"Backend Engineer",
		"Frontend Engineer",
		"Data Scientist",
		"Software Engineer (Platform)",
		"Software Engineer (Payments)",
		"(Staff Infrastructure)",
	}
	cities := []string{
		"Austin, TX", "Seattle, WA", "New York, NY", "San Francisco, CA",
		"Denver, CO", "Boston, MA", "United States", "Remote",
	}
	vocab := make([]string, 300)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("tok%d", i)
	}
	makeDesc := func(seed int) string {
		r := rand.New(rand.NewPCG(uint64(seed), uint64(seed*17+3)))
		var sb strings.Builder
		for range 80 {
			sb.WriteString(vocab[r.IntN(len(vocab))])
			sb.WriteByte(' ')
		}
		return sb.String()
	}

	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var ledgerRecs []ledger.Record
	descs := make([]string, 30)
	for i := range descs {
		descs[i] = makeDesc(i + 1)
	}

	for i := range 220 {
		co := companies[rng.IntN(len(companies))]
		title := roles[rng.IntN(len(roles))]
		loc := cities[rng.IntN(len(cities))]
		desc := descs[rng.IntN(len(descs))]

		var k posting.Key
		var st posting.Status
		if rng.IntN(3) == 0 {
			k = boardKey(t, "dc", fmt.Sprintf("dc-%d", i))
			if rng.IntN(2) == 0 {
				st = posting.Digested
			} else {
				st = posting.Live
			}
		} else {
			k = boardKey(t, "gh", fmt.Sprintf("gh-%d", i))
			if rng.IntN(3) != 0 {
				st = posting.Digested
			} else {
				st = posting.Live
			}
		}
		ledgerRecs = append(ledgerRecs, ledger.Record{
			Key:       k,
			Status:    st,
			FirstSeen: base.Add(time.Duration(i) * time.Minute),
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

	// Build dupRecs sorted by nearDupRank and check brute-force parity on every index.
	dupRecs := make([]*dupRec, len(ledgerRecs))
	for i, r := range ledgerRecs {
		subj := subjOpen
		if r.Status == posting.Digested {
			if tierOf(r.Key) == tierJobBoard {
				subj = subjDigestedBoard
			} else {
				subj = subjDigestedEmployer
			}
		}
		dupRecs[i] = makeTestDupRec(r.Key, r.Status, r.Posting.Company, r.Posting.Title, r.Posting.Location, subj)
		dupRecs[i].rec = r
	}
	slices.SortFunc(dupRecs, nearDupRank)
	index, roleIndex, roleLocIndex, normRoleIndex := buildTestTitleIndexes(dupRecs)
	scratch := newTitleMatchScratch(len(dupRecs))

	for i, a := range dupRecs {
		want, wantCapped := titleMatchesBruteForce(a, i, dupRecs)
		got, gotCapped, ok := titleMatchesBoundedWithScratch(a, i, dupRecs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, nil)
		if !ok {
			t.Fatalf("i=%d: unexpected ok=false", i)
		}
		if gotCapped != wantCapped || !reflect.DeepEqual(got, want) {
			t.Fatalf("i=%d (%s, subj=%d): parity mismatch\ngot  (capped=%v): %+v\nwant (capped=%v): %+v",
				i, a.rec.Key, a.subj, gotCapped, got, wantCapped, want)
		}
	}

	// Full AnnotateNearDuplicates determinism check: parallel pre-warm run vs
	// no-prewarm (very large/zero-worker path isn't directly exposed, so compare
	// two full runs with identical clock and verify events, annotations, and
	// NearDupReport fields are bit-identical).
	fixedNow := base.Add(24 * time.Hour)
	runOnce := func() (NearDupReport, []ledger.Event) {
		l := &eventLedger{recs: slices.Clone(ledgerRecs)}
		rep, err := AnnotateNearDuplicates(ctx, l, fixedNow, NearDupOptions{
			Deadline: 10 * time.Second,
		})
		if err != nil {
			t.Fatalf("AnnotateNearDuplicates failed: %v", err)
		}
		rep.SetupTook = 0
		rep.CompareTook = 0
		return rep, l.evs
	}
	rep1, evs1 := runOnce()
	rep2, evs2 := runOnce()
	if rep1 != rep2 {
		t.Fatalf("NearDupReport mismatch across runs:\nrun1=%+v\nrun2=%+v", rep1, rep2)
	}
	if !reflect.DeepEqual(evs1, evs2) {
		t.Fatalf("ledger events mismatch across runs: len1=%d len2=%d", len(evs1), len(evs2))
	}
	if rep1.Subjects == 0 || rep1.Examined != rep1.Subjects {
		t.Fatalf("expected all subjects examined, got subjects=%d examined=%d", rep1.Subjects, rep1.Examined)
	}
}

func TestTitleMatchScratchGenWraparound(t *testing.T) {
	recs := []*dupRec{
		makeTestDupRec(boardKey(t, "gh", "0"), posting.Digested, "Acme", "Backend Engineer", "Austin, TX", subjDigestedEmployer),
		makeTestDupRec(boardKey(t, "gh", "1"), posting.Digested, "Acme", "Product Manager", "Seattle, WA", subjDigestedEmployer),
		makeTestDupRec(boardKey(t, "gh", "2"), posting.Live, "Acme", "Backend Engineer", "Austin, TX", subjOpen),
		makeTestDupRec(boardKey(t, "gh", "3"), posting.Digested, "Acme", "Backend Engineer", "Austin, TX", subjDigestedEmployer),
	}
	index, roleIndex, roleLocIndex, normRoleIndex := buildTestTitleIndexes(recs)

	scratch := newTitleMatchScratch(len(recs))
	// Seed stale stamps with gen=1 and gen=MaxUint32 and bogus high counts/indices
	// to verify wraparound clears all stamp slices before reusing gen=1.
	for idx := range recs {
		scratch.stamp[idx] = 1
		scratch.counts[idx] = 999
		scratch.cutStamp[idx] = 1
		scratch.cutCounts[idx] = 999
		scratch.seenStamp[idx] = 1
		scratch.seenIdx[idx] = 999
	}
	scratch.gen = math.MaxUint32 - 1

	// Call 1: gen advances to MaxUint32 (no wrap yet).
	got1, capped1, ok1 := titleMatchesBoundedWithScratch(recs[2], 2, recs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, nil)
	if !ok1 || scratch.gen != math.MaxUint32 {
		t.Fatalf("expected ok=true and gen=MaxUint32, got ok=%v gen=%d", ok1, scratch.gen)
	}
	want2, wantCapped2 := titleMatchesBruteForce(recs[2], 2, recs)
	if capped1 != wantCapped2 || !reflect.DeepEqual(got1, want2) {
		t.Fatalf("at MaxUint32: got=(%v,%+v) want=(%v,%+v)", capped1, got1, wantCapped2, want2)
	}

	// Call 2: gen wraps from MaxUint32 -> 1; stamp slices MUST be zeroed so the
	// stale gen=1 entries seeded above cannot collide and corrupt counts/seen.
	got2, capped2, ok2 := titleMatchesBoundedWithScratch(recs[2], 2, recs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, nil)
	if !ok2 || scratch.gen != 1 {
		t.Fatalf("expected ok=true and wrapped gen=1, got ok=%v gen=%d", ok2, scratch.gen)
	}
	if capped2 != wantCapped2 || !reflect.DeepEqual(got2, want2) {
		t.Fatalf("after wraparound to gen=1: got=(%v,%+v) want=(%v,%+v)", capped2, got2, wantCapped2, want2)
	}
	// Verify untouched index 1 was actually zeroed by wraparound clear().
	if scratch.stamp[1] != 0 || scratch.cutStamp[1] != 0 || scratch.seenStamp[1] != 0 {
		t.Fatalf("expected untouched index 1 stamps to be zeroed on wraparound, got stamp=%d cutStamp=%d seenStamp=%d",
			scratch.stamp[1], scratch.cutStamp[1], scratch.seenStamp[1])
	}

	// Call 3: subjDigestedEmployer fast path right after wraparound (gen=2).
	got3, capped3, ok3 := titleMatchesBoundedWithScratch(recs[3], 3, recs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, nil)
	if !ok3 || scratch.gen != 2 {
		t.Fatalf("expected ok=true and gen=2, got ok=%v gen=%d", ok3, scratch.gen)
	}
	want3, wantCapped3 := titleMatchesBruteForce(recs[3], 3, recs)
	if capped3 != wantCapped3 || !reflect.DeepEqual(got3, want3) {
		t.Fatalf("subjDigestedEmployer at gen=2: got=(%v,%+v) want=(%v,%+v)", capped3, got3, wantCapped3, want3)
	}
}

func TestTitleMatchesDigestedEmployerRespectsStop(t *testing.T) {
	var recs []*dupRec
	for i := range NearDupMaxCandidates + 20 {
		recs = append(recs, makeTestDupRec(boardKey(t, "gh", fmt.Sprint(i)), posting.Digested, "Acme", "Backend Engineer", "Austin, TX", subjDigestedEmployer))
	}
	subj := makeTestDupRec(boardKey(t, "gh", "subj"), posting.Digested, "Acme", "Backend Engineer", "Austin, TX", subjDigestedEmployer)
	recs = append(recs, subj)

	index, roleIndex, roleLocIndex, normRoleIndex := buildTestTitleIndexes(recs)
	scratch := newTitleMatchScratch(len(recs))

	calls := 0
	stopAfter3 := func() bool {
		calls++
		return calls > 3
	}
	got, _, ok := titleMatchesBoundedWithScratch(subj, len(recs)-1, recs, index, roleIndex, roleLocIndex, normRoleIndex, scratch, stopAfter3)
	if ok || got != nil {
		t.Fatalf("expected abort on stop() in subjDigestedEmployer fast path: got=%v ok=%v", got, ok)
	}
}
