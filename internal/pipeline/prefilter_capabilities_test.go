package pipeline

import (
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestListedDropsCapabilityAwareListProvidesCountry(t *testing.T) {
	ex := config.Exclude{
		Titles:        []string{"intern"},
		OnlyLocations: []string{"United States"},
	}
	pol := DropPolicy{Exclude: ex.Match}
	listed := pol.ListedDrops()

	var recorded []string
	recordedDrop := pol.ListedDropsRecorded(func(_ posting.Posting, rule string) {
		recorded = append(recorded, rule)
	})

	// BambooHR declares ListProvidesCountry == false: a US city without country
	// (or an unlabelled city/remote flag on a list row) must NOT be dropped
	// during list planning, even if Location/Remote are populated on the row.
	bhRow := posting.Posting{
		ATS:      posting.BambooHR,
		Company:  "Acme",
		Title:    "Senior Backend Engineer",
		Location: "London", // outside US, but country is not reliably known at list time
		Remote:   true,
	}
	if listed(bhRow) {
		t.Fatalf("ListedDrops dropped BambooHR list row by location despite ListProvidesCountry=false")
	}
	if recordedDrop(bhRow) {
		t.Fatalf("ListedDropsRecorded dropped BambooHR list row by location despite ListProvidesCountry=false")
	}
	if len(recorded) != 0 {
		t.Fatalf("recorded = %v, want empty", recorded)
	}

	// Non-location exclusions (such as title exclusions) STILL apply to BambooHR list rows.
	bhIntern := posting.Posting{
		ATS:      posting.BambooHR,
		Company:  "Acme",
		Title:    "Software Engineering Intern",
		Location: "Austin, TX",
	}
	if !listed(bhIntern) {
		t.Fatalf("ListedDrops did not drop BambooHR intern list row")
	}
	if !recordedDrop(bhIntern) {
		t.Fatalf("ListedDropsRecorded did not drop BambooHR intern list row")
	}

	// After detail hydration, EvaluatePosting applies the location-country
	// exclusion normally.
	bhHydrated := bhRow
	bhHydrated.Location = "London, United Kingdom"
	if _, _, dropped := pol.EvaluatePosting(bhHydrated); !dropped {
		t.Fatalf("EvaluatePosting did not drop hydrated BambooHR non-US posting")
	}

	// Sources with ListProvidesCountry == true (e.g. Greenhouse) still apply
	// location-country exclusions during list planning.
	ghNonUS := posting.Posting{
		ATS:      posting.Greenhouse,
		Company:  "Acme",
		Title:    "Senior Backend Engineer",
		Location: "London, United Kingdom",
	}
	if !listed(ghNonUS) {
		t.Fatalf("ListedDrops did not drop Greenhouse non-US list row")
	}
}
