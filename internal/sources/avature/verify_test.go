package avature

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	f := newFake(t, 4)
	s, st := f.bounded(nil, nil)
	s.opt.ClassifyListed = func(p posting.Posting) srcutil.ListedVerdict {
		switch {
		case strings.HasSuffix(p.Title, f.ids[0]), strings.HasSuffix(p.Title, f.ids[1]):
			return srcutil.ListedDeferForDescription
		case strings.HasSuffix(p.Title, f.ids[2]):
			return srcutil.ListedDrop
		default:
			return srcutil.ListedKeep
		}
	}
	s.opt.DropFetched = func(p posting.Posting) bool {
		return strings.HasSuffix(p.Title, f.ids[0])
	}
	got, err := s.List(context.Background(), board())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || st.Prefiltered != 2 || st.Fetched != 2 {
		t.Fatalf("got %d postings, stats %+v", len(got), *st)
	}
}
