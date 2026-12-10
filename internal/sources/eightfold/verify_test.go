package eightfold

import (
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestTwoPhaseStaffVerifyAndPostFetchDrop(t *testing.T) {
	const n = 4
	s, asked, stats := bounded(t, n, nil, nil, nil)
	s.opt.ClassifyListed = func(p posting.Posting) srcutil.ListedVerdict {
		switch p.Title {
		case "Role " + id(0), "Role " + id(1):
			return srcutil.ListedDeferForDescription
		case "Role " + id(2):
			return srcutil.ListedDrop
		default:
			return srcutil.ListedKeep
		}
	}
	s.opt.DropFetched = func(p posting.Posting) bool {
		return strings.HasSuffix(string(p.Key), ":"+id(0))
	}
	got, err := s.List(context.Background(), board("t"))
	if err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 3 || (*asked)[0] != id(3) {
		t.Fatalf("asked order = %v, want %s first and %s omitted", *asked, id(3), id(2))
	}
	if len(got) != 2 || len(*stats) != 1 || (*stats)[0].Prefiltered != 2 || (*stats)[0].Fetched != 2 {
		t.Fatalf("got %d postings, stats %+v", len(got), *stats)
	}
}
