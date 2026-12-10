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

// At most three roles of one company lead the ranked section, and exact
// company + title duplicates are one row carrying a similar count; every
// collapsed role is still returned as new, so it is marked Digested.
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

	r1 := aged(rec("gh:a:1", posting.Explained, "ML  Engineer", fit("strong_fit")), 0)
	r1.Posting.Location = "San Francisco, CA"
	r1.Posting.URL = "https://acme.example/jobs/1"
	r2 := aged(rec("dc:dice:2", posting.Explained, "ml engineer!", fit("strong_fit")), 1)
	r2.Posting.Location = "San Francisco, California"
	r2.Posting.URL = "https://dice.example/jobs/2"
	r3 := aged(rec("gh:a:3", posting.Explained, "Data Engineer", fit("strong_fit")), 1)
	r3.Posting.Location = "Austin, TX"
	r3.Posting.URL = "https://acme.example/jobs/3"
	dup := []ledger.Record{r1, r2, r3}
	md, keys, shown := RenderShown(dup, nil, day, Counts{}, Options{})
	if len(keys) != 3 {
		t.Fatalf("collapsed roles must still be returned as new: %v", keys)
	}
	if n := strings.Count(md, "\n### "); n != 2 {
		t.Errorf("%d role rows, want 2 (the duplicates collapse):\n%s", n, md)
	}
	if !strings.Contains(md, "Similar: 1 more") {
		t.Errorf("the collapsed row must carry a similar count:\n%s", md)
	}
	if !strings.Contains(md, "San Francisco, CA · via Dice: <https://dice.example/jobs/2>") {
		t.Errorf("collapsed sibling must include location, source, and clickable URL:\n%s", md)
	}
	shownRanked := sectionKeys(shown, SectionRanked)
	wantKeys := make([]string, len(keys))
	for i, k := range keys {
		wantKeys[i] = string(k)
	}
	if !slices.Equal(shownRanked, wantKeys) {
		t.Errorf("Shown impressions %v must match keys marked Digested %v", shownRanked, wantKeys)
	}

	// Unsafe sibling URLs and Markdown in sibling locations are escaped.
	u1 := aged(rec("gh:u:1", posting.Explained, "Systems Engineer", fit("strong_fit")), 0)
	u1.Posting.Location = "[click](https://evil.example)"
	u1.Posting.URL = "https://acme.example/u/1"
	u2 := aged(rec("gh:u:2", posting.Explained, "Systems Engineer", fit("strong_fit")), 1)
	u2.Posting.Location = "[click](https://evil.example)"
	u2.Posting.URL = "javascript:alert(1)"
	md, _, _ = RenderShown([]ledger.Record{u1, u2}, nil, day, Counts{}, Options{})
	if strings.Contains(md, "javascript:") || !strings.Contains(md, "(no valid link)") {
		t.Errorf("unsafe sibling URL must be refused:\n%s", md)
	}
	if strings.Contains(md, "[click](https://evil.example)") {
		t.Errorf("sibling location Markdown must be escaped:\n%s", md)
	}

	// Distinct language tokens and distinct locations/remote modes never collapse.
	distinct := []ledger.Record{
		aged(rec("gh:a:cpp", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1),
		aged(rec("gh:a:cs", posting.Explained, "Senior C# Engineer", fit("strong_fit")), 1),
		aged(rec("gh:a:ny", posting.Explained, "Senior C++ Engineer", fit("strong_fit")), 1),
	}
	distinct[0].Posting.Location = "San Francisco, CA"
	distinct[1].Posting.Location = "San Francisco, CA"
	distinct[2].Posting.Location = "New York, NY"
	md, keys, shown = RenderShown(distinct, nil, day, Counts{}, Options{})
	if len(keys) != 3 || len(sectionKeys(shown, SectionRanked)) != 3 {
		t.Fatalf("keys=%v shown=%v", keys, shown)
	}
	if n := strings.Count(md, "\n### "); n != 3 {
		t.Errorf("%d role rows, want 3 (distinct languages/locations must not collapse):\n%s", n, md)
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

	// Top open also renders inline sibling links and records Shown entries for siblings.
	t1Ann := fit("strong_fit")
	t1Ann[ledger.AnnRank], t1Ann[ledger.AnnCoverage] = "80", "80"
	t1 := aged(rec("gh:top:1", posting.Digested, "Staff Engineer", t1Ann), 3)
	t1.Posting.Company = "Acme"
	t1.Posting.Location = "Seattle, WA"
	t1.Posting.URL = "https://acme.example/top/1"
	t2 := aged(rec("ad:us:2", posting.Digested, "Staff Engineer", fit("strong_fit")), 3)
	t2.Posting.Company = "Acme, Inc."
	t2.Posting.Location = "Seattle, Washington"
	t2.Posting.URL = "https://adzuna.example/top/2"
	md, _, shown := RenderShown([]ledger.Record{t1, t2}, nil, day, Counts{}, Options{TopOpen: 5})
	if !strings.Contains(md, "  - Similar: 1 more listing(s) of this title at this company:\n    - Seattle, WA · via Adzuna: <https://adzuna.example/top/2>") {
		t.Errorf("top open collapsed sibling must include inline link:\n%s", md)
	}
	if got := sectionKeys(shown, SectionTopOpen); !slices.Equal(got, []string{"gh:top:1", "ad:us:2"}) {
		t.Errorf("top open shown %v, want both representative and sibling", got)
	}
}
