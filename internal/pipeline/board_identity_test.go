package pipeline

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

func putScraped(t *testing.T, l ledger.Ledger, k posting.Key, sourceHost, company, title, loc, desc string, at time.Time) {
	t.Helper()
	p := posting.Posting{
		Key:         k,
		ATS:         posting.Page,
		Company:     company,
		Title:       title,
		Location:    loc,
		Description: desc,
		SourceHost:  sourceHost,
	}
	if err := l.Append(context.Background(), ledger.Event{
		V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestScrapedCrossBoardNearDupWidening(t *testing.T) {
	t2 := t1.Add(time.Hour)
	t.Run("directionalPlaceFit_and_candidatePriority", func(t *testing.T) {
		l := openLedger(t)
		jd := words("build distributed storage services and pipelines", 120)
		kIndeed := posting.Key("pg:www-indeed-com-scrape:loc1")
		kLinkedIn := posting.Key("pg:www-linkedin-com-scrape:loc1")

		// Indeed lists the state, LinkedIn lists a city inside that state.
		putScraped(t, l, kIndeed, "www.indeed.com", "Acme", "Staff Engineer", "Texas", jd, t0)
		putScraped(t, l, kLinkedIn, "www.linkedin.com", "Acme", "Staff Engineer", "Austin, TX", jd, t1)

		// Verify candidatePriority directly enables crossBoard place compatibility.
		a := &dupRec{
			rec:   ledger.Record{Key: kLinkedIn, Posting: posting.Posting{Key: kLinkedIn, Location: "Austin, TX", SourceHost: "www.linkedin.com"}},
			role:  roleTitle("Staff Engineer"),
			loc:   parsePlace(posting.Posting{Location: "Austin, TX"}).loose,
			board: posting.BoardLinkedIn,
			tier:  tierJobBoard,
		}
		b := &dupRec{
			rec:   ledger.Record{Key: kIndeed, Posting: posting.Posting{Key: kIndeed, Location: "Texas", SourceHost: "www.indeed.com"}},
			role:  roleTitle("Staff Engineer"),
			loc:   parsePlace(posting.Posting{Location: "Texas"}).loose,
			board: posting.BoardIndeed,
			tier:  tierJobBoard,
		}
		pri, exact, ok := candidatePriority(a, b, true)
		if !ok || !exact || pri != candPriExactRole+candPriCompatPlace {
			t.Fatalf("candidatePriority(LinkedIn, Indeed) = (%d, %v, %v), want (%d, true, true)",
				pri, exact, ok, candPriExactRole+candPriCompatPlace)
		}

		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report = %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, kLinkedIn, kIndeed)
		r, _ := l.Get(kLinkedIn)
		if !strings.Contains(r.Annotations[AnnDupWidened], "place") {
			t.Fatalf("AnnDupWidened = %q, want to include place", r.Annotations[AnnDupWidened])
		}
	})

	t.Run("crossBoardContainment_glassdoor_and_linkedin", func(t *testing.T) {
		l := openLedger(t)
		// Shared core body of 160 unique words; Glassdoor wraps it with a long
		// preamble that pushes the first-window Jaccard below NearDupDuplicate,
		// while crossBoardContainment finds the LinkedIn window inside Glassdoor's
		// full text.
		var coreParts, preParts []string
		for i := range 160 {
			coreParts = append(coreParts, fmt.Sprintf("coreword%03d", i))
		}
		for i := range 120 {
			preParts = append(preParts, fmt.Sprintf("glassdoorpreamble%03d", i))
		}
		core := strings.Join(coreParts, " ")
		wrapped := strings.Join(preParts, " ") + " " + core

		kGlassdoor := posting.Key("pg:www-glassdoor-com-scrape:cont1")
		kLinkedIn := posting.Key("pg:www-linkedin-com-scrape:cont1")

		putScraped(t, l, kGlassdoor, "www.glassdoor.com", "Acme", "Senior Systems Engineer", "Austin, TX", wrapped, t0)
		putScraped(t, l, kLinkedIn, "www.linkedin.com", "Acme", "Senior Systems Engineer", "Austin, TX", core, t1)

		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report = %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, kLinkedIn, kGlassdoor)
		r, _ := l.Get(kLinkedIn)
		if !strings.Contains(r.Annotations[AnnDupWidened], "text") {
			t.Fatalf("AnnDupWidened = %q, want to include text", r.Annotations[AnnDupWidened])
		}
	})

	t.Run("cutTitleOf_per_scraped_board_without_page_collision", func(t *testing.T) {
		orig, had := titleCutRunes[posting.BoardLinkedIn]
		titleCutRunes[posting.BoardLinkedIn] = 80
		t.Cleanup(func() {
			if had {
				titleCutRunes[posting.BoardLinkedIn] = orig
			} else {
				delete(titleCutRunes, posting.BoardLinkedIn)
			}
		})

		fullTitle := "Gadget Modeling Engineer, Synthetic Inference Fabric and Layout (Senior / Principal)"
		cut := cutTitle(t, fullTitle, 80)

		// Another Page board (Indeed) and an employer Page must not inherit LinkedIn's rule.
		if isCutTitle(posting.BoardIndeed, cut) {
			t.Fatal("isCutTitle(BoardIndeed) = true, want false")
		}
		if isCutTitle("", cut) {
			t.Fatal("isCutTitle('') = true, want false")
		}
		if !isCutTitle(posting.BoardLinkedIn, cut) {
			t.Fatal("isCutTitle(BoardLinkedIn) = false, want true")
		}

		// End-to-end: LinkedIn cut title folds onto Indeed full title in AnnotateNearDuplicates.
		l := openLedger(t)
		jd := words("design synthetic inference fabric and kernel pipelines", 120)
		kIndeed := posting.Key("pg:www-indeed-com-scrape:cut1")
		kLinkedIn := posting.Key("pg:www-linkedin-com-scrape:cut1")

		putScraped(t, l, kIndeed, "www.indeed.com", "Acme", fullTitle, "Austin, TX", jd, t0)
		putScraped(t, l, kLinkedIn, "www.linkedin.com", "Acme", cut, "Austin, TX", jd, t1)

		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report = %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, kLinkedIn, kIndeed)
		r, _ := l.Get(kLinkedIn)
		if !strings.Contains(r.Annotations[AnnDupWidened], "title") {
			t.Fatalf("AnnDupWidened = %q, want to include title", r.Annotations[AnnDupWidened])
		}

		// Verify titleMatchesBoundedWithScratch scores cutTitle for cross-board scraped pairs.
		recs := []*dupRec{
			{
				rec:     ledger.Record{Key: kIndeed, Posting: posting.Posting{Key: kIndeed, Company: "Acme", Title: fullTitle, Location: "Austin, TX", SourceHost: "www.indeed.com"}},
				company: looseCompany("Acme"),
				title:   textsim.TokenSet(looseTitleWords(fullTitle)),
				role:    roleTitle(fullTitle),
				loc:     parsePlace(posting.Posting{Location: "Austin, TX"}).loose,
				board:   posting.BoardIndeed,
				tier:    tierJobBoard,
			},
			{
				rec:      ledger.Record{Key: kLinkedIn, Posting: posting.Posting{Key: kLinkedIn, Company: "Acme", Title: cut, Location: "Austin, TX", SourceHost: "www.linkedin.com"}},
				company:  looseCompany("Acme"),
				title:    textsim.TokenSet(looseTitleWords(cut)),
				cutTitle: textsim.TokenSet(looseTitleWords(cutTitleLookup(posting.BoardLinkedIn, cut))),
				role:     roleTitle(cut),
				loc:      parsePlace(posting.Posting{Location: "Austin, TX"}).loose,
				board:    posting.BoardLinkedIn,
				tier:     tierJobBoard,
			},
		}
		idx, roleIdx, normIdx := buildDupIndex(recs)
		got, gotCapped, ok := titleMatchesBoundedWithScratch(recs[1], 1, recs, idx, roleIdx, normIdx, nil, nil)
		if !ok {
			t.Fatal("titleMatchesBoundedWithScratch aborted")
		}
		want, wantCapped := referenceTitleMatches(recs[1], 1, recs, idx, roleIdx, normIdx)
		assertDupMatchesBitIdentical(t, "scraped cross-board cutTitle", got, want, gotCapped, wantCapped)
		if len(got) != 1 || got[0].j != 0 {
			t.Fatalf("titleMatches = %+v, want match against j=0", got)
		}
	})

	t.Run("same_board_regional_hosts_remain_strict", func(t *testing.T) {
		l := openLedger(t)
		jd := words("build distributed storage services and pipelines", 120)
		kUS := posting.Key("pg:www-indeed-com-scrape:reg1")
		kUK := posting.Key("pg:www-indeed-co-uk-scrape:reg1")

		// Same board (Indeed US vs Indeed UK) with state vs city location:
		// must NOT trigger cross-board place widening.
		putScraped(t, l, kUS, "www.indeed.com", "Acme", "Staff Engineer", "Texas", jd, t0)
		putScraped(t, l, kUK, "www.indeed.co.uk", "Acme", "Staff Engineer", "Austin, TX", jd, t1)

		a := &dupRec{
			rec:   ledger.Record{Key: kUK, Posting: posting.Posting{Key: kUK, Location: "Austin, TX", SourceHost: "www.indeed.co.uk"}},
			role:  roleTitle("Staff Engineer"),
			loc:   parsePlace(posting.Posting{Location: "Austin, TX"}).loose,
			board: posting.BoardIndeed,
			tier:  tierJobBoard,
		}
		b := &dupRec{
			rec:   ledger.Record{Key: kUS, Posting: posting.Posting{Key: kUS, Location: "Texas", SourceHost: "www.indeed.com"}},
			role:  roleTitle("Staff Engineer"),
			loc:   parsePlace(posting.Posting{Location: "Texas"}).loose,
			board: posting.BoardIndeed,
			tier:  tierJobBoard,
		}
		if _, _, ok := candidatePriority(a, b, true); ok {
			t.Fatal("candidatePriority(Indeed UK, Indeed US, requireFit=true) = ok, want false")
		}

		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("same-board regional Indeed pair widened: report = %+v, want Duplicates=0", rep)
		}
		wantStatus(t, l, kUS, posting.Live)
		wantStatus(t, l, kUK, posting.Live)
	})

	t.Run("legacy_scraped_without_sourcehost_widens", func(t *testing.T) {
		l := openLedger(t)
		jd := words("build distributed storage services and pipelines", 120)
		kIndeed := posting.Key("pg:www-indeed-com-scrape:leg1")
		kLinkedIn := posting.Key("pg:www-linkedin-com-scrape:leg1")

		putScraped(t, l, kIndeed, "", "Acme", "Staff Engineer", "Texas", jd, t0)
		putScraped(t, l, kLinkedIn, "", "Acme", "Staff Engineer", "Austin, TX", jd, t1)

		rep := annotate(t, l, t2, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("legacy scraped cross-board report = %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, kLinkedIn, kIndeed)
	})
}

func TestScrapedCrossCandidatesAndReconcile(t *testing.T) {
	ctx := context.Background()
	t2 := t1.Add(time.Hour)

	t.Run("crossCandidates_pairs_distinct_scraped_and_rejects_same_board", func(t *testing.T) {
		l := openLedger(t)
		kIndeedUS := posting.Key("pg:www-indeed-com-scrape:req1")
		kIndeedUK := posting.Key("pg:www-indeed-co-uk-scrape:req1")
		kWellfound := posting.Key("pg:www-wellfound-com-scrape:req1")
		kEmpPage := posting.Key("pg:careers-acme-com-scrape:req1")

		title := "Staff Backend Engineer"
		putReq := func(k posting.Key, host, rawURL string) {
			p := posting.Posting{
				Key: k, ATS: posting.Page, Company: "Acme", Title: title,
				Location: "Austin, TX", Description: "desc", URL: rawURL, SourceHost: host,
			}
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: t0, Key: k, Status: posting.Live, Posting: &p, Reason: "new",
			}); err != nil {
				t.Fatal(err)
			}
		}
		putReq(kIndeedUS, "www.indeed.com", "https://www.indeed.com/viewjob?req_id=REQ-4242")
		putReq(kIndeedUK, "www.indeed.co.uk", "https://www.indeed.co.uk/viewjob?req_id=REQ-4242")
		putReq(kEmpPage, "careers.acme.com", "https://careers.acme.com/jobs/1001?req_id=REQ-4242")

		idx := buildIndex(l)
		pWellfound := posting.Posting{
			Key: kWellfound, ATS: posting.Page, Company: "Acme", Title: title,
			Location: "Austin, TX", Description: "desc",
			URL: "https://wellfound.com/jobs/333333?req_id=REQ-4242", SourceHost: "wellfound.com",
		}
		got := crossCandidates(pWellfound, idx)
		want := []posting.Key{kIndeedUK, kIndeedUS}
		slices.Sort(got)
		slices.Sort(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("crossCandidates(Wellfound) = %v, want %v (employer page excluded)", got, want)
		}

		// Same-board Indeed CA must reject both Indeed US and Indeed UK.
		pIndeedCA := posting.Posting{
			Key: "pg:ca-indeed-com-scrape:req1", ATS: posting.Page, Company: "Acme", Title: title,
			Location: "Austin, TX", Description: "desc",
			URL: "https://ca.indeed.com/viewjob?req_id=REQ-4242", SourceHost: "ca.indeed.com",
		}
		if gotSame := crossCandidates(pIndeedCA, idx); len(gotSame) != 0 {
			t.Fatalf("crossCandidates(Indeed CA) = %v, want empty (same board)", gotSame)
		}
	})

	t.Run("reconcile_and_oracle_parity_for_scraped_aggregators", func(t *testing.T) {
		subject, oracle := openLedger(t), openLedger(t)
		rc := NewReconciler(subject)

		indeedBoard := sources.Board{ATS: posting.Page, Token: "www-indeed-com-scrape", Company: "Indeed"}
		indeedUKBoard := sources.Board{ATS: posting.Page, Token: "www-indeed-co-uk-scrape", Company: "Indeed"}
		wellfoundBoard := sources.Board{ATS: posting.Page, Token: "wellfound-com-scrape", Company: "Wellfound"}

		title := "Staff Backend Engineer"
		urlIndeed := "https://www.indeed.com/viewjob?jk=111111&req_id=REQ-9876"
		urlIndeedUK := "https://www.indeed.co.uk/viewjob?jk=222222&req_id=REQ-9876"
		urlWellfound := "https://wellfound.com/jobs/333333?req_id=REQ-9876"
		kIndeed, err := posting.PageKey(indeedBoard.Token, urlIndeed)
		if err != nil {
			t.Fatal(err)
		}
		kIndeedUK, err := posting.PageKey(indeedUKBoard.Token, urlIndeedUK)
		if err != nil {
			t.Fatal(err)
		}
		kWellfound, err := posting.PageKey(wellfoundBoard.Token, urlWellfound)
		if err != nil {
			t.Fatal(err)
		}

		pIndeed := posting.Posting{
			Key: kIndeed, ATS: posting.Page, Company: "Acme", Title: title, Location: "Austin, TX",
			URL: urlIndeed, SourceHost: "www.indeed.com", Description: "desc",
		}
		pIndeedUK := posting.Posting{
			Key: kIndeedUK, ATS: posting.Page, Company: "Acme", Title: title, Location: "Austin, TX",
			URL: urlIndeedUK, SourceHost: "www.indeed.co.uk", Description: "desc",
		}
		pWellfound := posting.Posting{
			Key: kWellfound, ATS: posting.Page, Company: "Acme", Title: title, Location: "Austin, TX",
			URL: urlWellfound, SourceHost: "wellfound.com", Description: "desc",
		}

		step := func(name string, b sources.Board, listed []posting.Posting, at time.Time) {
			t.Helper()
			got, gerr := rc.Reconcile(ctx, b, listed, at)
			want, werr := oracleReconcile(ctx, oracle, b, listed, at, 0)
			if gerr != nil || werr != nil || got != want {
				t.Fatalf("%s: got (%+v, %v), oracle (%+v, %v)", name, got, gerr, want, werr)
			}
			if g, w := subject.All(), oracle.All(); !reflect.DeepEqual(g, w) {
				t.Fatalf("%s: ledgers differ\ngot  %+v\nwant %+v", name, g, w)
			}
			indexEqual(t, rc.index(), buildIndex(subject))
		}

		// 1. Indeed US arrives at t0 -> Live.
		step("indeed-us", indeedBoard, []posting.Posting{pIndeed}, t0)
		wantStatus(t, subject, kIndeed, posting.Live)

		// 2. Same-board Indeed UK arrives at t1 -> stays Live (not folded as cross-board).
		step("indeed-uk", indeedUKBoard, []posting.Posting{pIndeedUK}, t1)
		wantStatus(t, subject, kIndeedUK, posting.Live)

		// 3. Cross-board Wellfound arrives at t2 -> folded as Duplicate of Indeed US.
		step("wellfound", wellfoundBoard, []posting.Posting{pWellfound}, t2)
		wantDuplicate(t, subject, kWellfound, kIndeed)
	})
}
