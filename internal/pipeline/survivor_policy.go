package pipeline

import "github.com/bharathvbcr/Vani/internal/posting"

// survivorPolicy is the shared survivor and owner-work protection policy used
// across Reconcile (reconcile_identity.go), wrong-way fold repair
// (neardup_repair.go), and AnnotateNearDuplicates (neardup.go).
//
// It separates owner-work protection (Protected marks and non-carryover
// WorkedOn digested postings) from Digested status alone:
//   - Protected job-board records (any open status) and Digested job-board
//     records that WorkedOn protects without CarryOver retain survivor status
//     across every stage fail-closed.
//   - Unworked Digested job-board records do not retain survivor status over an
//     employer posting: Reconcile lets the arriving employer posting stay Live
//     and repairWrongWayFolds reopens employer duplicates folded under them, so
//     AnnotateNearDuplicates completes the handoff once the employer posting
//     reaches Digested.
type survivorPolicy struct {
	Protected func(posting.Key) bool
	WorkedOn  func(copy, survivor posting.Key) bool
	CarryOver func(copy, survivor posting.Key, match CarryOverMatch) bool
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
// Digested records where WorkedOn reports owner work retain survivor status.
// Unworked Digested job-board records return false so employer postings stay
// live (or reopen) for the digested handoff in AnnotateNearDuplicates.
func (p survivorPolicy) jobBoardRetainsSurvivor(jbKey posting.Key, jbStatus posting.Status, jbSourceHost string, empKey posting.Key) bool {
	if tierOfPosting(jbKey, jbSourceHost) != tierJobBoard {
		return false
	}
	if p.isProtected(jbKey) {
		return true
	}
	if jbStatus == posting.Digested && p.WorkedOn != nil && p.WorkedOn(jbKey, empKey) {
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

// canDemote evaluates whether copyKey (with copyStatus and copySourceHost) may
// be demoted onto survivorKey during AnnotateNearDuplicates. When Protected or
// WorkedOn guards the copy, CarryOver is attempted only for non-Protected
// Digested job-board copies (classified via tierOfPosting); failing or absent
// CarryOver keeps the copy fail-closed.
func (p survivorPolicy) canDemote(copyKey posting.Key, copyStatus posting.Status, copySourceHost string, survivorKey posting.Key, match CarryOverMatch) (demote, carriedOver bool) {
	if p.isProtected(copyKey) {
		return false, false
	}
	if copyStatus == posting.Digested && p.WorkedOn != nil && p.WorkedOn(copyKey, survivorKey) {
		if tierOfPosting(copyKey, copySourceHost) == tierJobBoard && p.CarryOver != nil && p.CarryOver(copyKey, survivorKey, match) {
			return true, true
		}
		return false, false
	}
	return true, false
}
