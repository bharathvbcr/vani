package pipeline

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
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
