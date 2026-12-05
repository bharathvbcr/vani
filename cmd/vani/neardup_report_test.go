package main

import (
	"bytes"
	"strings"
	"testing"
)

// A near-dup stage whose similarity failed names the first failure's text in
// the run report; pairs with nothing to compare (a blank description) are not
// counted as errors and do not make the run need attention on their own.
func TestNearDupReportNamesTheFirstSimilarityError(t *testing.T) {
	rec := histRec(1, outcomeOK)
	rec.NearDup = &nearDupSummary{Records: 9, SimilarityErrors: 2, SimilarityFirstError: "embed: metal device lost", SimilarityNoData: 4}
	text := (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(rec), Source: "last", Path: "last.json", Rec: rec}, histT0, true)
	if !text.HasFailures {
		t.Fatal("similarity errors were not a failure")
	}
	if want := "Near-duplicates: partial=false, 2 similarity error(s); first: embed: metal device lost"; !strings.Contains(text.Text, want) {
		t.Errorf("report missing %q\n%s", want, text.Text)
	}

	quiet := histRec(1, outcomeOK)
	quiet.NearDup = &nearDupSummary{Records: 9, SimilarityNoData: 4}
	text = (&env{stateDir: t.TempDir(), stderr: &bytes.Buffer{}}).runReportOf(runRef{ID: runID(quiet), Source: "last", Path: "last.json", Rec: quiet}, histT0, true)
	if strings.Contains(text.Text, "similarity error") {
		t.Errorf("pairs with no data were reported as errors:\n%s", text.Text)
	}
}
