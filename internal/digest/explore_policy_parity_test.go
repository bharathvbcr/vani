package digest

import (
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jobinsight"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestExploreExcludesHardExcludedDrops(t *testing.T) {
	t0 := day.Add(-24 * time.Hour)
	applyExcl := ledger.Record{
		Key:       "gh:co:excl-apply",
		Status:    posting.Dropped,
		FirstSeen: t0,
		LastEvent: t0,
		Posting:   posting.Posting{Key: "gh:co:excl-apply", Title: "Staff Intern", Company: "Co", URL: "https://example.com/1", PostedAt: t0},
		Annotations: map[string]string{
			pipeline.AnnExcluded: `excluded: title matches "Intern"`,
		},
	}
	triageExcl := ledger.Record{
		Key:       "gh:co:excl-triage",
		Status:    posting.Dropped,
		FirstSeen: t0,
		LastEvent: t0,
		Posting:   posting.Posting{Key: "gh:co:excl-triage", Title: "London Engineer", Company: "Co", URL: "https://example.com/2", PostedAt: t0},
		Annotations: map[string]string{
			"triage.backend":     pipeline.ExcludeBackend,
			pipeline.AnnExcluded: `excluded: location is outside only_locations ("London")`,
		},
	}
	titleDrop := ledger.Record{
		Key:       "gh:co:title-drop",
		Status:    posting.Dropped,
		FirstSeen: t0,
		LastEvent: t0,
		Posting:   posting.Posting{Key: "gh:co:title-drop", Title: "Account Executive", Company: "Co", URL: "https://example.com/3", PostedAt: t0},
		Annotations: map[string]string{
			"triage.backend":  pipeline.TitleBackend,
			"triage.role_fit": "mismatch_domain",
		},
	}
	recs := []ledger.Record{applyExcl, triageExcl, titleDrop}
	_, _, shown := RenderShown(recs, nil, day, Counts{}, Options{ExploreDropped: 10, RankContext: &jobinsight.RankContext{DropRules: rules}})
	var gotKeys []posting.Key
	for _, s := range shown {
		if s.Section == SectionExplore && s.Source == ExploreSourceDropped {
			gotKeys = append(gotKeys, s.Key)
		}
	}
	if len(gotKeys) != 1 || gotKeys[0] != titleDrop.Key {
		t.Fatalf("explore:dropped = %v, want only [%s] (hard-excluded drops must not enter explore:dropped)", gotKeys, titleDrop.Key)
	}
}

func TestDropClassParityWithEval(t *testing.T) {
	evalRules := make([]eval.DropRule, len(rules))
	for i, r := range rules {
		evalRules[i] = eval.DropRule{Slot: r.Slot, Values: r.Values}
	}
	mk := func(ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:         "gh:co:1",
			Status:      posting.Dropped,
			Annotations: ann,
		}
	}
	cases := []struct {
		name string
		rec  ledger.Record
		want string
	}{
		{
			name: "ApplyExclusions title without triage.backend",
			rec:  mk(map[string]string{pipeline.AnnExcluded: `excluded: title matches "Intern"`}),
			want: "exclude:title",
		},
		{
			name: "ApplyExclusions company with prior model readings",
			rec: mk(map[string]string{
				"triage.backend":     "liquid/d1-ultra",
				"triage.role_fit":    "mismatch_domain",
				pipeline.AnnExcluded: `excluded: company is "SecretCorp"`,
			}),
			want: "exclude:company",
		},
		{
			name: "EvaluatePostingProtected location",
			rec: mk(map[string]string{
				"triage.backend":     pipeline.ExcludeBackend,
				pipeline.AnnExcluded: `excluded: location is outside only_locations ("Berlin")`,
			}),
			want: "exclude:location",
		},
		{
			name: "EvaluatePostingProtected unrecognised location",
			rec: mk(map[string]string{
				"triage.backend":     pipeline.ExcludeBackend,
				pipeline.AnnExcluded: `excluded: location is outside only_locations ("Zzyzxville") (` + eval.UnrecognisedLocationMark + `)`,
			}),
			want: "exclude:location_unrecognised",
		},
		{
			name: "ApplyExclusions description",
			rec:  mk(map[string]string{pipeline.AnnExcluded: `excluded: description matches "clearance"`}),
			want: "exclude:description",
		},
		{
			name: "ApplyExclusions unknown field",
			rec:  mk(map[string]string{pipeline.AnnExcluded: `excluded: something else`}),
			want: "exclude:other",
		},
		{
			name: "title drop",
			rec:  dropped("gh:co:2", pipeline.TitleBackend, "role_fit", "mismatch_domain"),
			want: "title:role_fit",
		},
		{
			name: "model drop",
			rec:  dropped("gh:co:3", "liquid/d1-ultra", "seniority", "staff_plus"),
			want: "model:seniority",
		},
		{
			name: "unknown backend",
			rec:  dropped("gh:co:4", "", "seniority", "manager"),
			want: "unknown:seniority",
		},
		{
			name: "non-dropped",
			rec:  rec("gh:co:5", posting.Digested, "Kept", fit("mismatch_domain")),
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotDigest := DropClass(tc.rec, rules)
			gotEval := eval.DropClass(tc.rec, evalRules)
			if gotDigest != tc.want {
				t.Errorf("digest.DropClass = %q, want %q", gotDigest, tc.want)
			}
			if gotDigest != gotEval {
				t.Errorf("digest.DropClass = %q != eval.DropClass = %q", gotDigest, gotEval)
			}
			for _, secret := range []string{"Intern", "SecretCorp", "Berlin", "Zzyzxville", "clearance", "mismatch_domain", "staff_plus"} {
				if strings.Contains(gotDigest, secret) {
					t.Errorf("digest.DropClass %q leaked rule value %q", gotDigest, secret)
				}
			}
		})
	}
}

func TestAgeNeutralExemptsUndatedInTopOpenAndExplore(t *testing.T) {
	old := day.Add(-45 * 24 * time.Hour)
	annOpen := func() map[string]string {
		return map[string]string{
			ledger.AnnRank: "80", ledger.AnnCoverage: "80",
			"triage.role_fit": "strong_fit", "triage.role_fit.reading": "answered", "triage.role_fit.p": "0.95",
		}
	}
	annDrop := func() map[string]string {
		return map[string]string{
			"triage.backend":  pipeline.TitleBackend,
			"triage.role_fit": "mismatch_domain",
		}
	}
	mk := func(key string, st posting.Status, company string, postedAt time.Time, ann map[string]string) ledger.Record {
		return ledger.Record{
			Key:         posting.Key(key),
			Status:      st,
			FirstSeen:   old,
			LastEvent:   old,
			Posting:     posting.Posting{Key: posting.Key(key), Title: "Software Engineer", Company: company, URL: "https://example.com/" + key, PostedAt: postedAt},
			Annotations: ann,
		}
	}

	undatedNeutralTop := mk("gh:google:1", posting.Digested, "Google", time.Time{}, annOpen())
	undatedNeutralFold := mk("gh:google:2", posting.Digested, "Google", time.Time{}, annOpen())
	datedNeutral := mk("gh:google:3", posting.Digested, "Google", old, annOpen())
	undatedPlain := mk("gh:acme:1", posting.Digested, "Acme", time.Time{}, annOpen())
	undatedNeutralDrop := mk("gh:google:4", posting.Dropped, "Google", time.Time{}, annDrop())
	datedNeutralDrop := mk("gh:google:5", posting.Dropped, "Google", old, annDrop())
	undatedPlainDrop := mk("gh:acme:2", posting.Dropped, "Acme", time.Time{}, annDrop())

	recs := []ledger.Record{
		undatedNeutralTop,
		undatedNeutralFold,
		datedNeutral,
		undatedPlain,
		undatedNeutralDrop,
		datedNeutralDrop,
		undatedPlainDrop,
	}
	opts := Options{
		RankContext:      &jobinsight.RankContext{AgeNeutral: jobinsight.AgeNeutralSet([]string{"Google"}), DropRules: rules},
		TopOpen:          1,
		ExploreBelowFold: 5,
		ExploreDropped:   5,
	}
	_, _, shown := RenderShown(recs, nil, day, Counts{}, opts)

	var topKeys, foldKeys, dropKeys []posting.Key
	for _, s := range shown {
		switch {
		case s.Section == SectionTopOpen:
			topKeys = append(topKeys, s.Key)
		case s.Section == SectionExplore && s.Source == ExploreSourceBelowFold:
			foldKeys = append(foldKeys, s.Key)
		case s.Section == SectionExplore && s.Source == ExploreSourceDropped:
			dropKeys = append(dropKeys, s.Key)
		}
	}
	if len(topKeys) != 1 || (topKeys[0] != undatedNeutralTop.Key && topKeys[0] != undatedNeutralFold.Key) {
		t.Errorf("Top open = %v, want 1 undated AgeNeutral role", topKeys)
	}
	if len(foldKeys) != 1 || (foldKeys[0] != undatedNeutralTop.Key && foldKeys[0] != undatedNeutralFold.Key) {
		t.Errorf("explore:below_fold = %v, want remaining 1 undated AgeNeutral role", foldKeys)
	}
	if len(dropKeys) != 1 || dropKeys[0] != undatedNeutralDrop.Key {
		t.Errorf("explore:dropped = %v, want only [%s]", dropKeys, undatedNeutralDrop.Key)
	}
}

func TestExploreExcludesAbsentDroppedPostings(t *testing.T) {
	t0 := day.Add(-24 * time.Hour)
	mkDrop := func(key string) ledger.Record {
		return ledger.Record{
			Key:       posting.Key(key),
			Status:    posting.Dropped,
			FirstSeen: t0,
			LastEvent: t0,
			Posting:   posting.Posting{Key: posting.Key(key), Title: "Account Executive", Company: "Co", URL: "https://example.com/" + key, PostedAt: t0},
			Annotations: map[string]string{
				"triage.backend":  pipeline.TitleBackend,
				"triage.role_fit": "mismatch_domain",
			},
		}
	}
	closedDrop := mkDrop("gh:co:closed-drop")
	liveDrop := mkDrop("gh:co:live-drop")

	_, _, shown := RenderShown([]ledger.Record{closedDrop, liveDrop}, nil, day, Counts{}, Options{
		ExploreDropped: 10,
		RankContext:    &jobinsight.RankContext{DropRules: rules},
		AbsentDropped:  map[posting.Key]bool{closedDrop.Key: true},
	})
	var gotKeys []posting.Key
	for _, s := range shown {
		if s.Section == SectionExplore && s.Source == ExploreSourceDropped {
			gotKeys = append(gotKeys, s.Key)
		}
	}
	if len(gotKeys) != 1 || gotKeys[0] != liveDrop.Key {
		t.Fatalf("explore:dropped = %v, want only [%s] (closed dropped roles must be excluded)", gotKeys, liveDrop.Key)
	}
}
