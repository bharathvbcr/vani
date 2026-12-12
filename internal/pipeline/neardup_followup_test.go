package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// The work-mode guard reads every explicit qualifier: a bracket does not hide
// a trailing mode, and two titles that share a mode never conflict.
func TestConflictingWorkModeReadsBracketsAndTail(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"URGENT: Software Engineer - Remote [Hybrid]", "Software Engineer - Remote", false},
		{"Software Engineer - Remote [Hybrid]", "Software Engineer - Onsite", true},
		{"Onsite: Software Engineer", "Remote: Software Engineer", true},
		{"[Hybrid] Software Engineer", "Software Engineer (Hybrid)", false},
		{"Software Engineer", "Software Engineer - Remote", false},
		{"", "Software Engineer - Remote", false},
		{"Software Engineer - On-Site", "URGENT: Remote: Software Engineer", true},
	} {
		if got := conflictingWorkMode(tc.a, tc.b); got != tc.want {
			t.Errorf("conflictingWorkMode(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := conflictingWorkMode(tc.b, tc.a); got != tc.want {
			t.Errorf("conflictingWorkMode(%q, %q) = %v, want %v (reversed)", tc.b, tc.a, got, tc.want)
		}
	}
}

// roleTitle strips a trailing work mode, so the same-role path and the agency
// path must check explicit modes too: an explicit Remote and an explicit
// Onsite posting are different jobs even with the same text and place.
func TestNearDupConflictingWorkModesNeverFoldOnAnyPath(t *testing.T) {
	jd := words("duty", 120)
	t.Run("same company, same role", func(t *testing.T) {
		l := openLedger(t)
		a := ndAdd(t, l, "1", "Acme", "Software Engineer - Onsite", "Austin, TX", jd, t0)
		b := ndAdd(t, l, "2", "Acme", "Software Engineer - Remote", "Austin, TX", jd, t0.Add(time.Minute))
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 {
			t.Fatalf("conflicting work modes folded: %+v", rep)
		}
		wantLive(t, l, a, b)
	})
	t.Run("same company, shared mode still folds", func(t *testing.T) {
		l := openLedger(t)
		a := ndAdd(t, l, "1", "Acme", "Software Engineer - Remote", "Austin, TX", jd, t0)
		b := ndAdd(t, l, "2", "Acme", "Software Engineer (Remote)", "Austin, TX", jd, t0.Add(time.Minute))
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 1 {
			t.Fatalf("shared work mode did not fold: %+v", rep)
		}
		wantDuplicate(t, l, b, a)
	})
	t.Run("staffing agency copy", func(t *testing.T) {
		l := openLedger(t)
		ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer - Onsite", "Austin, TX", jd, t0, posting.Digested)
		copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer - Remote", "Austin, TX", words("agencywrap", 80)+jd, t1, posting.Digested)
		rep := annotate(t, l, t1, NearDupOptions{})
		if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Candidates != 0 {
			t.Fatalf("agency copy with a conflicting work mode matched: %+v", rep)
		}
		r := wantStatus(t, l, copyK, posting.Digested)
		if r.Annotations[AnnDupCandidateOf] != "" {
			t.Fatalf("unexpected candidate_of=%q", r.Annotations[AnnDupCandidateOf])
		}
	})
}

// The newest posting keeps its deadline exemption on the agency path: a spent
// deadline must not stop the role index before the newest job-board copy is
// decided (decide's doc; neardup_newest_test.go for the other paths).
func TestNearDupNewestAgencyCopyIsDecidedWhenTheDeadlineIsSpent(t *testing.T) {
	jd := words("duty", 120)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", words("agencywrap", 80)+jd, t1, posting.Live)
	rep := annotate(t, l, t1, NearDupOptions{Deadline: time.Nanosecond})
	if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Candidates != 1 {
		t.Fatalf("newest agency copy was not decided past a spent deadline: %+v", rep)
	}
	r := wantStatus(t, l, copyK, posting.Live)
	if r.Annotations[AnnDupCandidateOf] != string(own) || r.Annotations[AnnDupContainment] != "1.00" {
		t.Fatalf("annotations %v, want candidate_of=%q containment=1.00", r.Annotations, own)
	}
}

// A board copy that embeds a short employer posting at the end of a long,
// varied wrapper still finds it on the full-text retry: fingerprints are
// sampled from every window, not as one global bottom-K the wrapper fills.
func TestNearDupAgencyRetryFindsPostingAfterLongWrapper(t *testing.T) {
	jd := words("duty", 120)
	// ~150 KiB, under NearDupFullTextMaxBytes. With this wrapper none of a
	// single global bottom-16 falls in jd (checked against the code before
	// per-window sampling, which left the copy unmatched).
	wrapper := words("wa", 18000)
	if len(wrapper)+len(jd) > NearDupFullTextMaxBytes {
		t.Fatalf("fixture %d bytes exceeds the full-text bound", len(wrapper)+len(jd))
	}
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Acme", "Senior Software Engineer", "Austin, TX", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Apex Staffing Partners", "Senior Software Engineer", "Austin, TX", wrapper+jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{Deadline: time.Minute})
	if rep.Duplicates != 0 || rep.AgencyFolds != 0 || rep.Candidates != 1 {
		t.Fatalf("employer posting after a long wrapper was not found: %+v", rep)
	}
	r := wantStatus(t, l, copyK, posting.Digested)
	if r.Annotations[AnnDupCandidateOf] != string(own) || r.Annotations[AnnDupContainment] != "1.00" {
		t.Fatalf("annotations %v, want candidate_of=%q containment=1.00", r.Annotations, own)
	}
}
