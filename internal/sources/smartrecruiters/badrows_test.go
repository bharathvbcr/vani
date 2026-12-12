package smartrecruiters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	const base = "https://api.smartrecruiters.com/v1/companies/ServiceNow/postings"
	b := sources.Board{ATS: posting.SmartRecruiters, Token: "ServiceNow", Company: "ServiceNow"}

	makeBounded := func(badCount int, transportErrID string) (*source, *[]Stats) {
		var content []map[string]any
		replies := map[string]srctest.Reply{}
		for i := range 10 {
			id := fmt.Sprintf("744000158170%03d", i)
			content = append(content, map[string]any{
				"id":           id,
				"name":         "Role " + id,
				"releasedDate": "2026-10-27T23:38:56.725Z",
				"location":     map[string]any{"city": "Santa Clara", "region": "California", "country": "us", "remote": false},
			})
			switch {
			case id == transportErrID:
				replies[base+"/"+id] = srctest.Reply{Err: errors.New("transport boom")}
			case i < badCount:
				raw, _ := json.Marshal(map[string]any{
					"id":           id,
					"name":         "Role " + id,
					"postingUrl":   "ftp://invalid.example/" + id,
					"releasedDate": "2026-10-27T23:38:56.725Z",
				})
				replies[base+"/"+id] = srctest.Reply{Status: 200, Body: raw}
			default:
				raw, _ := json.Marshal(map[string]any{
					"id":           id,
					"name":         "Role " + id,
					"postingUrl":   "https://jobs.smartrecruiters.com/ServiceNow/" + id,
					"releasedDate": "2026-10-27T23:38:56.725Z",
					"location":     map[string]any{"city": "Santa Clara", "region": "California", "country": "us", "fullLocation": "Santa Clara, California, United States"},
					"jobAd": map[string]any{"sections": map[string]any{
						"jobDescription": map[string]any{"title": "Job Description", "text": "<p>Build systems.</p>"},
					}},
				})
				replies[base+"/"+id] = srctest.Reply{Status: 200, Body: raw}
			}
		}
		listRaw, _ := json.Marshal(map[string]any{"totalFound": 10, "offset": 0, "limit": 100, "content": content})
		replies[base+"?limit=100&offset=0"] = srctest.Reply{Status: 200, Body: listRaw}

		var reps []Stats
		s, err := NewWith(srctest.New(replies), Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
			Wait:   func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		if err != nil {
			t.Fatal(err)
		}
		return s.(*source), &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeBounded(1, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, b)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 9 {
			t.Fatalf("got %d postings, want 9", len(got))
		}
		if reported != 1 {
			t.Fatalf("sink reported %d bad rows, want 1", reported)
		}
		if len(*reps) != 1 || (*reps)[0].Bad != 1 {
			t.Fatalf("Stats = %+v, want Bad=1", *reps)
		}
	})

	t.Run("without sink bad row fails the board", func(t *testing.T) {
		src, _ := makeBounded(1, "")
		if _, err := src.List(context.Background(), b); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(2, "")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, b); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(0, "744000158170000")
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, b); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
