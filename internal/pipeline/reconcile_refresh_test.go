package pipeline

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// refreshPerKey is the per-key refresh ledgerIndex.refresh replaced (one
// slices.Insert/Delete per touched key), kept as the parity oracle and the
// benchmark baseline.
func (x *ledgerIndex) refreshPerKey(l ledger.Ledger) {
	for k := range x.touched {
		r, ok := l.Get(k)
		if !ok {
			continue
		}
		if old, had := x.info[k]; had {
			x.remove(k)
			x.events = refTimeDrop(x.events, old.last)
		} else {
			x.keys = insertSorted(x.keys, k)
		}
		in := infoOf(r)
		x.add(k, in)
		x.events = refTimeInsert(x.events, in.last)
	}
	clear(x.touched)
}

func refTimeInsert(ts []time.Time, t time.Time) []time.Time {
	if t.IsZero() {
		return ts
	}
	i, _ := slices.BinarySearchFunc(ts, t, time.Time.Compare)
	return slices.Insert(ts, i, t)
}

func refTimeDrop(ts []time.Time, t time.Time) []time.Time {
	if t.IsZero() {
		return ts
	}
	if i, found := slices.BinarySearchFunc(ts, t, time.Time.Compare); found {
		return slices.Delete(ts, i, i+1)
	}
	return ts
}

// refreshRec is a random record for the refresh parity test: few companies,
// titles, places, links and instants, so tuples, links, duplicate_of targets
// and event times collide often.
func refreshRec(rng *rand.Rand, k posting.Key, base time.Time) ledger.Record {
	statuses := []posting.Status{posting.Live, posting.Digested, posting.Dead, posting.Duplicate}
	st := statuses[rng.IntN(len(statuses))]
	var last time.Time
	switch rng.IntN(4) {
	case 0: // zero: not history
	case 1: // a shared instant in another zone
		last = base.Add(time.Duration(rng.IntN(5)) * time.Hour).In(time.FixedZone("x", 3600*rng.IntN(3)))
	default:
		last = base.Add(time.Duration(rng.IntN(40)) * time.Minute)
	}
	r := ledger.Record{
		Key: k, Status: st, FirstSeen: base.Add(-time.Duration(rng.IntN(10)) * time.Hour), LastEvent: last,
		Posting: posting.Posting{
			Key: k, ATS: k.ATS(),
			Company:  fmt.Sprintf("Co%d", rng.IntN(4)),
			Title:    fmt.Sprintf("Engineer %d", rng.IntN(3)),
			Location: []string{"Remote", "Austin, TX", ""}[rng.IntN(3)],
		},
	}
	if rng.IntN(3) == 0 {
		r.Posting.URL = fmt.Sprintf("https://jobs.example.com/view/%d", rng.IntN(6))
	}
	if st == posting.Duplicate {
		r.Annotations = map[string]string{DuplicateOfKey: fmt.Sprintf("gh:co:%03d", rng.IntN(30))}
	}
	return r
}

// The batched refresh must leave exactly the index the per-key refresh leaves
// and a fresh buildIndex reads, over random touch sets: updated records (new,
// unchanged, zero and zone-shifted instants, status, tuple, link and
// duplicate_of changes), new keys in any order, touched keys the ledger never
// got (a failed write), repeated rounds and empty rounds.
func TestLedgerIndexRefreshBatchMatchesPerKey(t *testing.T) {
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 389))
		l := &memLedger{recs: map[posting.Key]ledger.Record{}}
		keyOf := func(i int) posting.Key {
			if i%5 == 0 {
				return posting.Key(fmt.Sprintf("pg:example.com:%03d", i)) // weak key
			}
			return posting.Key(fmt.Sprintf("gh:co:%03d", i))
		}
		for i := range rng.IntN(40) {
			k := keyOf(i * 2)
			l.recs[k] = refreshRec(rng, k, base)
		}
		batch, perKey := buildIndex(l), buildIndex(l)
		for round := range 6 {
			touched := map[posting.Key]bool{}
			if round != 3 { // round 3 touches nothing
				for range rng.IntN(25) {
					k := keyOf(rng.IntN(90))
					touched[k] = true
					switch rng.IntN(5) {
					case 0: // a failed write: touched, never in the ledger (unless it already was)
					case 1: // unchanged record
						if r, ok := l.recs[k]; ok {
							l.recs[k] = r
						}
					default:
						r := refreshRec(rng, k, base)
						if old, ok := l.recs[k]; ok && rng.IntN(3) == 0 {
							r.LastEvent = old.LastEvent // same instant, other fields change
						}
						l.recs[k] = r
					}
				}
			}
			for k := range touched {
				batch.touched[k] = true
				perKey.touched[k] = true
			}
			batch.refresh(l)
			perKey.refreshPerKey(l)
			if len(batch.touched) != 0 {
				t.Fatalf("seed %d round %d: touched not cleared", seed, round)
			}
			indexEqual(t, batch, perKey)
			indexEqual(t, batch, buildIndex(l))
			if !slices.IsSortedFunc(batch.events, time.Time.Compare) || !slices.IsSorted(batch.keys) {
				t.Fatalf("seed %d round %d: index slices not sorted", seed, round)
			}
		}
	}
}

func TestMergeAndDropSorted(t *testing.T) {
	cmpInt := func(a, b int) int { return a - b }
	for seed := range uint64(500) {
		rng := rand.New(rand.NewPCG(seed, 7))
		s := make([]int, rng.IntN(20))
		for i := range s {
			s[i] = rng.IntN(10)
		}
		slices.Sort(s)
		add := make([]int, rng.IntN(8))
		for i := range add {
			add[i] = rng.IntN(12)
		}
		want := slices.Clone(s)
		for _, v := range add {
			i, _ := slices.BinarySearch(want, v)
			want = slices.Insert(want, i, v)
		}
		got := mergeSorted(slices.Clone(s), slices.Clone(add), cmpInt)
		if !slices.Equal(got, want) {
			t.Fatalf("merge %v + %v = %v, want %v", s, add, got, want)
		}
		drop := make([]int, rng.IntN(8))
		for i := range drop {
			drop[i] = rng.IntN(12) // some absent, some repeated
		}
		want = slices.Clone(s)
		for _, v := range drop {
			if i, found := slices.BinarySearch(want, v); found {
				want = slices.Delete(want, i, i+1)
			}
		}
		got = dropSorted(slices.Clone(s), slices.Clone(drop), cmpInt)
		if !slices.Equal(got, want) {
			t.Fatalf("drop %v - %v = %v, want %v", s, drop, got, want)
		}
	}
}

// BenchmarkLedgerIndexRefresh measures one refresh at live ledger scale
// (N = 150,000 records) for a board touching M keys, 90% existing records
// with a new last event and 10% new keys interleaved with existing ones.
// "batch" is ledgerIndex.refresh, "perkey" the per-key path it replaced.
//
//	go test -run '^$' -bench BenchmarkLedgerIndexRefresh -benchmem ./internal/pipeline/
func BenchmarkLedgerIndexRefresh(b *testing.B) {
	for _, m := range []int{10, 100, 1_000, 10_000} {
		b.Run(fmt.Sprintf("M=%d/batch", m), func(b *testing.B) {
			benchLedgerIndexRefresh(b, 150_000, m, (*ledgerIndex).refresh)
		})
		b.Run(fmt.Sprintf("M=%d/perkey", m), func(b *testing.B) {
			benchLedgerIndexRefresh(b, 150_000, m, (*ledgerIndex).refreshPerKey)
		})
	}
}

func benchLedgerIndexRefresh(b *testing.B, total, touched int, refresh func(*ledgerIndex, ledger.Ledger)) {
	newCount := max(touched/10, 1)
	updateCount := touched - newCount
	baseTime := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	mk := func(k posting.Key, i int, t time.Time) ledger.Record {
		return ledger.Record{Key: k, Status: posting.Live, FirstSeen: t, LastEvent: t,
			Posting: posting.Posting{Key: k, ATS: posting.Greenhouse, Company: fmt.Sprintf("Company %03d", i%500),
				Title: fmt.Sprintf("Engineer %d", i), Location: "Remote"}}
	}
	l := &memLedger{recs: make(map[posting.Key]ledger.Record, total+newCount)}
	existing := make([]posting.Key, total)
	for i := range total {
		k := posting.Key(fmt.Sprintf("gh:co%03d:%06d", i%500, i))
		existing[i] = k
		l.recs[k] = mk(k, i, baseTime.Add(time.Duration(i%10_000)*time.Second))
	}
	idx := buildIndex(l)
	baseKeys, baseEvents := slices.Clone(idx.keys), slices.Clone(idx.events)
	updateKeys := make([]posting.Key, updateCount)
	baseRecs := make([]ledger.Record, updateCount)
	stride := total / max(updateCount, 1)
	for i := range updateCount {
		updateKeys[i] = existing[i*stride]
		baseRecs[i] = l.recs[updateKeys[i]]
	}
	newKeys := make([]posting.Key, newCount)
	for i := range newCount {
		k := posting.Key(fmt.Sprintf("gh:co%03d:%06d-new", i%500, i*(total/newCount)))
		newKeys[i] = k
		l.recs[k] = mk(k, i, baseTime.Add(time.Duration(20_000+i)*time.Second))
	}
	b.ReportAllocs()
	for iter := 0; b.Loop(); iter++ {
		b.StopTimer()
		for _, k := range newKeys {
			idx.remove(k)
			delete(idx.info, k)
		}
		for i, k := range updateKeys {
			idx.remove(k)
			idx.add(k, infoOf(baseRecs[i]))
			r := baseRecs[i]
			r.LastEvent = baseTime.Add(time.Duration(30_000+iter*updateCount+i) * time.Second)
			l.recs[k] = r
		}
		idx.keys = append(idx.keys[:0], baseKeys...)
		idx.events = append(idx.events[:0], baseEvents...)
		clear(idx.touched)
		for _, k := range updateKeys {
			idx.touched[k] = true
		}
		for _, k := range newKeys {
			idx.touched[k] = true
		}
		b.StartTimer()
		refresh(idx, l)
	}
}
