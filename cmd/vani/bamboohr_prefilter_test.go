package main

import (
	"bytes"
	"context"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
)

func TestBambooHRRunWireDefersLocationExclusionUntilDetail(t *testing.T) {
	var (
		mu      sync.Mutex
		fetched = map[string]bool{}
	)
	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		u, err := url.Parse(r.URL)
		if err != nil {
			return srctest.Reply{}, false
		}
		switch u.Path {
		case "/careers/list":
			// City/State only (no addressCountry):
			// - id 1: US city without country ("Lehi, Utah") — must be fetched, then kept after detail supplies United States.
			// - id 2: International city without country ("Waterloo, Ontario") — must be fetched (not prefilter-dropped), then dropped after detail supplies Canada.
			// - id 3: Excluded title ("Software Intern") — must be prefiltered before detail fetch and recorded in PrefilterSample with raw City/State.
			return srctest.Reply{Status: 200, Body: []byte(`{
				"meta":{"totalCount":3},
				"result":[
					{"id":"1","jobOpeningName":"Backend Engineer","location":{"city":"Lehi","state":"Utah"}},
					{"id":"2","jobOpeningName":"Systems Engineer","location":{"city":"Waterloo","state":"Ontario"}},
					{"id":"3","jobOpeningName":"Software Intern","location":{"city":"Provo","state":"Utah"}}
				]
			}`)}, true
		case "/careers/1/detail":
			mu.Lock()
			fetched["1"] = true
			mu.Unlock()
			return srctest.Reply{Status: 200, Body: []byte(`{"result":{"jobOpening":{
				"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/1",
				"jobOpeningName":"Backend Engineer",
				"jobOpeningStatus":"Open",
				"description":"<p>Build Go services.</p>",
				"datePosted":"2026-12-01",
				"location":{"city":"Lehi","state":"Utah","addressCountry":"United States"}
			}}}`)}, true
		case "/careers/2/detail":
			mu.Lock()
			fetched["2"] = true
			mu.Unlock()
			return srctest.Reply{Status: 200, Body: []byte(`{"result":{"jobOpening":{
				"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/2",
				"jobOpeningName":"Systems Engineer",
				"jobOpeningStatus":"Open",
				"description":"<p>Build distributed systems.</p>",
				"datePosted":"2026-12-01",
				"location":{"city":"Waterloo","state":"Ontario","addressCountry":"Canada"}
			}}}`)}, true
		case "/careers/3/detail":
			mu.Lock()
			fetched["3"] = true
			mu.Unlock()
			return srctest.Reply{Status: 500}, true
		default:
			return srctest.Reply{Status: 404}, true
		}
	})

	state := t.TempDir()
	led, err := ledger.Open(filepath.Join(state, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	board := sources.Board{
		ATS:     posting.BambooHR,
		Token:   "acme",
		Company: "Acme",
	}
	cfg := config.Config{
		AllowedHosts: []string{"acme.bamboohr.com"},
		Watchlist:    []sources.Board{board},
		Exclude: config.Exclude{
			Titles:        []string{"intern"},
			OnlyLocations: []string{"United States"},
		},
	}
	var warn bytes.Buffer
	w := &wired{
		cfg:      cfg,
		stateDir: state,
		led:      led,
		warn:     &warn,
	}
	w.openPrefilterSample()

	policy := dropPolicy(cfg, "")
	src := bamboohr.NewWith(d, bamboohr.Options{
		Stored:     func(sources.Board) []posting.Posting { return nil },
		DropListed: w.listedDropsFor(policy, pipeline.FieldTitle|pipeline.FieldCompany),
		Wait:       func(context.Context, time.Duration) error { return nil },
	})
	posts, err := src.List(context.Background(), board)
	if err != nil {
		t.Fatalf("bamboohr List: %v", err)
	}
	w.savePrefilterSample()

	mu.Lock()
	got1, got2, got3 := fetched["1"], fetched["2"], fetched["3"]
	mu.Unlock()
	if !got1 || !got2 {
		t.Fatalf("expected both id 1 (US) and id 2 (international) details to be fetched; fetched=%v", map[string]bool{"1": got1, "2": got2, "3": got3})
	}
	if got3 {
		t.Fatal("excluded title id 3 should have been prefiltered before detail fetch")
	}
	if len(posts) != 2 {
		t.Fatalf("len(posts) = %d, want 2", len(posts))
	}

	// Post-detail full-policy evaluation: id 1 (United States) stays, id 2 (Canada) drops.
	byKey := map[posting.Key]posting.Posting{}
	for _, p := range posts {
		byKey[p.Key] = p
	}
	k1, _ := posting.BambooHRKey("acme", "1")
	k2, _ := posting.BambooHRKey("acme", "2")
	if _, reason, drop := policy.EvaluatePosting(byKey[k1]); drop {
		t.Fatalf("US posting id 1 should not drop post-detail; got reason=%q", reason)
	}
	if _, reason, drop := policy.EvaluatePosting(byKey[k2]); !drop || reason == "" {
		t.Fatalf("international posting id 2 should drop post-detail; got drop=%v reason=%q", drop, reason)
	}

	// Verify PrefilterSample recorded the title drop with raw City/State from listedPosting.
	s, err := pipeline.LoadPrefilterSample(filepath.Join(state, "audit", "prefilter-sample.json"), 50)
	if err != nil {
		t.Fatal(err)
	}
	rows, seen := s.Week(eval.WeekSeed(now()))
	if len(rows) != 1 || seen != 1 {
		t.Fatalf("prefilter sample rows=%d seen=%d, want 1/1: %+v", len(rows), seen, rows)
	}
	if rows[0].Rule != "exclude_title" || rows[0].Title != "Software Intern" || rows[0].Location != "Provo, Utah" {
		t.Errorf("unexpected sample row: %+v", rows[0])
	}
}
