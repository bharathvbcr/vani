package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A squash-key hit ("OpenAI" for "Open AI") has not passed the description
// check yet, so it must not hide the related names the word lookup then left
// out past NearDupRelatedMaxNames: the lookup reports itself skipped, and
// related recovery still finds the employer whose text the copy shares.
func TestNearDupSquashHitStillReportsSkippedNames(t *testing.T) {
	jd := words("openlabsrole", 150)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", "Senior Software Engineer", "San Francisco, CA", words("openaiown", 150), t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Open Systems", "Senior Software Engineer", "San Francisco, CA", words("opensystemsown", 150), t0.Add(time.Minute), posting.Digested)
	own := ndPut(t, l, boardKey(t, "gh", "3"), "Open Labs", "Senior Software Engineer", "San Francisco, CA", jd, t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Open AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 1 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the skipped lookup counted and the copy folded onto Open Labs", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}

// A fourth "Open" employer makes the word key wide (more names than
// NearDupRelatedMaxNames under one key), so the lookup leaves names out by the
// wide-key guard rather than by the per-name overflow. A squash candidate
// (OpenAI) that then fails the description check must not hide that: the
// lookup still reports itself skipped and related recovery finds Open Labs
// (PR #636 review round 3).
func TestNearDupSquashMissWideKeyStillRecovers(t *testing.T) {
	jd := words("openlabsrole", 150)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", "Senior Software Engineer", "San Francisco, CA", words("openaiown", 150), t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Open Systems", "Senior Software Engineer", "San Francisco, CA", words("opensystemsown", 150), t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "4"), "Open Source", "Senior Software Engineer", "San Francisco, CA", words("opensourceown", 150), t0.Add(90*time.Second), posting.Digested)
	own := ndPut(t, l, boardKey(t, "gh", "3"), "Open Labs", "Senior Software Engineer", "San Francisco, CA", jd, t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Open AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 1 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the skipped lookup counted and the copy folded onto Open Labs", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}

// The same wide key with a squash candidate that passes: the copy folds onto
// OpenAI, as before.
func TestNearDupSquashHitWideKeyStillFolds(t *testing.T) {
	jd := words("openaiown", 150)
	l := openLedger(t)
	sq := ndPut(t, l, boardKey(t, "gh", "1"), "OpenAI", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Open Systems", "Senior Software Engineer", "San Francisco, CA", words("opensystemsown", 150), t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "4"), "Open Source", "Senior Software Engineer", "San Francisco, CA", words("opensourceown", 150), t0.Add(90*time.Second), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "3"), "Open Labs", "Senior Software Engineer", "San Francisco, CA", words("openlabsrole", 150), t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Open AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the copy folded onto OpenAI", rep)
	}
	wantWidened(t, l, copyK, sq, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}
