package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// agencyMatches leaves out same- and related-company employers and every
// candidate in skip before the candidate cap, so a retry is never crowded
// out by candidates the first pass already scored.
func TestAgencyMatchesFiltersCompanyAndSkipBeforeTheCap(t *testing.T) {
	mk := func(k posting.Key, co, desc string) *dupRec {
		const title = "Senior Software Engineer"
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	var recs []*dupRec
	var board strings.Builder
	const distractors = nearDupAgencyMaxCandidates + 8
	for i := range distractors {
		// About one 4 KiB query window per distractor, so each window's
		// bottom-K holds the distractor's own indexed fingerprints.
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Distractor%d", i), d))
		board.WriteString(d)
	}
	same := words("samecoseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "same"), "Apex Staffing Partners", same))
	sameJ := len(recs) - 1
	emp := words("employerseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "emp"), "Acme", emp))
	empJ := len(recs) - 1
	board.WriteString(same)
	board.WriteString(emp)
	recs = append(recs, mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	js := func(ms []dupMatch) []int {
		out := make([]int, len(ms))
		for k, m := range ms {
			out[k] = m.j
		}
		return out
	}

	firstM, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	first := js(firstM)
	if len(first) == 0 || len(first) > nearDupAgencyMaxCandidates {
		t.Fatalf("first pass returned %d candidates, want 1..%d", len(first), nearDupAgencyMaxCandidates)
	}
	if slices.Contains(first, sameJ) {
		t.Fatalf("same-company employer %d reached the agency candidates: %v", sameJ, first)
	}

	skip := map[int]bool{}
	for j := range distractors {
		skip[j] = true
	}
	retryM, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, skip, nil, nil)
	retry := js(retryM)
	if !slices.Equal(retry, []int{empJ}) {
		t.Fatalf("retry with every distractor skipped = %v, want only the employer [%d]", retry, empJ)
	}
	if got, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, map[int]bool{empJ: true, sameJ: true}, nil, nil); slices.ContainsFunc(got, func(m dupMatch) bool { return m.j == empJ || m.j == sameJ }) {
		t.Fatalf("skipped or same-company candidate returned: %v", js(got))
	}
}

// agencyMatches excludes conflicting-location employers before applying the
// nearDupAgencyMaxCandidates cap so they cannot crowd out an eligible twin.
func TestAgencyMatchesFiltersPlaceConflictBeforeTheCap(t *testing.T) {
	mk := func(k posting.Key, co, loc, desc string) *dupRec {
		const title = "Senior Software Engineer"
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	var recs []*dupRec
	var board strings.Builder
	const distractors = nearDupAgencyMaxCandidates + 4
	for i := range distractors {
		d := words(fmt.Sprintf("locseg%dw", i), 380)
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("ConflictCo%d", i), "Seattle, WA", d))
		board.WriteString(d)
	}
	emp := words("employerseg", 380)
	recs = append(recs, mk(boardKey(t, "gh", "emp"), "Acme", "Austin, TX", emp))
	empJ := len(recs) - 1
	board.WriteString(emp)
	recs = append(recs, mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", "Austin, TX", board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	got, _ := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if len(got) != 1 || got[0].j != empJ {
		t.Fatalf("agencyMatches with %d placeConflict distractors = %v, want only [%d]", distractors, got, empJ)
	}
}

// agencyIdentityMatches returns zero candidates when a staffing repost carries
// only a staffing brand name (no ATS URL, employer mention, or requisition ID),
// even when many employers share the same opening text.
func TestAgencyIdentityMatchesStaffingBrandOnlyReturnsZero(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedopen", 120)
	var recs []*dupRec
	for i := range 20 {
		k, err := posting.GreenhouseKey(fmt.Sprintf("employer%d", i), "1")
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: fmt.Sprintf("Employer%d", i), Title: title, Location: "Austin, TX", Description: shared}},
			company: looseCompany(fmt.Sprintf("Employer%d", i)),
			role:    roleTitle(title),
			tier:    tierOf(k),
		})
	}
	boardK := boardKey(t, "dc", "staffing-only")
	recs = append(recs, &dupRec{
		rec:     ledger.Record{Key: boardK, Posting: posting.Posting{Company: "Apex Staffing Partners", Title: title, Location: "Austin, TX", Description: shared}},
		company: looseCompany("Apex Staffing Partners"),
		role:    roleTitle(title),
		tier:    tierOf(boardK),
		subj:    subjDigestedBoard,
	})
	bi := len(recs) - 1
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	// Single-employer shingle buckets must have dropped all cross-employer shingles.
	if got, ok := agencyMatches(a, bi, recs, ix, textsim.DefaultMaxBytes, nil, nil, nil); !ok || len(got) != 0 {
		t.Fatalf("agencyMatches = %v, ok %v; want empty, true", got, ok)
	}
	// Identity fallback must also return zero candidates without explicit employer evidence.
	if got, ok := agencyIdentityMatches(a, bi, recs, ix, nil, nil, nil); !ok || len(got) != 0 {
		t.Fatalf("agencyIdentityMatches for staffing-only repost = %v, ok %v; want nil, true", got, ok)
	}
}

// agencyIdentityMatches excludes same-company, related-company, skip, and
// placeConflict candidates before the nearDupAgencyMaxCandidates cap, and
// ensureRole caps each fallback bucket at nearDupAgencyMaxBucket.
func TestAgencyIdentityMatchesFiltersAndCaps(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedopen", 120)
	mk := func(k posting.Key, co, loc, desc string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}

	var recs []*dupRec
	// Place-conflict employers with the same requisition ID as the board posting.
	const conflicts = nearDupAgencyMaxCandidates + 4
	for i := range conflicts {
		k, err := posting.GreenhouseKey(fmt.Sprintf("conflict%d", i), fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, mk(k, fmt.Sprintf("ConflictCo%d", i), "Seattle, WA", "Requisition ID: JR-99100. "+shared))
	}
	// Same-company and related-company employers mentioning the same ATS board.
	sameK, err := posting.GreenhouseKey("targetboard", "same")
	if err != nil {
		t.Fatal(err)
	}
	recs = append(recs, mk(sameK, "Apex Staffing Partners", "Austin, TX", shared))
	sameJ := len(recs) - 1

	// Skipped employer on the same ATS board.
	skipK, err := posting.GreenhouseKey("targetboard", "skip")
	if err != nil {
		t.Fatal(err)
	}
	recs = append(recs, mk(skipK, "TargetCorp", "Austin, TX", shared))
	skipJ := len(recs) - 1

	// Eligible employer twin on the same ATS board.
	empK, err := posting.GreenhouseKey("targetboard", "twin")
	if err != nil {
		t.Fatal(err)
	}
	recs = append(recs, mk(empK, "TargetCorp", "Austin, TX", shared))
	empJ := len(recs) - 1

	boardK := boardKey(t, "dc", "1")
	board := mk(boardK, "Apex Staffing Partners", "Austin, TX", "Requisition ID: JR-99100. "+shared)
	board.rec.Posting.ApplyURL = "https://boards.greenhouse.io/targetboard/jobs/twin"
	board.subj = subjDigestedBoard
	recs = append(recs, board)
	bi := len(recs) - 1

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(board.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}

	// Verify byReq bucket was capped at nearDupAgencyMaxBucket.
	parts := ix.matchingParts(board.role, board.place())
	if len(parts) == 0 {
		t.Fatal("missing partition for board role/country")
	}
	part := parts[0]
	if got := len(part.byReq["jr99100"]); got != nearDupAgencyMaxBucket {
		t.Fatalf("len(part.byReq[jr99100]) = %d, want cap %d", got, nearDupAgencyMaxBucket)
	}

	got, ok := agencyIdentityMatches(board, bi, recs, ix, map[int]bool{skipJ: true}, nil, nil)
	if !ok {
		t.Fatal("agencyIdentityMatches stopped without a stop func")
	}
	if len(got) != 1 || got[0].j != empJ {
		t.Fatalf("agencyIdentityMatches = %v, want only [%d] (sameJ=%d, skipJ=%d)", got, empJ, sameJ, skipJ)
	}
}

// Generic company names and generic requisition IDs are excluded from the
// fallback maps in ensureRole.
func TestAgencyIdentityIndexExcludesGenericNamesAndReqIDs(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedopen", 120)
	mk := func(k posting.Key, co, desc string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	recs := []*dupRec{
		mk(boardKey(t, "gh", "1"), "Core", "Requisition ID: 2026. "+shared),
		mk(boardKey(t, "gh", "2"), "Go", "Requisition ID: 9999. "+shared),
		mk(boardKey(t, "gh", "3"), "Global Services", "Requisition ID: 123. "+shared),
		mk(boardKey(t, "dc", "1"), "Jobs Hub", "Core Go Global Services Requisition ID: 2026 9999 123. "+shared),
	}
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	ix := newAgencyIndex(recs)
	if !ix.ensureRole(recs[bi].role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	parts := ix.matchingParts(recs[bi].role, recs[bi].place())
	if len(parts) == 0 {
		t.Fatal("missing partition for board role/country")
	}
	part := parts[0]
	if len(part.byCompany) != 0 {
		t.Fatalf("generic company names entered byCompany: %v", part.byCompany)
	}
	if len(part.byReq) != 0 {
		t.Fatalf("generic req IDs entered byReq: %v", part.byReq)
	}
	if got, ok := agencyIdentityMatches(recs[bi], bi, recs, ix, nil, nil, nil); !ok || len(got) != 0 {
		t.Fatalf("agencyIdentityMatches with only generic names/reqs = %v, ok %v; want nil, true", got, ok)
	}
}

// When stop fires during ensureRole or agencyIdentityMatches, building aborts
// without caching partial partition state and lookup returns ok=false promptly.
func TestAgencyIdentityStopAbortsWithoutPartialCache(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedopen", 120)
	var recs []*dupRec
	for i := range 10 {
		co := fmt.Sprintf("DistinctCo%d", i)
		recs = append(recs, &dupRec{
			rec:     ledger.Record{Key: boardKey(t, "gh", fmt.Sprint(i)), Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: shared}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierEmployer,
		})
	}
	board := &dupRec{
		rec:     ledger.Record{Key: boardKey(t, "dc", "1"), Posting: posting.Posting{Company: "Apex Staffing Partners", Title: title, Location: "Austin, TX", Description: "Client DistinctCo9. " + shared}},
		company: looseCompany("Apex Staffing Partners"),
		role:    roleTitle(title),
		tier:    tierJobBoard,
		subj:    subjDigestedBoard,
	}
	recs = append(recs, board)
	bi := len(recs) - 1

	// 1. Stop during ensureRole (after first employer's outer check, before its req scan).
	ix := newAgencyIndex(recs)
	checks := 0
	if ix.ensureRole(board.role, recs, func() bool { checks++; return checks >= 2 }) {
		t.Fatal("ensureRole succeeded despite stop firing before agencyRequisitionIDs")
	}
	if ix.built[board.role] || len(ix.parts) != 0 {
		t.Fatalf("partial partition state cached after ensureRole abort: built=%v parts=%d", ix.built[board.role], len(ix.parts))
	}

	// Build cleanly, then verify stop during agencyIdentityMatches company scan.
	if !ix.ensureRole(board.role, recs, nil) {
		t.Fatal("ensureRole failed without stop")
	}
	asked := 0
	got, ok := agencyIdentityMatches(board, bi, recs, ix, nil, nil, func() bool { asked++; return asked > 3 })
	if ok || got != nil {
		t.Fatalf("agencyIdentityMatches past stop = %v, ok %v; want nil, false", got, ok)
	}
	if asked != 4 {
		t.Fatalf("stop asked %d times, want 4 (aborted promptly mid-scan)", asked)
	}
}

// Multi-word employer names with a generic prefix (anchored on their longest
// distinctive word) retrieve candidates across both named-country and
// unnamed-country partitions without double-counting or dropping the second
// partition.
func TestAgencyIdentityMatchesAnchorAcrossPartitions(t *testing.T) {
	const title = "Senior Software Engineer"
	shared := words("sharedopen", 120)
	mk := func(k posting.Key, co, loc, desc string) *dupRec {
		return &dupRec{
			rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: loc, Description: desc}},
			company: looseCompany(co),
			role:    roleTitle(title),
			tier:    tierOf(k),
		}
	}
	recs := []*dupRec{
		mk(boardKey(t, "gh", "1"), "The QuasarLabs", "Austin, TX", shared),
		mk(boardKey(t, "gh", "2"), "The QuasarLabs", "", shared),
		mk(boardKey(t, "dc", "1"), "Apex Staffing Partners", "Austin, TX", "Hiring for The QuasarLabs team. "+shared),
	}
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(recs[bi].role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	got, ok := agencyIdentityMatches(recs[bi], bi, recs, ix, nil, nil, nil)
	if !ok {
		t.Fatal("agencyIdentityMatches stopped without a stop func")
	}
	if len(got) != 2 || got[0].j != 0 || got[1].j != 1 {
		t.Fatalf("agencyIdentityMatches = %v, want [0, 1]", got)
	}
}

// scanAgencyWords must match textsim.Words on word index, lowercased FNV-1a
// hash, and rune count across ASCII, Unicode, punctuation, and mid-rune
// maxBytes truncation so zero-allocation anchor lookup never diverges from
// ev.words().
func TestScanAgencyWordsMatchesTextsimWords(t *testing.T) {
	cases := []struct {
		name     string
		s        string
		maxBytes int
	}{
		{name: "ascii", s: "Hiring for The QuasarLabs (Austin, TX) — Req #42!", maxBytes: 1024},
		{name: "unicode", s: "Über-Café Münchner_Straße 2026 naïve", maxBytes: 1024},
		{name: "mid-rune-cut", s: "Alpha ÜberCafé Beta", maxBytes: 7},
		{name: "invalid-utf8", s: "abc\xffdef\xfe123", maxBytes: 64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := textsim.Words(tc.s, tc.maxBytes)
			type seen struct {
				pos   int
				wh    uint64
				runes int
			}
			var got []seen
			ok := scanAgencyWords(tc.s, tc.maxBytes, nil, func(pos int, wh uint64, runes int) bool {
				got = append(got, seen{pos: pos, wh: wh, runes: runes})
				return true
			})
			if !ok {
				t.Fatal("scanAgencyWords returned false without stop")
			}
			if len(got) != len(want) {
				t.Fatalf("word count = %d, want %d (%v)", len(got), len(want), want)
			}
			for i, w := range want {
				if got[i].pos != i {
					t.Fatalf("word %d (%q): pos = %d, want %d", i, w, got[i].pos, i)
				}
				if got[i].wh != agencyWordHash(w) {
					t.Fatalf("word %d (%q): hash = %x, want %x", i, w, got[i].wh, agencyWordHash(w))
				}
				if got[i].runes != utf8.RuneCountInString(w) {
					t.Fatalf("word %d (%q): runes = %d, want %d", i, w, got[i].runes, utf8.RuneCountInString(w))
				}
			}
		})
	}
	// Verify stop cancels scanAgencyWords cleanly.
	calls := 0
	if scanAgencyWords(words("tok", 80), 4096, func() bool { calls++; return calls >= 2 }, func(int, uint64, int) bool { return true }) {
		t.Fatal("scanAgencyWords returned true after stop fired")
	}
}
