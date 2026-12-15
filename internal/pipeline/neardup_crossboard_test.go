package pipeline

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func putNearDupPosting(t *testing.T, l ledger.Ledger, p posting.Posting, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	ctx := context.Background()
	if p.ATS == "" {
		p.ATS = p.Key.ATS()
	}
	if err := l.Append(ctx, ledger.Event{
		V: ledger.SchemaVersion, At: at, Key: p.Key, Status: posting.Live, Reason: "new", Posting: &p,
	}); err != nil {
		t.Fatal(err)
	}
	if st != posting.Live {
		if err := l.Append(ctx, ledger.Event{
			V: ledger.SchemaVersion, At: at.Add(time.Second), Key: p.Key, Status: st, Reason: string(st),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return p.Key
}

func makeBoardDupRec(k posting.Key, sourceHost string) *dupRec {
	tier, board := boardOfPosting(k, sourceHost)
	return &dupRec{
		rec: ledger.Record{
			Key: k,
			Posting: posting.Posting{
				Key:        k,
				ATS:        k.ATS(),
				SourceHost: sourceHost,
			},
		},
		tier:  tier,
		board: board,
	}
}

func TestIsCrossBoard(t *testing.T) {
	scrapedBoards := []struct {
		name string
		key  posting.Key
		host string
	}{
		{"LinkedIn", "pg:www-linkedin-com-scrape:1", "www.linkedin.com"},
		{"Glassdoor", "pg:www-glassdoor-com-scrape:1", "www.glassdoor.com"},
		{"Naukri", "pg:www-naukri-com-scrape:1", "www.naukri.com"},
		{"Indeed", "pg:www-indeed-com-scrape:1", "www.indeed.com"},
		{"Monster", "pg:www-monster-com-scrape:1", "www.monster.com"},
		{"ZipRecruiter", "pg:www-ziprecruiter-com-scrape:1", "www.ziprecruiter.com"},
		{"Wellfound", "pg:www-wellfound-com-scrape:1", "www.wellfound.com"},
		{"Dice", "pg:www-dice-com-scrape:1", "www.dice.com"},
		{"SimplyHired", "pg:www-simplyhired-com-scrape:1", "www.simplyhired.com"},
	}

	t.Run("all scraped board pairs", func(t *testing.T) {
		for i, a := range scrapedBoards {
			ra := makeBoardDupRec(a.key, a.host)
			if ra.tier != tierJobBoard || ra.board != a.name {
				t.Fatalf("boardOfPosting(%s) = (%d, %q), want (%d, %q)", a.key, ra.tier, ra.board, tierJobBoard, a.name)
			}
			for j, b := range scrapedBoards {
				rb := makeBoardDupRec(b.key, b.host)
				want := i != j
				if got := isCrossBoard(ra, rb); got != want {
					t.Fatalf("isCrossBoard(%s, %s) = %v, want %v", a.name, b.name, got, want)
				}
			}
		}
	})

	t.Run("scraped vs API boards and same-board pairs", func(t *testing.T) {
		cases := []struct {
			name   string
			kA, hA string
			kB, hB string
			want   bool
		}{
			{"LinkedIn scrape vs Dice API", "pg:www-linkedin-com-scrape:1", "www.linkedin.com", "dc:dice:1", "", true},
			{"Indeed scrape vs Himalayas API", "pg:www-indeed-com-scrape:1", "www.indeed.com", "hm:himalayas:1", "", true},
			{"Glassdoor scrape vs ZipRecruiter API", "pg:www-glassdoor-com-scrape:1", "www.glassdoor.com", "zr:ziprecruiter:1", "", true},
			{"Wellfound scrape vs RemoteOK API", "pg:www-wellfound-com-scrape:1", "www.wellfound.com", "ro:remoteok:1", "", true},
			{"Monster scrape vs Adzuna API", "pg:www-monster-com-scrape:1", "www.monster.com", "ad:adzuna:1", "", true},
			{"regional Indeed ccTLDs are same board", "pg:www-indeed-com-scrape:1", "www.indeed.com", "pg:www-indeed-co-uk-scrape:2", "www.indeed.co.uk", false},
			{"regional Indeed vs LinkedIn is cross-board", "pg:www-indeed-co-uk-scrape:1", "www.indeed.co.uk", "pg:www-linkedin-com-scrape:2", "www.linkedin.com", true},
			{"same-board API Dice pair", "dc:dice:1", "", "dc:dice:2", "", false},
			{"same-board API ZipRecruiter pair", "zr:ziprecruiter:1", "", "zr:ziprecruiter:2", "", false},
			{"Dice API vs Dice scrape with SourceHost", "dc:dice:101", "", "pg:www-dice-com-scrape:202", "www.dice.com", false},
			{"Dice API vs Dice scrape legacy empty SourceHost", "dc:dice:101", "", "pg:www-dice-com-scrape:202", "", false},
			{"ZipRecruiter API vs ZipRecruiter scrape with SourceHost", "zr:ziprecruiter:101", "", "pg:www-ziprecruiter-com-scrape:202", "www.ziprecruiter.com", false},
			{"ZipRecruiter API vs ZipRecruiter scrape legacy empty SourceHost", "zr:ziprecruiter:101", "", "pg:www-ziprecruiter-com-scrape:202", "", false},
			{"employer vs scraped job board", "gh:acme:1", "", "pg:www-linkedin-com-scrape:1", "www.linkedin.com", false},
			{"employer vs employer", "gh:acme:1", "", "lv:acme:2", "", false},
			{"lookalike employer host vs LinkedIn scrape", "pg:my-dice-com-scrape:abc", "my-dice.com", "pg:www-linkedin-com-scrape:1", "www.linkedin.com", false},
			{"lookalike employer host vs Dice API", "pg:my-dice-com-scrape:abc", "my-dice.com", "dc:dice:101", "", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ra := makeBoardDupRec(posting.Key(tc.kA), tc.hA)
				rb := makeBoardDupRec(posting.Key(tc.kB), tc.hB)
				if got := isCrossBoard(ra, rb); got != tc.want {
					t.Fatalf("isCrossBoard(%s, %s) = %v, want %v", tc.kA, tc.kB, got, tc.want)
				}
				if got := isCrossBoard(rb, ra); got != tc.want {
					t.Fatalf("isCrossBoard(%s, %s) [reversed] = %v, want %v", tc.kB, tc.kA, got, tc.want)
				}
			})
		}
	})

	t.Run("lazy fallback when dupRec literal omits board", func(t *testing.T) {
		li := &dupRec{
			rec: ledger.Record{
				Key:     "pg:www-linkedin-com-scrape:101",
				Posting: posting.Posting{Key: "pg:www-linkedin-com-scrape:101", ATS: posting.Page, SourceHost: "www.linkedin.com"},
			},
			tier: tierJobBoard,
		}
		ind := &dupRec{
			rec: ledger.Record{
				Key:     "pg:www-indeed-com-scrape:202",
				Posting: posting.Posting{Key: "pg:www-indeed-com-scrape:202", ATS: posting.Page, SourceHost: "www.indeed.com"},
			},
			tier: tierJobBoard,
		}
		diceAPI := &dupRec{
			rec: ledger.Record{
				Key:     "dc:dice:101",
				Posting: posting.Posting{Key: "dc:dice:101", ATS: posting.Dice},
			},
			tier: tierJobBoard,
		}
		diceScrape := &dupRec{
			rec: ledger.Record{
				Key:     "pg:www-dice-com-scrape:202",
				Posting: posting.Posting{Key: "pg:www-dice-com-scrape:202", ATS: posting.Page, SourceHost: "www.dice.com"},
			},
			tier: tierJobBoard,
		}
		unknown := &dupRec{
			rec: ledger.Record{
				Key:     "pg:my-dice-com-scrape:abc",
				Posting: posting.Posting{Key: "pg:my-dice-com-scrape:abc", ATS: posting.Page, SourceHost: "my-dice.com"},
			},
			tier: tierJobBoard, // even if forced, empty resolved board name returns false
		}

		if !isCrossBoard(li, ind) {
			t.Fatal("lazy fallback: expected LinkedIn vs Indeed to be cross-board")
		}
		if isCrossBoard(diceAPI, diceScrape) {
			t.Fatal("lazy fallback: expected Dice API vs Dice scrape to be same-board")
		}
		if isCrossBoard(unknown, ind) {
			t.Fatal("lazy fallback: expected empty resolved board name to return false")
		}
	})
}

func TestNearDupCrossBoardScrapedPairsFold(t *testing.T) {
	jd := words("duty", 100)

	t.Run("differing remote flags", func(t *testing.T) {
		l := openLedger(t)
		first := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-linkedin-com-scrape:101", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", Remote: false, SourceHost: "www.linkedin.com", Description: jd,
		}, t0, posting.Live)
		second := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-indeed-com-scrape:202", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", Remote: true, SourceHost: "www.indeed.com", Description: jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, second, first)
		wantLive(t, l, first)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("city vs state", func(t *testing.T) {
		l := openLedger(t)
		first := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-linkedin-com-scrape:101", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", SourceHost: "www.linkedin.com", Description: jd,
		}, t0, posting.Live)
		second := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-indeed-com-scrape:202", Company: "Acme", Title: "Software Engineer",
			Location: "Washington, USA", SourceHost: "www.indeed.com", Description: jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceFitWidened != 1 {
			t.Fatalf("report %+v, want Duplicates=1 PlaceFitWidened=1", rep)
		}
		wantWidened(t, l, second, first, "place")
		wantLive(t, l, first)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("40-word description wrapper", func(t *testing.T) {
		l := openLedger(t)
		first := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-linkedin-com-scrape:101", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", SourceHost: "www.linkedin.com", Description: jd,
		}, t0, posting.Live)
		second := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-indeed-com-scrape:202", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", SourceHost: "www.indeed.com", Description: words("wrapper", 40) + jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 {
			t.Fatalf("report %+v, want Duplicates=1 TextWidened=1", rep)
		}
		wantWidened(t, l, second, first, "text")
		wantLive(t, l, first)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("legacy scraped pair without SourceHost folds", func(t *testing.T) {
		l := openLedger(t)
		first := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-linkedin-com-scrape:101", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", Description: jd,
		}, t0, posting.Live)
		second := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-indeed-com-scrape:202", Company: "Acme", Title: "Software Engineer",
			Location: "Washington, USA", Description: jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceFitWidened != 1 {
			t.Fatalf("report %+v, want Duplicates=1 PlaceFitWidened=1", rep)
		}
		wantWidened(t, l, second, first, "place")
	})
}

func TestNearDupSameBoardAPIVsScrapeStaysStrict(t *testing.T) {
	jd := words("duty", 100)

	cases := []struct {
		name         string
		apiKey       posting.Key
		scrapeKey    posting.Key
		scrapeHost   string
		locA, locB   string
		remA, remB   bool
		descA, descB string
	}{
		{
			name:       "Dice API vs Dice scrape differing remote flags",
			apiKey:     "dc:dice:101",
			scrapeKey:  "pg:www-dice-com-scrape:202",
			scrapeHost: "www.dice.com",
			locA:       "Seattle, WA",
			locB:       "Seattle, WA",
			remA:       false,
			remB:       true,
			descA:      jd,
			descB:      jd,
		},
		{
			name:       "Dice API vs Dice scrape city vs state",
			apiKey:     "dc:dice:101",
			scrapeKey:  "pg:www-dice-com-scrape:202",
			scrapeHost: "www.dice.com",
			locA:       "Seattle, WA",
			locB:       "Washington, USA",
			descA:      jd,
			descB:      jd,
		},
		{
			name:       "ZipRecruiter API vs ZipRecruiter scrape differing remote flags",
			apiKey:     "zr:ziprecruiter:101",
			scrapeKey:  "pg:www-ziprecruiter-com-scrape:202",
			scrapeHost: "www.ziprecruiter.com",
			locA:       "Seattle, WA",
			locB:       "Seattle, WA",
			remA:       false,
			remB:       true,
			descA:      jd,
			descB:      jd,
		},
		{
			name:       "ZipRecruiter API vs ZipRecruiter scrape city vs state",
			apiKey:     "zr:ziprecruiter:101",
			scrapeKey:  "pg:www-ziprecruiter-com-scrape:202",
			scrapeHost: "www.ziprecruiter.com",
			locA:       "Seattle, WA",
			locB:       "Washington, USA",
			descA:      jd,
			descB:      jd,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			first := putNearDupPosting(t, l, posting.Posting{
				Key: tc.apiKey, Company: "Acme", Title: "Software Engineer",
				Location: tc.locA, Remote: tc.remA, Description: tc.descA,
			}, t0, posting.Live)
			second := putNearDupPosting(t, l, posting.Posting{
				Key: tc.scrapeKey, Company: "Acme", Title: "Software Engineer",
				Location: tc.locB, Remote: tc.remB, SourceHost: tc.scrapeHost, Description: tc.descB,
			}, t1, posting.Live)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 {
				t.Fatalf("report %+v, want Duplicates=0 for same-board API vs scrape", rep)
			}
			wantLive(t, l, first, second)
		})
	}
}

func TestNearDupSourceHostLookalikeStaysEmployer(t *testing.T) {
	jd := words("duty", 100)

	t.Run("lookalike employer vs employer does not widen on remote flag", func(t *testing.T) {
		l := openLedger(t)
		first := putNearDupPosting(t, l, posting.Posting{
			Key: "gh:acme:1", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", Remote: false, Description: jd,
		}, t0, posting.Live)
		second := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:my-dice-com-scrape:abc", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", Remote: true, SourceHost: "my-dice.com", Description: jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("report %+v, want Duplicates=0 for lookalike employer vs employer", rep)
		}
		wantLive(t, l, first, second)
	})

	t.Run("lookalike employer ranks ahead of earlier Indeed scrape", func(t *testing.T) {
		l := openLedger(t)
		indeed := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:www-indeed-com-scrape:202", Company: "Acme", Title: "Software Engineer",
			Location: "Washington, USA", SourceHost: "www.indeed.com", Description: jd,
		}, t0, posting.Live)
		lookalike := putNearDupPosting(t, l, posting.Posting{
			Key: "pg:my-dice-com-scrape:abc", Company: "Acme", Title: "Software Engineer",
			Location: "Seattle, WA", SourceHost: "my-dice.com", Description: jd,
		}, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("report %+v, want Duplicates=1", rep)
		}
		// Lookalike employer (tierEmployer) must survive while Indeed (tierJobBoard) folds onto it.
		wantDuplicate(t, l, indeed, lookalike)
		wantLive(t, l, lookalike)
	})
}

func TestCandidatePriorityCrossBoardScraped(t *testing.T) {
	t.Run("unit: awards candPriCompatPlace to cross-board scraped pair only", func(t *testing.T) {
		mk := func(k posting.Key, host, loc string) *dupRec {
			p := posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Backend Engineer", Location: loc, SourceHost: host}
			tier, board := boardOfPosting(k, host)
			pl := parsePlace(p)
			return &dupRec{
				rec:   ledger.Record{Key: k, Posting: p},
				role:  roleTitle(p.Title),
				loc:   pl.loose,
				pl:    pl,
				tier:  tier,
				board: board,
			}
		}

		linkedin := mk("pg:www-linkedin-com-scrape:101", "www.linkedin.com", "Seattle, WA")
		indeed := mk("pg:www-indeed-com-scrape:202", "www.indeed.com", "Washington, USA")
		pri, exact, ok := candidatePriority(indeed, linkedin, true)
		if !ok || !exact || pri != candPriExactRole+candPriCompatPlace {
			t.Fatalf("candidatePriority(Indeed, LinkedIn) = (%d, %v, %v), want (%d, true, true)",
				pri, exact, ok, candPriExactRole+candPriCompatPlace)
		}

		diceAPI := mk("dc:dice:101", "", "Seattle, WA")
		diceScrape := mk("pg:www-dice-com-scrape:202", "www.dice.com", "Washington, USA")
		pri, exact, ok = candidatePriority(diceScrape, diceAPI, false)
		if !ok || !exact || pri != candPriExactRole {
			t.Fatalf("candidatePriority(Dice scrape, Dice API, requireFit=false) = (%d, %v, %v), want (%d, true, true)",
				pri, exact, ok, candPriExactRole)
		}
		if _, _, ok := candidatePriority(diceScrape, diceAPI, true); ok {
			t.Fatal("candidatePriority(Dice scrape, Dice API, requireFit=true) = ok, want false")
		}
	})

	t.Run("cap: compatible cross-board scraped twin survives NearDupMaxCandidates", func(t *testing.T) {
		jd := words("scrapedcap", 100)
		l := openLedger(t)
		for i := range NearDupMaxCandidates + 15 {
			putNearDupPosting(t, l, posting.Posting{
				Key:         posting.Key(fmt.Sprintf("pg:www-linkedin-com-scrape:decoy-%d", i)),
				Company:     "BigCorp",
				Title:       "Backend Engineer",
				Location:    "Seattle, WA",
				SourceHost:  "www.linkedin.com",
				Description: words(fmt.Sprintf("decoy%dx", i), 100),
			}, t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		twin := putNearDupPosting(t, l, posting.Posting{
			Key:         "pg:www-linkedin-com-scrape:twin",
			Company:     "BigCorp",
			Title:       "Backend Engineer",
			Location:    "Austin, TX; Dallas, TX",
			SourceHost:  "www.linkedin.com",
			Description: jd,
		}, t0.Add(time.Hour), posting.Digested)
		subject := putNearDupPosting(t, l, posting.Posting{
			Key:         "pg:www-indeed-com-scrape:subject",
			Company:     "BigCorp",
			Title:       "Backend Engineer",
			Location:    "Austin, TX",
			SourceHost:  "www.indeed.com",
			Description: jd,
		}, t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.PlaceWidened != 1 || rep.CandidatesCapped == 0 {
			t.Fatalf("report %+v, want Duplicates=1 PlaceWidened=1 CandidatesCapped>0", rep)
		}
		wantDuplicate(t, l, subject, twin)
	})
}
