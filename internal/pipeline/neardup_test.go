package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// words builds a description of n distinct words with the given prefix.
func words(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s%d ", prefix, i)
	}
	return b.String()
}

// shares is a description whose first `same` of n words match words("duty", n).
func shares(same, n int) string { return words("duty", same) + words("other", n-same) }

// ndAdd writes a live posting first seen at `at`.
func ndAdd(t *testing.T, l ledger.Ledger, id, company, title, loc, desc string, at time.Time) posting.Key {
	t.Helper()
	k, err := posting.GreenhouseKey("acme", id)
	if err != nil {
		t.Fatal(err)
	}
	p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: company, Title: title, Location: loc, Description: desc}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	return k
}

func annotate(t *testing.T, l ledger.Ledger, now time.Time, opt NearDupOptions) NearDupReport {
	t.Helper()
	rep, err := AnnotateNearDuplicates(ctx, l, now, opt)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

var t1 = t0.Add(time.Hour)

func TestNearDupTitleVariantWithTheSameJDIsADuplicate(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, earlier, later, coA, coB string }{
		{"bracketed remote tag", "Senior Engineer", "Senior Engineer (Remote)", "Acme", "Acme"},
		{"earlier carries the tag", "Senior Engineer (Remote)", "Senior Engineer", "Acme", "Acme"},
		{"trailing work mode", "Senior Engineer", "Senior Engineer - Hybrid", "Acme", "Acme"},
		{"requisition number", "Senior Engineer", "Senior Engineer R-20431", "Acme", "Acme"},
		{"legal suffix", "Senior Engineer", "Senior Engineer", "Acme", "Acme Inc."},
		{"legal suffixes both ways", "Senior Engineer", "Senior Engineer", "ACME Corp", "Acme, Inc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndAdd(t, l, "1", tc.coA, tc.earlier, "Remote", jd, t0)
			second := ndAdd(t, l, "2", tc.coB, tc.later, "Remote", jd, t1)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 || rep.Partial {
				t.Fatalf("report %+v", rep)
			}
			wantDuplicate(t, l, second, first)
			if a := rec(t, l, second).Annotations; a[AnnDupMethod] != DupMethodShingle || a[AnnDupScore] != "1.00" {
				t.Fatalf("annotations %v", a)
			}
			wantLive(t, l, first)
		})
	}
}

func TestNearDupSurvivorIsTheEarliestFirstSeenWhateverTheKeyOrder(t *testing.T) {
	l := openLedger(t)
	late := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", words("duty", 100), t1) // sorts first by key
	early := ndAdd(t, l, "9", "Acme", "Engineer", "Remote", words("duty", 100), t0)
	annotate(t, l, t1, NearDupOptions{})
	wantDuplicate(t, l, late, early)
	wantLive(t, l, early)
}

func TestNearDupSameJDInTwoCitiesAreSiblings(t *testing.T) {
	l := openLedger(t)
	jd := words("duty", 100)
	ny := ndAdd(t, l, "1", "Acme", "Engineer", "New York, NY", jd, t0)
	sf := ndAdd(t, l, "2", "Acme", "Engineer", "San Francisco, CA", jd, t1)
	sea := ndAdd(t, l, "3", "Acme", "Engineer", "Seattle, WA", jd, t1.Add(time.Hour))
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Siblings != 2 {
		t.Fatalf("report %+v", rep)
	}
	wantLive(t, l, ny, sf, sea)
	for _, k := range []posting.Key{sf, sea} {
		if a := rec(t, l, k).Annotations; a[AnnDupSiblingOf] != string(ny) || a[AnnDupScore] != "1.00" || a[DuplicateOfKey] != "" {
			t.Fatalf("%s annotations %v", k, a)
		}
	}
	if a := rec(t, l, ny).Annotations; a[AnnDupSiblingOf] != "" {
		t.Fatalf("the head carries %v", a)
	}
}

// Cases a bench ledger demoted wrongly before roleTitle and the remote places:
// templated JDs (shingle score 0.9-1.0) for different jobs at one company.
func TestNearDupDifferentRolesOnOneTemplateAreNeverDuplicates(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct{ name, earlier, later string }{
		{"seniority", "Staff Software Engineer - IAM", "Senior Staff Software Engineer - IAM"},
		{"level dropped", "Software Engineer - Database Engine Internals", "Senior Software Engineer - Database Engine Internals"},
		{"bracketed team", "Solutions Architect - Digital Native Business (Healthtech)", "Solutions Architect - Digital Native Business (Fintech)"},
		{"bracketed term", "Research Intern, Inference (Winter 2027)", "Research Intern, Inference (Summer 2027)"},
		{"bracketed segment", "Delivery Solutions Architect - Public Sector", "Delivery Solutions Architect - Public Sector (Federal)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndAdd(t, l, "1", "Acme", tc.earlier, "Belgrade, Serbia", jd, t0)
			second := ndAdd(t, l, "2", "Acme", tc.later, "Belgrade, Serbia", jd, t1)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("report %+v", rep)
			}
			wantLive(t, l, first, second)
			if a := rec(t, l, second).Annotations; a[AnnDupCandidateOf] != string(first) {
				t.Fatalf("want a candidate of %s, got %v", first, a)
			}
		})
	}
}

func TestNearDupRemoteRolesInDifferentPlacesAreSiblings(t *testing.T) {
	jd := words("duty", 100)
	add := func(l ledger.Ledger, id, loc string, at time.Time) posting.Key {
		k, err := posting.GreenhouseKey("acme", id)
		if err != nil {
			t.Fatal(err)
		}
		p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Applied AI Engineer, Codex", Location: loc, Remote: true, Description: jd}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		return k
	}
	l := openLedger(t)
	london := add(l, "1", "London, UK", t0)
	madrid := add(l, "2", "Madrid, Spain", t1)
	texas := add(l, "3", "Remote - Texas", t1.Add(time.Hour))
	georgia := add(l, "4", "Remote - Georgia", t1.Add(2*time.Hour))
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 {
		t.Fatalf("remote roles in different places were demoted: %+v", rep)
	}
	wantLive(t, l, london, madrid, texas, georgia)
	if a := rec(t, l, madrid).Annotations; a[AnnDupSiblingOf] != string(london) {
		t.Fatalf("madrid annotations %v", a)
	}
}

func TestNearDupPartialOverlapIsOnlyACandidate(t *testing.T) {
	l := openLedger(t)
	a := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", words("duty", 100), t0)
	b := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", shares(80, 100), t1) // 80 shared words: about 0.66
	c := ndAdd(t, l, "3", "Acme", "Engineer", "Remote", shares(50, 100), t1.Add(time.Hour))
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Candidates != 1 {
		t.Fatalf("report %+v", rep)
	}
	wantLive(t, l, a, b, c)
	an := rec(t, l, b).Annotations
	if an[AnnDupCandidateOf] != string(a) || an[AnnDupScore] < "0.60" || an[AnnDupScore] >= "0.90" {
		t.Fatalf("candidate annotations %v", an)
	}
	if got := rec(t, l, c).Annotations; got[AnnDupCandidateOf] != "" || got[AnnDupScore] != "" {
		t.Fatalf("a 0.3 overlap was annotated: %v", got)
	}
}

func TestNearDupNeedsRealDescriptionsOnBothSides(t *testing.T) {
	long := words("duty", 100)
	short := words("duty", NearDupMinWords-1)
	for _, tc := range []struct{ name, a, b string }{
		{"both empty", "", ""},
		{"both short and equal", short, short},
		{"one empty", long, ""},
		{"one short", long, short},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			ndAdd(t, l, "1", "Acme", "Engineer", "Remote", tc.a, t0)
			ndAdd(t, l, "2", "Acme", "Engineer", "Remote", tc.b, t1)
			before := l.All()
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Compared != 0 || rep.Skipped != 1 || rep.Written != 0 || !reflect.DeepEqual(l.All(), before) {
				t.Fatalf("report %+v", rep)
			}
		})
	}
}

func TestNearDupLeavesUnrelatedPostingsAlone(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	ndAdd(t, l, "1", "Acme", "Senior Engineer", "Remote", jd, t0)
	ndAdd(t, l, "2", "Globex", "Senior Engineer", "Remote", jd, t1)                       // another company
	ndAdd(t, l, "3", "Acme", "Engineer", "Remote", jd, t1)                                // title overlap 0.5
	ndAdd(t, l, "4", "Acme", "Senior Data Scientist", "Remote", jd, t1)                   // another role
	ndAdd(t, l, "5", "Acme", "Senior Engineer Frontend", "Remote", jd, t1.Add(time.Hour)) // 2/3
	before := l.All()
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Written != 0 || rep.Compared != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("report %+v", rep)
	}
}

func TestNearDupNeverDemotesAMarkedOrDigestedPosting(t *testing.T) {
	jd := words("duty", 100)
	t.Run("marked", func(t *testing.T) {
		l := openLedger(t)
		first := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", jd, t0)
		marked := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", jd, t1)
		rep := annotate(t, l, t1, NearDupOptions{Protected: func(k posting.Key) bool { return k == marked }})
		if rep.Duplicates != 0 || rep.Candidates != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantLive(t, l, first, marked)
		if got := rec(t, l, marked).Annotations; got[AnnDupCandidateOf] != string(first) || got[AnnDupScore] != "1.00" {
			t.Fatalf("annotations %v", got)
		}
	})
	// An employer's digested posting was already shown: it is a fold-only
	// subject that waits when its only strict match is not yet digested, so it
	// is neither demoted nor annotated.
	t.Run("digested", func(t *testing.T) {
		l := openLedger(t)
		first := ndAdd(t, l, "1", "Acme", "Engineer", "Remote", jd, t0)
		second := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", jd, t1)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: second, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		before := l.All()
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Records != 2 || rep.Subjects != 2 || rep.DigestedEmployerSubjects != 1 || rep.DigestedEmployerWaiting != 1 || rep.Examined != 2 || rep.Written != 0 || !reflect.DeepEqual(l.All(), before) {
			t.Fatalf("report %+v", rep)
		}
		wantLive(t, l, first)
		if r := rec(t, l, second); r.Status != posting.Digested || len(r.Annotations) != len(before[1].Annotations) {
			t.Fatalf("the digested posting was touched: %+v", r)
		}
	})
}

func TestNearDupDeadlineIsReportedAsPartial(t *testing.T) {
	l := openLedger(t)
	jd := words("duty", 100)
	ndAdd(t, l, "1", "Acme", "Engineer", "Remote", jd, t0)
	dup := ndAdd(t, l, "2", "Acme", "Engineer", "Remote", jd, t1)
	// The newest posting is always decided, even past a spent deadline (it has
	// nothing to annotate here); the two older ones are what the deadline cuts.
	ndAdd(t, l, "3", "Globex", "Designer", "Remote", words("task", 100), t1.Add(time.Minute))
	before := l.All()
	rep, err := AnnotateNearDuplicates(ctx, l, t1, NearDupOptions{Deadline: -time.Second})
	if err != nil {
		t.Fatalf("a deadline is a partial run, not an error: %v", err)
	}
	if !rep.Partial || rep.PartialInSimilarity || rep.Examined != 1 || rep.Records != 3 || rep.Written != 0 || !reflect.DeepEqual(l.All(), before) {
		t.Fatalf("report %+v", rep)
	}
	// Run to completion the same ledger is not partial, and the duplicate lands.
	rep = annotate(t, l, t1, NearDupOptions{})
	if rep.Partial || rep.Examined != 3 || rep.Duplicates != 1 {
		t.Fatalf("full run %+v", rep)
	}
	if rec(t, l, dup).Status != posting.Duplicate {
		t.Fatal("the duplicate did not land")
	}
}

func TestNearDupCancelledContextIsAnError(t *testing.T) {
	l := openLedger(t)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := AnnotateNearDuplicates(cctx, l, t1, NearDupOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNearDupRerunWritesNothing(t *testing.T) {
	l := openLedger(t)
	jd := words("duty", 100)
	ndAdd(t, l, "1", "Acme", "Engineer", "Remote", jd, t0)
	ndAdd(t, l, "2", "Acme", "Engineer", "Remote", jd, t1)                             // duplicate
	ndAdd(t, l, "3", "Acme", "Engineer", "Austin, TX", jd, t1.Add(time.Hour))          // sibling
	ndAdd(t, l, "4", "Acme", "Engineer", "Remote", shares(80, 100), t1.Add(time.Hour)) // candidate
	first := annotate(t, l, t1, NearDupOptions{})
	if first.Written != 3 || first.Duplicates != 1 || first.Siblings != 1 || first.Candidates != 1 {
		t.Fatalf("first run %+v", first)
	}
	after := l.All()
	again := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
	if again.Written != 0 || !reflect.DeepEqual(l.All(), after) {
		t.Fatalf("second run %+v", again)
	}
	if again.Siblings != 1 || again.Candidates != 1 {
		t.Fatalf("a rerun must still report what it found: %+v", again)
	}
}

func TestNearDupForgetsAnAnnotationWhoseTargetLeft(t *testing.T) {
	l := openLedger(t)
	jd := words("duty", 100)
	ny := ndAdd(t, l, "1", "Acme", "Engineer", "New York, NY", jd, t0)
	sf := ndAdd(t, l, "2", "Acme", "Engineer", "San Francisco, CA", jd, t1)
	annotate(t, l, t1, NearDupOptions{})
	if rec(t, l, sf).Annotations[AnnDupSiblingOf] != string(ny) {
		t.Fatal("no sibling annotation to forget")
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: ny, Status: posting.Dead}); err != nil {
		t.Fatal(err)
	}
	annotate(t, l, t1, NearDupOptions{})
	if got := rec(t, l, sf).Annotations; got[AnnDupSiblingOf] != "" || got[AnnDupScore] != "" {
		t.Fatalf("stale annotations %v", got)
	}
}

func TestNearDupSimilarityOnlyAnnotatesCandidates(t *testing.T) {
	setup := func(t *testing.T) (*ledger.File, posting.Key) {
		l := openLedger(t)
		ndAdd(t, l, "1", "Acme", "Engineer", "Remote", words("duty", 100), t0)
		return l, ndAdd(t, l, "2", "Acme", "Engineer", "Remote", shares(80, 100), t1)
	}
	t.Run("not configured", func(t *testing.T) {
		l, _ := setup(t)
		if rep := annotate(t, l, t1, NearDupOptions{}); rep.SimilarityConfigured {
			t.Fatalf("report %+v", rep)
		}
	})
	t.Run("a reading", func(t *testing.T) {
		l, k := setup(t)
		calls := 0
		var gotTitleA, gotDescA, gotTitleB, gotDescB string
		rep := annotate(t, l, t1, NearDupOptions{Similarity: func(_ context.Context, titleA, descA, titleB, descB string) (float64, bool, error) {
			calls++
			gotTitleA, gotDescA, gotTitleB, gotDescB = titleA, descA, titleB, descB
			return 0.97654, true, nil
		}})
		if !rep.SimilarityConfigured || calls != 1 || rec(t, l, k).Annotations[AnnDupCosine] != "0.977" || rec(t, l, k).Status != posting.Live {
			t.Fatalf("report %+v, %d calls, %v", rep, calls, rec(t, l, k).Annotations)
		}
		if gotTitleA != "Engineer" || gotTitleB != "Engineer" || gotDescA == "" || gotDescB == "" {
			t.Fatalf("unexpected similarity args: titleA=%q titleB=%q len(descA)=%d len(descB)=%d", gotTitleA, gotTitleB, len(gotDescA), len(gotDescB))
		}
	})
	t.Run("failures are counted, never fatal", func(t *testing.T) {
		for name, tc := range map[string]struct {
			f            func(context.Context, string, string, string, string) (float64, bool, error)
			errs, noData int
			firstErr     string
		}{
			// An error is a failed reading, with its text kept.
			"error": {func(context.Context, string, string, string, string) (float64, bool, error) {
				return 0, false, errors.New("down")
			}, 1, 0, "down"},
			// No data (a blank description) is nothing to compare, not a failure.
			"no data": {func(context.Context, string, string, string, string) (float64, bool, error) { return 0.99, false, nil }, 0, 1, ""},
		} {
			l, k := setup(t)
			rep := annotate(t, l, t1, NearDupOptions{Similarity: tc.f})
			if rep.SimilarityErrors != tc.errs || rep.SimilarityNoData != tc.noData || rep.SimilarityFirstError != tc.firstErr ||
				rec(t, l, k).Annotations[AnnDupCosine] != "" || rec(t, l, k).Annotations[AnnDupCandidateOf] == "" {
				t.Fatalf("%s: report %+v, %v", name, rep, rec(t, l, k).Annotations)
			}
		}
	})
	t.Run("an error's text is one bounded line", func(t *testing.T) {
		l, _ := setup(t)
		long := "metal\ndevice\tlost " + strings.Repeat("x", 500)
		rep := annotate(t, l, t1, NearDupOptions{Similarity: func(context.Context, string, string, string, string) (float64, bool, error) {
			return 0, false, errors.New(long)
		}})
		got := rep.SimilarityFirstError
		if !strings.HasPrefix(got, "metal device lost x") || strings.ContainsAny(got, "\n\t") || len([]rune(got)) != maxSimilarityErrorRunes || !strings.HasSuffix(got, "…") {
			t.Fatalf("first error %q (%d runes)", got, len([]rune(got)))
		}
		l2, _ := setup(t)
		if rep := annotate(t, l2, t1, NearDupOptions{Similarity: func(context.Context, string, string, string, string) (float64, bool, error) {
			return 0, false, errors.New(" \n ")
		}}); rep.SimilarityFirstError != "error with no text" {
			t.Fatalf("blank error text recorded as %q", rep.SimilarityFirstError)
		}
	})
	t.Run("dice skills stripped without mutating stored description", func(t *testing.T) {
		l := openLedger(t)
		empDesc := words("duty", 100)
		diceRaw := shares(80, 100) + "\n\nSkills\nGo, Kubernetes, Postgres"
		ndPut(t, l, boardKey(t, "gh", "emp1"), "Acme", "Backend Engineer", "Remote", empDesc, t0, posting.Live)
		diceK := ndPut(t, l, boardKey(t, "dc", "dice1"), "Acme", "Backend Engineer", "Remote", diceRaw, t1, posting.Live)
		diceRec := rec(t, l, diceK)
		norm := NearDupDescription(diceRec)
		if strings.Contains(norm, "Skills") {
			t.Fatalf("NearDupDescription did not strip Dice Skills footer: %q", norm)
		}
		if !strings.Contains(diceRec.Posting.Description, "\n\nSkills\nGo, Kubernetes, Postgres") {
			t.Fatalf("NearDupDescription mutated stored posting description: %q", diceRec.Posting.Description)
		}
		var sawTitleA, sawDescA, sawTitleB string
		rep := annotate(t, l, t1, NearDupOptions{Similarity: func(_ context.Context, titleA, descA, titleB, descB string) (float64, bool, error) {
			sawTitleA, sawDescA, sawTitleB = titleA, descA, titleB
			return 0.95, true, nil
		}})
		if rep.Candidates != 1 || sawTitleA != "Backend Engineer" || sawTitleB != "Backend Engineer" {
			t.Fatalf("report %+v, titles=(%q, %q)", rep, sawTitleA, sawTitleB)
		}
		if strings.Contains(sawDescA, "Skills") {
			t.Fatalf("Similarity received unstripped Dice Skills footer: %q", sawDescA)
		}
	})
}

func TestNearDupBoundsCandidatesPerPosting(t *testing.T) {
	l := openLedger(t)
	const n = NearDupMaxCandidates + 10
	for i := range n { // same title, unrelated descriptions
		ndAdd(t, l, fmt.Sprint(i), "Acme", "Engineer", "Remote", words(fmt.Sprintf("w%d_", i), 40), t0.Add(time.Duration(i)*time.Minute))
	}
	rep := annotate(t, l, t1, NearDupOptions{})
	wantCompared, wantCapped := 0, 0
	for i := range n {
		wantCompared += min(i, NearDupMaxCandidates)
		if i > NearDupMaxCandidates {
			wantCapped++
		}
	}
	if rep.Compared != wantCompared || rep.CandidatesCapped != wantCapped || rep.Written != 0 || rep.Partial {
		t.Fatalf("report %+v, want %d compared and %d capped", rep, wantCompared, wantCapped)
	}
}

func TestLooseNames(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Inc.":               "acme",
		"ACME, Inc":               "acme",
		"Acme Co., Ltd.":          "acme",
		"Acme GmbH":               "acme",
		"Inc":                     "inc", // never reduced to nothing
		"Co Op Bank":              "co op bank",
		"Ünï Corporation":         "ünï",
		"":                        "",
		strings.Repeat("a", 5000): strings.Repeat("a", maxLooseCompanyBytes),
	} {
		if got := looseCompany(in); got != want {
			t.Errorf("looseCompany(%q) = %q, want %q", truncateBytes(in, 20), got, want)
		}
	}
	for in, want := range map[string]string{
		"Senior Engineer (Remote)":                     "senior engineer",
		"Senior Engineer [Berlin] - Hybrid":            "senior engineer",
		"Senior Engineer R-20431":                      "senior engineer",
		"Senior Engineer – On-site":                    "senior engineer",
		"Senior Engineer - Remote Team Lead":           "senior engineer remote team lead", // "remote" only strips as a tail
		"Senior Engineer - Remote - R-20431":           "senior engineer",
		"Senior Engineer - Hybrid | R-20431":           "senior engineer",
		"Senior Engineer - On-site, R-20431":           "senior engineer",
		"Senior Engineer - Remote R-20431":             "senior engineer",
		"Senior Engineer - Remote (R-20431)":           "senior engineer",
		"Senior Engineer - Hybrid [12345]":             "senior engineer",
		"Senior Engineer - Onsite {REQ-20431}":         "senior engineer",
		"Senior Engineer - R-20431 - Remote":           "senior engineer",
		"Senior Engineer - Remote Team Lead - R-20431": "senior engineer remote team lead",
		"Research Intern (Summer 2027)":                "research intern",
		"Research Intern - 2027":                       "research intern 2027",
		"Engineer II":                                  "engineer ii",
		"(Remote)":                                     "",
		"Senior C++ Engineer (Remote)":                 "senior c++ engineer",
		"Senior C# Engineer - Hybrid":                  "senior c# engineer",
		"Senior C Engineer":                            "senior c engineer",
		"Senior F# Engineer":                           "senior f# engineer",
		"Senior .NET Engineer":                         "senior .net engineer",
		"Senior NET Engineer":                          "senior net engineer",
		"Staff+ Software Engineer":                     "staff software engineer",
	} {
		if got := strings.Join(looseTitleWords(in), " "); got != want {
			t.Errorf("looseTitleWords(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Senior Engineer (Remote)":                     "senior engineer",
		"Senior Engineer - Hybrid":                     "senior engineer",
		"Senior Engineer R-20431":                      "senior engineer",
		"Senior Engineer - Remote - R-20431":           "senior engineer",
		"Senior Engineer - Hybrid | R-20431":           "senior engineer",
		"Senior Engineer - On-site, R-20431":           "senior engineer",
		"Senior Engineer - Remote R-20431":             "senior engineer",
		"Senior Engineer - Remote (R-20431)":           "senior engineer",
		"Senior Engineer - Hybrid [12345]":             "senior engineer",
		"Senior Engineer - Onsite {REQ-20431}":         "senior engineer",
		"Senior Engineer - R-20431 - Remote":           "senior engineer",
		"Senior Engineer - Remote Team Lead - R-20431": "senior engineer remote team lead",
		"Senior Staff Software Engineer (Backend)":     "senior staff software engineer backend",
		"Senior Staff Software Engineer - Backend":     "senior staff software engineer backend",
		"Research Intern (Summer 2027)":                "research intern summer 2027",
		"Research Intern - 2027":                       "research intern 2027",
		"Sr. Software Engineer":                        "senior software engineer",
		"Sr. SWE":                                      "senior software engineer",
		"Jr. Eng Mgr":                                  "junior engineer manager",
		"Senior C++ Engineer (Remote)":                 "senior c++ engineer",
		"Senior C# Engineer - Hybrid":                  "senior c# engineer",
		"Senior C Engineer":                            "senior c engineer",
		"Senior F# Engineer":                           "senior f# engineer",
		"Senior .NET Engineer":                         "senior .net engineer",
		"Senior NET Engineer":                          "senior net engineer",
		"Software Engineer (.NET)":                     "software engineer .net",
		"Software Engineer (NET)":                      "software engineer net",
		"Staff+ Software Engineer":                     "staff software engineer",
		"Sr. C++ Eng":                                  "senior c++ engineer",
	} {
		if got := roleTitle(in); got != want {
			t.Errorf("roleTitle(%q) = %q, want %q", in, got, want)
		}
	}
	if roleTitle("Senior Software Engineer") != roleTitle("Sr. Software Engineer") {
		t.Error("Sr. Software Engineer must canonicalize to Senior Software Engineer")
	}
	if roleTitle("Staff Engineer") == roleTitle("Senior Staff Engineer") || roleTitle("Architect (Federal)") == roleTitle("Architect (SLED)") {
		t.Error("a different seniority or qualifier must be a different role")
	}
	if roleTitle("Senior C++ Engineer") == roleTitle("Senior C# Engineer") ||
		roleTitle("Senior C++ Engineer") == roleTitle("Senior C Engineer") ||
		roleTitle("Senior C# Engineer") == roleTitle("Senior F# Engineer") ||
		roleTitle("Senior .NET Engineer") == roleTitle("Senior NET Engineer") ||
		roleTitle("Software Engineer (.NET)") == roleTitle("Software Engineer (NET)") {
		t.Error("distinct language titles must not share a roleTitle")
	}
	loc := func(l string, remote bool) string { return looseLocation(posting.Posting{Location: l, Remote: remote}) }
	if loc("United States - NY New York", false) != loc("New York, NY", false) {
		t.Errorf("reversed US location %q != %q", loc("United States - NY New York", false), loc("New York, NY", false))
	}
	if loc("United States, Washington, Redmond", false) != loc("Redmond, WA", false) {
		t.Errorf("reversed US comma location %q != %q", loc("United States, Washington, Redmond", false), loc("Redmond, WA", false))
	}
	if loc("United States - NY", false) == loc("New York, NY", false) || loc("United States", false) == loc("New York, NY", false) {
		t.Error("state-only or country-only location must not equal city location")
	}
	// A remote role keeps its places: a remote posting in Texas is not one in Georgia,
	// and a remote role in London is not the onsite one there.
	if loc("Remote - Texas", false) == loc("Remote - Georgia", false) || loc("London, UK", true) == loc("Madrid, Spain", true) {
		t.Error("remote postings in different places compare equal")
	}
	if loc("Remote - Texas", false) != loc("remote - texas", false) || loc("London, UK", true) == loc("London, UK", false) {
		t.Error("remote places compare wrongly")
	}
	if loc("New York, NY", false) != loc("new  york, NY", false) || loc("New York, NY", false) == loc("San Francisco, CA", false) {
		t.Error("places compare wrongly")
	}
	if loc("", false) != loc("", false) || loc("", false) == loc("Austin, TX", false) {
		t.Error("an unplaced posting must equal only another unplaced one")
	}
	// Remote scopes distinguish otherwise identical cities, and equivalent
	// multi-country scopes compare equal regardless of order.
	if loc("Portland; Remote - US", false) == loc("Portland; Remote - Canada", false) {
		t.Error("same city with different remote country scopes must not compare equal")
	}
	if loc("Portland; Remote - Europe", false) == loc("Portland; Remote - APAC", false) {
		t.Error("same city with different remote region scopes must not compare equal")
	}
	if loc("Remote (US, Canada)", false) != loc("Remote (Canada, US)", false) {
		t.Error("reordered multi-country remote scopes must compare equal")
	}
	if loc("Portland; Remote (US, Canada)", false) != loc("Portland; Remote (Canada, US)", false) {
		t.Error("same city with reordered multi-country remote scopes must compare equal")
	}
	if loc("Austin, TX; Remote - US", false) == loc("Austin, TX", false) {
		t.Error("remote-scoped posting must not equal onsite posting at the same city")
	}
	if loc("Remote - US", false) == loc("Remote", false) {
		t.Error("scoped remote posting must not equal unscoped remote posting")
	}
	if got := remoteScopeKey("US, Canada, us, "); got != "canada,us" {
		t.Errorf("remoteScopeKey = %q, want %q", got, "canada,us")
	}
	if got := remoteScopeKey(""); got != "" {
		t.Errorf("remoteScopeKey(\"\") = %q, want empty", got)
	}
}

func TestNearDupEmployerOntoEmployerRemoteScopes(t *testing.T) {
	jd := words("duty", 100)
	for _, tc := range []struct {
		name, firstLoc, secondLoc string
		wantDup                   bool
	}{
		{"same city, conflicting country scopes", "Portland; Remote - US", "Portland; Remote - Canada", false},
		{"same city, conflicting region scopes", "Portland; Remote - Europe", "Portland; Remote - APAC", false},
		{"reordered multi-country scopes", "Remote (US, Canada)", "Remote (Canada, US)", true},
		{"same city, reordered multi-country scopes", "Portland; Remote (US, Canada)", "Portland; Remote (Canada, US)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", tc.firstLoc, jd, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Engineer", tc.secondLoc, jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if !tc.wantDup {
				if rep.Duplicates != 0 || rep.Siblings != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantLive(t, l, first, second)
				if got := rec(t, l, second).Annotations[AnnDupSiblingOf]; got != string(first) {
					t.Fatalf("sibling_of %q, want %q", got, first)
				}
				return
			}
			wantDuplicate(t, l, second, first)
			if got := rec(t, l, second).Annotations[AnnDupMethod]; got != DupMethodShingle {
				t.Fatalf("method %q, want %q", got, DupMethodShingle)
			}
		})
	}
}

func TestNearDupTitleMatchesPrioritizesLocationBeforeCap(t *testing.T) {
	jd := words("duty", 100)
	const decoys = NearDupMaxCandidates + 5
	for _, tc := range []struct {
		name       string
		twinLoc    string
		copyLoc    string
		wantMethod string
	}{
		{"exact location twin past cap", "Austin, TX", "Austin, TX", DupMethodShingle},
		{"boardPlaceFit twin past cap", "Austin, TX; Denver, CO", "Austin, TX", DupMethodShingleBoard},
		{"unnamed board location prefers exact match over non-equal fits", "Remote", "Remote", DupMethodShingle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			for i := range decoys {
				ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), "Acme", "Software Engineer", "Seattle, WA",
					words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
			}
			twin := ndPut(t, l, boardKey(t, "gh", "twin"), "Acme", "Software Engineer", tc.twinLoc, jd,
				t0.Add(time.Duration(decoys+1)*time.Second), posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Software Engineer", tc.copyLoc, jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			// The copy's lookup is capped; since PR #180 the digested employer
			// decoys are subjects too (subjDigestedEmployer) and the later ones
			// cap their own lookups, so the count is at least 1.
			if rep.CandidatesCapped < 1 || rep.Duplicates != 1 {
				t.Fatalf("report %+v, want the copy's lookup capped and 1 duplicate", rep)
			}
			wantDuplicate(t, l, copyK, twin)
			if got := rec(t, l, copyK).Annotations[AnnDupMethod]; got != tc.wantMethod {
				t.Fatalf("dup.method = %q, want %q", got, tc.wantMethod)
			}
		})
	}
}

func TestNearDupConcurrentPreWarmPlaceSafe(t *testing.T) {
	jd := words("duty", 100)
	const decoys = NearDupMaxCandidates + 5
	const copies = 40 // >= 32 so AnnotateNearDuplicates runs the concurrent pre-warm pool
	l := openLedger(t)
	for i := range decoys {
		ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), "Acme", "Software Engineer", "Seattle, WA",
			words(fmt.Sprintf("other%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
	}
	twin := ndPut(t, l, boardKey(t, "gh", "twin"), "Acme", "Software Engineer", "Austin, TX; Denver, CO", jd,
		t0.Add(time.Duration(decoys+1)*time.Second), posting.Digested)
	var copyKeys []posting.Key
	for i := range copies {
		co := "Acme"
		if i%2 == 1 {
			co = "Acme Systems"
		}
		k := ndPut(t, l, boardKey(t, "dc", fmt.Sprint(i)), co, "Software Engineer", "Austin, TX", jd,
			t1.Add(time.Duration(i)*time.Second), posting.Digested)
		copyKeys = append(copyKeys, k)
	}
	rep := annotate(t, l, t1.Add(time.Hour), NearDupOptions{})
	if rep.Duplicates != copies {
		t.Fatalf("report %+v, want %d duplicates", rep, copies)
	}
	for _, k := range copyKeys {
		wantDuplicate(t, l, k, twin)
	}
}

func TestNormRoleTitlePreservesLanguagePunctuation(t *testing.T) {
	for in, want := range map[string]string{
		"Sr. C++ Eng":                                  "senior c++ engineer",
		"Senior C++ Engineer":                          "senior c++ engineer",
		"Sr. C# Eng":                                   "senior c# engineer",
		"Senior C Engineer":                            "senior c engineer",
		"Sr. F# Dev":                                   "senior f# developer",
		"Sr. .NET Eng":                                 "senior .net engineer",
		"Senior NET Engineer":                          "senior net engineer",
		"Software Engineer (.NET)":                     "software engineer .net",
		"Software Engineer (NET)":                      "software engineer net",
		"Staff+ Software Engineer":                     "staff software engineer",
		"Staff Software Engineer":                      "staff software engineer",
		"Platform Engineer - Remote - R-20431":         "platform engineer",
		"Platform Engineer - Hybrid | R-20431":         "platform engineer",
		"Platform Engineer - On-site, R-20431":         "platform engineer",
		"Platform Engineer - Remote R-20431":           "platform engineer",
		"Platform Engineer - Remote (R-20431)":         "platform engineer",
		"Platform Engineer - Hybrid [12345]":           "platform engineer",
		"Platform Engineer - Onsite {REQ-20431}":       "platform engineer",
		"Platform Engineer - R-20431 - Remote":         "platform engineer",
		"Senior Engineer - Remote Team Lead - R-20431": "senior engineer remote team lead",
		"Research Intern (Summer 2027)":                "research intern summer 2027",
		"Research Intern - 2027":                       "research intern 2027",
	} {
		if got := normRoleTitle(in); got != want {
			t.Errorf("normRoleTitle(%q) = %q, want %q", in, got, want)
		}
	}
	longTitle := "Senior C++ " + strings.Repeat("a", maxLooseTitleBytes*2)
	if got := normRoleTitle(longTitle); len(got) > maxLooseTitleBytes {
		t.Errorf("normRoleTitle(oversized) len = %d, want <= %d", len(got), maxLooseTitleBytes)
	}
}

func TestNearDupLanguageTitlesStayDistinct(t *testing.T) {
	jd := words("duty", 100)
	distinct := []struct {
		name         string
		kindA, kindB string
		titleA       string
		titleB       string
	}{
		{"C++ vs C#", "gh", "gh", "Senior C++ Engineer", "Senior C# Engineer"},
		{"C++ vs C", "gh", "gh", "Senior C++ Engineer", "Senior C Engineer"},
		{"C# vs F#", "gh", "gh", "Senior C# Engineer", "Senior F# Engineer"},
		{".NET vs NET", "gh", "gh", "Senior .NET Engineer", "Senior NET Engineer"},
		{"bracketed .NET vs NET", "gh", "gh", "Software Engineer (.NET)", "Software Engineer (NET)"},
		{"widened board Sr. C++ vs employer C#", "gh", "dc", "Senior C# Engineer", "Sr. C++ Eng"},
		{"widened board Sr. .NET vs employer NET", "gh", "dc", "Senior NET Engineer", "Sr. .NET Eng"},
	}
	for _, tc := range distinct {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.kindA, "1"), "Acme", tc.titleA, "Austin, TX", jd, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, tc.kindB, "2"), "Acme", tc.titleB, "Austin, TX", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("report %+v, want 0 duplicates for %q vs %q", rep, tc.titleA, tc.titleB)
			}
			wantLive(t, l, first, second)
		})
	}

	// Same language role (and Staff+ vs Staff) still folds into Duplicate.
	matching := []struct {
		name         string
		kindA, kindB string
		titleA       string
		titleB       string
	}{
		{"widened board Sr. C++ onto employer Senior C++", "gh", "dc", "Senior C++ Engineer", "Sr. C++ Eng"},
		{"Staff+ vs Staff", "gh", "gh", "Staff Software Engineer", "Staff+ Software Engineer"},
	}
	for _, tc := range matching {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := ndPut(t, l, boardKey(t, tc.kindA, "1"), "Acme", tc.titleA, "Austin, TX", jd, t0, posting.Live)
			second := ndPut(t, l, boardKey(t, tc.kindB, "2"), "Acme", tc.titleB, "Austin, TX", jd, t1, posting.Live)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 1 {
				t.Fatalf("report %+v, want 1 duplicate for %q vs %q", rep, tc.titleA, tc.titleB)
			}
			wantDuplicate(t, l, second, first)
		})
	}
}
