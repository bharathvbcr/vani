package jobview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func dupRecord(status posting.Status, ann map[string]string) ledger.Record {
	return ledger.Record{Key: "gh:acme:2", Status: status, Annotations: ann,
		Posting: posting.Posting{Key: "gh:acme:2", Company: "Acme", Title: "Engineer"}}
}

func TestToJobCarriesNearDuplicateAnnotations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status posting.Status
		ann    map[string]string
		want   Job
	}{
		{"duplicate", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:acme:1", pipeline.AnnDupMethod: "shingle", pipeline.AnnDupScore: "0.97"},
			Job{DupOf: "gh:acme:1", DupScore: 0.97}},
		{"candidate", posting.Live,
			map[string]string{pipeline.AnnDupCandidateOf: "gh:acme:1", pipeline.AnnDupScore: "0.66"},
			Job{DupCandidateOf: "gh:acme:1", DupScore: 0.66}},
		{"sibling", posting.Live,
			map[string]string{pipeline.AnnDupSiblingOf: "gh:acme:1", pipeline.AnnDupScore: "1.00"},
			Job{DupSiblingOf: "gh:acme:1", DupScore: 1}},
		{"candidate kept by containment shows the containment", posting.Live,
			map[string]string{pipeline.AnnDupCandidateOf: "gh:acme:1", pipeline.AnnDupScore: "0.24", pipeline.AnnDupContainment: "0.97"},
			Job{DupCandidateOf: "gh:acme:1", DupScore: 0.97}},
		{"containment under the window overlap", posting.Duplicate,
			map[string]string{pipeline.DuplicateOfKey: "gh:acme:1", pipeline.AnnDupScore: "0.95", pipeline.AnnDupContainment: "0.91"},
			Job{DupOf: "gh:acme:1", DupScore: 0.95}},
		{"containment out of range is dropped", posting.Live,
			map[string]string{pipeline.AnnDupCandidateOf: "gh:acme:1", pipeline.AnnDupScore: "0.24", pipeline.AnnDupContainment: "1.5"},
			Job{DupCandidateOf: "gh:acme:1", DupScore: 0.24}},
		{"none", posting.Live, nil, Job{}},
		{"score out of range or not a number is dropped", posting.Live,
			map[string]string{pipeline.AnnDupCandidateOf: "gh:acme:1", pipeline.AnnDupScore: "7"},
			Job{DupCandidateOf: "gh:acme:1"}},
		{"garbage score", posting.Live, map[string]string{pipeline.AnnDupScore: "NaN"}, Job{}},
		{"control characters in a key are cleaned", posting.Live,
			map[string]string{pipeline.AnnDupSiblingOf: "gh:acme:1\n\x1b[31m"},
			Job{DupSiblingOf: "gh:acme:1 [31m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := ToJob(dupRecord(tc.status, tc.ann), marks.Entry{})
			if j.DupOf != tc.want.DupOf || j.DupCandidateOf != tc.want.DupCandidateOf ||
				j.DupSiblingOf != tc.want.DupSiblingOf || j.DupScore != tc.want.DupScore {
				t.Fatalf("got dup fields %q %q %q %v, want %q %q %q %v",
					j.DupOf, j.DupCandidateOf, j.DupSiblingOf, j.DupScore,
					tc.want.DupOf, tc.want.DupCandidateOf, tc.want.DupSiblingOf, tc.want.DupScore)
			}
		})
	}
}

func TestJobJSONOmitsDuplicateFieldsWhenThereAreNone(t *testing.T) {
	b, err := json.Marshal(ToJob(dupRecord(posting.Live, nil), marks.Entry{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "dup_") {
		t.Fatalf("a plain job carries duplicate fields: %s", b)
	}
	b, err = json.Marshal(ToJob(dupRecord(posting.Duplicate, map[string]string{pipeline.DuplicateOfKey: "gh:acme:1", pipeline.AnnDupScore: "0.95"}), marks.Entry{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"dup_of":"gh:acme:1"`, `"dup_score":0.95`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s missing from %s", want, b)
		}
	}
}

func TestToJobCarriesDupCosineAndVeto(t *testing.T) {
	j := ToJob(dupRecord(posting.Digested, map[string]string{
		pipeline.AnnDupCandidateOf: "gh:acme:1",
		pipeline.AnnDupCosine:      "0.934",
		pipeline.AnnDupVeto:        "seniority",
	}), marks.Entry{})
	if j.DupCandidateOf != "gh:acme:1" || j.DupCosine == nil || *j.DupCosine != 0.934 || j.DupVeto != "seniority" {
		t.Fatalf("unexpected dup fields: %+v", j)
	}
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"dup_candidate_of":"gh:acme:1"`, `"dup_cosine":0.934`, `"dup_veto":"seniority"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s missing from %s", want, b)
		}
	}
	// Out-of-range or NaN cosine is dropped cleanly.
	for _, bad := range []string{"1.5", "-1.2", "NaN", "bad"} {
		jBad := ToJob(dupRecord(posting.Digested, map[string]string{
			pipeline.AnnDupCandidateOf: "gh:acme:1",
			pipeline.AnnDupCosine:      bad,
		}), marks.Entry{})
		if jBad.DupCosine != nil {
			t.Fatalf("cosine %q should be dropped, got %v", bad, *jBad.DupCosine)
		}
	}
}
