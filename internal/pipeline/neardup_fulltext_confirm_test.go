package pipeline

import (
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/textsim"
)

// TestNearDupLongSharedPreambleDistinctBodiesStayOpen is the regression test
// for pairs that share a company preamble longer than textsim.DefaultMaxBytes
// (4,096 bytes) while describing distinct roles past that cap.
func TestNearDupLongSharedPreambleDistinctBodiesStayOpen(t *testing.T) {
	preamble := words("acmepreamble", 410) // ~6,050 bytes > 4,096
	if len(preamble) < 6000 {
		t.Fatalf("preamble length %d, want >= 6000", len(preamble))
	}
	payments := preamble + words("paymentsrole", 250)
	infra := preamble + words("infrastructurerole", 250)

	l := openLedger(t)
	k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", payments, t0)
	k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", infra, t1)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Siblings != 0 || rep.Partial {
		t.Fatalf("distinct roles past 4 KiB preamble folded: %+v", rep)
	}
	wantLive(t, l, k1, k2)
	rerunWritesNothing(t, l, NearDupOptions{})
}

// TestNearDupLongSharedPreambleTrueDuplicateFolds verifies that a true
// duplicate pair sharing a >4 KiB preamble and identical role bodies still
// folds onto the earlier survivor with status=duplicate and dup.method=shingle.
func TestNearDupLongSharedPreambleTrueDuplicateFolds(t *testing.T) {
	preamble := words("acmepreamble", 410) // ~6,050 bytes
	jd := preamble + words("paymentsrole", 250)

	l := openLedger(t)
	k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", jd, t0)
	k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", jd, t1)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.Partial {
		t.Fatalf("true duplicate > 4 KiB report %+v, want Duplicates=1 Partial=false", rep)
	}
	wantDuplicate(t, l, k2, k1)
	if a := rec(t, l, k2).Annotations; a[AnnDupMethod] != DupMethodShingle || a[AnnDupScore] != "1.00" {
		t.Fatalf("annotations %v, want method=%s score=1.00", a, DupMethodShingle)
	}
	wantLive(t, l, k1)
	rerunWritesNothing(t, l, NearDupOptions{})
}

// TestNearDupLongSharedPreambleCandidatePreserved verifies Requirement 6: when
// full-text confirmation rejects a terminal fold on a same-company pair, a
// non-terminal AnnDupCandidateOf annotation is still recorded if the full-text
// Jaccard meets NearDupCandidate (0.60).
func TestNearDupLongSharedPreambleCandidatePreserved(t *testing.T) {
	preamble := words("acmepreamble", 410) // ~6,050 bytes (~406 shingles)
	// Adding ~80 distinct words on each side yields full-text Jaccard
	// ~406 / (406 + 80 + 80) ≈ 0.72: >= NearDupCandidate (0.60) and < NearDupDuplicate (0.90).
	desc1 := preamble + words("alpha", 80)
	desc2 := preamble + words("beta", 80)

	l := openLedger(t)
	k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", desc1, t0)
	k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", desc2, t1)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Candidates != 1 || rep.Siblings != 0 || rep.Partial {
		t.Fatalf("report %+v, want Duplicates=0 Candidates=1 Siblings=0 Partial=false", rep)
	}
	wantLive(t, l, k1, k2)
	a := rec(t, l, k2).Annotations
	if a[AnnDupCandidateOf] != string(k1) {
		t.Fatalf("dup.candidate_of = %q, want %q", a[AnnDupCandidateOf], k1)
	}
	if a[AnnDupScore] == "" || a[AnnDupScore] == "1.00" {
		t.Fatalf("dup.score = %q, want updated full-text score in [0.60, 0.90)", a[AnnDupScore])
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

// TestNearDupLongSharedPreambleBlocksFalseSibling verifies that distinct roles
// in different cities sharing a >4 KiB preamble are not classified as siblings.
func TestNearDupLongSharedPreambleBlocksFalseSibling(t *testing.T) {
	preamble := words("acmepreamble", 410)
	desc1 := preamble + words("paymentsrole", 250)
	desc2 := preamble + words("infrastructurerole", 250)

	l := openLedger(t)
	k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", desc1, t0)
	k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "New York, NY", desc2, t1)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 0 || rep.Siblings != 0 || rep.Partial {
		t.Fatalf("distinct roles across cities marked sibling: %+v", rep)
	}
	wantLive(t, l, k1, k2)
	if a := rec(t, l, k2).Annotations; a[AnnDupSiblingOf] != "" {
		t.Fatalf("unexpected dup.sibling_of=%q", a[AnnDupSiblingOf])
	}
	rerunWritesNothing(t, l, NearDupOptions{})
}

func TestSortedJaccard(t *testing.T) {
	tests := []struct {
		name string
		a, b []uint64
		want float64
	}{
		{"both empty", nil, nil, 0},
		{"left empty", nil, []uint64{1, 2, 3}, 0},
		{"right empty", []uint64{1, 2, 3}, nil, 0},
		{"identical", []uint64{1, 5, 9}, []uint64{1, 5, 9}, 1},
		{"disjoint", []uint64{1, 3, 5}, []uint64{2, 4, 6}, 0},
		{"partial", []uint64{1, 2, 3, 4}, []uint64{3, 4, 5, 6}, 2.0 / 6.0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sortedJaccard(tc.a, tc.b)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("sortedJaccard(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestConfirmFullTextShortDescriptionsSkipFullText verifies that descriptions
// at or below textsim.DefaultMaxBytes never invoke dupRec.fullText (fullDone
// remains false).
func TestConfirmFullTextShortDescriptionsSkipFullText(t *testing.T) {
	short := words("duty", 100)
	if len(short) > textsim.DefaultMaxBytes {
		t.Fatalf("short len %d > DefaultMaxBytes", len(short))
	}
	// Exact boundary: pad to exactly textsim.DefaultMaxBytes bytes.
	exact := short + strings.Repeat(" ", textsim.DefaultMaxBytes-len(short))
	if len(exact) != textsim.DefaultMaxBytes {
		t.Fatalf("exact len %d, want %d", len(exact), textsim.DefaultMaxBytes)
	}

	a := &dupRec{desc: exact}
	b := &dupRec{desc: exact}
	score, ok := confirmFullText(a, b, 1.0, NearDupDuplicate, nil)
	if !ok || score != 1.0 {
		t.Fatalf("confirmFullText short = (%v, %v), want (1.0, true)", score, ok)
	}
	if a.fullDone || b.fullDone {
		t.Fatalf("confirmFullText invoked fullText on <=4 KiB pair (a.fullDone=%v b.fullDone=%v)", a.fullDone, b.fullDone)
	}
}

// TestConfirmFullTextEmptyAndStopFailClosed verifies Requirement 7: empty
// full-text shingle sets and expired stop() callbacks fail closed.
func TestConfirmFullTextEmptyAndStopFailClosed(t *testing.T) {
	longValid := words("acmepreamble", 410) + words("paymentsrole", 100)
	// Repeated single word past 4 KiB produces fewer distinct shingles than
	// NearDupMinWords-NearDupShingleWords+1, so fullText() returns nil.
	longLowEntropy := strings.Repeat("word ", 1000)

	t.Run("empty full-text shingle set fails closed", func(t *testing.T) {
		a := &dupRec{desc: longValid}
		b := &dupRec{desc: longLowEntropy}
		score, ok := confirmFullText(a, b, 1.0, NearDupDuplicate, nil)
		if !ok || score != 0 {
			t.Fatalf("confirmFullText with empty fullText = (%v, %v), want (0, true)", score, ok)
		}
		if len(b.full) != 0 {
			t.Fatalf("expected empty full-text shingles for low-entropy desc, got %d", len(b.full))
		}
	})

	t.Run("stop before a.fullText fails closed without shingling", func(t *testing.T) {
		a := &dupRec{desc: longValid}
		b := &dupRec{desc: longValid}
		score, ok := confirmFullText(a, b, 1.0, NearDupDuplicate, func() bool { return true })
		if ok || score != 0 {
			t.Fatalf("confirmFullText with expired stop = (%v, %v), want (0, false)", score, ok)
		}
		if a.fullDone || b.fullDone {
			t.Fatalf("stop before fullText still called fullText (a=%v b=%v)", a.fullDone, b.fullDone)
		}
	})

	t.Run("stop between a.fullText and b.fullText fails closed", func(t *testing.T) {
		a := &dupRec{desc: longValid}
		b := &dupRec{desc: longValid}
		calls := 0
		stop := func() bool {
			calls++
			return calls >= 2
		}
		score, ok := confirmFullText(a, b, 1.0, NearDupDuplicate, stop)
		if ok || score != 0 {
			t.Fatalf("confirmFullText with mid-flight stop = (%v, %v), want (0, false)", score, ok)
		}
		if !a.fullDone || b.fullDone {
			t.Fatalf("expected a.fullDone=true b.fullDone=false, got a=%v b=%v", a.fullDone, b.fullDone)
		}
	})
}

// TestNearDupFullTextAdversarialCases covers asymmetric lengths (one short,
// one long), malformed UTF-8 past 4 KiB, oversized descriptions (>256 KiB),
// and an expired deadline during confirmation.
func TestNearDupFullTextAdversarialCases(t *testing.T) {
	t.Run("one short and one long posting do not fold", func(t *testing.T) {
		opening := words("sharedopen", 240) // ~3,300 bytes <= 4,096
		if len(opening) > textsim.DefaultMaxBytes {
			t.Fatalf("opening len %d > DefaultMaxBytes", len(opening))
		}
		longDesc := opening + words("extrabody", 250) // > 4,096 bytes
		if len(longDesc) <= textsim.DefaultMaxBytes {
			t.Fatalf("longDesc len %d <= DefaultMaxBytes", len(longDesc))
		}

		l := openLedger(t)
		k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", opening, t0)
		k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", longDesc, t1)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Partial {
			t.Fatalf("short+long pair folded: %+v", rep)
		}
		wantLive(t, l, k1, k2)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("malformed UTF-8 past 4 KiB stays safe and does not fold distinct bodies", func(t *testing.T) {
		preamble := words("acmepreamble", 410)
		badUTF8 := "\xff\xfe\x80\x81\xc0\xaf"
		desc1 := preamble + badUTF8 + words("paymentsrole", 250)
		desc2 := preamble + badUTF8 + words("infrastructurerole", 250)

		l := openLedger(t)
		k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", desc1, t0)
		k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", desc2, t1)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Partial {
			t.Fatalf("malformed UTF-8 distinct bodies folded: %+v", rep)
		}
		wantLive(t, l, k1, k2)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("descriptions exceeding NearDupFullTextMaxBytes are bounded and handled safely", func(t *testing.T) {
		preamble := words("acmepreamble", 410)
		pad := strings.Repeat(" paddingtoken ", (NearDupFullTextMaxBytes/14)+500)
		desc1 := preamble + words("paymentsrole", 250) + pad
		desc2 := preamble + words("infrastructurerole", 250) + pad
		if len(desc1) <= NearDupFullTextMaxBytes || len(desc2) <= NearDupFullTextMaxBytes {
			t.Fatalf("oversized test descriptions must exceed NearDupFullTextMaxBytes (%d)", NearDupFullTextMaxBytes)
		}

		l := openLedger(t)
		k1 := ndAdd(t, l, "1", "Acme", "Senior Software Engineer", "San Francisco, CA", desc1, t0)
		k2 := ndAdd(t, l, "2", "Acme", "Senior Software Engineer", "San Francisco, CA", desc2, t1)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Partial {
			t.Fatalf("oversized distinct bodies folded or timed out: %+v", rep)
		}
		wantLive(t, l, k1, k2)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("expired deadline during confirmation returns Partial=true and demotes nothing", func(t *testing.T) {
		preamble := words("acmepreamble", 410)
		jd := preamble + words("paymentsrole", 250)

		// Sweep the fake clock's expiration tick until k1 finishes (Examined=1)
		// and both descriptions are shingled (Shingled=2), so expiration lands
		// inside k2's confirmFullText stop() check. Use time.Now() as the base
		// so context.WithDeadline does not expire immediately on wall time.
		base := time.Now()
		hitConfirmation := false
		for expireAt := int64(2); expireAt <= 64; expireAt++ {
			l := openLedger(t)
			k1 := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
			k2 := ndPut(t, l, boardKey(t, "gh", "2"), "Acme", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

			var calls atomic.Int64
			clk := func() time.Time {
				if calls.Add(1) >= expireAt {
					return base.Add(time.Minute)
				}
				return base
			}
			rep := annotate(t, l, t1, NearDupOptions{Deadline: time.Second, clock: clk})
			if rep.Partial {
				if rep.Duplicates != 0 || rep.Written != 0 {
					t.Fatalf("expireAt=%d demoted on Partial run: %+v", expireAt, rep)
				}
				wantStatus(t, l, k1, posting.Digested)
				wantStatus(t, l, k2, posting.Digested)
				if rep.Examined == 1 && rep.Shingled == 2 {
					hitConfirmation = true
					// A subsequent run with a normal deadline completes cleanly.
					full := annotate(t, l, t1, NearDupOptions{})
					if full.Partial || full.Duplicates != 1 {
						t.Fatalf("follow-up run report %+v, want Partial=false Duplicates=1", full)
					}
					wantDuplicate(t, l, k2, k1)
					rerunWritesNothing(t, l, NearDupOptions{})
					break
				}
			}
		}
		if !hitConfirmation {
			t.Fatal("failed to trigger Partial=true during confirmFullText (Examined=1 Shingled=2)")
		}
	})

	t.Run("related-company pair > 4 KiB confirms full text", func(t *testing.T) {
		preamble := words("acmepreamble", 410)
		jd := preamble + words("paymentsrole", 250)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1"), "Acme Technologies", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Partial || rep.Duplicates != 1 || rep.CompanyWidened != 1 {
			t.Fatalf("related-company true duplicate > 4 KiB report %+v, want Duplicates=1 CompanyWidened=1", rep)
		}
		wantDuplicate(t, l, board, emp)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related-requisition pair > 4 KiB confirms full text", func(t *testing.T) {
		preamble := words("acmepreamble", 410)
		jd := preamble + words("paymentsrole", 250)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1"), "Acme Technologies", "Senior Software Engineer R-98765", "San Francisco, CA", jd, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "1"), "Acme", "Senior Software Engineer R-98765", "San Francisco, CA", jd, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Partial || rep.Duplicates != 1 {
			t.Fatalf("related-requisition true duplicate > 4 KiB report %+v, want Duplicates=1", rep)
		}
		wantDuplicate(t, l, board, emp)
		rerunWritesNothing(t, l, NearDupOptions{})
	})
}

// TestNearDupContainmentFullTextShingles verifies that all confirmFullText
// fallback paths (onto, crossBoard, related, scoreRelatedRecovery, scoreAgency,
// exactIdentityCandidates) and excerptContainment score full-text shingles
// rather than 4 KiB window shingles when descriptions exceed DefaultMaxBytes.
func TestNearDupContainmentFullTextShingles(t *testing.T) {
	preamble := words("acmepreamble", 410) // ~6,050 bytes > 4,096
	if len(preamble) <= textsim.DefaultMaxBytes {
		t.Fatalf("preamble len %d <= DefaultMaxBytes", len(preamble))
	}
	payments := preamble + words("paymentsrole", 250)
	infra := preamble + words("infrastructurerole", 250)

	t.Run("onto distinct bodies past 4 KiB preamble stay open", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1001"), "Acme", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "9001"), "Acme", "Senior Software Engineer", "San Francisco, CA", infra, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TextWidened != 0 || rep.Partial {
			t.Fatalf("onto distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("onto true wrapped duplicate past 4 KiB folds", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "1002"), "Acme", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "9002"), "Acme", "Senior Software Engineer", "San Francisco, CA", words("boardheader", 120)+payments+words("boardfooter", 80), t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.Partial {
			t.Fatalf("onto wrapped duplicate > 4 KiB report %+v, want Duplicates=1 TextWidened=1", rep)
		}
		wantWidened(t, l, board, emp, "text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("crossBoard distinct bodies past 4 KiB preamble stay open", func(t *testing.T) {
		l := openLedger(t)
		b1 := ndPut(t, l, boardKey(t, "dc", "2001"), "Acme", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		b2 := ndPut(t, l, boardKey(t, "ro", "2002"), "Acme", "Senior Software Engineer", "San Francisco, CA", infra, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TextWidened != 0 || rep.Partial {
			t.Fatalf("crossBoard distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, b1, posting.Digested)
		wantStatus(t, l, b2, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("crossBoard true wrapped duplicate past 4 KiB folds", func(t *testing.T) {
		l := openLedger(t)
		b1 := ndPut(t, l, boardKey(t, "dc", "2003"), "Acme", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		b2 := ndPut(t, l, boardKey(t, "ro", "2004"), "Acme", "Senior Software Engineer", "San Francisco, CA", words("boardheader", 120)+payments, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.TextWidened != 1 || rep.Partial {
			t.Fatalf("crossBoard wrapped duplicate > 4 KiB report %+v, want Duplicates=1 TextWidened=1", rep)
		}
		wantWidened(t, l, b2, b1, "text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related company distinct bodies past 4 KiB preamble stay open", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "3001"), "Acme Technologies", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "3002"), "Acme", "Senior Software Engineer", "San Francisco, CA", infra, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.CompanyWidened != 0 || rep.TextWidened != 0 || rep.Partial {
			t.Fatalf("related company distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("related company true wrapped duplicate past 4 KiB folds", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "3003"), "Acme Technologies", "Senior Software Engineer", "San Francisco, CA", payments, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "3004"), "Acme", "Senior Software Engineer", "San Francisco, CA", words("boardheader", 120)+payments, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TextWidened != 1 || rep.Partial {
			t.Fatalf("related company wrapped duplicate > 4 KiB report %+v, want Duplicates=1 CompanyWidened=1 TextWidened=1", rep)
		}
		wantWidened(t, l, board, emp, "company,text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("scoreRelatedRecovery distinct bodies past 4 KiB preamble stay open", func(t *testing.T) {
		l := openLedger(t)
		// Three distinct employer names sharing "amazon" overflow
		// NearDupRelatedMaxNames (2), setting relSkipped=true so the board
		// posting enters scoreRelatedRecovery.
		emp := ndPut(t, l, boardKey(t, "gh", "4001"), "Amazon", "Senior Software Engineer", "Seattle, WA", payments, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "4002"), "Amazon Robotics", "Senior Software Engineer", "Seattle, WA", words("roboticsbody", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "4003"), "Amazon Kuiper", "Senior Software Engineer", "Seattle, WA", words("kuiperbody", 150), t0.Add(2*time.Minute), posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "4004"), "Amazon Web Services", "Senior Software Engineer", "Seattle, WA", infra, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.RelatedSkipped != 1 || rep.Partial {
			t.Fatalf("scoreRelatedRecovery distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("scoreRelatedRecovery true wrapped duplicate past 4 KiB folds", func(t *testing.T) {
		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "4005"), "Amazon", "Senior Software Engineer", "Seattle, WA", payments, t0, posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "4006"), "Amazon Robotics", "Senior Software Engineer", "Seattle, WA", words("roboticsbody", 150), t0.Add(time.Minute), posting.Digested)
		ndPut(t, l, boardKey(t, "gh", "4007"), "Amazon Kuiper", "Senior Software Engineer", "Seattle, WA", words("kuiperbody", 150), t0.Add(2*time.Minute), posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "4008"), "Amazon Web Services", "Senior Software Engineer", "Seattle, WA", words("boardheader", 120)+payments, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TextWidened != 1 || rep.RelatedSkipped != 1 || rep.Partial {
			t.Fatalf("scoreRelatedRecovery wrapped duplicate > 4 KiB report %+v, want Duplicates=1 CompanyWidened=1 TextWidened=1 RelatedSkipped=1", rep)
		}
		wantWidened(t, l, board, emp, "company,text")
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("exactIdentityCandidates related req distinct bodies past 4 KiB stay open", func(t *testing.T) {
		// NearDupRelatedReqMinOverlap is 0.60, so make each disjoint body large
		// enough (350 words vs 410-word preamble) that full-text containment is
		// ~406/756 ≈ 0.54 < 0.60, whereas 4 KiB window containment was 1.00.
		reqPayments := preamble + words("paymentsreqbody", 350)
		reqInfra := preamble + words("infrareqbody", 350)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "5001"), "Acme Technologies", "Senior Software Engineer R-98765", "San Francisco, CA", reqPayments, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "5002"), "Acme", "Senior Software Engineer R-98765", "San Francisco, CA", reqInfra, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.Partial {
			t.Fatalf("exactIdentityCandidates distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("excerptContainment rejects long board posting with shared preamble and disjoint body", func(t *testing.T) {
		// Employer is > 2.5x longer than board so board/emp word ratio < 0.40,
		// skipping containment's board-in-emp direction and reaching excerptContainment.
		// Board shares a >4 KiB preamble (past openingCutoffWords=200) followed by a
		// disjoint role body.
		longPreamble := words("sharedpre", 500) // ~6,300 bytes; 300 words past 200-word opening cutoff
		empLong := longPreamble + words("empprimarybody", 1400)
		boardDisjoint := longPreamble + words("boardotherrole", 250)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "6001"), "Acme", "Senior Software Engineer", "San Francisco, CA", empLong, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "6002"), "Acme", "Senior Software Engineer", "San Francisco, CA", boardDisjoint, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.ExcerptFolds != 0 || rep.Partial {
			t.Fatalf("long board with shared preamble and disjoint body folded as excerpt: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("scoreAgency distinct bodies past 4.5 KiB preamble stay open", func(t *testing.T) {
		// ~4.5 KiB (~670-word) shared preamble mentioning Acme plus disjoint
		// 160-word employer and 400-word agency role tails: window Jaccard is
		// 1.00 and agencyBodyShareOK passes (~0.74 >= 0.70), while full-text
		// Jaccard (~0.54) and full-text containment (~0.80) stay below 0.90.
		agencyPreamble := "About Acme: " + words("pre", 670)
		if len(agencyPreamble) <= textsim.DefaultMaxBytes {
			t.Fatalf("agencyPreamble len %d <= DefaultMaxBytes", len(agencyPreamble))
		}
		empDesc := agencyPreamble + words("pay", 160)
		agencyDesc := agencyPreamble + words("srch", 400)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "7001"), "Acme", "Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "7002"), "Insight Global", "Software Engineer", "Austin, TX", agencyDesc, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Partial {
			t.Fatalf("scoreAgency distinct roles folded: %+v", rep)
		}
		wantStatus(t, l, emp, posting.Digested)
		wantStatus(t, l, board, posting.Digested)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("scoreAgency true wrapped duplicate past 4 KiB folds", func(t *testing.T) {
		// Short agency header keeps 4 KiB window Jaccard >= 0.90 so
		// confirmFullText runs; longer agency footer drops full-text Jaccard
		// below 0.90 so scoreAgency falls through to containment(a, b) and
		// folds with widenAgency and widenText.
		agencyPreamble := "About Acme: " + words("pre", 670)
		empDesc := agencyPreamble + words("pay", 160)
		wrappedDesc := words("hdr", 10) + empDesc + words("ftr", 150)

		l := openLedger(t)
		emp := ndPut(t, l, boardKey(t, "gh", "7003"), "Acme", "Software Engineer", "Austin, TX", empDesc, t0, posting.Digested)
		board := ndPut(t, l, boardKey(t, "dc", "7004"), "Insight Global", "Software Engineer", "Austin, TX", wrappedDesc, t1, posting.Digested)

		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TextWidened != 1 || rep.Partial {
			t.Fatalf("scoreAgency wrapped duplicate > 4 KiB report %+v, want Duplicates=1 AgencyFolds=1 TextWidened=1 Partial=false", rep)
		}
		wantDuplicate(t, l, board, emp)
		r := rec(t, l, board)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || r.Annotations[AnnDupWidened] != "text,agency" {
			t.Fatalf("annotations %v, want method=%q widened=%q", r.Annotations, DupMethodBoardTextFit, "text,agency")
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("scoreAgency expired deadline during confirmation returns Partial=true and demotes nothing", func(t *testing.T) {
		agencyPreamble := "About Acme: " + words("pre", 670)
		jd := agencyPreamble + words("pay", 160)

		base := time.Now()
		hitConfirmation := false
		for expireAt := int64(2); expireAt <= 128; expireAt++ {
			l := openLedger(t)
			emp := ndPut(t, l, boardKey(t, "gh", "7005"), "Acme", "Software Engineer", "Austin, TX", jd, t0, posting.Digested)
			board := ndPut(t, l, boardKey(t, "dc", "7006"), "Insight Global", "Software Engineer", "Austin, TX", jd, t1, posting.Digested)

			var calls atomic.Int64
			clk := func() time.Time {
				if calls.Add(1) >= expireAt {
					return base.Add(time.Minute)
				}
				return base
			}
			rep := annotate(t, l, t1, NearDupOptions{Deadline: time.Second, clock: clk})
			if rep.Partial {
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Written != 0 {
					t.Fatalf("expireAt=%d demoted on Partial run: %+v", expireAt, rep)
				}
				wantStatus(t, l, emp, posting.Digested)
				wantStatus(t, l, board, posting.Digested)
				if rep.Examined == 1 && rep.Shingled == 2 {
					hitConfirmation = true
					full := annotate(t, l, t1, NearDupOptions{})
					if full.Partial || full.Duplicates != 1 || full.AgencyFolds != 1 {
						t.Fatalf("follow-up run report %+v, want Partial=false Duplicates=1 AgencyFolds=1", full)
					}
					wantDuplicate(t, l, board, emp)
					rerunWritesNothing(t, l, NearDupOptions{})
					break
				}
			}
		}
		if !hitConfirmation {
			t.Fatal("failed to trigger Partial=true during scoreAgency confirmFullText (Examined=1 Shingled=2)")
		}
	})
}
