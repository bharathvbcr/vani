package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func prefilterPolicy() pipeline.DropPolicy {
	x := config.Exclude{
		Titles:        []string{"intern"},
		Companies:     []string{"BlockedCo"},
		Locations:     []string{"France"},
		OnlyLocations: []string{"United States"},
	}
	return pipeline.DropPolicy{Exclude: x.Match}
}

// The DropListed the adapters take notes each row it drops, with the rule, in
// the run's sample and counts, and writes the sample once when the run saves it.
// Location exclusions are deferred to post-detail triage, while title and
// company drops retain their listed location in the sample.
func TestListedDropsFeedTheSampleAndTheRunCounts(t *testing.T) {
	state := t.TempDir()
	var warn bytes.Buffer
	w := &wired{stateDir: state, warn: &warn}
	w.openPrefilterSample()
	drop := w.listedDrops(prefilterPolicy())
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Intern", Location: "Austin, TX", Remote: true}) {
				t.Error("an excluded title was not dropped")
			}
			if !drop(posting.Posting{ATS: posting.Workday, Company: "BlockedCo", Title: "Engineer", Location: "Paris, France"}) {
				t.Error("an excluded company was not dropped")
			}
			if drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Paris, France"}) {
				t.Error("a location-only exclusion must be deferred to post-detail triage")
			}
			if drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Zzyzxville", Remote: true}) {
				t.Error("an unrecognised location must be deferred to post-detail triage")
			}
			if drop(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Engineer", Location: "Austin, TX"}) {
				t.Error("a posting no rule matches was dropped")
			}
		}()
	}
	wg.Wait()
	w.mu.Lock()
	counts := w.prefilterRulesLocked()
	w.mu.Unlock()
	if counts["exclude_title"] != 4 || counts["exclude_company"] != 4 || len(counts) != 2 {
		t.Errorf("counts = %v", counts)
	}
	path := filepath.Join(state, "audit", "prefilter-sample.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the sample was written before the run saved it: %v", err)
	}
	w.savePrefilterSample()
	s, err := pipeline.LoadPrefilterSample(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	rows, seen := s.Week(eval.WeekSeed(now()))
	if len(rows) != 2 || seen != 8 {
		t.Fatalf("rows %d seen %d, want the two distinct rows of 8 reports: %+v", len(rows), seen, rows)
	}
	got := map[string]pipeline.PrefilterRow{}
	for _, r := range rows {
		got[r.Rule+"|"+r.Title+"|"+r.Location] = r
	}
	internRow, okIntern := got["exclude_title|Software Intern|Austin, TX"]
	_, okCompany := got["exclude_company|Engineer|Paris, France"]
	if !okIntern || !internRow.Remote || !okCompany {
		t.Errorf("rows = %+v", got)
	}
	// A second run adds to the file and does not repeat a row.
	w2 := &wired{stateDir: state, warn: &warn}
	w2.openPrefilterSample()
	w2.listedDrops(prefilterPolicy())(posting.Posting{ATS: posting.Workday, Company: "Acme", Title: "Software Intern", Location: "Austin, TX", Remote: true})
	w2.savePrefilterSample()
	s, _ = pipeline.LoadPrefilterSample(path, 50)
	if rows, seen := s.Week(eval.WeekSeed(now())); len(rows) != 2 || seen != 9 {
		t.Errorf("after a second run rows %d seen %d", len(rows), seen)
	}
}

// A sample that cannot be read is said and left alone, and the run still
// drops and counts.
func TestListedDropsWithAnUnreadableSampleStillDropAndLeaveTheFile(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, "audit", "prefilter-sample.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"v":7}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var warn bytes.Buffer
	w := &wired{stateDir: state, warn: &warn}
	w.openPrefilterSample()
	if !w.listedDrops(prefilterPolicy())(posting.Posting{ATS: posting.Workday, Title: "Intern"}) {
		t.Error("an unreadable sample stopped the drop")
	}
	w.savePrefilterSample()
	if b, _ := os.ReadFile(path); string(b) != `{"v":7}` {
		t.Errorf("the unreadable file was overwritten: %q", b)
	}
	if !strings.Contains(warn.String(), "prefilter sample not kept") {
		t.Errorf("no warning:\n%s", warn.String())
	}
	w.mu.Lock()
	counts := w.prefilterRulesLocked()
	w.mu.Unlock()
	if counts["exclude_title"] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

// No exclusions, no listing drop: the adapters see nil, as before, and a run
// with no state dir records nothing but still counts.
func TestListedDropsNilWithoutAPolicyAndNoStateDirKeepsNothing(t *testing.T) {
	w := &wired{warn: &bytes.Buffer{}}
	w.openPrefilterSample()
	if w.listedDrops(pipeline.DropPolicy{}) != nil {
		t.Error("a policy with no rules must give the adapters nil")
	}
	if !w.listedDrops(prefilterPolicy())(posting.Posting{Title: "Intern"}) {
		t.Error("no drop")
	}
	w.savePrefilterSample() // nothing to write, nowhere to write it: no panic, no file
	var nilRun wired
	nilRun.notePrefilter(posting.Posting{Title: "x"}, "exclude_title") // before openPrefilterSample: ignored
}

// The production listing opens the sample, and a run that reads no board still
// saves nothing and leaves an existing file alone.
func TestReadBoardsOpensAndSavesThePrefilterSample(t *testing.T) {
	l := newTestLedger(t)
	cfg := config.Default()
	cfg.Watchlist = nil
	d, err := egress.New(egress.Config{AllowedHosts: []string{"boards.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	w := &wired{cfg: cfg, stateDir: state, led: l, warn: &bytes.Buffer{}, live: &liveNote{}}
	if _, err := w.readBoards(t.Context(), d, prefilterPolicy(), nil); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	opened := w.prefilter != nil && w.prefilter.sample != nil
	w.mu.Unlock()
	if !opened {
		t.Error("readBoards did not open the prefilter sample")
	}
	if _, err := os.Stat(filepath.Join(state, "audit", "prefilter-sample.json")); !os.IsNotExist(err) {
		t.Errorf("a run that dropped nothing wrote a sample: %v", err)
	}
}

// Listing-time prefiltering must never drop on exclude.locations or
// exclude.only_locations (including unrecognised places and Remote=true), while
// post-detail EvaluatePosting still enforces those location rules on the full
// posting payload.
func TestListedDropsDeferAllLocationExclusionsToPostDetailTriage(t *testing.T) {
	x := config.Exclude{
		Locations:     []string{"France", "remote"},
		OnlyLocations: []string{"United States"},
	}
	pol := pipeline.DropPolicy{Exclude: x.Match}
	plain := pol.ListedDrops()
	var recorded []string
	recDrop := pol.ListedDropsRecorded(func(p posting.Posting, rule string) {
		recorded = append(recorded, p.Title+"="+rule)
	})
	cases := []struct {
		name     string
		post     posting.Posting
		wantRule string
	}{
		{"excluded location", posting.Posting{Title: "Engineer", Location: "Paris, France"}, "exclude_location"},
		{"outside only_locations", posting.Posting{Title: "Engineer", Location: "Berlin, Germany"}, "exclude_location"},
		{"unrecognised location", posting.Posting{Title: "Engineer", Location: "Zzyzxville"}, "exclude_location_unrecognised"},
		{"remote excluded", posting.Posting{Title: "Engineer", Remote: true}, "exclude_location"},
		{"remote abroad", posting.Posting{Title: "Engineer", Location: "Remote - India", Remote: true}, "exclude_location"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if plain(tc.post) {
				t.Errorf("ListedDrops(%+v) = true, want false", tc.post)
			}
			if recDrop(tc.post) {
				t.Errorf("ListedDropsRecorded(%+v) = true, want false", tc.post)
			}
			_, reason, dropped := pol.EvaluatePosting(tc.post)
			if !dropped {
				t.Fatalf("post-detail EvaluatePosting(%+v) = false, want true", tc.post)
			}
			if got := pipeline.PrefilterRule(reason); got != tc.wantRule {
				t.Errorf("post-detail rule(%q) = %q, want %q", reason, got, tc.wantRule)
			}
		})
	}
	if len(recorded) != 0 {
		t.Errorf("location-only rules recorded listing drops: %v", recorded)
	}
}
