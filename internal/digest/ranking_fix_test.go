package digest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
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
	if got := first(Options{HalfLifeDays: 365}); got != "gh:a:old" {
		t.Errorf("half-life 365: %s leads, want the excellent older one", got)
	}
	if got := first(Options{HalfLifeDays: 2}); got != "gh:a:fresh" {
		t.Errorf("half-life 2: %s leads, want the fresh one", got)
	}
	// An unusable half-life falls back to the default rather than ranking by NaN.
	for _, h := range []float64{-5, 0, 1e9} {
		if got := first(Options{HalfLifeDays: h}); got != "gh:a:fresh" {
			t.Errorf("half-life %v: %s leads, want the default order", h, got)
		}
	}
}

func inPlace(r ledger.Record, loc string, remote bool) ledger.Record {
	r.Posting.Location = loc
	r.Posting.Remote = remote
	return r
}

// At most three roles of one company lead the ranked section, and exact
// company + title + location duplicates collapse into one row carrying a
// similar count; only rendered representatives are returned in keys so
// unrendered siblings remain Explained for the next run.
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
	md, keys := Render(recs, nil, day, Counts{})
	if len(keys) != 8 {
		t.Fatalf("every rendered role is returned as new: %v", keys)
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
		t.Errorf("heading must count rendered roles:\n%s", md)
	}

	dup := []ledger.Record{
		aged(rec("gh:a:1", posting.Explained, "ML  Engineer", fit("strong_fit")), 1),
		aged(rec("gh:a:2", posting.Explained, "ml engineer!", fit("strong_fit")), 1),
		aged(rec("gh:a:3", posting.Explained, "Data Engineer", fit("strong_fit")), 1),
	}
	md, keys, shown := RenderShown(dup, nil, day, Counts{}, Options{})
	if want := []posting.Key{"gh:a:1", "gh:a:3"}; !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v (unrendered sibling must stay out of keys)", keys, want)
	}
	shownSet := map[posting.Key]bool{}
	for _, s := range shown {
		shownSet[s.Key] = true
	}
	for _, k := range keys {
		if !shownSet[k] {
			t.Errorf("returned key %s is not in shown impressions", k)
		}
	}
	if !strings.Contains(md, "## Ranked roles (2)") {
		t.Errorf("heading must count rendered rows (2):\n%s", md)
	}
	if n := strings.Count(md, "\n### "); n != 2 {
		t.Errorf("%d role rows, want 2 (the duplicates collapse):\n%s", n, md)
	}
	if !strings.Contains(md, "- Similar: 1 more listing(s) of this title at this company\n") {
		t.Errorf("the collapsed row must preserve the similar line format:\n%s", md)
	}

	// Simulate marking returned keys Digested: the unrendered sibling remains
	// Explained and is rendered on the next digest run.
	digested := map[posting.Key]bool{}
	for _, k := range keys {
		digested[k] = true
	}
	next := make([]ledger.Record, len(dup))
	for i, r := range dup {
		if digested[r.Key] {
			r.Status = posting.Digested
		}
		next[i] = r
	}
	md2, keys2, shown2 := RenderShown(next, nil, day, Counts{}, Options{})
	if want := []posting.Key{"gh:a:2"}; !slices.Equal(keys2, want) {
		t.Fatalf("next run keys = %v, want %v (unrendered sibling must stay eligible)", keys2, want)
	}
	if !strings.Contains(md2, "## Ranked roles (1)") || len(shown2) != 1 || shown2[0].Key != "gh:a:2" {
		t.Errorf("next run must render gh:a:2 once, got shown=%v:\n%s", shown2, md2)
	}
}

func TestDigestDistinctLanguagesAndLocationsRenderSeparately(t *testing.T) {
	recs := []ledger.Record{
		inPlace(aged(rec("gh:a:cpp", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1), "San Francisco, CA", false),
		inPlace(aged(rec("gh:a:cs", posting.Explained, "Senior C# Engineer", fit("strong_fit")), 1), "San Francisco, CA", false),
		inPlace(aged(rec("gh:a:dotnet", posting.Explained, "Senior .NET Engineer", fit("strong_fit")), 1), "San Francisco, CA", false),
		inPlace(aged(rec("gh:a:nyc", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1), "New York, NY", false),
		inPlace(aged(rec("gh:a:rem-us", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1), "Remote - US", false),
		inPlace(aged(rec("gh:a:rem-eu", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1), "Remote - Europe", false),
	}
	md, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{})
	if len(keys) != len(recs) {
		t.Fatalf("got %d keys (%v), want all %d distinct roles", len(keys), keys, len(recs))
	}
	if len(shown) != len(recs) {
		t.Fatalf("got %d shown, want %d", len(shown), len(recs))
	}
	if !strings.Contains(md, fmt.Sprintf("## Ranked roles (%d)", len(recs))) {
		t.Errorf("heading must count all %d rendered roles:\n%s", len(recs), md)
	}
	if strings.Contains(md, "Similar:") {
		t.Errorf("distinct languages, cities, and remote scopes must not collapse:\n%s", md)
	}
}

func TestDigestLegalSuffixVariantsShareCompanyCap(t *testing.T) {
	variants := []string{"Acme", "Acme, Inc.", "ACME LLC", "Acme Corporation", "Acmé Ltd."}
	var recs []ledger.Record
	for i, co := range variants {
		r := aged(rec(fmt.Sprintf("gh:acme:%d", i), posting.Explained, fmt.Sprintf("Acme role %d", i), fit("strong_fit")), 1)
		recs = append(recs, inCompany(r, co))
	}
	for i := 0; i < 50; i++ {
		r := aged(rec(fmt.Sprintf("gh:other:%02d", i), posting.Explained, fmt.Sprintf("Other role %d", i), fit("partial_fit")), 1)
		recs = append(recs, inCompany(r, fmt.Sprintf("OtherCo%02d", i)))
	}
	_, keys := Render(recs, nil, day, Counts{})
	if len(keys) != len(recs) {
		t.Fatalf("expected all %d roles, got %d", len(recs), len(keys))
	}
	acmeTop50 := 0
	for _, k := range keys[:50] {
		if strings.HasPrefix(string(k), "gh:acme:") {
			acmeTop50++
		}
	}
	if acmeTop50 != 3 {
		t.Errorf("got %d Acme variants in top 50, want 3 (shared company cap)", acmeTop50)
	}
}

func TestTopOpenDiversity(t *testing.T) {
	var recs []ledger.Record
	for i := 0; i < 6; i++ {
		r := aged(rec(fmt.Sprintf("gh:big:%d", i), posting.Digested, fmt.Sprintf("Big role %d", i), fit("strong_fit")), 3)
		recs = append(recs, inCompany(r, "BigCo"))
	}
	for i := 0; i < 3; i++ {
		r := aged(rec(fmt.Sprintf("gh:small:%d", i), posting.Digested, fmt.Sprintf("Small role %d", i), fit("partial_fit")), 3)
		recs = append(recs, inCompany(r, fmt.Sprintf("Small%d", i)))
	}
	_, _, shown := RenderShown(recs, nil, day, Counts{}, Options{TopOpen: 6})
	got := sectionKeys(shown, SectionTopOpen)
	if len(got) != 6 {
		t.Fatalf("top open %v", got)
	}
	big := 0
	for _, k := range got {
		if strings.HasPrefix(k, "gh:big:") {
			big++
		}
	}
	if big > 3 {
		t.Errorf("%d BigCo roles in top open %v", big, got)
	}
}
