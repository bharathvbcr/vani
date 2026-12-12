package digest

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// A role DevPrism never scored stays under "Not ranked", while a role DevPrism
// scored with no must-haves joins "Ranked roles" with its inline coverage-unknown
// note and preserves SectionCoverageUnknown in Shown.
func TestDigestSeparatesNeverScoredFromCoverageUnknown(t *testing.T) {
	recs := []ledger.Record{
		rec("gh:a:1", posting.Explained, "NeverScored", map[string]string{"explanation": "x"}),
		rec("gh:a:2", posting.Explained, "NoMustHaves", map[string]string{
			"explanation": "y", ledger.AnnCoverageUnknown: ledger.CoverageNoMustHaves,
		}),
		rec("gh:a:3", posting.Explained, "Ranked", map[string]string{"rank": "70"}),
	}
	md, keys, shown := RenderShown(recs, nil, day, Counts{}, Options{})

	if strings.Contains(md, "no particular order") {
		t.Errorf("a priority-sorted bucket claims no order:\n%s", md)
	}
	if strings.Contains(md, "## Coverage unknown") {
		t.Errorf("coverage_unknown should merge into Ranked roles, not its own heading:\n%s", md)
	}
	wantNotRanked := "## Not ranked (1)\n\nDevPrism did not score these, so they have no must-have coverage; they are listed by priority alone.\n\n### NeverScored at Acme\n"
	if !strings.Contains(md, wantNotRanked) {
		t.Errorf("missing Not ranked block %q in:\n%s", wantNotRanked, md)
	}
	ranked, notRanked := strings.Index(md, "## Ranked roles (2)"), strings.Index(md, "## Not ranked (1)")
	if ranked < 0 || notRanked < ranked {
		t.Errorf("want Ranked roles (2) before Not ranked (1):\n%s", md)
	}
	// Per-role coverage line: only the never-scored role says "not scored".
	unknownRole := md[strings.Index(md, "### NoMustHaves"):notRanked]
	if strings.Contains(unknownRole, "not scored") || !strings.Contains(unknownRole, "- Must-have coverage: unknown (DevPrism found no must-haves)") {
		t.Errorf("coverage-unknown role line:\n%s", unknownRole)
	}
	neverRole := md[strings.Index(md, "### NeverScored"):]
	if !strings.Contains(neverRole, "- Must-have coverage: not scored") {
		t.Errorf("never-scored role line:\n%s", neverRole)
	}
	if len(keys) != 3 || len(shown) != 3 || shown[0].Section != SectionRanked || shown[1].Section != SectionCoverageUnknown || shown[2].Section != SectionUnranked {
		t.Errorf("keys %v, shown %+v", keys, shown)
	}
}
