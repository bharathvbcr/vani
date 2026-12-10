package dice

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	gs := guids(0, 4)
	f := newFake(t, map[string][]string{"ml": gs})
	var st Stats
	got, err := src(f.doer(), &Options{
		ClassifyListed: func(p posting.Posting) srcutil.ListedVerdict {
			switch {
			case strings.HasSuffix(p.Title, gs[0][:8]), strings.HasSuffix(p.Title, gs[1][:8]):
				return srcutil.ListedDeferForDescription
			case strings.HasSuffix(p.Title, gs[2][:8]):
				return srcutil.ListedDrop
			default:
				return srcutil.ListedKeep
			}
		},
		DropFetched: func(p posting.Posting) bool {
			return strings.HasSuffix(p.Title, gs[0][:8])
		},
		Report: func(_ sources.Board, x Stats) { st = x },
	}).List(context.Background(), diceBoard("ml"))
	if err != nil {
		t.Fatal(err)
	}
	fetched := f.detailIDs()
	if len(fetched) != 3 || fetched[0] != gs[3] {
		t.Fatalf("fetched order = %v, want %s first and %s omitted", fetched, gs[3], gs[2])
	}
	if len(got) != 2 || st.Prefiltered != 2 || st.Fetched != 2 {
		t.Fatalf("got %d, stats %+v", len(got), st)
	}
}
