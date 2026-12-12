package pipeline

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// semanticPlaceVocab is location text of every shape placeFitOf reads: cities
// with US states (some sharing a name across states, one inside another),
// states alone, countries alone, cities abroad, remote scopes known and
// regional, unknown towns, parse gaps, and empty.
var semanticPlaceVocab = []string{
	"Seattle, WA", "Seattle, WA, USA", "Austin, TX", "Austin, TX, United States", "Springfield, MO",
	"Springfield, IL", "Springfield, MO (HQ)", "Kansas City, MO", "North Kansas City, MO", "Portland, OR",
	"Portland, ME", "New York, NY", "Redmond, Washington", "Texas", "WA", "California", "Illinois",
	"United States", "USA", "Canada", "United Kingdom", "Germany", "India", "London, United Kingdom",
	"Toronto, Canada", "Toronto, ON", "Berlin, Germany", "Bengaluru, India", "Remote", "Remote - US",
	"Remote - Europe", "Remote (Anywhere)", "Remote, Canada", "Remote - Americas", "Hybrid - Seattle, WA",
	"Atlantis", "UnknownCity", "HQ", "United States, Washington, Redmond", "US-WA-Bellevue", "",
}

func randomPlaceText(rng *rand.Rand) string {
	n := 1 + rng.IntN(3)
	if rng.IntN(3) > 0 {
		n = 1
	}
	parts := make([]string, n)
	for i := range parts {
		parts[i] = semanticPlaceVocab[rng.IntN(len(semanticPlaceVocab))]
	}
	sep := []string{"; ", " | ", " or "}[rng.IntN(3)]
	return strings.Join(parts, sep)
}

// The employer index must visit every employer whose place does not conflict
// with the query's (placeFitOf != placeConflict): the buckets may let through
// more, never fewer.
func TestEmpVecIndexVisitsEveryNonConflictingPlace(t *testing.T) {
	visited, fits, total := 0, 0, 0
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 390))
		var emps []*placeParse
		var idx empVecIndex
		for j := range 300 {
			p := parsePlace(posting.Posting{Location: randomPlaceText(rng), Remote: rng.IntN(5) == 0})
			emps = append(emps, p)
			idx.add(empVec{j: j, place: p}, p)
		}
		for range 300 {
			q := parsePlace(posting.Posting{Location: randomPlaceText(rng), Remote: rng.IntN(5) == 0})
			seen := map[int]bool{}
			idx.forEachCandidate(q, func(ev *empVec) bool {
				if seen[ev.j] {
					t.Fatalf("seed %d: employer %d visited twice", seed, ev.j)
				}
				seen[ev.j] = true
				return true
			})
			for j, e := range emps {
				if placeFitOf(q, e) == placeConflict {
					continue
				}
				fits++
				if !seen[j] {
					t.Fatalf("seed %d: query %q skips employer %q (fit %v)", seed, q.hay, e.hay, placeFitOf(q, e))
				}
			}
			visited += len(seen)
			total += len(emps)
		}
	}
	t.Logf("visited %d of %d employer places (%d fit)", visited, total, fits)
}

// A visit that returns false stops the walk, whichever bucket it is in.
func TestEmpVecIndexStopsWhenAsked(t *testing.T) {
	var idx empVecIndex
	for j, loc := range []string{"", "Seattle, WA", "Austin, TX", "United States", "Atlantis"} {
		p := parsePlace(posting.Posting{Location: loc})
		idx.add(empVec{j: j, place: p}, p)
	}
	for _, loc := range []string{"", "Seattle, WA", "United States", "Atlantis"} {
		calls := 0
		idx.forEachCandidate(parsePlace(posting.Posting{Location: loc}), func(*empVec) bool { calls++; return false })
		if calls != 1 {
			t.Fatalf("query %q: %d visits after a stop, want 1", loc, calls)
		}
	}
	var empty empVecIndex
	empty.forEachCandidate(parsePlace(posting.Posting{Location: "Seattle, WA"}), func(*empVec) bool {
		t.Fatal("empty index visited something")
		return true
	})
}

// dot32Bounded must pass exactly the pairs dot32 passes at the threshold, and
// return dot32's cosine bit for bit: over unit and non-unit vectors, short
// and long, near-duplicates and opposites, with thresholds at, just above and
// just below the cosine itself.
func TestDot32BoundedMatchesDot32(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 90))
	for _, dim := range []int{1, 3, 300, 511, 512, 513, 768, 1024} {
		for range 400 {
			a := makeUnitVec(rng, dim)
			var b []float32
			switch rng.IntN(5) {
			case 0:
				b = append([]float32(nil), a...)
			case 1:
				b = blendUnitVec(a, makeUnitVec(rng, dim), 0.80+0.2*rng.Float64())
			case 2:
				b = make([]float32, dim)
				for i := range b {
					b[i] = -a[i]
				}
			case 3: // not unit: the tail carries most of the mass
				b = make([]float32, dim)
				for i := range b {
					b[i] = float32(rng.NormFloat64())
					if i >= dim/2 {
						b[i] *= 4
					}
				}
			default:
				b = makeUnitVec(rng, dim)
			}
			want := dot32(a, b)
			qa1, qa2 := suffixNorms(a)
			eb1, eb2 := suffixNorms(b)
			for _, thresh := range []float64{NearDupSemanticCandidateCos, want, math.Nextafter(want, 2), math.Nextafter(want, -2), -1, rng.Float64()} {
				got, pass := dot32Bounded(a, b, qa1, qa2, eb1, eb2, thresh)
				if wantPass := !math.IsNaN(want) && want >= thresh; pass != wantPass || (pass && got != want) {
					t.Fatalf("dim %d thresh %v: got (%v, %v), dot32 %v", dim, thresh, got, pass, want)
				}
			}
		}
	}
}

// The pruning bound's fixed margin is sized for unit rows. A finite row far
// from unit length (the vector cache's decoder returns rows as stored) can lose
// a term to rounding in its suffix norm larger than the margin, so such rows
// take dot32 whole: the pair below has dot32 1 (the +-2^54 terms cancel) but
// a suffix-norm bound that dropped the final 1.
func TestDot32BoundedNonUnitRowsTakeTheFullDot(t *testing.T) {
	const dim = 512
	a, b := make([]float32, dim), make([]float32, dim)
	a[0], a[256], a[257] = 1<<27, 1<<27, 1
	b[0], b[256], b[257] = -(1 << 27), 1<<27, 1
	want := dot32(a, b)
	if want < NearDupSemanticCandidateCos {
		t.Fatalf("setup: dot32 = %v", want)
	}
	qa1, qa2 := suffixNorms(a)
	eb1, eb2 := suffixNorms(b)
	got, pass := dot32Bounded(a, b, qa1, qa2, eb1, eb2, NearDupSemanticCandidateCos)
	if !pass || got != want {
		t.Fatalf("dot32Bounded = (%v, %v), dot32 %v", got, pass, want)
	}
	// Unit rows, what VectorCache.Put stores, keep the early exit.
	u := makeUnitVec(rand.New(rand.NewPCG(5, 391)), 768)
	if t1, t2 := suffixNorms(u); math.IsInf(t1, 1) || math.IsInf(t2, 1) {
		t.Fatalf("unit row lost its suffix norms: %v %v", t1, t2)
	}
}

// The digested job-board semantic candidate, found through the place index
// and the bounded dot product, must be the one a brute-force scan of every
// employer finds (place fit, then the highest cosine, then the earliest rank),
// with the same formatted cosine, over random places and random vectors that
// include exact ties.
func TestNearDupDigestedSemanticRandomParity(t *testing.T) {
	for seed := range uint64(8) {
		rng := rand.New(rand.NewPCG(seed, 3900))
		dim := []int{3, 768}[seed%2]
		l := openLedger(t)
		type item struct {
			key   posting.Key
			vec   []float32
			place *placeParse
		}
		vecs := map[string][]float32{}
		var emps, boards []item
		for id := range 60 {
			loc := randomPlaceText(rng)
			title := fmt.Sprintf("EmpTitle %d", id)
			v := makeUnitVec(rng, dim)
			if id > 0 && rng.IntN(6) == 0 {
				v = emps[rng.IntN(len(emps))].vec // an exact tie with an earlier employer
			}
			vecs[title] = v
			k := ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("emp-%03d", id)), fmt.Sprintf("EmpCo%d", id), title, loc,
				words(fmt.Sprintf("empbody%d", id), 80), t0.Add(time.Duration(id)*time.Second), posting.Digested)
			emps = append(emps, item{key: k, vec: v, place: parsePlace(posting.Posting{Location: loc})})
		}
		for id := range 30 {
			loc := randomPlaceText(rng)
			title := fmt.Sprintf("DiceTitle %d", id)
			// Blend with an employer the place fits when there is one, so most
			// board postings have candidates to rank.
			place := parsePlace(posting.Posting{Location: loc})
			target := emps[rng.IntN(len(emps))].vec
			for _, j := range rng.Perm(len(emps)) {
				if placeFitOf(place, emps[j].place) != placeConflict {
					target = emps[j].vec
					break
				}
			}
			v := blendUnitVec(target, makeUnitVec(rng, dim), []float64{0.99, 0.94, 0.89, 0.7}[rng.IntN(4)])
			vecs[title] = v
			k := ndPut(t, l, boardKey(t, "dc", fmt.Sprintf("dice-%03d", id)), fmt.Sprintf("StaffCo%d", id), title, loc,
				words(fmt.Sprintf("dicebody%d", id), 80), t1.Add(time.Duration(id)*time.Second), posting.Digested)
			boards = append(boards, item{key: k, vec: v, place: parsePlace(posting.Posting{Location: loc})})
		}
		rep := annotate(t, l, t1, NearDupOptions{
			Deadline:                 time.Minute,
			DigestedSimilarityBudget: time.Minute,
			CachedVector: func(title, _ string) ([]float32, bool) {
				v, ok := vecs[title]
				return v, ok
			},
		})
		if rep.Partial || rep.DigestedSimilaritySkipped != 0 {
			t.Fatalf("seed %d: run cut short: %+v", seed, rep)
		}
		found := 0
		for _, d := range boards {
			bestIdx, bestCos := -1, 0.0
			for j, e := range emps {
				if placeFitOf(d.place, e.place) == placeConflict {
					continue
				}
				cos := dot32(d.vec, e.vec)
				if math.IsNaN(cos) || cos < NearDupSemanticCandidateCos {
					continue
				}
				if bestIdx < 0 || cos > bestCos || (cos == bestCos && j < bestIdx) {
					bestIdx, bestCos = j, cos
				}
			}
			wantKey, wantCos := "", ""
			if bestIdx >= 0 {
				wantKey, wantCos = string(emps[bestIdx].key), strconv.FormatFloat(bestCos, 'f', 3, 64)
				found++
			}
			got := rec(t, l, d.key)
			if got.Annotations[AnnDupCandidateOf] != wantKey || got.Annotations[AnnDupCosine] != wantCos {
				t.Fatalf("seed %d board %s: got (%q, %q), brute force (%q, %q)", seed, d.key,
					got.Annotations[AnnDupCandidateOf], got.Annotations[AnnDupCosine], wantKey, wantCos)
			}
		}
		if found < len(boards)/4 {
			t.Fatalf("seed %d: only %d of %d board postings had a candidate; the parity check compared too little", seed, found, len(boards))
		}
	}
}
