package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/page"
)

type robotsCountingDoer struct {
	hits atomic.Int32
}

func (d *robotsCountingDoer) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	d.hits.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("User-agent: *\nAllow: /\n")),
		Request:    req,
	}, nil
}

type robotsCheckSource struct {
	d    egress.Doer
	host string
}

func (robotsCheckSource) ATS() posting.ATS { return posting.Jobvite }

func (s robotsCheckSource) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	for _, p := range []string{"/" + b.Token + "/jobs", "/" + b.Token + "/job/"} {
		ok, err := page.RobotsAllows(ctx, s.d, s.host, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, context.Canceled
		}
	}
	return nil, nil
}

// listBoards wires a run-scoped page.RobotsCache into the run context so
// multiple boards sharing one host (such as jobs.jobvite.com) fetch /robots.txt
// once for the whole run.
func TestListBoardsSharesRobotsCacheAcrossBoards(t *testing.T) {
	d := &robotsCountingDoer{}
	watchlist := []sources.Board{
		{ATS: posting.Jobvite, Token: "alpha", Company: "Alpha"},
		{ATS: posting.Jobvite, Token: "beta", Company: "Beta"},
		{ATS: posting.Jobvite, Token: "gamma", Company: "Gamma"},
	}
	srcs := map[posting.ATS]sources.Source{
		posting.Jobvite: robotsCheckSource{d: d, host: "jobs.jobvite.com"},
	}
	reconcile := func(_ context.Context, _ sources.Board, _ []posting.Posting, _ time.Time) (pipeline.Summary, error) {
		return pipeline.Summary{}, nil
	}
	rep, err := listBoards(context.Background(), watchlist, srcs, nil, reconcile, func(string, ...any) {}, "")
	if err != nil {
		t.Fatalf("listBoards: %v", err)
	}
	if rep.Read != 3 || rep.Failed != 0 {
		t.Fatalf("report = %+v, want 3 read and 0 failed", rep)
	}
	if hits := d.hits.Load(); hits != 1 {
		t.Fatalf("robots.txt fetched %d times across 3 boards on jobs.jobvite.com, want 1", hits)
	}
}
