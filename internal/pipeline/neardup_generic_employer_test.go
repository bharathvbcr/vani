package pipeline

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// An employer whose whole name is one word that genericEmployerNames lists
// ("Meta") is still the employer a job board names at length ("Meta
// Platforms, Inc."): the employer's name is within the board's, and the role,
// the text and the place agree, so the copy folds by company widening. The
// generic-word guard is for names that share only a generic word, not for an
// employer named by it (lane integ23 review of #698).
func TestNearDupGenericOneWordEmployerStillFolds(t *testing.T) {
	jd := words("duty", 100)
	l := openLedger(t)
	own := ndPut(t, l, boardKey(t, "gh", "1"), "Meta", "Engineer", "Menlo Park, CA", jd, t0, posting.Digested)
	copyK := ndPut(t, l, boardKey(t, "dc", "1"), "Meta Platforms, Inc.", "Engineer", "Menlo Park, CA", jd, t1, posting.Digested)
	rep := annotate(t, l, t1, NearDupOptions{})
	if rep.Duplicates != 1 || rep.CompanyWidened != 1 {
		t.Fatalf("report %+v, want the board copy folded onto the employer by company widening", rep)
	}
	wantWidened(t, l, copyK, own, "company")
	rerunWritesNothing(t, l, NearDupOptions{})
}
