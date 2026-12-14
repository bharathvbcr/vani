package pipeline

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// nearDupBenchLedger is a synthetic ledger shaped like the live one: about
// 60,000 open postings, of which 13,000 are digested Dice postings (the
// digested job-board subjects), 45,000 digested employer postings and 2,000
// new employer postings. Every tenth Dice posting copies an employer
// posting, a third of them each way: its company, title and text under a
// country-only location (a fold by the job-board place rule); its title and
// text under a longer company name and the city spelled out with its state
// and country (the company relation and the state-or-area place fit); its
// company, title and place behind a wrapper of other text (full-text
// containment). The rest are unrelated text. Company names are distinct
// words ("Co12") under coFormat "Co%d", as real employers' are; "Company %d"
// gives every name the same generic first word, so all are related to one
// another (relatedCompany): BenchmarkNearDupStageGenericFirstWord, and
// TestNearDupGenericFirstWordIsBounded for its bound.
func nearDupBenchLedger(b *testing.B, coFormat string) *eventLedger {
	b.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	vocab := make([]string, 4000)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("w%d", i)
	}
	text := func() string {
		var sb strings.Builder
		for range 120 {
			sb.WriteString(vocab[r.IntN(len(vocab))])
			sb.WriteByte(' ')
		}
		return sb.String()
	}
	roles := []string{"Software Engineer", "Senior Software Engineer", "Staff Engineer", "Data Scientist", "ML Engineer",
		"Product Manager", "Site Reliability Engineer", "Backend Engineer", "Frontend Engineer", "Research Scientist"}
	cities := []string{"Austin, TX", "Denver, CO", "Seattle, WA", "New York, NY", "San Francisco, CA", "Boston, MA"}
	spelled := []string{"Austin, Texas, USA", "Denver, Colorado, USA", "Seattle, Washington, USA", "New York, New York, USA",
		"San Francisco, California, USA", "Boston, Massachusetts, USA"}
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record
	add := func(k posting.Key, st posting.Status, co, title, loc, desc string, at time.Time) {
		recs = append(recs, ledger.Record{Key: k, Status: st, FirstSeen: at,
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: co, Title: title, Location: loc, Description: desc}})
	}
	type src struct {
		co, title, desc string
		city            int
	}
	var employer []src
	for i := range 47000 {
		k, err := posting.GreenhouseKey(fmt.Sprintf("co%d", i%2000), fmt.Sprint(i))
		if err != nil {
			b.Fatal(err)
		}
		s := src{fmt.Sprintf(coFormat, i%2000), roles[r.IntN(len(roles))] + fmt.Sprintf(" %d", r.IntN(40)), text(), r.IntN(len(cities))}
		employer = append(employer, s)
		st := posting.Digested
		if i >= 45000 {
			st = posting.Live
		}
		add(k, st, s.co, s.title, cities[s.city], s.desc, base.Add(time.Duration(i)*time.Minute))
	}
	for i := range 13000 {
		k, err := posting.DiceKey("dice", fmt.Sprintf("guid-%d", i))
		if err != nil {
			b.Fatal(err)
		}
		s := src{fmt.Sprintf(coFormat, r.IntN(2000)), roles[r.IntN(len(roles))] + fmt.Sprintf(" %d", r.IntN(40)), text(), 0}
		loc := "United States"
		switch i % 30 {
		case 0:
			s = employer[r.IntN(45000)]
		case 10:
			s = employer[r.IntN(45000)]
			s.co += " Systems"
			loc = spelled[s.city]
		case 20:
			s = employer[r.IntN(45000)]
			s.desc = "Company Description " + text() + s.desc
			loc = cities[s.city]
		}
		add(k, posting.Digested, s.co, s.title, loc, s.desc, base.Add(time.Duration(i)*time.Minute+30*time.Second))
	}
	return &eventLedger{recs: recs}
}

// BenchmarkNearDupStage is the whole stage (setup and compare, writes
// captured in memory) on nearDupBenchLedger, with the default deadline. The
// ms metrics are the report's SetupTook and CompareTook of the last run.
func BenchmarkNearDupStage(b *testing.B) { benchNearDupStage(b, nearDupBenchLedger(b, "Co%d")) }

// BenchmarkNearDupStageGenericFirstWord is BenchmarkNearDupStage with every
// company named "Company N": every pair of names is related, so each job-board
// copy compares up to NearDupMaxCandidates employer postings of its role.
func BenchmarkNearDupStageGenericFirstWord(b *testing.B) {
	benchNearDupStage(b, nearDupBenchLedger(b, "Company %d"))
}

// nearDupLargeEmployerLedger models a single large employer with 3,000 open
// and digested postings sharing common title tokens across roles and cities
// (2,400 digested employer, 300 live employer, 300 digested Dice postings).
// Without the early rank cutoff and subjDigestedEmployer roleIndex fast path,
// every digested employer posting scans the full token posting lists for the
// company.
func nearDupLargeEmployerLedger(tb testing.TB) *eventLedger {
	tb.Helper()
	r := rand.New(rand.NewPCG(7, 11))
	vocab := make([]string, 800)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("t%d", i)
	}
	text := func() string {
		var sb strings.Builder
		for range 80 {
			sb.WriteString(vocab[r.IntN(len(vocab))])
			sb.WriteByte(' ')
		}
		return sb.String()
	}
	roles := []string{
		"Software Engineer", "Senior Software Engineer", "Staff Software Engineer",
		"Principal Software Engineer", "Backend Software Engineer", "Frontend Software Engineer",
		"Full Stack Software Engineer", "Platform Software Engineer", "Systems Software Engineer",
		"Machine Learning Software Engineer",
	}
	cities := []string{"Austin, TX", "Seattle, WA", "New York, NY", "San Francisco, CA", "Boston, MA", "Denver, CO"}
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record
	add := func(k posting.Key, st posting.Status, title, loc, desc string, at time.Time) {
		recs = append(recs, ledger.Record{Key: k, Status: st, FirstSeen: at,
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: "MegaCorp", Title: title, Location: loc, Description: desc}})
	}
	for i := range 2700 {
		k, err := posting.GreenhouseKey("megacorp", fmt.Sprint(i))
		if err != nil {
			tb.Fatal(err)
		}
		title := fmt.Sprintf("%s %d", roles[r.IntN(len(roles))], r.IntN(30))
		loc := cities[r.IntN(len(cities))]
		st := posting.Digested
		if i >= 2400 {
			st = posting.Live
		}
		add(k, st, title, loc, text(), base.Add(time.Duration(i)*time.Minute))
	}
	for i := range 300 {
		k, err := posting.DiceKey("dice", fmt.Sprintf("mega-%d", i))
		if err != nil {
			tb.Fatal(err)
		}
		title := fmt.Sprintf("%s %d", roles[r.IntN(len(roles))], r.IntN(30))
		loc := cities[r.IntN(len(cities))]
		add(k, posting.Digested, title, loc, text(), base.Add(time.Duration(i)*time.Minute+30*time.Second))
	}
	return &eventLedger{recs: recs}
}

// BenchmarkNearDupStageLargeEmployer benchmarks a single large employer with
// thousands of open and digested postings sharing common title tokens.
func BenchmarkNearDupStageLargeEmployer(b *testing.B) {
	benchNearDupStage(b, nearDupLargeEmployerLedger(b))
}

// BenchmarkNearDupStageMultiCityEmployer models large national employers
// posting the same roles across dozens of distinct cities, exercising
// roleLocIndex narrowing for subjDigestedEmployer and flat scratch counters
// under high per-company token fan-out.
func BenchmarkNearDupStageMultiCityEmployer(b *testing.B) {
	b.Helper()
	r := rand.New(rand.NewPCG(7, 13))
	vocab := make([]string, 4000)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("w%d", i)
	}
	text := func() string {
		var sb strings.Builder
		for range 120 {
			sb.WriteString(vocab[r.IntN(len(vocab))])
			sb.WriteByte(' ')
		}
		return sb.String()
	}
	roles := []string{
		"Software Engineer", "Senior Software Engineer", "Staff Software Engineer",
		"Data Scientist", "Product Manager", "Site Reliability Engineer",
	}
	cities := make([]string, 40)
	for i := range cities {
		cities[i] = fmt.Sprintf("City%d, TX", i)
	}
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record
	// 5 large national employers x 1,000 digested employer postings + 40 live each.
	for i := range 5200 {
		coIdx := i % 5
		k, err := posting.GreenhouseKey(fmt.Sprintf("natco%d", coIdx), fmt.Sprint(i))
		if err != nil {
			b.Fatal(err)
		}
		st := posting.Digested
		if i >= 5000 {
			st = posting.Live
		}
		recs = append(recs, ledger.Record{
			Key:       k,
			Status:    st,
			FirstSeen: base.Add(time.Duration(i) * time.Minute),
			Posting: posting.Posting{
				Key:         k,
				ATS:         k.ATS(),
				Company:     fmt.Sprintf("NationalCo%d", coIdx),
				Title:       roles[r.IntN(len(roles))],
				Location:    cities[r.IntN(len(cities))],
				Description: text(),
			},
		})
	}
	// 500 digested job-board postings across the same large employers.
	for i := range 500 {
		coIdx := i % 5
		k, err := posting.DiceKey("dice", fmt.Sprintf("nat-guid-%d", i))
		if err != nil {
			b.Fatal(err)
		}
		recs = append(recs, ledger.Record{
			Key:       k,
			Status:    posting.Digested,
			FirstSeen: base.Add(time.Duration(5200+i) * time.Minute),
			Posting: posting.Posting{
				Key:         k,
				ATS:         k.ATS(),
				Company:     fmt.Sprintf("NationalCo%d", coIdx),
				Title:       roles[r.IntN(len(roles))],
				Location:    cities[r.IntN(len(cities))],
				Description: text(),
			},
		})
	}
	benchNearDupStage(b, &eventLedger{recs: recs})
}

func benchNearDupStage(b *testing.B, l *eventLedger) {
	b.ReportAllocs()
	b.ResetTimer()
	var rep NearDupReport
	for b.Loop() {
		l.evs = nil
		var err error
		rep, err = AnnotateNearDuplicates(ctx, l, time.Now(), NearDupOptions{})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(rep.SetupTook.Microseconds())/1000, "setup-ms")
	b.ReportMetric(float64(rep.CompareTook.Microseconds())/1000, "compare-ms")
	b.ReportMetric(float64(rep.Subjects), "subjects")
	b.ReportMetric(float64(rep.DigestedBoardDuplicates), "board-folds")
	b.ReportMetric(float64(rep.DigestedEmployerDuplicates), "employer-folds")
	if rep.Partial {
		b.ReportMetric(1, "partial")
	}
}

// BenchmarkNearDupDigestedSemanticCandidate benchmarks Phase 2 cached semantic
// candidate lookup with 768-dimensional vectors stored in semantic.VectorCache
// and accessed via semantic.NewCachedDupVectorLookup under NearDupDeadline, at
// 2,000 employer and 500 Dice postings (the whole search fits the deadline)
// and at 20,000 and 2,000 (live-like: the vector cache holds at most 25,000
// vectors, so the search is bounded by the deadline and semantic-cands and
// sim-skipped say how far it got).
func BenchmarkNearDupDigestedSemanticCandidate(b *testing.B) {
	for _, size := range [][2]int{{2000, 500}, {20000, 2000}} {
		b.Run(fmt.Sprintf("emp=%d/board=%d", size[0], size[1]), func(b *testing.B) {
			benchDigestedSemanticCandidate(b, size[0], size[1])
		})
	}
}

func benchDigestedSemanticCandidate(b *testing.B, nEmp, nDice int) {
	const dim = 768
	rng := rand.New(rand.NewPCG(101, 202))
	unitVec := func() []float32 {
		v := make([]float32, dim)
		var sum float64
		for i := range v {
			x := rng.NormFloat64()
			v[i] = float32(x)
			sum += float64(v[i]) * float64(v[i])
		}
		inv := float32(1 / math.Sqrt(sum))
		for i := range v {
			v[i] *= inv
		}
		return v
	}

	vc, err := semantic.OpenVectorCache(b.TempDir(), nEmp+nDice+100)
	if err != nil {
		b.Fatal(err)
	}
	emb := semantic.NewFakeEmbedder(dim, nil)
	model := emb.Model()

	empLocs := []string{
		"Seattle, WA, USA", "Austin, TX, USA", "New York, NY, USA",
		"San Francisco, CA, USA", "Boston, MA, USA", "Denver, CO, USA",
		"Chicago, IL, USA", "Atlanta, GA, USA", "United States",
		"London, United Kingdom", "Toronto, Canada", "Remote",
	}
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var recs []ledger.Record
	empVecs := make([][]float32, nEmp)
	for i := range nEmp {
		k, err := posting.GreenhouseKey(fmt.Sprintf("emp%d", i), fmt.Sprint(i))
		if err != nil {
			b.Fatal(err)
		}
		title := fmt.Sprintf("Employer Role %d", i)
		desc := fmt.Sprintf("Employer description %d %s", i, strings.Repeat("alpha ", 40))
		loc := empLocs[i%len(empLocs)]
		recs = append(recs, ledger.Record{
			Key: k, Status: posting.Digested, FirstSeen: base.Add(time.Duration(i) * time.Minute),
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: fmt.Sprintf("EmpCo%d", i), Title: title, Location: loc, Description: desc},
		})
		v := unitVec()
		empVecs[i] = v
		if err := vc.Put(model, semantic.KindSimilarity, semantic.DupText(title, desc), v); err != nil {
			b.Fatal(err)
		}
	}
	for i := range nDice {
		k, err := posting.DiceKey("dice", fmt.Sprintf("guid-%d", i))
		if err != nil {
			b.Fatal(err)
		}
		title := fmt.Sprintf("Board Role %d", i)
		desc := fmt.Sprintf("Board description %d %s", i, strings.Repeat("beta ", 40))
		loc := empLocs[i%len(empLocs)]
		recs = append(recs, ledger.Record{
			Key: k, Status: posting.Digested, FirstSeen: base.Add(time.Duration(nEmp+i) * time.Minute),
			Posting: posting.Posting{Key: k, ATS: k.ATS(), Company: fmt.Sprintf("Staffing%d", i), Title: title, Location: loc, Description: desc},
		})
		var v []float32
		if i%10 == 0 {
			// Near-duplicate of a same-location employer posting.
			target := empVecs[i%nEmp]
			noise := unitVec()
			v = make([]float32, dim)
			var sum float64
			for d := range dim {
				v[d] = float32(0.95*float64(target[d]) + 0.31225*float64(noise[d]))
				sum += float64(v[d]) * float64(v[d])
			}
			inv := float32(1 / math.Sqrt(sum))
			for d := range dim {
				v[d] *= inv
			}
		} else {
			v = unitVec()
		}
		if err := vc.Put(model, semantic.KindSimilarity, semantic.DupText(title, desc), v); err != nil {
			b.Fatal(err)
		}
	}
	l := &eventLedger{recs: recs}
	lookup := semantic.NewCachedDupVectorLookup(emb, vc)

	b.ReportAllocs()
	b.ResetTimer()
	var rep NearDupReport
	for b.Loop() {
		l.evs = nil
		rep, err = AnnotateNearDuplicates(ctx, l, time.Now(), NearDupOptions{
			Deadline:     NearDupDeadline,
			CachedVector: lookup,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(rep.CompareTook.Microseconds())/1000, "compare-ms")
	b.ReportMetric(float64(rep.SimilarityTook.Microseconds())/1000, "sim-ms")
	b.ReportMetric(float64(rep.DigestedSemanticCandidates), "semantic-cands")
	b.ReportMetric(float64(rep.DigestedSimilaritySkipped), "sim-skipped")
	if rep.Partial {
		b.ReportMetric(1, "partial")
	}
}
