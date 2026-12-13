package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

type unstorableDiceSource struct {
	base       sources.Source
	unstorable int
}

func (u unstorableDiceSource) ATS() posting.ATS { return posting.Dice }

func (u unstorableDiceSource) List(ctx context.Context, b sources.Board) ([]posting.Posting, error) {
	ps, err := u.base.List(ctx, b)
	if err != nil {
		return nil, err
	}
	for i := 0; i < u.unstorable && i < len(ps); i++ {
		ps[i].Title = "" // rejected by srcutil.Storable
	}
	return ps, nil
}

// TestDiceThreeStageBoundInStorableListing verifies that a Dice listing with
// 5% bad search rows, 3% bad detail rows, and 4% unstorable rows fails in
// storableListing against the true listing total (100), not a doubled total.
func TestDiceThreeStageBoundInStorableListing(t *testing.T) {
	run := func(unstorable int) ([]posting.Posting, int, error) {
		guids := make([]string, 100)
		for i := range guids {
			guids[i] = fmt.Sprintf("%08x-0000-4000-8000-%012x", 0x2000+i, i)
		}
		badSearch := map[string]bool{}
		for i := 0; i < 5; i++ {
			badSearch[guids[i]] = true
		}
		badDetail := map[string]bool{}
		for i := 5; i < 8; i++ {
			badDetail[guids[i]] = true
		}

		sse := func(msg any) srctest.Reply {
			raw, _ := json.Marshal(msg)
			return srctest.Reply{
				Status: 200,
				Body:   []byte("event: message\ndata: " + string(raw) + "\n\n"),
				Header: http.Header{"Content-Type": {"text/event-stream"}},
			}
		}
		d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			if err := json.Unmarshal(r.Body, &msg); err != nil {
				t.Fatalf("bad request JSON: %v", err)
			}
			switch msg.Method {
			case "initialize":
				return sse(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"result": map[string]any{
						"protocolVersion": "2025-06-18",
						"capabilities":    map[string]any{"tools": map[string]any{}},
						"serverInfo":      map[string]any{"name": "dice-fake", "version": "1.0"},
					},
				}), true
			case "notifications/initialized":
				return srctest.Reply{Status: http.StatusAccepted}, true
			case "tools/call":
				switch msg.Params.Name {
				case "search_jobs":
					data := make([]any, 0, len(guids))
					for _, g := range guids {
						title := "ML Engineer " + g[:8]
						if badSearch[g] {
							title = "   "
						}
						data = append(data, map[string]any{
							"id": strings.ReplaceAll(g, "-", ""), "guid": g, "title": title,
							"postedDate": "2026-11-20T10:00:00Z", "modifiedDate": "2026-11-23T10:00:00Z",
							"jobLocation":    map[string]any{"displayName": "Austin, TX"},
							"detailsPageUrl": "https://www.dice.com/job-detail/" + g,
							"companyName":    "Example Corp",
						})
					}
					return sse(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"result": map[string]any{
							"structuredContent": map[string]any{
								"data":     data,
								"metadata": map[string]any{"page": 1, "pageSize": 100, "total": 100, "totalPages": 1},
							},
						},
					}), true
				case "get_job_details":
					g, _ := msg.Params.Arguments["job_id"].(string)
					if badDetail[g] {
						return sse(map[string]any{
							"jsonrpc": "2.0", "id": msg.ID,
							"result": map[string]any{"structuredContent": map[string]any{"skills": []any{}}},
						}), true
					}
					return sse(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"result": map[string]any{
							"structuredContent": map[string]any{
								"description": "<p>Role description</p>",
								"skills":      []any{},
							},
						},
					}), true
				}
			}
			return srctest.Reply{}, false
		})

		baseSrc, err := dice.NewWith(d, dice.Options{
			Stored: func(sources.Board) []posting.Posting { return nil },
			Wait:   func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		})
		if err != nil {
			t.Fatal(err)
		}

		var sinkTotal int
		ctx := srcutil.WithBadRowSink(context.Background(), func(_ sources.Board, skipped int, _ string) {
			sinkTotal += skipped
		})
		b := sources.Board{ATS: posting.Dice, Token: dice.Token, Company: "Dice", Search: "ml"}
		ps, err := listOneBoard(ctx, unstorableDiceSource{base: baseSrc, unstorable: unstorable}, b)
		return ps, sinkTotal, err
	}

	// 5 bad search + 3 bad detail + 4 unstorable = 12 > MaxGone(100)=10 -> must fail in storableListing.
	if _, _, err := run(4); err == nil || !strings.Contains(err.Error(), "11 bad rows of 100") {
		t.Fatalf("5+3+4 bad rows: got err=%v, want 11 bad rows of 100", err)
	}

	// 5 bad search + 3 bad detail + 2 unstorable = 10 == MaxGone(100) -> succeeds with 90 postings and sink sum 10.
	ps, sinkTotal, err := run(2)
	if err != nil {
		t.Fatalf("5+3+2 bad rows failed: %v", err)
	}
	if len(ps) != 90 || sinkTotal != 10 {
		t.Fatalf("5+3+2 bad rows: len=%d sinkTotal=%d, want 90 and 10", len(ps), sinkTotal)
	}
}
