package eval_test

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/digest"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// eval names the pipeline's exclusion and title markers without importing the
// pipeline; these pin the copies to the writers.
func TestDropClassMarkersMatchThePipeline(t *testing.T) {
	if eval.AnnExcludeMatched != pipeline.AnnExcluded {
		t.Errorf("eval.AnnExcludeMatched %q, pipeline.AnnExcluded %q", eval.AnnExcludeMatched, pipeline.AnnExcluded)
	}
	if eval.ExcludeBackend != pipeline.ExcludeBackend {
		t.Errorf("eval.ExcludeBackend %q, pipeline.ExcludeBackend %q", eval.ExcludeBackend, pipeline.ExcludeBackend)
	}
	if eval.TitleBackend != pipeline.TitleBackend {
		t.Errorf("eval.TitleBackend %q, pipeline.TitleBackend %q", eval.TitleBackend, pipeline.TitleBackend)
	}
}

// The words that mark an only_locations drop on an unrecognised place are
// written by config.Exclude.Match and read by the pipeline (the run record, the
// prefilter class) and by eval (the drop class); one change to them without the
// others would silently stop the class.
func TestUnrecognisedLocationMarkIsOneStringEverywhere(t *testing.T) {
	if eval.UnrecognisedLocationMark != config.UnrecognisedLocationMark || pipeline.LocationUnrecognisedMark != config.UnrecognisedLocationMark {
		t.Errorf("eval %q, pipeline %q, config %q", eval.UnrecognisedLocationMark, pipeline.LocationUnrecognisedMark, config.UnrecognisedLocationMark)
	}
	// The writer's reason is what the readers recognise.
	x := config.Exclude{OnlyLocations: []string{"United States"}}
	why, ok := x.Match(posting.Posting{Title: "T", Location: "Zzyzxville"})
	if !ok || !pipeline.UnrecognisedLocationReason(why) || !pipeline.UnrecognisedLocationReason("excluded: "+why) {
		t.Fatalf("pipeline does not read the config's reason %q", why)
	}
	r := ledger.Record{Key: "gh:a:1", Status: posting.Dropped, Annotations: map[string]string{
		"triage.backend": eval.ExcludeBackend, eval.AnnExcludeMatched: "excluded: " + why}}
	if got := eval.DropClass(r, nil); got != "exclude:location_unrecognised" {
		t.Errorf("DropClass = %q", got)
	}
	if got := pipeline.PrefilterRule("excluded: " + why); got != "exclude_location_unrecognised" {
		t.Errorf("PrefilterRule = %q", got)
	}
}

// digest.DropClass and eval.DropClass share ExclusionDropClass and must emit
// identical exclude:<field> labels for every triage-time exclusion, post-triage
// ApplyExclusions record (with prior model/title readings), and unrecognised
// location case, without leaking rule values.
func TestDigestAndEvalDropClassExclusionParity(t *testing.T) {
	evalRules := []eval.DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}},
		{Slot: "seniority", Values: []string{"staff_plus", "manager"}},
	}
	digestRules := []jobinsight.DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}},
		{Slot: "seniority", Values: []string{"staff_plus", "manager"}},
	}
	cases := []struct {
		name string
		ann  map[string]string
		want string
	}{
		{"triage title", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: `title matches "SecretTitle"`}, "exclude:title"},
		{"triage company", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: `company is "SecretCorp"`}, "exclude:company"},
		{"triage location", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: `location matches "SecretCity"`}, "exclude:location"},
		{"triage only_locations", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: "location is outside only_locations"}, "exclude:location"},
		{"triage location unrecognised", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: "location is outside only_locations (" + config.UnrecognisedLocationMark + ")"}, "exclude:location_unrecognised"},
		{"triage location unrecognised prefixed", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: "excluded: location is outside only_locations (" + config.UnrecognisedLocationMark + ")"}, "exclude:location_unrecognised"},
		{"triage description", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: "description matches an excluded phrase"}, "exclude:description"},
		{"triage unknown reason", map[string]string{"triage.backend": pipeline.ExcludeBackend, pipeline.AnnExcluded: "something unexpected"}, "exclude:other"},
		{"triage missing reason", map[string]string{"triage.backend": pipeline.ExcludeBackend}, "exclude:other"},
		{"post-triage over model reading", map[string]string{
			"triage.backend": "liquid/d1-ultra", "triage.role_fit": "mismatch_domain", "triage.role_fit.backend": "liquid/d1-ultra",
			pipeline.AnnExcluded: `excluded: company is "SecretCorp"`,
		}, "exclude:company"},
		{"post-triage over title reading", map[string]string{
			"triage.backend": pipeline.TitleBackend, "triage.seniority": "manager",
			pipeline.AnnExcluded: `excluded: title matches "SecretTitle"`,
		}, "exclude:title"},
		{"post-triage unrecognised location over model reading", map[string]string{
			"triage.backend": "liquid/d1-ultra", "triage.role_fit": "mismatch_domain",
			pipeline.AnnExcluded: "excluded: location is outside only_locations (" + config.UnrecognisedLocationMark + ")",
		}, "exclude:location_unrecognised"},
	}
	for _, c := range cases {
		r := ledger.Record{Key: "gh:a:1", Status: posting.Dropped, Annotations: c.ann}
		gotEval := eval.DropClass(r, evalRules)
		gotDigest := digest.DropClass(r, digestRules)
		if gotEval != c.want {
			t.Errorf("%s: eval.DropClass = %q, want %q", c.name, gotEval, c.want)
		}
		if gotDigest != gotEval {
			t.Errorf("%s: digest.DropClass = %q, eval.DropClass = %q (mismatch)", c.name, gotDigest, gotEval)
		}
		if strings.Contains(gotDigest, "Secret") {
			t.Errorf("%s: DropClass leaked rule value: %q", c.name, gotDigest)
		}
	}
}
