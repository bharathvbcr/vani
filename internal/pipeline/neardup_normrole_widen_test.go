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

func ndPutWithApplyURL(t *testing.T, l ledger.Ledger, k posting.Key, company, title, loc, desc, applyURL string, at time.Time, st posting.Status) posting.Key {
	t.Helper()
	p := posting.Posting{
		Key:         k,
		ATS:         k.ATS(),
		Company:     company,
		Title:       title,
		Location:    loc,
		Description: desc,
		ApplyURL:    applyURL,
	}
	if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: posting.Live, Posting: &p}); err != nil {
		t.Fatal(err)
	}
	if st != posting.Live {
		if err := l.Append(ctx, ledger.Event{V: ledger.SchemaVersion, At: at, Key: k, Status: st, Reason: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

// Related-company reposts with benign title tags or abbreviations fold in one
// pass as DupMethodBoardFit with AnnDupWidened="company,title", while exact
// titles still fold without widenTitle.
func TestNearDupNormRoleRelatedCompany(t *testing.T) {
	jd := words("cerebrasduty", 100)

	t.Run("normalized title folds with company,title", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Cerebras", "Senior Full Stack Software Engineer", "Sunnyvale, CA", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Cerebras Systems", "[URGENT] Sr. Full-Stack SWE", "Sunnyvale, CA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		r := wantWidened(t, l, copyK, own, "company,title")
		if r.Annotations[AnnDupMethod] != DupMethodBoardFit {
			t.Fatalf("method = %q, want %q", r.Annotations[AnnDupMethod], DupMethodBoardFit)
		}
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TitleWidened != 1 || rep.AgencyFolds != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantNoDupAnnotations(t, l, own)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("exact title related company does not set widenTitle", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, boardKey(t, "gh", "1"), "Cerebras", "Senior Full Stack Software Engineer", "Sunnyvale, CA", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Cerebras Systems", "Senior Full Stack Software Engineer", "Sunnyvale, CA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantWidened(t, l, copyK, own, "company")
		if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("conflicting work modes remain live", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Cerebras", "Senior Full Stack Software Engineer (Onsite)", "Sunnyvale, CA", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Cerebras Systems", "[URGENT] Sr. Full-Stack SWE (Remote)", "Sunnyvale, CA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TitleWidened != 0 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("differing seniority levels remain live", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Cerebras", "Staff Full Stack Software Engineer", "Sunnyvale, CA", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Cerebras Systems", "[URGENT] Sr. Full-Stack SWE", "Sunnyvale, CA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.TitleWidened != 0 || rep.CompanyWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})
}

// Staffing-agency reposts with benign title tags or abbreviations fold in one
// query pass as DupMethodBoardTextFit with AnnDupWidened containing
// "title,agency", while exact titles omit widenTitle and strict mode, seniority,
// and evidence gates remain enforced.
func TestNearDupNormRoleStaffingAgency(t *testing.T) {
	jd := words("stripeduty", 120)
	stripeKey, err := posting.GreenhouseKey("stripe", "1001")
	if err != nil {
		t.Fatal(err)
	}
	stripeApply := "https://boards.greenhouse.io/stripe/jobs/1001"

	t.Run("normalized title folds with title,agency", func(t *testing.T) {
		l := openLedger(t)
		own := ndPutWithApplyURL(t, l, stripeKey, "Stripe", "Senior Software Engineer", "San Francisco, CA", jd, stripeApply, t0, posting.Digested)
		copyK := ndPutWithApplyURL(t, l, boardKey(t, "dc", "1"), "Robert Half", "[URGENT] Sr. Software Engineer", "San Francisco, CA", jd, stripeApply, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || r.Annotations[AnnDupWidened] != "title,agency" {
			t.Fatalf("method=%q widened=%q, want %q %q", r.Annotations[AnnDupMethod], r.Annotations[AnnDupWidened], DupMethodBoardTextFit, "title,agency")
		}
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TitleWidened != 1 {
			t.Fatalf("report %+v", rep)
		}
		wantNoDupAnnotations(t, l, own)
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("exact title staffing agency does not set widenTitle", func(t *testing.T) {
		l := openLedger(t)
		own := ndPutWithApplyURL(t, l, stripeKey, "Stripe", "Senior Software Engineer", "San Francisco, CA", jd, stripeApply, t0, posting.Digested)
		copyK := ndPutWithApplyURL(t, l, boardKey(t, "dc", "1"), "Robert Half", "Senior Software Engineer", "San Francisco, CA", jd, stripeApply, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		wantDuplicate(t, l, copyK, own)
		r := rec(t, l, copyK)
		if r.Annotations[AnnDupMethod] != DupMethodBoardTextFit || r.Annotations[AnnDupWidened] != "agency" {
			t.Fatalf("method=%q widened=%q, want %q %q", r.Annotations[AnnDupMethod], r.Annotations[AnnDupWidened], DupMethodBoardTextFit, "agency")
		}
		if rep.Duplicates != 1 || rep.AgencyFolds != 1 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		rerunWritesNothing(t, l, NearDupOptions{})
	})

	t.Run("conflicting work modes remain live", func(t *testing.T) {
		l := openLedger(t)
		ndPutWithApplyURL(t, l, stripeKey, "Stripe", "Senior Software Engineer (Onsite)", "San Francisco, CA", jd, stripeApply, t0, posting.Digested)
		copyK := ndPutWithApplyURL(t, l, boardKey(t, "dc", "1"), "Robert Half", "[URGENT] Sr. Software Engineer (Remote)", "San Francisco, CA", jd, stripeApply, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("differing seniority levels remain live", func(t *testing.T) {
		l := openLedger(t)
		ndPutWithApplyURL(t, l, stripeKey, "Stripe", "Staff Software Engineer", "San Francisco, CA", jd, stripeApply, t0, posting.Digested)
		copyK := ndPutWithApplyURL(t, l, boardKey(t, "dc", "1"), "Robert Half", "[URGENT] Sr. Software Engineer", "San Francisco, CA", jd, stripeApply, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.TitleWidened != 0 {
			t.Fatalf("report %+v", rep)
		}
		wantStatus(t, l, copyK, posting.Live)
	})

	t.Run("missing repost evidence does not fold", func(t *testing.T) {
		l := openLedger(t)
		own := ndPut(t, l, stripeKey, "Stripe", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Globex Corp", "[URGENT] Sr. Software Engineer", "San Francisco, CA", jd, t1, posting.Live)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Candidates != 1 {
			t.Fatalf("report %+v", rep)
		}
		r := wantStatus(t, l, copyK, posting.Live)
		if r.Annotations[AnnDupCandidateOf] != string(own) {
			t.Fatalf("candidate_of = %q, want %q", r.Annotations[AnnDupCandidateOf], own)
		}
	})
}

// Two different employers sharing generic boilerplate under "Sr. Software
// Engineer" and "Senior Software Engineer" share one (normRole, country)
// partition in agencyIndex, so ensureRole marks the colliding shingles wide.
func TestAgencyIndexCrossEmployerBoilerplateAcrossTitleVariants(t *testing.T) {
	boiler := words("genericboilerplate", 120)
	mk := func(k posting.Key, co, title, desc string) *dupRec {
		return &dupRec{
			rec:      ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX", Description: desc}},
			company:  looseCompany(co),
			role:     roleTitle(title),
			normRole: normRoleTitle(title),
			tier:     tierOf(k),
		}
	}
	recs := []*dupRec{
		mk(boardKey(t, "gh", "1"), "Acme", "Sr. Software Engineer", boiler),
		mk(boardKey(t, "gh", "2"), "Globex", "Senior Software Engineer", boiler),
		mk(boardKey(t, "dc", "1"), "Robert Half", "[URGENT] Sr. SWE", boiler),
	}
	recs[2].subj = subjDigestedBoard

	ix := newAgencyIndex(recs)
	role := effectiveNormRole(recs[2])
	if role != "senior software engineer" {
		t.Fatalf("effectiveNormRole = %q, want %q", role, "senior software engineer")
	}
	if len(ix.empByRole) != 1 || len(ix.empByRole[role]) != 2 {
		t.Fatalf("empByRole = %v, want single partition with 2 employers", ix.empByRole)
	}
	if !ix.ensureRole(role, recs, nil) {
		t.Fatal("ensureRole returned false")
	}
	got, ok := agencyMatches(recs[2], 2, recs, ix, NearDupFullTextMaxBytes, nil, nil, nil)
	if !ok {
		t.Fatal("agencyMatches returned ok=false")
	}
	if len(got) != 0 {
		t.Fatalf("agencyMatches returned %v for cross-employer boilerplate across title variants, want empty", got)
	}
}

// relatedMatchesBounded ranks exactRole candidates ahead of normRole candidates
// before applying NearDupMaxCandidates, and buildRelIndex stores one entry per
// employer posting without duplicating maps for exact and normalized roles.
func TestRelatedMatchesRanksExactRoleAheadOfNormRole(t *testing.T) {
	mk := func(k posting.Key, co, title string) *dupRec {
		return &dupRec{
			rec:      ledger.Record{Key: k, Posting: posting.Posting{Company: co, Title: title, Location: "Austin, TX"}},
			company:  looseCompany(co),
			role:     roleTitle(title),
			normRole: normRoleTitle(title),
			loc:      "austin tx",
			tier:     tierOf(k),
		}
	}
	var recs []*dupRec
	// Place NearDupMaxCandidates normRole employers first (higher rank index)
	// followed by one exactRole employer.
	for i := range NearDupMaxCandidates {
		recs = append(recs, mk(boardKey(t, "gh", fmt.Sprintf("norm-%d", i)), "Cerebras", "Sr. Full-Stack SWE"))
	}
	exactIdx := len(recs)
	recs = append(recs, mk(boardKey(t, "gh", "exact"), "Cerebras", "Senior Full Stack Software Engineer"))
	subjIdx := len(recs)
	recs = append(recs, mk(boardKey(t, "dc", "1"), "Cerebras Systems", "Senior Full Stack Software Engineer"))

	ix := buildRelIndex(recs)
	// Verify every employer posting is indexed under one normalized role key
	// (no duplicate role + normRole keys for the same company).
	var roleKeys []string
	for k := range ix.groups {
		if !slices.Contains(roleKeys, k.role) {
			roleKeys = append(roleKeys, k.role)
		}
	}
	if len(roleKeys) != 1 || roleKeys[0] != "senior fullstack software engineer" {
		t.Fatalf("relIndex role keys = %v, want single normalized role", roleKeys)
	}

	got, capped, skipped, ok := relatedMatchesBounded(recs[subjIdx], subjIdx, recs, ix, nil)
	if !ok || !capped || skipped {
		t.Fatalf("relatedMatchesBounded ok=%v capped=%v skipped=%v, want true true false", ok, capped, skipped)
	}
	if len(got) != NearDupMaxCandidates || got[0].j != exactIdx {
		t.Fatalf("got[0].j = %d (len %d), want exactRole candidate %d first", got[0].j, len(got), exactIdx)
	}
}

// effectiveNormRole returns normRole when non-empty and falls back to role when
// normRole is empty.
func TestEffectiveNormRoleFallback(t *testing.T) {
	if got := effectiveNormRole(&dupRec{role: "sr swe", normRole: "senior software engineer"}); got != "senior software engineer" {
		t.Fatalf("got %q, want normRole", got)
	}
	if got := effectiveNormRole(&dupRec{role: "urgent", normRole: ""}); got != "urgent" {
		t.Fatalf("got %q, want fallback role", got)
	}
	if got := effectiveNormRole(&dupRec{}); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
	// Verify a real title whose normRoleTitle strips everything falls back cleanly.
	r := &dupRec{role: roleTitle("and"), normRole: normRoleTitle("and")}
	if r.normRole != "" || !strings.EqualFold(effectiveNormRole(r), "and") {
		t.Fatalf("role=%q normRole=%q effective=%q", r.role, r.normRole, effectiveNormRole(r))
	}
}
