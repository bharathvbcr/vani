package pipeline

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// A city's region excludes only that city from accounting for an area of the
// same name. Montreal, Quebec does not make Montreal count as Quebec City,
// and it must not stop another employer place that does name Quebec from
// accounting for it.
func TestRegionExclusionIsScopedToThePlaceThatSuppliedIt(t *testing.T) {
	const board = "Quebec, QC, Canada; Toronto, Canada"
	base := "Quebec, Quebec, Canada; Toronto, Canada"
	without := boardPlaceFit(posting.Posting{Location: board}, posting.Posting{Location: base})
	if without == placeConflict {
		t.Fatalf("control: boardPlaceFit(%q, %q) = conflict, want a fit", board, base)
	}
	with := base + "; Montreal, Quebec, Canada"
	if got := boardPlaceFit(posting.Posting{Location: board}, posting.Posting{Location: with}); got != without {
		t.Fatalf("boardPlaceFit(%q, %q) = %d, want %d (as without Montreal)", board, with, got, without)
	}
	// Montreal alone still does not stand for Quebec City.
	if got := boardPlaceFit(posting.Posting{Location: "Quebec, QC, Canada"}, posting.Posting{Location: "Montreal, Quebec, Canada"}); got != placeConflict {
		t.Fatalf("Quebec vs Montreal, Quebec = %d, want conflict", got)
	}
}
