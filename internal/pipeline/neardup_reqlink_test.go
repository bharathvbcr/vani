package pipeline

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A job_id read from a careers-site link is that site's own job number, not
// the employer's requisition (keyRequisition; exactIdentityCandidates says the
// same of link ids). It must not be weighed against the requisition an
// employer's key carries: a job board's copy whose apply link is the careers
// site still folds onto the employer's Workday posting. Two careers-site links
// with different job numbers still name two listings.
func TestNearDupCareersLinkJobIDDoesNotOutweighKeyRequisition(t *testing.T) {
	const title = "Senior Software Engineer"
	t.Run("careers job_id against a Workday key folds", func(t *testing.T) {
		jd := words("careerslinkrole", 120)
		l := openLedger(t)
		wd, err := posting.WorkdayKey("acme", "careers", "JR-1001")
		if err != nil {
			t.Fatal(err)
		}
		own := putReqConflictPosting(t, l, posting.Posting{
			Key: wd, Company: "Acme", Title: title, Location: "Austin, TX", Description: jd,
		}, t0, posting.Live)
		copyK := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "dc", "1"), Company: "Acme", Title: title, Location: "Austin, TX", Description: jd,
			URL: "https://www.dice.com/job-detail/1", ApplyURL: "https://careers.acme.test/apply?job_id=77123",
		}, t1, posting.Live)
		if rep := annotate(t, l, t1, NearDupOptions{}); rep.Duplicates != 1 {
			t.Fatalf("report %+v, want the board copy folded onto the Workday posting", rep)
		}
		wantDuplicate(t, l, copyK, own)
	})
	t.Run("two careers job numbers stay apart", func(t *testing.T) {
		jd := words("careerslinkpair", 120)
		l := openLedger(t)
		k1 := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "gh", "1"), Company: "Acme", Title: title, Location: "Austin, TX", Description: jd,
			URL: "https://careers.acme.test/apply?job_id=77123",
		}, t0, posting.Live)
		k2 := putReqConflictPosting(t, l, posting.Posting{
			Key: boardKey(t, "gh", "2"), Company: "Acme", Title: title, Location: "Austin, TX", Description: jd,
			URL: "https://careers.acme.test/apply?job_id=88456",
		}, t1, posting.Live)
		if rep := annotate(t, l, t1, NearDupOptions{}); rep.Duplicates != 0 {
			t.Fatalf("report %+v, want two careers job numbers left apart", rep)
		}
		wantStatus(t, l, k1, posting.Live)
		wantStatus(t, l, k2, posting.Live)
	})
}
