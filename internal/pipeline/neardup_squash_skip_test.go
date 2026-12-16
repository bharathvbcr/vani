package pipeline

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A squash-key hit ("AcmeAI" for "Acme AI") has not passed the description
// check yet, so it must not hide the related names the word lookup then left
// out past NearDupRelatedMaxNames: the lookup reports itself skipped, and
// related recovery still finds the employer whose text the copy shares.
func TestNearDupSquashHitStillReportsSkippedNames(t *testing.T) {
	jd := words("acmelabsrole", 150)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "AcmeAI", "Senior Software Engineer", "San Francisco, CA", words("acmeaiown", 150), t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme AI Systems", "Senior Software Engineer", "San Francisco, CA", words("acmesystemsown", 150), t0.Add(time.Minute), posting.Digested)
	own := ndPut(t, l, boardKey(t, "gh", "3"), "Acme AI Labs", "Senior Software Engineer", "San Francisco, CA", jd, t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 1 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the skipped lookup counted and the copy folded onto Acme AI Labs", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}

// A fourth "Acme AI" employer makes the word key wide (more names than
// NearDupRelatedMaxNames under one key), so the lookup leaves names out by the
// wide-key guard rather than by the per-name overflow. A squash candidate
// (AcmeAI) that then fails the description check must not hide that: the
// lookup still reports itself skipped and related recovery finds Acme AI Labs
// (PR #636 review round 3).
func TestNearDupSquashMissWideKeyStillRecovers(t *testing.T) {
	jd := words("acmelabsrole", 150)
	l := openLedger(t)
	ndPut(t, l, boardKey(t, "gh", "1"), "AcmeAI", "Senior Software Engineer", "San Francisco, CA", words("acmeaiown", 150), t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme AI Systems", "Senior Software Engineer", "San Francisco, CA", words("acmesystemsown", 150), t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "4"), "Acme AI Source", "Senior Software Engineer", "San Francisco, CA", words("acmesourceown", 150), t0.Add(90*time.Second), posting.Digested)
	own := ndPut(t, l, boardKey(t, "gh", "3"), "Acme AI Labs", "Senior Software Engineer", "San Francisco, CA", jd, t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.RelatedSkipped != 1 || rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the skipped lookup counted and the copy folded onto Acme AI Labs", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}

// The same wide key with a squash candidate that passes: the copy folds onto
// AcmeAI, as before.
func TestNearDupSquashHitWideKeyStillFolds(t *testing.T) {
	jd := words("acmeaiown", 150)
	l := openLedger(t)
	sq := ndPut(t, l, boardKey(t, "gh", "1"), "AcmeAI", "Senior Software Engineer", "San Francisco, CA", jd, t0, posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "2"), "Acme AI Systems", "Senior Software Engineer", "San Francisco, CA", words("acmesystemsown", 150), t0.Add(time.Minute), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "4"), "Acme AI Source", "Senior Software Engineer", "San Francisco, CA", words("acmesourceown", 150), t0.Add(90*time.Second), posting.Digested)
	ndPut(t, l, boardKey(t, "gh", "3"), "Acme AI Labs", "Senior Software Engineer", "San Francisco, CA", words("acmelabsrole", 150), t0.Add(2*time.Minute), posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Acme AI", "Senior Software Engineer", "San Francisco, CA", jd, t1, posting.Digested)

	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.CompanyWidened != 1 || rep.AgencyFolds != 0 {
		t.Fatalf("report %+v, want the copy folded onto AcmeAI", rep)
	}
	wantWidened(t, l, copyK, sq, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}
