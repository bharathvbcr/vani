package bamboohr_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/srctest"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestBambooHRScopedPrefilterFetchesIncompleteLocationsAndRetainsAuditLocation(t *testing.T) {
	listJSON := `{
		"meta":{"totalCount":3},
		"result":[
			{"id":"10","jobOpeningName":"Platform Engineer","location":{"city":"Orem","state":"Utah"}},
			{"id":"20","jobOpeningName":"Data Engineer","location":{"city":"Bengaluru","state":"Karnataka"}},
			{"id":"30","jobOpeningName":"Engineering Intern","location":{"city":"Salt Lake City","state":"Utah"}}
		]
	}`
	detail10 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/10",
		"jobOpeningName":"Platform Engineer",
		"jobOpeningStatus":"Open",
		"description":"<p>Platform role.</p>",
		"datePosted":"2026-12-01",
		"location":{"city":"Orem","state":"Utah","addressCountry":"United States"}
	}}}`
	detail20 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://acme.bamboohr.com/careers/20",
		"jobOpeningName":"Data Engineer",
		"jobOpeningStatus":"Open",
		"description":"<p>Data role.</p>",
		"datePosted":"2026-12-01",
		"location":{"city":"Bengaluru","state":"Karnataka","addressCountry":"India"}
	}}}`

	d := srctest.NewFunc(func(r srctest.Request) (srctest.Reply, bool) {
		switch {
		case strings.HasSuffix(r.URL, "/careers/list"):
			return srctest.Reply{Status: 200, Body: []byte(listJSON)}, true
		case strings.HasSuffix(r.URL, "/careers/10/detail"):
			return srctest.Reply{Status: 200, Body: []byte(detail10)}, true
		case strings.HasSuffix(r.URL, "/careers/20/detail"):
			return srctest.Reply{Status: 200, Body: []byte(detail20)}, true
		default:
			return srctest.Reply{Status: 500}, true
		}
	})

	x := config.Exclude{
		Titles:        []string{"intern"},
		OnlyLocations: []string{"United States"},
	}
	pol := pipeline.DropPolicy{Exclude: x.Match}
	var sampled []posting.Posting
	var gotStats srcutil.DetailStats
	src := bamboohr.NewWith(d, bamboohr.Options{
		Wait:   func(context.Context, time.Duration) error { return nil },
		Stored: func(sources.Board) []posting.Posting { return nil },
		DropListed: pol.ListedDropsFor(pipeline.FieldTitle|pipeline.FieldCompany, func(p posting.Posting, _ string) {
			sampled = append(sampled, p)
		}),
		Report: func(_ sources.Board, st srcutil.DetailStats) { gotStats = st },
	})

	b := sources.Board{ATS: posting.BambooHR, Token: "acme", Company: "Acme"}
	got, err := src.List(context.Background(), b)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d postings, want 2 (US + international fetched after detail): %+v", len(got), got)
	}
	if gotStats.Prefiltered != 1 || gotStats.Fetched != 2 {
		t.Fatalf("stats = %+v, want Prefiltered=1 Fetched=2", gotStats)
	}
	if len(sampled) != 1 || sampled[0].Title != "Engineering Intern" || sampled[0].Location != "" {
		t.Fatalf("sampled = %+v, want Engineering Intern with omitted incomplete location", sampled)
	}

	// Post-detail evaluation now sees addressCountry and keeps US while dropping India.
	if _, _, drop := pol.EvaluatePosting(got[0]); drop {
		t.Errorf("US posting %q (%q) dropped after detail", got[0].Title, got[0].Location)
	}
	if _, _, drop := pol.EvaluatePosting(got[1]); !drop {
		t.Errorf("India posting %q (%q) kept after detail, want dropped by only_locations", got[1].Title, got[1].Location)
	}
}
