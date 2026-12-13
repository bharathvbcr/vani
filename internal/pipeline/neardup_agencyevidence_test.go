package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func agencyEvidenceRec(k posting.Key, co, title, desc string) *dupRec {
	return &dupRec{
		rec:     ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
		company: looseCompany(co),
		role:    roleTitle(title),
		tier:    tierOf(k),
	}
}

// A labeled "Requisition ID:" (or "Requisition Number", "Job Requisition
// ID") yields the identifier after the whole label, not the tail of the word
// "requisition".
func TestAgencyRequisitionIDsReadsTheWholeRequisitionLabel(t *testing.T) {
	for _, tc := range []struct{ desc, want string }{
		{"Build services. Requisition ID: 48291.", "48291"},
		{"Build services. Requisition Number: 48291.", "48291"},
		{"Build services. Requisition #48291.", "48291"},
		{"Build services. Job Requisition ID: 48291.", "48291"},
		{"Build services. Job ID: 48291.", "48291"},
		{"Build services. Req ID: 48291.", "48291"},
		{"Build services. Requisition: A48291.", "a48291"},
	} {
		r := agencyEvidenceRec(boardKey(t, "dc", "1"), "Apex", "Software Engineer", tc.desc)
		if got := agencyRequisitionIDs(r); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("agencyRequisitionIDs(%q) = %q, want [%q]", tc.desc, got, tc.want)
		}
	}
}

// Unlabeled tokens count as requisition ids only under a known requisition
// prefix, separator or not; a technical token such as "TCP-8080" is not one.
func TestAgencyRequisitionIDsNeedsAKnownPrefixWhenUnlabeled(t *testing.T) {
	for _, tc := range []struct {
		desc string
		want []string
	}{
		{"Open TCP-8080 and SKU-123456 on the gateway.", nil},
		{"Work with ABC_20431 pipelines.", nil},
		{"Ref JR-12345 when applying.", []string{"jr12345"}},
		{"Ref JR12345 when applying.", []string{"jr12345"}},
		{"Ref R-20431 when applying.", []string{"r20431"}},
		{"Ref REQ_77123 when applying.", []string{"req77123"}},
		{"Job Code: TCP-8080 for this role.", []string{"tcp8080"}},
	} {
		r := agencyEvidenceRec(boardKey(t, "dc", "1"), "Apex", "Software Engineer", tc.desc)
		if got := agencyRequisitionIDs(r); !slices.Equal(got, tc.want) {
			t.Errorf("agencyRequisitionIDs(%q) = %q, want %q", tc.desc, got, tc.want)
		}
	}
}

// Workday boards are tenant/site: a link to one site of a tenant is not
// evidence for a posting on another site of the same tenant, and a URL that
// names no site is no board evidence at all.
func TestAtsBoardWorkdayIncludesTheSite(t *testing.T) {
	ext := atsBoard{ats: posting.Workday, token: "acme/external"}
	for _, tc := range []struct {
		raw  string
		want atsBoard
		ok   bool
	}{
		{"https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://acme.wd5.myworkdayjobs.com/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://wd5.myworkdaysite.com/recruiting/acme/External/job/Austin-TX/Engineer_R123", ext, true},
		{"https://wd5.myworkdaysite.com/en-US/recruiting/acme/External/job/Engineer_R123", ext, true},
		{"https://acme.wd5.myworkdayjobs.com/Students/job/Austin-TX/Engineer_R123", atsBoard{ats: posting.Workday, token: "acme/students"}, true},
		{"https://acme.wd5.myworkdayjobs.com/", atsBoard{}, false},
		{"https://acme.wd5.myworkdayjobs.com/en-US", atsBoard{}, false},
		{"https://wd5.myworkdaysite.com/recruiting/acme", atsBoard{}, false},
	} {
		got, ok := atsBoardFromURL(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("atsBoardFromURL(%q) = %+v, %v; want %+v, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	k, err := posting.WorkdayKey("acme", "External", "R123")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := atsBoardFromKey(k); !ok || got != ext {
		t.Errorf("atsBoardFromKey(%q) = %+v, %v; want %+v, true", k, got, ok, ext)
	}

	board := agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", "Software Engineer", "Build services.")
	board.rec.Posting.ApplyURL = "https://acme.wd5.myworkdayjobs.com/en-US/External/job/Austin-TX/Engineer_R123"
	mkEmp := func(site string) *dupRec {
		k, err := posting.WorkdayKey("acme", site, "R999")
		if err != nil {
			t.Fatal(err)
		}
		e := agencyEvidenceRec(k, "Globex", "Software Engineer", "Build services.")
		e.rec.Posting.URL = "https://acme.wd5.myworkdayjobs.com/" + site + "/job/Austin-TX/Engineer_R999"
		return e
	}
	if !newAgencyEvidenceCheck(board).matches(mkEmp("External")) {
		t.Error("a link to acme/External is not evidence for an acme/External posting")
	}
	if newAgencyEvidenceCheck(board).matches(mkEmp("Students")) {
		t.Error("a link to acme/External counted as evidence for an acme/Students posting")
	}
}

// Candidates with positive repost evidence take the candidate slots before
// ones that only share the board posting's preamble, so a short repost that
// names its employer is not crowded out by earlier same-city decoys.
func TestAgencyMatchesPrefersEvidenceBeforeTheCap(t *testing.T) {
	const title = "Senior Software Engineer"
	var recs []*dupRec
	var board strings.Builder
	const decoys = nearDupAgencyMaxCandidates + 4
	for i := range decoys {
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Decoy%d", i), title, d))
		board.WriteString(d)
	}
	emp := words("employerseg", 380)
	recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", "emp"), "Acme", title, emp))
	empJ := len(recs) - 1
	board.WriteString(emp)
	board.WriteString(" posted for Acme")
	recs = append(recs, agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", title, board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]

	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	ev := newAgencyEvidenceCheck(a)
	got, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, ev.matches, nil)
	if !ok {
		t.Fatal("agencyMatches stopped without a stop func")
	}
	if len(got) == 0 || len(got) > nearDupAgencyMaxCandidates {
		t.Fatalf("returned %d candidates, want 1..%d", len(got), nearDupAgencyMaxCandidates)
	}
	if !slices.ContainsFunc(got, func(m dupMatch) bool { return m.j == empJ }) {
		t.Fatalf("employer %d with repost evidence was cut by the candidate cap", empJ)
	}
	if len(got) != nearDupAgencyMaxCandidates {
		t.Fatalf("returned %d candidates, want the cap %d filled with evidence-less fallbacks", len(got), nearDupAgencyMaxCandidates)
	}
}

// PR #383 review: the evidence pass before the candidate cap runs prefer on
// every admitted candidate, each reading up to NearDupFullTextMaxBytes of its
// text, and did not look at the comparing deadline. It now asks stop before
// each call: once stop says so it ends within one call and reports it.
func TestAgencyMatchesEvidencePassStopsAtTheDeadline(t *testing.T) {
	const title = "Senior Software Engineer"
	var recs []*dupRec
	var board strings.Builder
	const decoys = nearDupAgencyMaxCandidates + 4
	for i := range decoys {
		d := words(fmt.Sprintf("seg%dw", i), 380)
		recs = append(recs, agencyEvidenceRec(boardKey(t, "gh", fmt.Sprint(i)), fmt.Sprintf("Decoy%d", i), title, d))
		board.WriteString(d)
	}
	recs = append(recs, agencyEvidenceRec(boardKey(t, "dc", "1"), "Jobs Hub", title, board.String()))
	bi := len(recs) - 1
	recs[bi].subj = subjDigestedBoard
	a := recs[bi]
	ix := newAgencyIndex(recs)
	if !ix.ensureRole(a.role, recs, nil) {
		t.Fatal("ensureRole stopped without a stop func")
	}
	calls := 0
	prefer := func(*dupRec) bool { calls++; return false }
	const allowed = 3
	asked := 0
	stop := func() bool { asked++; return asked > allowed }
	got, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, stop)
	if ok || got != nil {
		t.Fatalf("agencyMatches past its deadline = %v, ok %v; want nil, false", got, ok)
	}
	if calls != allowed {
		t.Fatalf("prefer ran %d times, want %d: the pass must end at the first stop", calls, allowed)
	}
	// Already past the deadline: no evidence check at all.
	calls = 0
	if _, ok := agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, func() bool { return true }); ok || calls != 0 {
		t.Fatalf("expired before the pass: ok %v, prefer ran %d times; want false, 0", ok, calls)
	}
	// A stop that never fires keeps the full pass and the cap.
	calls = 0
	got, ok = agencyMatches(a, bi, recs, ix, NearDupFullTextMaxBytes, nil, prefer, func() bool { return false })
	if !ok || len(got) != nearDupAgencyMaxCandidates || calls <= nearDupAgencyMaxCandidates {
		t.Fatalf("no deadline: %d candidates, ok %v, prefer %d times; want the cap %d, true, more than the cap", len(got), ok, calls, nearDupAgencyMaxCandidates)
	}
}

// End-to-end AnnotateNearDuplicates fallback tests: when 2 or 20 distinct
// employers share identical opening 4 KiB text in one (role, country)
// partition, single-employer shingles are dropped from agencyPart.buckets, and
// agencyIdentityMatches recovers evidenced reposts via ATS board token,
// employer company mention, or requisition ID while leaving unverified
// staffing-brand-only reposts open.
func TestNearDupAgencyIdentityFallbackEndToEnd(t *testing.T) {
	const title = "Senior Software Engineer"
	sharedOpening := words("sharedtemplate", 420) // > 4 KiB opening boilerplate

	for _, others := range []int{2, 20} {
		t.Run(fmt.Sprintf("others=%d", others), func(t *testing.T) {
			seedShared := func(t *testing.T, l ledger.Ledger, targetKey posting.Key, targetCo, targetDesc string) posting.Key {
				t.Helper()
				for i := range others {
					k, err := posting.GreenhouseKey(fmt.Sprintf("otherco%d", i), "1")
					if err != nil {
						t.Fatal(err)
					}
					ndPut(t, l, k, fmt.Sprintf("OtherCo%d", i), title, "Austin, TX", sharedOpening, t0.Add(time.Duration(i)*time.Second), posting.Digested)
				}
				return ndPut(t, l, targetKey, targetCo, title, "Austin, TX", targetDesc, t0.Add(time.Duration(others+1)*time.Second), posting.Digested)
			}

			t.Run("ATS board fallback folds evidenced repost", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.GreenhouseKey("acmecorp", "77")
				if err != nil {
					t.Fatal(err)
				}
				own := seedShared(t, l, empK, "AcmeCorp", sharedOpening)

				copyK := boardKey(t, "dc", "ats-1")
				p := posting.Posting{
					Key:         copyK,
					ATS:         copyK.ATS(),
					Company:     "Apex Staffing Partners",
					Title:       title,
					Location:    "Austin, TX",
					Description: sharedOpening,
					ApplyURL:    "https://boards.greenhouse.io/acmecorp/jobs/77?utm_source=dice",
				}
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &p}); err != nil {
					t.Fatal(err)
				}
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
					t.Fatal(err)
				}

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

			t.Run("employer mention fallback folds evidenced repost", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.GreenhouseKey("zephyrlabs", "88")
				if err != nil {
					t.Fatal(err)
				}
				own := seedShared(t, l, empK, "Zephyr Labs", sharedOpening)
				copyK := ndPut(t, l, boardKey(t, "dc", "mention-1"), "Apex Staffing Partners", title, "Austin, TX", "Hiring for Zephyr Labs. "+sharedOpening, t1, posting.Digested)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
					t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
				}
				wantDuplicate(t, l, copyK, own)
				rerunWritesNothing(t, l, NearDupOptions{})
			})

			t.Run("requisition ID fallback folds evidenced repost", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.WorkdayKey("nimbusio", "external", "JR-61234")
				if err != nil {
					t.Fatal(err)
				}
				own := seedShared(t, l, empK, "NimbusIO", sharedOpening)
				copyK := ndPut(t, l, boardKey(t, "dc", "req-1"), "Apex Staffing Partners", title, "Austin, TX", "Requisition ID: JR-61234. "+sharedOpening, t1, posting.Digested)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.AgencyFolds != 1 {
					t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1", rep)
				}
				wantDuplicate(t, l, copyK, own)
				rerunWritesNothing(t, l, NearDupOptions{})
			})

			t.Run("wrapped repost beyond 4 KiB folds via fallback and agencyContainment", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.GreenhouseKey("acmecorp", "99")
				if err != nil {
					t.Fatal(err)
				}
				empDesc := words("sharedshort", 120)
				for i := range others {
					k, err := posting.GreenhouseKey(fmt.Sprintf("otherwrap%d", i), "1")
					if err != nil {
						t.Fatal(err)
					}
					ndPut(t, l, k, fmt.Sprintf("OtherWrap%d", i), title, "Austin, TX", empDesc, t0.Add(time.Duration(i)*time.Second), posting.Digested)
				}
				own := ndPut(t, l, empK, "AcmeCorp", title, "Austin, TX", empDesc, t0.Add(time.Duration(others+1)*time.Second), posting.Digested)

				wrapper := words("agencywrapper", 420) // > 4 KiB
				copyK := ndPut(t, l, boardKey(t, "dc", "wrap-1"), "Apex Staffing Partners", title, "Austin, TX", wrapper+"Client AcmeCorp is hiring. "+empDesc, t1, posting.Digested)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TextWidened != 1 {
					t.Fatalf("report %+v, want Duplicates=1 AgencyFolds=1 TextWidened=1", rep)
				}
				wantDuplicate(t, l, copyK, own)
				rerunWritesNothing(t, l, NearDupOptions{})
			})

			t.Run("unverified staffing-only repost stays open", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.GreenhouseKey("acmecorp", "100")
				if err != nil {
					t.Fatal(err)
				}
				seedShared(t, l, empK, "AcmeCorp", sharedOpening)
				copyK := ndPut(t, l, boardKey(t, "dc", "unverified-1"), "Apex Staffing Partners", title, "Austin, TX", sharedOpening, t1, posting.Digested)

				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("unverified staffing repost folded unexpectedly: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
				rerunWritesNothing(t, l, NearDupOptions{})
			})

			t.Run("evidenced fallback still enforces text overlap and place gates", func(t *testing.T) {
				l := openLedger(t)
				empK, err := posting.GreenhouseKey("acmecorp", "101")
				if err != nil {
					t.Fatal(err)
				}
				seedShared(t, l, empK, "AcmeCorp", sharedOpening)
				// Same ATS ApplyURL, but completely different description text.
				copyK := boardKey(t, "dc", "low-overlap")
				p := posting.Posting{
					Key:         copyK,
					ATS:         copyK.ATS(),
					Company:     "Apex Staffing Partners",
					Title:       title,
					Location:    "Austin, TX",
					Description: words("completelydifferent", 120),
					ApplyURL:    "https://boards.greenhouse.io/acmecorp/jobs/101",
				}
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Live, Posting: &p}); err != nil {
					t.Fatal(err)
				}
				if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: t1, Key: copyK, Status: posting.Digested, Reason: "test"}); err != nil {
					t.Fatal(err)
				}
				rep := annotate(t, l, t1, NearDupOptions{})
				if rep.Duplicates != 0 || rep.AgencyFolds != 0 {
					t.Fatalf("low-overlap fallback candidate folded unexpectedly: %+v", rep)
				}
				wantStatus(t, l, copyK, posting.Digested)
			})
		})
	}
}
