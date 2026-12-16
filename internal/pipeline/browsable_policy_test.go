package pipeline

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// TestSurvivorPolicyProtectsOwnerWorkOnEveryBrowsableStatus checks that the
// owner's work protects a job-board copy at every status the Jobs views list
// (posting.Status.Browsable), not Digested alone, and that only a Digested
// copy releases survivor status for CarryOver: an earlier one is not left
// untouched by exact identity, so releasing it would let Reconcile demote it
// with its work stranded. Adapted from #659.
func TestSurvivorPolicyProtectsOwnerWorkOnEveryBrowsableStatus(t *testing.T) {
	jbKey := posting.Key("dc:dice:200")
	empKey := posting.Key("gh:acme:100")
	worked := func(c, s posting.Key) bool { return c == jbKey && s == empKey }
	for _, st := range []posting.Status{posting.Triaged, posting.Unsure, posting.Scored, posting.Explained, posting.Digested} {
		t.Run(string(st), func(t *testing.T) {
			rec := ledger.Record{Key: jbKey, Status: st, Posting: posting.Posting{Key: jbKey}}

			unworked := survivorPolicy{}
			if unworked.jobBoardRetainsSurvivor(jbKey, st, "", empKey) {
				t.Fatalf("unworked %s retains survivor", st)
			}
			if got, want := unworked.blocksExactDemotion(rec, empKey), st == posting.Digested; got != want {
				t.Fatalf("unworked %s blocksExactDemotion = %v, want %v (only Terminal Digested waits)", st, got, want)
			}
			if demote, carried := unworked.canDemote(rec, empKey); !demote || carried {
				t.Fatalf("unworked %s canDemote = (%v,%v), want (true,false)", st, demote, carried)
			}

			noCarry := survivorPolicy{WorkedOn: worked}
			if !noCarry.jobBoardRetainsSurvivor(jbKey, st, "", empKey) || !noCarry.blocksExactDemotion(rec, empKey) {
				t.Fatalf("worked-on %s without CarryOver is not held", st)
			}
			if demote, carried := noCarry.canDemote(rec, empKey); demote || carried {
				t.Fatalf("worked-on %s without CarryOver canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}

			failCarry := survivorPolicy{WorkedOn: worked, CarryOver: func(posting.Key, posting.Key) bool { return false }}
			if demote, carried := failCarry.canDemote(rec, empKey); demote || carried {
				t.Fatalf("worked-on %s with a failing CarryOver canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}

			carry := survivorPolicy{WorkedOn: worked, CanCarryOver: worked, CarryOver: worked}
			if got, want := carry.jobBoardRetainsSurvivor(jbKey, st, "", empKey), st != posting.Digested; got != want {
				t.Fatalf("carryover-eligible %s retains survivor = %v, want %v", st, got, want)
			}
			if !carry.blocksExactDemotion(rec, empKey) {
				t.Fatalf("carryover-eligible %s is not left for the handoff: Reconcile would demote it without CarryOver", st)
			}
			if demote, carried := carry.canDemote(rec, empKey); !demote || !carried {
				t.Fatalf("carryover-eligible %s canDemote = (%v,%v), want (true,true)", st, demote, carried)
			}

			empRec := ledger.Record{Key: empKey, Status: st, Posting: posting.Posting{Key: empKey}}
			empWorked := survivorPolicy{
				WorkedOn:  func(c, _ posting.Key) bool { return c == empKey },
				CarryOver: func(posting.Key, posting.Key) bool { return true },
			}
			if demote, carried := empWorked.canDemote(empRec, "gh:acme:050"); demote || carried {
				t.Fatalf("worked-on employer %s canDemote = (%v,%v), want (false,false)", st, demote, carried)
			}
		})
	}
	for _, st := range []posting.Status{posting.Discovered, posting.Live} {
		rec := ledger.Record{Key: jbKey, Status: st, Posting: posting.Posting{Key: jbKey}}
		p := survivorPolicy{WorkedOn: func(posting.Key, posting.Key) bool { return true }}
		if demote, _ := p.canDemote(rec, empKey); !demote {
			t.Fatalf("%s copy (not yet listed for browsing) asked WorkedOn: canDemote false", st)
		}
	}
}
