package pipeline

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

var oracleDescs = func() []string {
	r := rand.New(rand.NewPCG(5, 6))
	var out []string
	for range 8 {
		var sb strings.Builder
		for range 150 {
			fmt.Fprintf(&sb, "w%d ", r.IntN(3000))
		}
		out = append(out, sb.String())
	}
	return out
}()

func oracleTitle(r *rand.Rand) string {
	pieces := []string{"Senior", "Sr.", "Software", "Engineer", "SWE", "Staff", "Backend", "Data", "Scientist", "II", "Platform", "(Remote)", "- Remote", "R12345", "REQ-99", "(Cloud", "Infrastructure)", "Manager", "Intern", "Hybrid", "12345", "Full-time", "-", "/", "&", "Lead"}
	n := r.IntN(7)
	var ws []string
	for range n {
		ws = append(ws, pieces[r.IntN(len(pieces))])
	}
	if r.IntN(25) == 0 {
		return strings.Repeat("Senior Distributed Systems Software Engineer Platform ", 2) + "(Austin"
	}
	return strings.Join(ws, " ")
}

func oracleLedger(seed uint64, n int) []ledger.Record {
	r := rand.New(rand.NewPCG(seed, seed*7+1))
	cos := []string{"Acme", "Acme Inc", "Beta", "Gamma Labs", ""}
	locs := []string{"Austin, TX", "Seattle, WA", "United States", "Remote", "", "Austin, Texas, USA"}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var out []ledger.Record
	pool := []string{}
	for idx := range n {
		var k posting.Key
		var err error
		switch idx % 5 {
		case 0:
			k, err = posting.DiceKey("dice", fmt.Sprintf("g-%d", r.IntN(n)))
		case 1:
			k, err = posting.LeverKey("acme", fmt.Sprintf("l-%d", r.IntN(n*2)))
		default:
			k, err = posting.GreenhouseKey("acme", fmt.Sprintf("e-%d", r.IntN(n*2))) // collisions model a damaged ledger
		}
		if err != nil {
			panic(err)
		}
		title := oracleTitle(r)
		if len(pool) > 0 && r.IntN(3) != 0 {
			title = pool[r.IntN(len(pool))]
		}
		pool = append(pool, title)
		st := posting.Digested
		if r.IntN(3) == 0 {
			st = posting.Live
		}
		out = append(out, ledger.Record{Key: k, Status: st, FirstSeen: base.Add(time.Duration(r.IntN(900)) * time.Minute),
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: cos[r.IntN(len(cos))], Title: title, Location: locs[r.IntN(len(locs))],
				Description: oracleDescs[r.IntN(len(oracleDescs))]}})
	}
	return out
}

func oracleRecs(lrs []ledger.Record) []*dupRec {
	recs := make([]*dupRec, len(lrs))
	for i, lr := range lrs {
		board := posting.BoardIdentity(lr.Key, lr.Posting.SourceHost)
		tier := tierEmployer
		if board != "" {
			tier = tierJobBoard
		}
		pl := parsePlace(lr.Posting)
		recs[i] = &dupRec{rec: lr, company: looseCompany(lr.Posting.Company), title: textsim.TokenSet(looseTitleWords(lr.Posting.Title)),
			role: roleTitle(lr.Posting.Title), normRole: normRoleTitle(lr.Posting.Title), loc: pl.loose, pl: pl, board: board, tier: tier, subj: subjectOf(lr.Status, tier)}
		if lk := cutTitleLookup(board, lr.Posting.Title); lk != lr.Posting.Title {
			recs[i].cutTitle = textsim.TokenSet(looseTitleWords(lk))
		}
	}
	slices.SortFunc(recs, nearDupRank)
	return recs
}

// TestTitleMatchesOracleParitySeeds compares titleMatchesBoundedWithScratch,
// one scratch reused across every subject, with referenceTitleMatches (the
// pre-fast-path scan) bit for bit over 60 randomized ledgers of 150 to 1,330
// postings: shared titles, cut titles, empty companies and places, keys a
// damaged ledger lists twice, and enough same-company postings to hit
// NearDupMaxCandidates. It fails if no subject was capped, so the cap stays
// exercised.
func TestTitleMatchesOracleParitySeeds(t *testing.T) {
	subjects, nonEmpty, capped, roleEmptyTitled := 0, 0, 0, 0
	for seed := range uint64(60) {
		recs := oracleRecs(oracleLedger(seed+1, 150+int(seed)*20))
		index, roleIndex, normRoleIndex := map[titleToken][]int{}, map[roleKey][]int{}, map[roleKey][]int{}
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
		var scratch titleMatchScratch
		for i, a := range recs {
			if a.role == "" && len(a.title) > 0 {
				roleEmptyTitled++
			}
			want, wantCapped := referenceTitleMatches(a, i, recs, index, roleIndex, normRoleIndex)
			got, gotCapped, ok := titleMatchesBoundedWithScratch(a, i, recs, index, roleIndex, normRoleIndex, nil, &scratch)
			if !ok {
				t.Fatalf("seed %d i=%d: aborted", seed, i)
			}
			subjects++
			if len(want) > 0 {
				nonEmpty++
			}
			if wantCapped {
				capped++
			}
			if gotCapped != wantCapped || len(got) != len(want) {
				t.Fatalf("seed %d i=%d subj=%v role=%q: got %d capped=%v, want %d capped=%v\n%+v\n%+v", seed, i, a.subj, a.role, len(got), gotCapped, len(want), wantCapped, got, want)
			}
			for k := range got {
				if got[k].j != want[k].j || math.Float64bits(got[k].score) != math.Float64bits(want[k].score) || got[k].exactRescue != want[k].exactRescue {
					t.Fatalf("seed %d i=%d [%d]: got %+v want %+v", seed, i, k, got[k], want[k])
				}
			}
		}
	}
	if capped == 0 || nonEmpty == 0 {
		t.Fatalf("generator lost coverage: %d subjects with candidates, %d capped", nonEmpty, capped)
	}
	t.Logf("subjects=%d with-candidates=%d capped=%d role-empty-but-titled=%d", subjects, nonEmpty, capped, roleEmptyTitled)
}

// TestDigestedEmployerWithoutRoleKeepsTokenPath: a digested employer posting
// whose title has words but no roleTitle is not in roleIndex, and before the
// fast path it could still match an earlier same-place posting that also has
// no roleTitle through the title tokens. The fast path is only for subjects
// with a roleTitle, so that match stays.
func TestDigestedEmployerWithoutRoleKeepsTokenPath(t *testing.T) {
	mk := func(id string) *dupRec {
		k := boardKey(t, "gh", id)
		p := posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Platform Engineer", Location: "Austin, TX"}
		pl := parsePlace(p)
		return &dupRec{rec: ledger.Record{Key: k, Status: posting.Digested, Posting: p}, company: looseCompany("Acme"),
			title: textsim.TokenSet(looseTitleWords(p.Title)), role: "", loc: pl.loose, pl: pl, tier: tierEmployer, subj: subjDigestedEmployer}
	}
	recs := []*dupRec{mk("1"), mk("2")}
	index, roleIndex, normRoleIndex := buildDupIndex(recs)
	want, wantCapped := referenceTitleMatches(recs[1], 1, recs, index, roleIndex, normRoleIndex)
	if len(want) != 1 || want[0].j != 0 {
		t.Fatalf("reference = %+v, want posting 0", want)
	}
	var scratch titleMatchScratch
	got, capped, ok := titleMatchesBoundedWithScratch(recs[1], 1, recs, index, roleIndex, normRoleIndex, nil, &scratch)
	if !ok {
		t.Fatal("aborted")
	}
	assertDupMatchesBitIdentical(t, "no-role digested employer", got, want, capped, wantCapped)
}
