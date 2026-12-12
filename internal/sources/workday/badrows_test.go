package workday

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDetailBadRowIsolation(t *testing.T) {
	makeBounded := func(badCount int, transportErrIdx int) (*source, *[]Stats) {
		var rows []map[string]any
		details := map[string]srctest.Reply{}
		for i := range 10 {
			reqID := fmt.Sprintf("JR20270%02d", i)
			extPath := fmt.Sprintf("/job/US-CA-Santa-Clara/Role-%02d_%s", i, reqID)
			rows = append(rows, map[string]any{
				"title":         fmt.Sprintf("Role %02d", i),
				"externalPath":  extPath,
				"locationsText": "US, CA, Santa Clara",
				"bulletFields":  []string{reqID},
			})
			switch {
			case i == transportErrIdx:
				details[siteURL+extPath] = srctest.Reply{Err: errors.New("transport boom")}
			case i < badCount:
				body, _ := json.Marshal(map[string]any{"jobPostingInfo": map[string]any{
					"id":          reqID,
					"jobReqId":    reqID,
					"title":       fmt.Sprintf("Role %02d", i),
					"startDate":   "2026-10-18",
					"externalUrl": "ftp://invalid.example/" + reqID,
				}})
				details[siteURL+extPath] = srctest.Reply{Status: 200, Body: body}
			default:
				body, _ := json.Marshal(map[string]any{"jobPostingInfo": map[string]any{
					"id":             reqID,
					"jobReqId":       reqID,
					"title":          fmt.Sprintf("Role %02d", i),
					"jobDescription": "<p>Build systems.</p>",
					"location":       "US, CA, Santa Clara",
					"startDate":      "2026-10-18",
					"externalUrl":    "https://" + host + "/NVIDIAExternalCareerSite" + extPath,
				}})
				details[siteURL+extPath] = srctest.Reply{Status: 200, Body: body}
			}
		}
		listRaw, _ := json.Marshal(map[string]any{"total": 10, "jobPostings": rows})
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			if r.Method == "POST" && r.URL == jobsURL {
				return ok(string(listRaw)), true
			}
			if r.Method == "GET" && strings.HasPrefix(r.URL, siteURL+"/job/") {
				rp, hit := details[r.URL]
				return rp, hit
			}
			return srctest.Reply{}, false
		})
		var reps []Stats
		s, err := NewWith(d, Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Report: func(_ sources.Board, st Stats) { reps = append(reps, st) },
		})
		if err != nil {
			t.Fatal(err)
		}
		src := s.(*source)
		src.now = func() time.Time { return fixedNow }
		return src, &reps
	}

	t.Run("one bad row skipped with sink and reported in Stats.Bad", func(t *testing.T) {
		src, reps := makeBounded(1, -1)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		got, err := src.List(ctx, board)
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
		src, _ := makeBounded(1, -1)
		if _, err := src.List(context.Background(), board); err == nil {
			t.Fatal("expected error without BadRowSink")
		}
	})

	t.Run("exceeding MaxGone fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(2, -1)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected error when bad rows exceed MaxGone(10)=1")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on abort, got %d", reported)
		}
	})

	t.Run("transport error fails the board even with sink", func(t *testing.T) {
		src, _ := makeBounded(0, 0)
		var reported int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, n int, _ string) { reported += n })
		if _, err := src.List(ctx, board); err == nil {
			t.Fatal("expected transport error to fail the board")
		}
		if reported != 0 {
			t.Fatalf("sink should not fire on transport error, got %d", reported)
		}
	})
}
