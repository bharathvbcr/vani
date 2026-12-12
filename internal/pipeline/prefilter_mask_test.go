package pipeline_test

import (
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestListedDropsForSkipsLocationRulesWhenFieldLocationOmitted(t *testing.T) {
	x := config.Exclude{
		Titles:        []string{"intern"},
		Companies:     []string{"BlockedCorp"},
		Locations:     []string{"France", "remote"},
		OnlyLocations: []string{"United States"},
	}
	pol := pipeline.DropPolicy{
		Rules: []pipeline.DropRule{{Slot: "role_type", Values: []string{"sales"}}},
		ReadTitle: func(title string) []pipeline.TitleReading {
			if title == "Account Executive" {
				return []pipeline.TitleReading{{Slot: "role_type", Value: "sales", Matched: "Account Executive"}}
			}
			return nil
		},
		Exclude: x.Match,
	}

	sample := pipeline.NewPrefilterSample(50)
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	rec := func(p posting.Posting, rule string) {
		sample.Note(p, rule, "2026-W50", at)
	}

	dropNoLoc := pol.ListedDropsFor(pipeline.FieldTitle|pipeline.FieldCompany, rec)
	if dropNoLoc == nil {
		t.Fatal("ListedDropsFor returned nil for active policy")
	}

	// Location and OnlyLocations exclusions must be skipped when FieldLocation is excluded.
	for _, p := range []posting.Posting{
		{ATS: posting.BambooHR, Company: "Acme", Title: "Software Engineer", Location: "Paris, France"},
		{ATS: posting.BambooHR, Company: "Acme", Title: "Software Engineer", Location: "London"},
		{ATS: posting.BambooHR, Company: "Acme", Title: "Software Engineer", Location: "Lehi, UT"},
		{ATS: posting.BambooHR, Company: "Acme", Title: "Software Engineer", Remote: true},
	} {
		if dropNoLoc(p) {
			t.Errorf("ListedDropsFor(FieldTitle|FieldCompany) unexpectedly dropped %+v", p)
		}
	}

	// Title exclusion, company exclusion, and title reading still drop, and
	// record the full original listing row (including raw Location) in PrefilterSample.
	titleDrop := posting.Posting{ATS: posting.BambooHR, Company: "Acme", Title: "Software Intern", Location: "Lehi, UT"}
	companyDrop := posting.Posting{ATS: posting.BambooHR, Company: "BlockedCorp", Title: "Software Engineer", Location: "Berlin"}
	readDrop := posting.Posting{ATS: posting.BambooHR, Company: "Acme", Title: "Account Executive", Location: "Toronto"}
	for _, p := range []posting.Posting{titleDrop, companyDrop, readDrop} {
		if !dropNoLoc(p) {
			t.Errorf("ListedDropsFor(FieldTitle|FieldCompany) kept %+v, want dropped", p)
		}
	}

	rows, seen := sample.Week("2026-W50")
	if len(rows) != 3 || seen != 3 {
		t.Fatalf("sample rows=%d seen=%d, want 3/3: %+v", len(rows), seen, rows)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.Rule+"|"+r.Title] = r.Location
	}
	if got["exclude_title|Software Intern"] != "Lehi, UT" {
		t.Errorf("title drop sample lost raw location: %v", got)
	}
	if got["exclude_company|Software Engineer"] != "Berlin" {
		t.Errorf("company drop sample lost raw location: %v", got)
	}
	if got["read_role_type|Account Executive"] != "Toronto" {
		t.Errorf("title-reading drop sample lost raw location: %v", got)
	}

	// Backward compatibility: ListedDrops() and ListedDropsFor(ListedFieldsAll) still enforce locations.
	dropAll := pol.ListedDrops()
	if !dropAll(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Engineer", Location: "Paris, France"}) {
		t.Error("ListedDrops() did not drop excluded location")
	}
	if !pol.ListedDropsFor(pipeline.ListedFieldsAll)(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Engineer", Location: "London"}) {
		t.Error("ListedDropsFor(ListedFieldsAll) did not drop outside only_locations")
	}

	// Empty mask or empty policy returns nil.
	if pol.ListedDropsFor(0) != nil {
		t.Error("ListedDropsFor(0) should return nil")
	}
	if (pipeline.DropPolicy{}).ListedDropsFor(pipeline.FieldTitle) != nil {
		t.Error("empty DropPolicy.ListedDropsFor should return nil")
	}
}

func TestListedDropsForOmittingFieldLocationAlsoSkipsRemote(t *testing.T) {
	x := config.Exclude{Locations: []string{"remote"}}
	pol := pipeline.DropPolicy{Exclude: x.Match}
	drop := pol.ListedDropsFor(pipeline.FieldTitle | pipeline.FieldCompany | pipeline.FieldRemote)
	if drop(posting.Posting{ATS: posting.BambooHR, Company: "Acme", Title: "Engineer", Remote: true}) {
		t.Error("omitting FieldLocation must skip location/remote exclusion rules")
	}
}
