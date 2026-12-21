package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestExactURLRankLevels(t *testing.T) {
	otherKey, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		key        posting.Key
		sourceHost string
		wantRank   exactURLRank
		wantClaim  bool
		wantDemote bool
	}{
		{
			name:       "ats_employer_greenhouse",
			key:        posting.Key("gh:acme:12345"),
			wantRank:   exactURLRankATSEmployer,
			wantClaim:  true,
			wantDemote: true,
		},
		{
			name:       "careers_page_employer",
			key:        posting.Key("pg:careers-acme-com:12345"),
			sourceHost: "careers.acme.com",
			wantRank:   exactURLRankPageEmployer,
			wantClaim:  true,
			wantDemote: true,
		},
		{
			name:       "careers_page_employer_empty_source_host",
			key:        posting.Key("pg:acme:12345"),
			wantRank:   exactURLRankPageEmployer,
			wantClaim:  true,
			wantDemote: true,
		},
		{
			name:       "job_board_ats_dice",
			key:        posting.Key("dc:dice:100"),
			wantRank:   exactURLRankOther,
			wantClaim:  true,
			wantDemote: false,
		},
		{
			name:       "aggregator_pg_scrape_with_source_host",
			key:        posting.Key("pg:www-linkedin-com-scrape:12345"),
			sourceHost: "www.linkedin.com",
			wantRank:   exactURLRankOther,
			wantClaim:  false,
			wantDemote: false,
		},
		{
			name:       "aggregator_pg_scrape_legacy_no_source_host",
			key:        posting.Key("pg:www-indeed-com-scrape:12345"),
			wantRank:   exactURLRankOther,
			wantClaim:  false,
			wantDemote: false,
		},
		{
			name:       "fallback_other_key",
			key:        otherKey,
			wantRank:   exactURLRankOther,
			wantClaim:  false,
			wantDemote: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := exactURLRankOf(tc.key, tc.sourceHost); got != tc.wantRank {
				t.Errorf("exactURLRankOf(%q, %q) = %d, want %d", tc.key, tc.sourceHost, got, tc.wantRank)
			}
			if got := canClaimURL(tc.key, tc.sourceHost); got != tc.wantClaim {
				t.Errorf("canClaimURL(%q, %q) = %v, want %v", tc.key, tc.sourceHost, got, tc.wantClaim)
			}
			if got := canDemoteURLTwins(tc.key, tc.sourceHost); got != tc.wantDemote {
				t.Errorf("canDemoteURLTwins(%q, %q) = %v, want %v", tc.key, tc.sourceHost, got, tc.wantDemote)
			}
		})
	}
}

func TestExactURLPageEmployerReconcileAndPartial(t *testing.T) {
	ctx := context.Background()
	const sharedURL = "https://careers.acme.com/jobs/12345"
	pageBoard := sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme"}
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}

	makePage := func() posting.Posting {
		return posting.Posting{
			Key: posting.Key("pg:careers-acme-com:12345"), ATS: posting.Page, SourceHost: "careers.acme.com",
			Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
			URL: sharedURL, Description: words("employer", 80),
		}
	}
	makeDice := func() posting.Posting {
		return posting.Posting{
			Key: posting.Key("dc:dice:100"), ATS: posting.Dice,
			Company: "Acme Corp", Title: "Principal Platform Role", Location: "Austin, TX",
			URL: sharedURL, Description: words("board", 20),
		}
	}

	for _, partial := range []bool{false, true} {
		mode := "Reconcile"
		if partial {
			mode = "ReconcilePartial"
		}
		reconcile := func(t *testing.T, l ledger.Ledger, b sources.Board, at time.Time, p posting.Posting) Summary {
			t.Helper()
			rc := NewReconciler(l)
			var (
				s   Summary
				err error
			)
			if partial {
				s, err = rc.ReconcilePartial(ctx, b, []posting.Posting{p}, at)
			} else {
				s, err = rc.Reconcile(ctx, b, []posting.Posting{p}, at)
			}
			if err != nil {
				t.Fatal(err)
			}
			return s
		}

		t.Run(mode+"/page_first_then_job_board", func(t *testing.T) {
			l := openLedger(t)
			pg := makePage()
			jb := makeDice()
			reconcile(t, l, pageBoard, t0, pg)
			s := reconcile(t, l, dcBoard, t0.Add(time.Hour), jb)
			if s.New != 0 || s.Duplicate != 1 {
				t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
			}
			wantLive(t, l, pg.Key)
			wantDuplicate(t, l, jb.Key, pg.Key)
		})

		t.Run(mode+"/job_board_first_then_page", func(t *testing.T) {
			l := openLedger(t)
			pg := makePage()
			jb := makeDice()
			reconcile(t, l, dcBoard, t0, jb)
			s := reconcile(t, l, pageBoard, t0.Add(time.Hour), pg)
			if s.New != 1 || s.Duplicate != 1 {
				t.Fatalf("summary %+v, want New=1 Duplicate=1", s)
			}
			wantLive(t, l, pg.Key)
			wantDuplicate(t, l, jb.Key, pg.Key)
		})
	}
}

func TestExactURLAggregatorAndOtherCannotClaimOrDemote(t *testing.T) {
	const sharedURL = "https://careers.acme.com/jobs/12345"
	liBoard := sources.Board{ATS: posting.Page, Token: "www-linkedin-com-scrape", Company: "LinkedIn"}
	otherBoard := sources.Board{ATS: posting.Other, Token: "other", Company: "Other"}
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}

	li := posting.Posting{
		Key: posting.Key("pg:www-linkedin-com-scrape:12345"), ATS: posting.Page, SourceHost: "www.linkedin.com",
		Company: "Acme", Title: "Staff Engineer", Location: "Remote",
		URL: sharedURL, Description: "d",
	}
	otherKey, err := posting.FallbackKey("Acme", "Staff Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	other := posting.Posting{
		Key: otherKey, ATS: posting.Other,
		Company: "Acme", Title: "Staff Engineer", Location: "Remote",
		URL: sharedURL, Description: "d",
	}
	jb := posting.Posting{
		Key: posting.Key("dc:dice:100"), ATS: posting.Dice,
		Company: "Acme", Title: "Different Title", Location: "Remote",
		URL: sharedURL, Description: "d",
	}

	t.Run("aggregator_pg_first_does_not_claim_arriving_job_board", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, liBoard, t0, li)
		s := reconcileOne(t, l, dcBoard, t0.Add(time.Hour), jb)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, li.Key, jb.Key)
	})

	t.Run("aggregator_pg_arriving_after_job_board_folds_onto_job_board_and_never_demotes", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, dcBoard, t0, jb)
		s := reconcileOne(t, l, liBoard, t0.Add(time.Hour), li)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, li.Key, jb.Key)
	})

	t.Run("other_key_first_does_not_claim_arriving_job_board", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, otherBoard, t0, other)
		s := reconcileOne(t, l, dcBoard, t0.Add(time.Hour), jb)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, other.Key, jb.Key)
	})

	t.Run("other_key_arriving_after_job_board_folds_and_never_demotes", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, dcBoard, t0, jb)
		s := reconcileOne(t, l, otherBoard, t0.Add(time.Hour), other)
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, other.Key, jb.Key)
	})
}

func TestExactURLCrossStagePrecedenceAgreement(t *testing.T) {
	ctx := context.Background()
	const sharedURL = "https://boards.greenhouse.io/acme/jobs/12345"
	ghBoard := sources.Board{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}
	pageBoard := sources.Board{ATS: posting.Page, Token: "careers-acme-com", Company: "Acme"}
	dcBoard := sources.Board{ATS: posting.Dice, Token: "dice", Company: "Dice"}

	jd := words("sharedjobdescription", 80)
	gh := posting.Posting{
		Key: posting.Key("gh:acme:12345"), ATS: posting.Greenhouse,
		Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: sharedURL, Description: jd,
	}
	pg := posting.Posting{
		Key: posting.Key("pg:careers-acme-com:12345"), ATS: posting.Page, SourceHost: "careers.acme.com",
		Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: sharedURL, Description: jd,
	}
	jb := posting.Posting{
		Key: posting.Key("dc:dice:100"), ATS: posting.Dice,
		Company: "Acme", Title: "Staff Engineer", Location: "Austin, TX",
		URL: sharedURL, Description: words("boardsummary", 20),
	}

	type item struct {
		name  string
		board sources.Board
		post  posting.Posting
	}
	items := []item{
		{"gh", ghBoard, gh},
		{"pg", pageBoard, pg},
		{"dc", dcBoard, jb},
	}
	perms := [][3]int{
		{0, 1, 2}, {0, 2, 1},
		{1, 0, 2}, {1, 2, 0},
		{2, 0, 1}, {2, 1, 0},
	}

	for _, perm := range perms {
		orderName := items[perm[0]].name + "_" + items[perm[1]].name + "_" + items[perm[2]].name

		t.Run("Reconcile/"+orderName, func(t *testing.T) {
			l := openLedger(t)
			for idx, pIdx := range perm {
				reconcileOne(t, l, items[pIdx].board, t0.Add(time.Duration(idx)*time.Hour), items[pIdx].post)
			}
			wantLive(t, l, gh.Key)
			wantDuplicate(t, l, pg.Key, gh.Key)
			wantDuplicate(t, l, jb.Key, gh.Key)
		})

		t.Run("NearDup/"+orderName, func(t *testing.T) {
			l := openLedger(t)
			for idx, pIdx := range perm {
				p := items[pIdx].post
				at := t0.Add(time.Duration(idx) * time.Hour)
				if err := l.Append(ctx, ledger.Event{
					V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p,
				}); err != nil {
					t.Fatal(err)
				}
			}
			annotate(t, l, t0.Add(4*time.Hour), NearDupOptions{})
			wantLive(t, l, gh.Key)
			wantDuplicate(t, l, pg.Key, gh.Key)
			wantDuplicate(t, l, jb.Key, gh.Key)
		})
	}

	t.Run("NearDup/page_seen_earlier_with_different_title_still_folds_onto_ats_employer", func(t *testing.T) {
		l := openLedger(t)
		pgDiff := pg
		pgDiff.Title = "Platform Lead"
		pgDiff.Description = words("shortpage", 10)
		for i, p := range []posting.Posting{pgDiff, gh, jb} {
			p := p
			at := t0.Add(time.Duration(i) * time.Hour)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}
		annotate(t, l, t0.Add(4*time.Hour), NearDupOptions{})
		wantLive(t, l, gh.Key)
		wantDuplicate(t, l, pgDiff.Key, gh.Key)
		wantDuplicate(t, l, jb.Key, gh.Key)
	})

	t.Run("Reconcile_then_NearDup/unworked_digested_job_board_handoff_to_pg_employer", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, dcBoard, t0, jb)
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(10 * time.Minute), Key: jb.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}

		// Arriving pg employer stays Live while unworked Digested job-board copy waits.
		s := reconcileOne(t, l, pageBoard, t0.Add(time.Hour), pg)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg.Key)
		wantStatus(t, l, jb.Key, posting.Digested)

		// Once pg employer is Digested, AnnotateNearDuplicates completes the handoff.
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t0.Add(2 * time.Hour), Key: pg.Key, Status: posting.Digested}); err != nil {
			t.Fatal(err)
		}
		rep := annotate(t, l, t0.Add(3*time.Hour), NearDupOptions{})
		if rep.DigestedBoardDuplicates != 1 {
			t.Fatalf("report %+v, want DigestedBoardDuplicates=1", rep)
		}
		wantStatus(t, l, pg.Key, posting.Digested)
		wantDuplicate(t, l, jb.Key, pg.Key)
	})

	t.Run("ambiguous_two_pg_employers_block_claim_in_both_stages", func(t *testing.T) {
		pg2 := posting.Posting{
			Key: posting.Key("pg:careers-acme-com:67890"), ATS: posting.Page, SourceHost: "careers.acme.com",
			Company: "Acme", Title: "Other Role", Location: "Austin, TX",
			URL: sharedURL, Description: words("secondpage", 15),
		}
		l := openLedger(t)
		for i, p := range []posting.Posting{pg, pg2} {
			p := p
			at := t0.Add(time.Duration(i) * time.Hour)
			if err := l.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}
		// Reconcile: two open pg: employers on sharedURL make the link ambiguous for jb.
		s := reconcileOne(t, l, dcBoard, t0.Add(2*time.Hour), jb)
		if s.New != 1 || s.Duplicate != 0 {
			t.Fatalf("summary %+v, want New=1 Duplicate=0", s)
		}
		wantLive(t, l, pg.Key, pg2.Key, jb.Key)

		// AnnotateNearDuplicates: same ambiguity check prevents exact-URL folding of jb.
		jbShort := jb
		jbShort.Title = "Unrelated Short Listing"
		jbShort.Description = words("shortboard", 8)
		lND := openLedger(t)
		for i, p := range []posting.Posting{pg, pg2, jbShort} {
			p := p
			at := t0.Add(time.Duration(i) * time.Hour)
			if err := lND.Append(ctx, ledger.Event{
				V: ledger.SchemaVersion, At: at, SeenAt: at, Key: p.Key, Status: posting.Live, Posting: &p,
			}); err != nil {
				t.Fatal(err)
			}
		}
		annotate(t, lND, t0.Add(3*time.Hour), NearDupOptions{})
		wantLive(t, lND, pg.Key, pg2.Key, jbShort.Key)
	})

	t.Run("protected_job_board_blocks_pg_employer_demotion_in_reconcile", func(t *testing.T) {
		l := openLedger(t)
		reconcileOne(t, l, dcBoard, t0, jb)

		rc := NewReconciler(l)
		rc.Protect(func(k posting.Key) bool { return k == jb.Key })
		s, err := rc.Reconcile(ctx, pageBoard, []posting.Posting{pg}, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.New != 0 || s.Duplicate != 1 {
			t.Fatalf("summary %+v, want New=0 Duplicate=1", s)
		}
		wantLive(t, l, jb.Key)
		wantDuplicate(t, l, pg.Key, jb.Key)
	})
}
