package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// Exact-role candidates and non-conflicting places rank ahead of loose-title
// candidates before NearDupMaxCandidates (50) is enforced, so a large employer
// with >50 open roles still folds its true twin.
func TestNearDupExactRoleRanksAheadOfCap(t *testing.T) {
	jd := words("duty", 100)
	t.Run("exact role beats >50 loose-title decoys", func(t *testing.T) {
		l := openLedger(t)
		// 60 earlier loose-title postings with high word overlap ("Software Engineer Platform N")
		// that would previously fill all 50 candidate slots before the exact-role twin.
		for i := range NearDupMaxCandidates + 15 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("decoy-%d", i)), "BigCorp",
				fmt.Sprintf("Software Engineer Platform Team (%d)", i), "Austin, TX",
				words(fmt.Sprintf("decoy%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		twin := ndPut(t, l, boardKey(t, "gh", "twin"), "BigCorp",
			"Software Engineer Platform Team", "Austin, TX", jd,
			t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"Software Engineer Platform Team", "Austin, TX", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.ExactRoleRescued != 1 || rep.CandidatesCapped != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, twin)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("non-conflicting place beats >50 conflicting-city same-role postings", func(t *testing.T) {
		l := openLedger(t)
		for i := range NearDupMaxCandidates + 10 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("sea-%d", i)), "BigCorp",
				"Senior Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("sea%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		twin := ndPut(t, l, boardKey(t, "gh", "aus"), "BigCorp",
			"Senior Software Engineer", "Austin, TX", jd,
			t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"Senior Software Engineer", "Austin, Texas, USA", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.ExactRoleRescued != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, twin)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("direct exact-role lookup rescues identical roleTitle below NearDupTitleMin", func(t *testing.T) {
		l := openLedger(t)
		// looseTitleWords drops "(ML Platform)" on the first title ({software, engineer}),
		// while the second keeps {software, engineer, ml, platform}: Jaccard 2/4 = 0.50 < 0.80,
		// but roleTitle is identical ("software engineer ml platform").
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Software Engineer (ML Platform)", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Software Engineer - ML Platform", "Austin, TX", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.ExactRoleRescued != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// Deterministic role normalization strips benign board prefixes, punctuation,
// and exact-synonym abbreviations while keeping seniority, season, track, and
// clearance qualifiers strict.
func TestNearDupNormalizedRoleTitle(t *testing.T) {
	jd := words("duty", 100)
	t.Run("benign board prefixes and punctuation fold", func(t *testing.T) {
		for _, tc := range []struct{ name, empTitle, boardTitle string }{
			{"urgent prefix", "Senior Software Engineer", "URGENT: Senior Software Engineer"},
			{"leading urgent bracket", "Backend Engineer", "[Urgent] Backend Engineer"},
			{"leading remote dash", "Backend Engineer", "Remote - Backend Engineer"},
			{"now hiring prefix", "Data Engineer", "Now Hiring: Data Engineer"},
			{"ampersand vs and", "ML & AI Engineer", "ML and AI Engineer"},
			{"hyphenated compound", "Senior Fullstack Engineer", "Sr. Full-Stack Eng"},
			{"sre expansion", "Site Reliability Engineer", "SRE"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", tc.empTitle, "Austin, TX", jd, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", tc.boardTitle, "Austin, TX", jd, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.TitleWidened != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantWidened(t, l, copyK, own, "title")
				rerunWritesNothing(t, l, NearDupOptions{})
			})
		}
	})

	t.Run("seniority, season, track, and clearance qualifiers stay strict", func(t *testing.T) {
		for _, tc := range []struct{ name, empTitle, boardTitle string }{
			{"senior vs staff", "Senior Software Engineer", "Staff Software Engineer"},
			{"level I vs II", "Software Engineer I", "Software Engineer II"},
			{"jr vs sr", "Jr. Software Engineer", "Sr. Software Engineer"},
			{"summer vs winter", "Software Engineer Intern (Summer 2027)", "Software Engineer Intern (Winter 2027)"},
			{"federal vs sled", "Solutions Architect (Federal)", "Solutions Architect (SLED)"},
			{"new grad vs non-grad", "New Grad Software Engineer", "Software Engineer"},
			{"clearance vs none", "Software Engineer (TS/SCI)", "Software Engineer"},
			{"secret vs top secret", "Software Engineer (Secret)", "Software Engineer (Top Secret)"},
			{"onsite vs remote prefix", "Onsite: Software Engineer", "Remote: Software Engineer"},
			{"hybrid vs onsite prefix", "[Hybrid] Software Engineer", "Onsite: Software Engineer"},
			{"chained urgent remote vs onsite tail", "Software Engineer - On-Site", "URGENT: Remote: Software Engineer"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", tc.empTitle, "Austin, TX", jd, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", tc.boardTitle, "Austin, TX", jd, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.TitleWidened != 0 {
					t.Fatalf("%s folded unexpectedly: %+v", tc.name, rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})
}

// Non-opening board excerpts with >= 100 distinct 5-word shingles pass below
// NearDupContainMinRatio (0.40) when exact company, role, and place hold;
// opening-only boilerplate excerpts and repetitive stubs never fold.
func TestNearDupExcerptContainmentAndBoilerplateDefense(t *testing.T) {
	intro := words("intro", 220)
	body := words("rolebody", 140)
	tail := words("tail", 540)
	fullEmp := intro + body + tail // 900 words

	t.Run("non-opening body excerpt below 0.40 ratio folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", fullEmp, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", body, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.ExcerptFolds != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, own, "text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("opening-only excerpt never folds", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", fullEmp, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", words("intro", 140), t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.ExcerptFolds != 0 {
			t.Fatalf("opening-only excerpt folded: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})

	t.Run("excerpt rejects differing remote scopes at same city", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX; Remote - Europe", fullEmp, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX; Remote - US", body, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.ExcerptFolds != 0 {
			t.Fatalf("differing remote scopes excerpt folded unexpectedly: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})

	t.Run("excerpt requires exact company, role, and place", func(t *testing.T) {
		for _, tc := range []struct{ name, co, title, loc string }{
			{"related company", "Acme Systems", "Engineer", "Austin, TX"},
			{"widened place", "Acme", "Engineer", "United States"},
			{"normalized role", "Acme", "Eng", "Austin, TX"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", fullEmp, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), tc.co, tc.title, tc.loc, body, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.ExcerptFolds != 0 {
					t.Fatalf("%s excerpt folded unexpectedly: %+v", tc.name, rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})

	t.Run("repetitive single-token and two-token stubs never fold", func(t *testing.T) {
		for _, tc := range []struct{ name, desc string }{
			{"single token repeated", strings.Repeat("engineer ", 150)},
			{"two tokens repeated", strings.Repeat("hello world ", 100)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Engineer", "Austin, TX", tc.desc, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Engineer", "Austin, TX", tc.desc, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 {
					t.Fatalf("repetitive stub folded: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})
}

// Staffing-agency copies under unrelated company names fold onto employer
// postings via the bounded text-first rare-shingle index with dup.method set
// to board-text-fit and dup.widened including agency.
func TestNearDupStaffingAgencyTextFirstMatch(t *testing.T) {
	jd := words("duty", 120)

	t.Run("staffing agency copy folds with board-text-fit and agency tag", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "United States", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || r.Annotations[AnnDupWidened] != "agency" {
			t.Fatalf("annotations %v, want method=%q widened=%q", r.Annotations, DupMethodBoardTextFit, "agency")
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("staffing agency wrapped text folds with text,agency", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, Texas, USA", words("agencywrap", 80)+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TextWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || !strings.Contains(r.Annotations[AnnDupWidened], "agency") || !strings.Contains(r.Annotations[AnnDupWidened], "text") {
			t.Fatalf("annotations %v", r.Annotations)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("cross-country, unplaceable region, conflicting city, seniority, and low overlap never fold", func(t *testing.T) {
		for _, tc := range []struct {
			name, empLoc, boardTitle, boardLoc, boardDesc string
		}{
			{"cross-country US vs CA", "Austin, TX", "Senior Software Engineer", "Toronto, Canada", jd},
			{"unplaceable region vs named country", "Berlin, Germany", "Senior Software Engineer", "Europe", jd},
			{"remote europe vs remote us", "Remote - Europe", "Senior Software Engineer", "Remote - US", jd},
			{"conflicting US cities", "Austin, TX", "Senior Software Engineer", "Seattle, WA", jd},
			{"conflicting seniority", "Austin, TX", "Staff Software Engineer", "Austin, TX", jd},
			{"overlap under 0.90", "Austin, TX", "Senior Software Engineer", "Austin, TX", shares(70, 120)},
			{"repetitive stub", "Austin, TX", "Senior Software Engineer", "Austin, TX", strings.Repeat("duty ", 150)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", tc.empLoc, jd, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", tc.boardTitle, tc.boardLoc, tc.boardDesc, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("%s folded unexpectedly: %+v", tc.name, rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})

	t.Run("wide boilerplate shingle bucket stays bounded", func(t *testing.T) {
		l := openLedger(t)
		boiler := words("sharedboiler", 120)
		for i := range nearDupAgencyMaxBucket + 5 {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Employer%d", i), "Engineer", "Austin, TX",
				boiler, t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "StaffingCo", "Engineer", "Austin, TX", boiler, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		// All shingles in boiler exceeded nearDupAgencyMaxBucket and were dropped.
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Compared != 0 {
			t.Fatalf("wide boilerplate bucket was not dropped: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
	})

	t.Run("full-text agency probe retries after ineligible or non-matching first-window hits", func(t *testing.T) {
		wrapper := words("wrapper", 420) // > 4 KiB
		employerJD := words("duty", 120)
		boardDesc := wrapper + employerJD
		// First-window distractor shares wrapper words with the board's opening
		// (> 5 words so it produces shared 5-word shingles in the 4 KiB window),
		// but has completely different body text.
		distractorDesc := words("wrapper", 120) + words("other", 80)

		for _, tc := range []struct {
			name         string
			distractorCo string
		}{
			{"same-company wrapper hit", "Apex Staffing Partners"},
			{"unrelated-company wrapper hit", "OtherCo"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "1"), tc.distractorCo, "Senior Software Engineer", "Austin, TX", distractorDesc, t0, posting.Digested)
				own := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Senior Software Engineer", "Austin, TX", employerJD, t0.Add(time.Second), posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Digested)
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
					t.Fatalf("report %+v", rep)
				}
				wantDuplicate(t, l, copyK, own)
				r := wantStatus(t, l, copyK, posting.Duplicate)
				if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit {
					t.Fatalf("method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardTextFit)
				}
				rerunWritesNothing(t, l, NearDupOptions{})
			})
		}
	})

	t.Run("unrelated companies with identical templated text do not fold without agency or employer evidence", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", "Austin, TX", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
			t.Fatalf("unrelated company folded without agency evidence: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("board posting naming the employer folds with board-text-fit and AgencyFolds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", "Austin, TX", "Our client Acme is hiring. "+jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
			t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
		}
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || !strings.Contains(r.Annotations[AnnDupWidened], "agency") {
			t.Fatalf("annotations %v, want method=%q widened containing agency", r.Annotations, DupMethodBoardTextFit)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("generic or short single-word employer names do not create false agency evidence", func(t *testing.T) {
		for _, empCo := range []string{"Go", "Core", "Cloud", "Data", "Global Services"} {
			t.Run(empCo, func(t *testing.T) {
				l := openLedger(t)
				desc := "We build " + strings.ToLower(empCo) + " infrastructure. " + jd
				ndPut(t, l, boardKey(t, "gh", "1"), empCo, "Senior Software Engineer", "Austin, TX", desc, t0, posting.Digested)
				copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Globex Labs", "Senior Software Engineer", "Austin, TX", desc, t1, posting.Digested)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("generic employer %q created false agency fold: %+v", empCo, rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		}
	})

	t.Run("agency containment rejects unnamed locations and opening-only templates", func(t *testing.T) {
		t.Run("unnamed board location rejected for containment", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Remote", words("agencywrap", 80)+jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
				t.Fatalf("unnamed location folded via agency containment: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})

		t.Run("both unnamed locations rejected for containment", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Remote", jd, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Remote", words("agencywrap", 80)+jd, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
				t.Fatalf("both unnamed locations folded via agency containment: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})

		t.Run("opening-only template rejected for agency containment", func(t *testing.T) {
			l := openLedger(t)
			opening := words("templateintro", 150)
			empDesc := opening + words("distinctbody", 200)
			ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", opening, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
				t.Fatalf("opening-only template folded via agency containment: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
		})
	})
}

// Protected, WorkedOn, and undigested-survivor guards hold across all newly
// widened fold paths (exact-role rescue, normalized role, non-opening excerpt,
// and staffing-agency board-text-fit).
func TestNearDupGuardsHoldForAllNewPaths(t *testing.T) {
	jd := words("duty", 120)
	fullEmp := words("intro", 220) + words("rolebody", 140) + words("tail", 540)

	paths := []struct {
		name                             string
		empCo, empTitle, empDesc         string
		boardCo, boardTitle, boardDesc   string
		expectCandidateOnProtectedOrWait bool
	}{
		{"exact-role rescue", "Acme", "Software Engineer (ML Platform)", jd, "Acme", "Software Engineer - ML Platform", jd, true},
		{"normalized role", "Acme", "Senior Software Engineer", jd, "Acme", "URGENT: Sr. Software Engineer", jd, true},
		{"non-opening excerpt", "Acme", "Engineer", fullEmp, "Acme", "Engineer", words("rolebody", 140), true},
		{"staffing agency", "Acme", "Senior Software Engineer", jd, "Apex Staffing Partners", "Senior Software Engineer", jd, false},
	}

	for _, p := range paths {
		t.Run(p.name+"/Protected", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), p.empCo, p.empTitle, "Austin, TX", p.empDesc, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), p.boardCo, p.boardTitle, "Austin, TX", p.boardDesc, t1, posting.Digested)
			opt := NearDupOptions{Protected: func(k posting.Key) bool { return k == copyK }}
			rep := annotate(t, l, t1, opt)
			if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
				t.Fatalf("report %+v", rep)
			}
			r := wantStatus(t, l, copyK, posting.Digested)
			if hasCand := r.Annotations[AnnDupCandidateOf] != ""; hasCand != p.expectCandidateOnProtectedOrWait {
				t.Fatalf("candidate_of=%q, want hasCand=%v", r.Annotations[AnnDupCandidateOf], p.expectCandidateOnProtectedOrWait)
			}
			rerunWritesNothing(t, l, opt)
		})

		t.Run(p.name+"/WorkedOn", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "1"), p.empCo, p.empTitle, "Austin, TX", p.empDesc, t0, posting.Digested)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), p.boardCo, p.boardTitle, "Austin, TX", p.boardDesc, t1, posting.Digested)
			opt := NearDupOptions{WorkedOn: func(c, _ posting.Key) bool { return c == copyK }}
			rep := annotate(t, l, t1, opt)
			if rep.Duplicates != 0 || rep.DigestedBoardKept != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
			rerunWritesNothing(t, l, opt)
		})

		t.Run(p.name+"/undigested survivor waits then folds once digested", func(t *testing.T) {
			l := openLedger(t)
			own := ndPut(t, l, boardKey(t, "gh", "1"), p.empCo, p.empTitle, "Austin, TX", p.empDesc, t0, posting.Live)
			copyK := ndPut(t, l, boardKey(t, "dc", "1"), p.boardCo, p.boardTitle, "Austin, TX", p.boardDesc, t1, posting.Digested)
			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.DigestedBoardWaiting != 1 {
				t.Fatalf("report %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Digested)
			rerunWritesNothing(t, l, NearDupOptions{})

			if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1.Add(time.Minute), Key: own, Status: posting.Digested, Reason: "digested"}); err != nil {
				t.Fatal(err)
			}
			rep2 := annotate(t, l, t1.Add(2*time.Minute), NearDupOptions{})
			if rep2.Duplicates != 1 {
				t.Fatalf("after survivor digested: %+v", rep2)
			}
			wantDuplicate(t, l, copyK, own)
			rerunWritesNothing(t, l, NearDupOptions{})
		})
	}
}

// When a company has more than NearDupMaxCandidates (50) candidates,
// titleMatches prioritizes normRole matches ahead of loose-title decoys and
// prioritizes cross-board place-compatible matches ahead of conflicting-place
// same-role decoys (respecting directional placeFitOf).
func TestNearDupOverCapPrioritizesNormRoleAndCrossBoardPlaceFit(t *testing.T) {
	jd := words("duty", 100)
	const decoys = NearDupMaxCandidates + 15

	t.Run("normRole beats >50 loose-title decoys with exact location", func(t *testing.T) {
		l := openLedger(t)
		for i := range decoys {
			ndPut(t, l, boardKey(t, "gh", fmt.Sprintf("decoy-%d", i)), "BigCorp",
				fmt.Sprintf("URGENT: Software Engineer Platform Team (%d)", i), "Austin, TX",
				words(fmt.Sprintf("decoy%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		// Exact normRole match ("URGENT: Software Engineer Platform Team" ->
		// "software engineer platform team") with lower title Jaccard (4/5=0.80)
		// than the >50 decoys (5/5=1.00) and later rank.
		twin := ndPut(t, l, boardKey(t, "gh", "twin"), "BigCorp",
			"Software Engineer Platform Team", "Austin, TX", jd,
			t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"URGENT: Software Engineer Platform Team", "Austin, TX", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.TitleWidened != 1 || rep.CandidatesCapped < 1 {
			t.Fatalf("report %+v", rep)
		}
		wantWidened(t, l, copyK, twin, "title")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("cross-board place-compatible twin beats >50 conflicting-city same-role decoys", func(t *testing.T) {
		l := openLedger(t)
		for i := range decoys {
			ndPut(t, l, boardKey(t, "hm", fmt.Sprintf("sea-%d", i)), "BigCorp",
				"Senior Software Engineer", "Seattle, WA",
				words(fmt.Sprintf("sea%dw", i), 100), t0.Add(time.Duration(i)*time.Second), posting.Digested)
		}
		// Multi-city survivor on Himalayas; single-city subject on Dice arrives later.
		twin := ndPut(t, l, boardKey(t, "hm", "aus"), "BigCorp",
			"Senior Software Engineer", "Austin, TX; Denver, CO", jd,
			t0.Add(time.Hour), posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "BigCorp",
			"Senior Software Engineer", "Austin, TX", jd,
			t1.Add(time.Hour), posting.Digested)

		rep := annotate(t, l, t1.Add(2*time.Hour), NearDupOptions{})
		if rep.Duplicates != 1 || rep.CandidatesCapped < 1 {
			t.Fatalf("report %+v", rep)
		}
		wantDuplicate(t, l, copyK, twin)
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}
