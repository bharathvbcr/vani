package page

import (
	"strings"
	"testing"
	"time"
)

func TestFindJobPostingSchemaOrgEdgeCases(t *testing.T) {
	pageURL := "https://careers.example.com/jobs/123"
	cases := []struct {
		name      string
		block     string
		wantTitle string
		wantLoc   string
		wantDesc  string
		wantDate  time.Time
	}{
		{
			name: "graph wrapper, Country object, prefixed type, single jobLocation, zoneless date, raw control chars",
			block: `{
				"@context": "https://schema.org",
				"@graph": [
					{"@type": "Organization", "name": "Example"},
					{
						"@type": "https://schema.org/JobPosting",
						"title": "Platform Engineer",
						"description": "&lt;p&gt;Build` + "\t" + `reliable` + "\n" + `services.&lt;/p&gt;",
						"datePosted": "2026-10-15T09:30:00",
						"validThrough": "2027-06-01T18:00:00",
						"hiringOrganization": {"@type": "Organization", "name": "Example"},
						"jobLocation": {
							"@type": "Place",
							"address": {
								"addressLocality": "London, United Kingdom",
								"addressCountry": {"@type": "Country", "name": "United Kingdom"}
							}
						},
						"url": "` + pageURL + `"
					}
				]
			}`,
			wantTitle: "Platform Engineer",
			wantLoc:   "London, United Kingdom",
			wantDesc:  "Build reliable services.",
			wantDate:  time.Date(2026, 10, 15, 9, 30, 0, 0, time.UTC),
		},
		{
			name: "top-level array with schema prefix",
			block: `[
				{"@type": "WebPage", "name": "Careers"},
				{
					"@type": "schema:JobPosting",
					"title": "Data Engineer",
					"description": "<p>Ship` + "\t" + `pipelines.</p>",
					"datePosted": "2026-10-16T12:00:00",
					"jobLocation": {"@type": "Place", "address": {"addressLocality": "Berlin", "addressCountry": {"@type": "Country", "name": "DE"}}},
					"url": "` + pageURL + `"
				}
			]`,
			wantTitle: "Data Engineer",
			wantLoc:   "Berlin, DE",
			wantDesc:  "Ship pipelines.",
			wantDate:  time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC),
		},
		{
			name: "plain-string jobLocation and named Place with empty address object",
			block: `{
				"@type": "JobPosting",
				"title": "Site Reliability Engineer",
				"description": "<p>Keep services up.</p>",
				"datePosted": "2026-10-17T08:00:00",
				"jobLocation": [
					"Seattle, WA",
					{"@type": "Place", "name": "Dublin Hub", "address": {"@type": "PostalAddress"}}
				],
				"url": "` + pageURL + `"
			}`,
			wantTitle: "Site Reliability Engineer",
			wantLoc:   "Seattle, WA; Dublin Hub",
			wantDesc:  "Keep services up.",
			wantDate:  time.Date(2026, 10, 17, 8, 0, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jp, ok := findJobPosting(pageURL, []string{tc.block}, fixedNow)
			if !ok {
				t.Fatalf("expected JobPosting to be found")
			}
			if jp.title != tc.wantTitle || jp.location != tc.wantLoc || !strings.Contains(jp.description, tc.wantDesc) || !jp.postedAt.Equal(tc.wantDate) {
				t.Fatalf("got %+v, want title=%q loc=%q desc~=%q date=%v", jp, tc.wantTitle, tc.wantLoc, tc.wantDesc, tc.wantDate)
			}
		})
	}

	t.Run("location output capped at 400 bytes", func(t *testing.T) {
		var locs []string
		for i := 0; i < 10; i++ {
			locs = append(locs, `"`+strings.Repeat("x", 60)+string(rune('0'+i))+`"`)
		}
		block := `{"@type":"JobPosting","title":"Capped","jobLocation":[` + strings.Join(locs, ",") + `],"url":"` + pageURL + `"}`
		jp, ok := findJobPosting(pageURL, []string{block}, fixedNow)
		if !ok {
			t.Fatalf("expected JobPosting to be found")
		}
		if len(jp.location) > 400 || jp.location == "" {
			t.Fatalf("len(location) = %d, want 1..400", len(jp.location))
		}
	})
}
