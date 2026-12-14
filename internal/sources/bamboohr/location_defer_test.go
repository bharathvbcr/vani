package bamboohr

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
)

func TestDropListedDefersLocationRulesUntilDetailCountryArrives(t *testing.T) {
	// List rows only have city + state (no addressCountry). A city/state like
	// "Toronto, ON" or "Waterloo, Ontario" or a US city without country must not
	// be dropped at list time by only_locations or locations rules, whereas
	// title exclusions must still prefilter before detail fetch.
	list := `{
		"meta": {"totalCount": 3},
		"result": [
			{"id": "10", "jobOpeningName": "Backend Engineer", "departmentLabel": "Engineering", "isRemote": true, "locationType": "1", "location": {"city": "London", "state": ""}},
			{"id": "11", "jobOpeningName": "Software Engineering Intern", "departmentLabel": "Engineering", "isRemote": false, "locationType": "0", "location": {"city": "Austin", "state": "TX"}},
			{"id": "12", "jobOpeningName": "Platform Engineer", "departmentLabel": "Engineering", "isRemote": false, "locationType": "0", "location": {"city": "Springfield", "state": ""}}
		]
	}`
	detail10 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://sortitt.bamboohr.com/careers/10",
		"jobOpeningName":"Backend Engineer",
		"jobOpeningStatus":"Open",
		"departmentLabel":"Engineering",
		"description":"<p>Build APIs</p>",
		"datePosted":"2026-10-20",
		"locationType":"1",
		"location":{"city":"London","state":"Kentucky","addressCountry":"United States"}
	}}}`
	detail12 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://sortitt.bamboohr.com/careers/12",
		"jobOpeningName":"Platform Engineer",
		"jobOpeningStatus":"Open",
		"departmentLabel":"Engineering",
		"description":"<p>Build infra</p>",
		"datePosted":"2026-10-20",
		"locationType":"0",
		"location":{"city":"Springfield","state":"IL","addressCountry":"United States"}
	}}}`

	for name, excl := range map[string]config.Exclude{
		"only_locations_and_title": {
			Titles:        []string{"intern"},
			OnlyLocations: []string{"United States"},
		},
		"locations_and_title": {
			Titles:    []string{"intern"},
			Locations: []string{"United Kingdom", "remote"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := site(list, map[string]string{"10": detail10, "12": detail12}, nil)
			var stats srcutil.DetailStats
			w := &waits{}
			s := NewWith(d, Options{
				Wait:   w.wait,
				Stored: func(sources.Board) []posting.Posting { return nil },
				DropListed: func(p posting.Posting) bool {
					if p.Location != "" || p.Remote {
						t.Errorf("listedPosting leaked location=%q remote=%v", p.Location, p.Remote)
					}
					_, drop := excl.Match(p)
					return drop
				},
				Report: func(_ sources.Board, st srcutil.DetailStats) { stats = st },
			}).(*source)
			s.now = func() time.Time { return fixedNow }

			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatalf("List failed: %v", err)
			}
			// Job 11 ("Intern") was prefiltered; jobs 10 and 12 fetched details with addressCountry.
			if stats.Listed != 3 || stats.Prefiltered != 1 || stats.Fetched != 2 || len(got) != 2 {
				t.Fatalf("stats=%+v len(got)=%d", stats, len(got))
			}
			for _, u := range d.URLs() {
				if strings.Contains(u, "/careers/11/detail") {
					t.Fatalf("prefiltered intern job 11 should not have fetched detail: %v", d.URLs())
				}
			}
			if got[0].Location != "London, Kentucky, United States" || !got[0].Remote {
				t.Fatalf("job 10 location=%q remote=%v", got[0].Location, got[0].Remote)
			}
			if got[1].Location != "Springfield, IL, United States" {
				t.Fatalf("job 12 location=%q", got[1].Location)
			}
		})
	}
}

func TestDropListedRemoteKnownDefersLocationRulesUntilDetailCountryArrives(t *testing.T) {
	// Production wires BambooHR with DropListedRemoteKnown backed by
	// Exclude.MatchListed with MissingCountry: true (and MayBeRemote: true when
	// remoteKnown is false). On-site rows with ambiguous city ("London" for
	// London, Kentucky) or state ("Georgia") must fetch details for
	// addressCountry, while excluded titles still prefilter before detail fetch.
	list := `{
		"meta": {"totalCount": 3},
		"result": [
			{"id": "10", "jobOpeningName": "Backend Engineer", "departmentLabel": "Engineering", "isRemote": false, "locationType": "0", "location": {"city": "London", "state": ""}},
			{"id": "11", "jobOpeningName": "Software Engineering Intern", "departmentLabel": "Engineering", "isRemote": false, "locationType": "0", "location": {"city": "Austin", "state": "TX"}},
			{"id": "12", "jobOpeningName": "Platform Engineer", "departmentLabel": "Engineering", "isRemote": false, "locationType": "0", "location": {"city": "", "state": "Georgia"}}
		]
	}`
	detail10 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://sortitt.bamboohr.com/careers/10",
		"jobOpeningName":"Backend Engineer",
		"jobOpeningStatus":"Open",
		"departmentLabel":"Engineering",
		"description":"<p>Build APIs</p>",
		"datePosted":"2026-10-20",
		"locationType":"0",
		"location":{"city":"London","state":"Kentucky","addressCountry":"United States"}
	}}}`
	detail12 := `{"result":{"jobOpening":{
		"jobOpeningShareUrl":"https://sortitt.bamboohr.com/careers/12",
		"jobOpeningName":"Platform Engineer",
		"jobOpeningStatus":"Open",
		"departmentLabel":"Engineering",
		"description":"<p>Build infra</p>",
		"datePosted":"2026-10-20",
		"locationType":"0",
		"location":{"city":"Atlanta","state":"Georgia","addressCountry":"United States"}
	}}}`

	for name, excl := range map[string]config.Exclude{
		"only_locations_and_title": {
			Titles:        []string{"intern"},
			OnlyLocations: []string{"United States"},
		},
		"locations_georgia_and_title": {
			Titles:    []string{"intern"},
			Locations: []string{"Georgia"},
		},
		"locations_london_and_remote_and_title": {
			Titles:    []string{"intern"},
			Locations: []string{"London", "remote"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := site(list, map[string]string{"10": detail10, "12": detail12}, nil)
			var stats srcutil.DetailStats
			w := &waits{}
			s := NewWith(d, Options{
				Wait:   w.wait,
				Stored: func(sources.Board) []posting.Posting { return nil },
				DropListedRemoteKnown: func(p posting.Posting, remoteKnown bool) bool {
					caps := config.ListedLocationCaps{MissingCountry: true, MayBeRemote: !remoteKnown}
					_, drop := excl.MatchListed(p, caps)
					return drop
				},
				Report: func(_ sources.Board, st srcutil.DetailStats) { stats = st },
			}).(*source)
			s.now = func() time.Time { return fixedNow }

			got, err := s.List(context.Background(), board)
			if err != nil {
				t.Fatalf("List failed: %v", err)
			}
			if stats.Listed != 3 || stats.Prefiltered != 1 || stats.Fetched != 2 || len(got) != 2 {
				t.Fatalf("stats=%+v len(got)=%d", stats, len(got))
			}
			for _, u := range d.URLs() {
				if strings.Contains(u, "/careers/11/detail") {
					t.Fatalf("prefiltered intern job 11 should not have fetched detail: %v", d.URLs())
				}
			}
			if got[0].Location != "London, Kentucky, United States" {
				t.Fatalf("job 10 location=%q, want %q", got[0].Location, "London, Kentucky, United States")
			}
			if got[1].Location != "Atlanta, Georgia, United States" {
				t.Fatalf("job 12 location=%q, want %q", got[1].Location, "Atlanta, Georgia, United States")
			}
		})
	}
}
