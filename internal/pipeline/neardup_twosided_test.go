package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// LEAD5 regression: an employer posting with a company intro and a Dice copy
// with an adapter-appended single-line Skills footer must fold via standard
// one-sided containment once SourceTextFor strips Dice's Skills footer, while
// keeping Skills intact in stored Posting.Description.
func TestNearDupDiceSkillsStripLEAD5(t *testing.T) {
	intro := words("acmeintro", 65)
	body := words("rolebody", 210)
	skillsLine := "Go, Kubernetes, Distributed Systems, PostgreSQL, AWS, Terraform, Docker, gRPC, Linux, Python, Redis, Kafka, Prometheus, Grafana, Microservices, Observability, Networking, Security, SQL, CI, CD, Monitoring, Testing, Architecture, Scalability, Reliability, Automation, Cloud, Containers, Tracing"
	empDesc := intro + body
	diceDesc := body + "\n\nSkills\n" + skillsLine

	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "emp1"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Live)
	copyK := ndPut(t, l, boardKey(t, "dc", "dice1"), "Acme", "Senior Software Engineer", "Austin, TX", diceDesc, t1, posting.Live)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.ExcerptFolds != 0 || rep.TwoSidedBodyFolds != 0 {
		t.Fatalf("LEAD5 report = %+v, want Duplicates=1 TextWidened=1 ExcerptFolds=0 TwoSidedBodyFolds=0", rep)
	}
	wantWidened(t, l, copyK, own, "text")
	r := rec(t, l, copyK)
	if r.Annotations[AnnDupContainment] != "1.00" {
		t.Fatalf("LEAD5 containment = %q, want 1.00", r.Annotations[AnnDupContainment])
	}
	if !strings.Contains(r.Posting.Description, "\n\nSkills\n"+skillsLine) {
		t.Fatalf("stored Dice description lost Skills section: %q", r.Posting.Description)
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

// Upstream two-sided wrapped copies (employer intro + board HTML boilerplate
// footer) at exact company, role, and place fold via twoSidedExactBodyContainment,
// while distinct roles, short/repetitive bodies, low full-text overlap, and
// widened company/role/place/cross-board/agency paths fail closed.
func TestNearDupTwoSidedExactBodyContainment(t *testing.T) {
	intro := words("companyintro", 60)
	body := words("corebody", 260)
	footer := words("boardfooter", 45)
	empDesc := intro + body
	boardDesc := body + footer

	t.Run("upstream two-sided wrapper at exact company role place folds", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "emp2"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "hm", "board2"), "Acme", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.ExcerptFolds != 0 || rep.TwoSidedBodyFolds != 1 {
			t.Fatalf("report = %+v, want Duplicates=1 TextWidened=1 ExcerptFolds=0 TwoSidedBodyFolds=1", rep)
		}
		wantWidened(t, l, copyK, own, "text")
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupContainment] != "1.00" {
			t.Fatalf("containment = %q, want 1.00", r.Annotations[AnnDupContainment])
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("distinct roles sharing only a company intro stay live", func(t *testing.T) {
		sharedIntro := words("sharedcompanyintro", 140)
		roleA := sharedIntro + words("backendrole", 180)
		roleB := sharedIntro + words("frontendrole", 180)

		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "emp-intro"), "Acme", "Software Engineer", "Austin, TX", roleA, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "hm", "board-intro"), "Acme", "Software Engineer", "Austin, TX", roleB, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
			t.Fatalf("distinct roles sharing only intro folded: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("short or repetitive non-opening body fails closed", func(t *testing.T) {
		// 140 total words -> openingCutoffWords(140)=100 -> 40 body words (< 50 distinct shingles).
		shortEmp := words("shortintro", 50) + words("shortbody", 90)
		shortBoard := words("shortbody", 90) + words("shortfooter", 30)

		// Repetitive non-opening body has far fewer than 50 distinct 5-word shingles.
		repBody := strings.Repeat("build reliable systems daily ", 60)
		repEmp := words("repintro", 60) + repBody
		repBoard := repBody + words("repfooter", 30)

		for _, tc := range []struct {
			name      string
			emp, copy string
		}{
			{"short non-opening body", shortEmp, shortBoard},
			{"repetitive non-opening body", repEmp, repBoard},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "emp-short"), "Acme", "Engineer", "Austin, TX", tc.emp, t0, posting.Live)
				copyK := ndPut(t, l, boardKey(t, "hm", "board-short"), "Acme", "Engineer", "Austin, TX", tc.copy, t1, posting.Live)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
					t.Fatalf("%s folded unexpectedly: %+v", tc.name, rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("full-text share below 0.75 floor fails closed", func(t *testing.T) {
		// Employer has 120-word intro + 200-word body (320 words); board has
		// 200-word body + 120-word footer (320 words). Body share is 1.00,
		// word ratio is 1.00, but each side's full-text share is ~0.62 < 0.75.
		bigIntro := words("bigintro", 120)
		sharedBody := words("sharedbody", 200)
		bigFooter := words("bigfooter", 120)

		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "emp-floor"), "Acme", "Engineer", "Austin, TX", bigIntro+sharedBody, t0, posting.Live)
		copyK := ndPut(t, l, boardKey(t, "hm", "board-floor"), "Acme", "Engineer", "Austin, TX", sharedBody+bigFooter, t1, posting.Live)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
			t.Fatalf("below-0.75 full-text share folded unexpectedly: %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("never fires when company role or place differs", func(t *testing.T) {
		for _, tc := range []struct {
			name, empTitle, co, title, loc string
		}{
			{"related company", "Senior Software Engineer", "Acme Systems", "Senior Software Engineer", "Austin, TX"},
			{"widened place", "Senior Software Engineer", "Acme", "Senior Software Engineer", "United States"},
			{"different place", "Senior Software Engineer", "Acme", "Senior Software Engineer", "Seattle, WA"},
			{"normalized role", "Senior Software Engineer", "Acme", "URGENT: Senior Software Engineer", "Austin, TX"},
			{"different role", "Senior Software Engineer", "Acme", "Staff Software Engineer", "Austin, TX"},
			{"cut title", "Senior Software Engineer Platform Infrastructure Reliability Systems", "Acme", "Senior Software Engineer Platform Infrastructure", "Austin, TX"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				l := openLedger(t)
				ndPut(t, l, boardKey(t, "gh", "emp-gate"), "Acme", tc.empTitle, "Austin, TX", empDesc, t0, posting.Live)
				copyK := ndPut(t, l, boardKey(t, "hm", "board-gate"), tc.co, tc.title, tc.loc, boardDesc, t1, posting.Live)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
					t.Fatalf("%s folded unexpectedly: %+v", tc.name, rep)
				}
				wantStatus(t, l, copyK, posting.Live)
			})
		}
	})

	t.Run("never fires on cross-board or agency paths", func(t *testing.T) {
		t.Run("cross-board", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "hm", "cb1"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Live)
			copyK := ndPut(t, l, boardKey(t, "ro", "cb2"), "Acme", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Live)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
				t.Fatalf("cross-board folded unexpectedly: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Live)
		})

		t.Run("agency", func(t *testing.T) {
			l := openLedger(t)
			ndPut(t, l, boardKey(t, "gh", "ag-emp"), "Acme", "Senior Software Engineer", "Austin, TX", empDesc, t0, posting.Live)
			copyK := ndPut(t, l, boardKey(t, "hm", "ag-board"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", boardDesc, t1, posting.Live)

			rep := annotate(t, l, t1, NearDupOptions{})
			if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
				t.Fatalf("agency path folded unexpectedly: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Live)
		})
	})
}

// A two-sided wrapped copy whose requisition ids are disjoint from the
// employer posting's is a different requisition (conflictingRequisitions):
// the body-based fallback must not fold it. Agreeing or absent ids still fold.
func TestNearDupTwoSidedRespectsConflictingRequisitions(t *testing.T) {
	intro := words("companyintro", 60)
	body := words("corebody", 260)
	footer := words("boardfooter", 45)
	put := func(t *testing.T, l ledger.Ledger, k posting.Key, desc, url string, at time.Time) posting.Key {
		t.Helper()
		p := posting.Posting{Key: k, ATS: k.ATS(), Company: "Acme", Title: "Senior Software Engineer", Location: "Austin, TX", Description: desc, URL: url}
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		return k
	}
	for _, tc := range []struct {
		name             string
		empURL, boardURL string
		wantFold         bool
	}{
		{"disjoint ids stay apart", "https://example.invalid/emp?req_id=R-20431", "https://example.invalid/board?req_id=R-20432", false},
		{"shared id folds", "https://example.invalid/emp?req_id=R-20431", "https://example.invalid/board?req_id=R-20431", true},
		{"one side without id folds", "https://example.invalid/emp?req_id=R-20431", "https://example.invalid/board", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := openLedger(t)
			put(t, l, boardKey(t, "gh", "emp-req"), intro+body, tc.empURL, t0)
			copyK := put(t, l, boardKey(t, "hm", "board-req"), body+footer, tc.boardURL, t1)
			rep := annotate(t, l, t1, NearDupOptions{})
			if tc.wantFold {
				if rep.Duplicates != 1 {
					t.Fatalf("report = %+v, want the copy folded", rep)
				}
				return
			}
			if rep.Duplicates != 0 || rep.TwoSidedBodyFolds != 0 {
				t.Fatalf("disjoint requisitions folded: %+v", rep)
			}
			wantStatus(t, l, copyK, posting.Live)
		})
	}
}
