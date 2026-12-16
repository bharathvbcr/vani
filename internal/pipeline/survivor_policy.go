package pipeline

import (
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// survivorPolicy is the shared survivor and owner-work protection policy used
// across Reconcile (reconcile_identity.go), wrong-way fold repair
// (neardup_repair.go), and AnnotateNearDuplicates (neardup.go).
//
// It separates owner-work protection (Protected marks and non-carryover
// WorkedOn browsable postings, posting.Status.Browsable) from Digested status
// alone:
//   - Protected job-board records (any open status) and browsable job-board
//     records that WorkedOn protects without CanCarryOver retain survivor status
//     across every stage fail-closed. The owner can work on a posting the Jobs
//     views list before it is digested, so the protection covers every
//     browsable status, not Digested alone.
//   - Unworked Digested job-board records, and Digested job-board records whose
//     only owner work is carryover-eligible (CanCarryOver returns true), do not
//     retain survivor status over an employer posting: Reconcile lets the
//     arriving employer posting stay Live and repairWrongWayFolds reopens
//     employer duplicates folded under them, so AnnotateNearDuplicates completes
//     the handoff (running CarryOver fail-closed) once the employer posting
//     reaches Digested.
type survivorPolicy struct {
	Protected    func(posting.Key) bool
	WorkedOn     func(copy, survivor posting.Key) bool
	CanCarryOver func(copy, survivor posting.Key) bool
	CarryOver    func(copy, survivor posting.Key) bool
}

// isProtected reports whether k is explicitly protected by the owner's marks.
func (p survivorPolicy) isProtected(k posting.Key) bool {
	return p.Protected != nil && p.Protected(k)
}

// jobBoardRetainsSurvivor reports whether an open job-board record jbKey with
// status jbStatus must retain immutable survivor status against employer record
// empKey across reconciliation and wrong-way fold repair.
//
// Owner-work protections fail closed: Protected records of any status and
// browsable records where WorkedOn reports non-carryover owner work retain
// survivor status. Unworked Digested job-board records, and Digested job-board
// records where CanCarryOver reports that the owner work is carryover-eligible,
// return false so employer postings stay live (or reopen) for the digested
// handoff in AnnotateNearDuplicates.
func (p survivorPolicy) jobBoardRetainsSurvivor(jbKey posting.Key, jbStatus posting.Status, jbSourceHost string, empKey posting.Key) bool {
	if tierOfPosting(jbKey, jbSourceHost) != tierJobBoard {
		return false
	}
	if p.isProtected(jbKey) {
		return true
	}
	if jbStatus.Browsable() && p.WorkedOn != nil && p.WorkedOn(jbKey, empKey) {
		// Only a Digested record is left untouched by exact identity
		// (Terminal) while it waits for the handoff, so only it may release
		// survivor status for CarryOver: an earlier browsable record that
		// released it would be demoted in Reconcile, which has no CarryOver,
		// stranding the owner's work.
		if jbStatus == posting.Digested && p.CanCarryOver != nil && p.CanCarryOver(jbKey, empKey) {
			return false
		}
		return true
	}
	return false
}

// identityTier returns the exact-identity survivor tier of an existing open
// record k (with status and its Posting.SourceHost) when ranked against rival:
//   - tierJobBoard for a job-board record that does not retain immutable
//     survivor status (unprotected Live/Triaged/Scored, or unworked Digested);
//   - tierEmployer for an employer record, or a Protected / WorkedOn job-board
//     record that exact-identity must never outrank or flip.
func (p survivorPolicy) identityTier(k posting.Key, status posting.Status, sourceHost string, rival posting.Key) int8 {
	if tierOfPosting(k, sourceHost) == tierJobBoard && !p.jobBoardRetainsSurvivor(k, status, sourceHost, rival) {
		return tierJobBoard
	}
	return tierEmployer
}

// blocksExactDemotion reports whether an existing record r must not be demoted
// to Duplicate by an arriving rival during exact-identity reconciliation
// (markWeakTwins, markURLTwins, markCrossTwins): terminal records, explicitly
// Protected records, and job-board records retaining survivor status under
// owner-work protections are left untouched.
func (p survivorPolicy) blocksExactDemotion(r ledger.Record, rival posting.Key) bool {
	return r.Status.Terminal() || p.isProtected(r.Key) || p.jobBoardRetainsSurvivor(r.Key, r.Status, r.Posting.SourceHost, rival)
}

// canDemote evaluates whether copyRec may be demoted onto survivorKey during
// AnnotateNearDuplicates. WorkedOn is asked about browsable copies (the owner
// can work on any posting the Jobs views list); when Protected or WorkedOn
// guards the copy, CarryOver is attempted only for non-Protected job-board
// copies;
// failing or absent CarryOver keeps the copy fail-closed.
func (p survivorPolicy) canDemote(copyRec ledger.Record, survivorKey posting.Key) (demote, carriedOver bool) {
	if p.isProtected(copyRec.Key) {
		return false, false
	}
	if copyRec.Status.Browsable() && p.WorkedOn != nil && p.WorkedOn(copyRec.Key, survivorKey) {
		if tierOfPosting(copyRec.Key, copyRec.Posting.SourceHost) == tierJobBoard && p.CarryOver != nil && p.CarryOver(copyRec.Key, survivorKey) {
			return true, true
		}
		return false, false
	}
	return true, false
}
