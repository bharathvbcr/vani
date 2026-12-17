package digest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/samecompany"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func inCompany(r ledger.Record, company string) ledger.Record {
	r.Posting.Company = company
	return r
}

// Equal priority breaks on relevance, not on the key: the one tie-break every
// list shares (jobinsight.ComparePriority).
func TestDigestTieBreaksOnRelevance(t *testing.T) {
	type cand struct {
		fit string
		age int
		res jobinsight.Result
	}
	build := func(key, fitv string, age int) ledger.Record {
		return aged(rec(key, posting.Explained, "Role "+key, fit(fitv)), age)
	}
	score := func(r ledger.Record) jobinsight.Result { return newScorer(nil, nil, day, Options{}).score(r) }
	var a, b *cand
	fits := []string{"strong_fit", "partial_fit", "adjacent"}
search:
	for _, fa := range fits {
		for ageA := 0; ageA < 40; ageA++ {
			ca := cand{fa, ageA, score(build("x", fa, ageA))}
			for _, fb := range fits {
				for ageB := 0; ageB < 40; ageB++ {
					cb := cand{fb, ageB, score(build("y", fb, ageB))}
					if ca.res.Score == cb.res.Score && ca.res.Relevance != cb.res.Relevance {
						a, b = &ca, &cb
						break search
					}
				}
			}
		}
	}
	if a == nil {
		t.Fatal("no fixture with equal priority and different relevance found")
	}
	hi, lo := a, b
	if lo.res.Relevance > hi.res.Relevance {
		hi, lo = lo, hi
	}
	// The key order opposes the relevance order, so a key-only tie-break fails.
	hiRec := build("gh:a:z", hi.fit, hi.age)
	loRec := build("gh:a:a", lo.fit, lo.age)
	hiRec.Posting.Title, loRec.Posting.Title = "High relevance", "Low relevance"
	for _, recs := range [][]ledger.Record{{hiRec, loRec}, {loRec, hiRec}} {
		_, keys := Render(recs, nil, day, Counts{})
		if want := []posting.Key{"gh:a:z", "gh:a:a"}; !slices.Equal(keys, want) {
			t.Fatalf("keys %v, want %v (equal priority %.1f, relevance %.1f over %.1f)", keys, want, hi.res.Score, hi.res.Relevance, lo.res.Relevance)
		}
	}
}

// The digest ages postings by the half-life it is given, as `vani jobs` does.
func TestDigestUsesGivenHalfLife(t *testing.T) {
	old := aged(rec("gh:a:old", posting.Explained, "Excellent but older", fit("strong_fit")), 21)
	fresh := aged(rec("gh:a:fresh", posting.Explained, "Mediocre and new", fit("adjacent")), 0)
	recs := []ledger.Record{old, fresh}
	first := func(o Options) posting.Key {
		_, keys := RenderWith(recs, nil, day, Counts{}, o)
		return keys[0]
	}
	if got := first(Options{}); got != "gh:a:fresh" {
		t.Fatalf("default half-life: %s leads, want the fresh one", got)
	}
	if got := first(Options{RankContext: &jobinsight.RankContext{HalfLifeDays: 365}}); got != "gh:a:old" {
		t.Errorf("half-life 365: %s leads, want the excellent older one", got)
	}
	if got := first(Options{RankContext: &jobinsight.RankContext{HalfLifeDays: 2}}); got != "gh:a:fresh" {
		t.Errorf("half-life 2: %s leads, want the fresh one", got)
	}
	// An unusable half-life falls back to the default rather than ranking by NaN.
	for _, h := range []float64{-5, 0, 1e9} {
		if got := first(Options{RankContext: &jobinsight.RankContext{HalfLifeDays: h}}); got != "gh:a:fresh" {
			t.Errorf("half-life %v: %s leads, want the default order", h, got)
		}
	}
}

// At most three roles of one company lead the ranked section, and no roles are
// collapsed by title: every selected posting renders in full with its own
// heading, URL, Digested key, and Shown entry.
func TestDigestDiversity(t *testing.T) {
	var recs []ledger.Record
	for i := 0; i < 5; i++ {
		k := fmt.Sprintf("gh:big:%d", i)
		r := aged(rec(k, posting.Explained, fmt.Sprintf("Big role %d", i), fit("strong_fit")), 1)
		recs = append(recs, inCompany(r, "BigCo"))
	}
	for i := 0; i < 3; i++ {
		k := fmt.Sprintf("gh:small:%d", i)
		r := aged(rec(k, posting.Explained, fmt.Sprintf("Small role %d", i), fit("partial_fit")), 1)
		recs = append(recs, inCompany(r, fmt.Sprintf("Small%d", i)))
	}
	md, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{})
	if len(keys) != 8 {
		t.Fatalf("every role is still new: %v", keys)
	}
	big := 0
	for _, k := range keys[:6] {
		if strings.HasPrefix(string(k), "gh:big:") {
			big++
		}
	}
	if big > 3 {
		t.Errorf("%d BigCo roles in the first six: %v", big, keys)
	}
	if !strings.Contains(md, "## Ranked roles (8)") {
		t.Errorf("heading must count every role:\n%s", md)
	}
	if strings.Contains(md, "Similar:") {
		t.Errorf("digest must not collapse rows into Similar:\n%s", md)
	}
	if got := sectionKeys(shown, SectionRanked); len(got) != len(keys) {
		t.Fatalf("shown ranked %d != keys %d", len(got), len(keys))
	}

	// Same-company roles with matching titles, language symbols (C++ vs C#), and
	// distinct locations all render as full rows with a 1-to-1 match across keys,
	// rendered URLs, and Shown entries.
	locRec := func(key, title, loc string) ledger.Record {
		r := aged(rec(key, posting.Explained, title, fit("strong_fit")), 1)
		r.Posting.Location = loc
		return r
	}
	full := []ledger.Record{
		locRec("gh:a:1", "ML  Engineer", "San Francisco, CA"),
		locRec("gh:a:2", "ml engineer!", "New York, NY"),
		locRec("gh:a:3", "Senior C++ Engineer", "Berlin"),
		locRec("gh:a:4", "Senior C# Engineer", "Berlin"),
	}
	md, keys, shown = RenderShown(full, nil, day, Counts{}, Options{})
	if len(keys) != len(full) {
		t.Fatalf("keys = %v, want %d", keys, len(full))
	}
	if n := strings.Count(md, "\n### "); n != len(full) {
		t.Errorf("%d role headings, want %d (no title folding):\n%s", n, len(full), md)
	}
	if strings.Contains(md, "Similar:") {
		t.Errorf("digest must not fold titles into Similar:\n%s", md)
	}
	shownRanked := sectionKeys(shown, SectionRanked)
	if len(shownRanked) != len(keys) {
		t.Fatalf("shown ranked %v != keys %v", shownRanked, keys)
	}
	for i, k := range keys {
		if shownRanked[i] != string(k) {
			t.Errorf("shown[%d] = %q, want %q", i, shownRanked[i], k)
		}
		wantURL := "<https://example.com/jobs/" + string(k) + ">"
		if !strings.Contains(md, wantURL) {
			t.Errorf("rendered digest missing URL %s for key %s:\n%s", wantURL, k, md)
		}
	}
}

// Legal-suffix variants (Acme, Acme, Inc.), accented names, and multiple boards
// sharing a watchlist domain share a single 3-row budget in the top 50, with
// surplus rows deferred below position 50 rather than dropped or folded.
func TestDigestCanonicalCompanyCap(t *testing.T) {
	co := samecompany.NewCompanies([]sources.Board{
		{ATS: posting.Greenhouse, Token: "acme-us", Company: "Acme", Domain: "acme.com"},
		{ATS: posting.Lever, Token: "acme-eu", Company: "Acme Europe", Domain: "acme.com"},
	})
	var recs []ledger.Record
	acmeInputs := []struct {
		key, company, title string
	}{
		{"gh:acme-us:1", "Acme", "Senior C++ Engineer"},
		{"lv:acme-eu:2", "Acme Europe", "Senior C# Engineer"},
		{"ab:other:3", "Acme, Inc.", "Staff Engineer"},
		{"ab:other:4", "Acme LLC", "Platform Engineer"},
		{"gh:acme-us:5", "Acme", "Distributed Systems Engineer"},
	}
	for _, a := range acmeInputs {
		r := aged(rec(a.key, posting.Explained, a.title, fit("strong_fit")), 1)
		recs = append(recs, inCompany(r, a.company))
	}
	// Fill 48 distinct employers so the top 50 window is full (3 Acme + 47 others)
	// and Acme's 4th and 5th roles are pushed to positions 51 and 52.
	for i := 0; i < 48; i++ {
		k := fmt.Sprintf("gh:other%02d:1", i)
		r := aged(rec(k, posting.Explained, fmt.Sprintf("Other Role %02d", i), fit("partial_fit")), 1)
		recs = append(recs, inCompany(r, fmt.Sprintf("OtherCo%02d", i)))
	}

	md, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{Companies: co})
	if len(keys) != len(recs) {
		t.Fatalf("keys = %d, want %d (no rows dropped)", len(keys), len(recs))
	}
	if strings.Contains(md, "Similar:") {
		t.Errorf("digest must not contain Similar:\n%s", md)
	}
	isAcme := func(k posting.Key) bool {
		return strings.HasPrefix(string(k), "gh:acme-us:") ||
			strings.HasPrefix(string(k), "lv:acme-eu:") ||
			strings.HasPrefix(string(k), "ab:other:")
	}
	acmeTop50 := 0
	for _, k := range keys[:jobinsight.DiversityWindow] {
		if isAcme(k) {
			acmeTop50++
		}
	}
	if acmeTop50 != jobinsight.DiversityPerCompany {
		t.Errorf("acme rows in top %d = %d, want %d", jobinsight.DiversityWindow, acmeTop50, jobinsight.DiversityPerCompany)
	}
	acmeBelow50 := 0
	for _, k := range keys[jobinsight.DiversityWindow:] {
		if isAcme(k) {
			acmeBelow50++
		}
	}
	if acmeBelow50 != 2 {
		t.Errorf("acme rows below top %d = %d, want 2", jobinsight.DiversityWindow, acmeBelow50)
	}
	shownRanked := sectionKeys(shown, SectionRanked)
	if len(shownRanked) != len(keys) {
		t.Fatalf("shown ranked %d != keys %d", len(shownRanked), len(keys))
	}
	for i, k := range keys {
		if shownRanked[i] != string(k) {
			t.Fatalf("shown[%d] = %q, want %q", i, shownRanked[i], k)
		}
		if !strings.Contains(md, "<https://example.com/jobs/"+string(k)+">") {
			t.Fatalf("missing rendered URL for %s", k)
		}
	}
}

func TestTopOpenDiversity(t *testing.T) {
	co := samecompany.NewCompanies([]sources.Board{
		{ATS: posting.Greenhouse, Token: "big-us", Company: "BigCo", Domain: "bigco.example"},
		{ATS: posting.Lever, Token: "big-eu", Company: "BigCo Europe", Domain: "bigco.example"},
	})
	recs := []ledger.Record{
		inCompany(aged(rec("gh:big-us:1", posting.Digested, "ML Engineer", fit("strong_fit")), 3), "BigCo"),
		inCompany(aged(rec("gh:big-us:2", posting.Digested, "ML Engineer", fit("strong_fit")), 3), "BigCo, Inc."),
		inCompany(aged(rec("lv:big-eu:3", posting.Digested, "Senior C++ Engineer", fit("strong_fit")), 3), "BigCo Europe"),
		inCompany(aged(rec("ab:big:4", posting.Digested, "Senior C# Engineer", fit("strong_fit")), 3), "BigCo LLC"),
		inCompany(aged(rec("gh:big-us:5", posting.Digested, "Platform Engineer", fit("strong_fit")), 3), "BigCo"),
	}
	for i := 0; i < 3; i++ {
		r := aged(rec(fmt.Sprintf("gh:small:%d", i), posting.Digested, fmt.Sprintf("Small role %d", i), fit("partial_fit")), 3)
		recs = append(recs, inCompany(r, fmt.Sprintf("Small%d", i)))
	}
	md, _, shown := RenderShown(recs, nil, day, Counts{}, Options{TopOpen: 6, Companies: co})
	got := sectionKeys(shown, SectionTopOpen)
	if len(got) != 6 {
		t.Fatalf("top open %v", got)
	}
	if strings.Contains(md, "Similar:") {
		t.Errorf("top open must not collapse rows into Similar:\n%s", md)
	}
	big := 0
	for _, k := range got {
		if strings.HasPrefix(k, "gh:big-us:") || strings.HasPrefix(k, "lv:big-eu:") || strings.HasPrefix(k, "ab:big:") {
			big++
		}
	}
	if big > 3 {
		t.Errorf("%d BigCo roles in top open %v", big, got)
	}
}
