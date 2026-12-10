package main

import (
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

// An excluded posting the exclusions no longer match has one of three fates at
// the next run, and `vani prefilter` names each: it stays dropped (its board is
// no longer watched), it waits for its board's listing, or it comes back at
// once (no full listing to wait for).
func TestPrefilterNamesEachReopenFate(t *testing.T) {
	weak, err := posting.FallbackKey("Acme", "Platform Engineer", "Remote")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(k posting.Key) ledger.Record {
		return ledger.Record{Key: k, Status: posting.Dropped,
			Posting:     posting.Posting{Key: k, Company: "Acme", Title: "Platform Engineer"},
			Annotations: map[string]string{pipeline.AnnExcluded: "excluded: title matches \"platform\""}}
	}
	recs := []ledger.Record{mk("gh:watched:1"), mk("gh:gone:1"), mk(weak)}
	sc := pipeline.ReopenScope{Watched: pipeline.WatchedBy([]sources.Board{{ATS: posting.Greenhouse, Token: "watched", Company: "Acme"}})}
	sc.Defer = sc.Watched
	rep := prefilterOf(recs, pipeline.DropPolicy{OpenRouter: "d1-ultra"}, nil, sc)
	if rep.ReopenWaits != 1 || rep.ReopenStays != 1 || rep.ReopenNow != 1 || len(rep.Reopen) != 3 {
		t.Fatalf("waits %d stays %d now %d of %d", rep.ReopenWaits, rep.ReopenStays, rep.ReopenNow, len(rep.Reopen))
	}
	want := map[posting.Key]string{"gh:watched:1": fateWaits, "gh:gone:1": fateStays, weak: fateNow}
	for _, r := range rep.Reopen {
		if r.Fate != want[r.Key] {
			t.Errorf("%s: fate %q, want %q", r.Key, r.Fate, want[r.Key])
		}
	}
	var b strings.Builder
	writePrefilter(&b, rep, len(recs), true)
	for _, w := range []string{
		"3 excluded posting(s) no longer match: 1 would wait, still dropped, until their board lists them again, 1 would come back to live at once",
		"1 would stay dropped (their board is no longer watched)",
		"gh:gone:1\tPlatform Engineer\tstays dropped: its board is no longer watched",
		"gh:watched:1\tPlatform Engineer\twaits, dropped, until its board lists it",
	} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("output lacks %q:\n%s", w, b.String())
		}
	}
	if strings.Contains(b.String(), "let back") {
		t.Errorf("the report still says let back:\n%s", b.String())
	}
}

// prefilterOf respects mark protection on Live postings: marked Live postings
// matching exclusions are not counted in Dropped, ByReason, Rows, or
// Unrecognised, while remaining Live postings still run EvaluateTitle.
func TestPrefilterRespectsMarkProtectionOnLivePostings(t *testing.T) {
	cfg := config.Config{
		Exclude: config.Exclude{
			Titles:        []string{"intern"},
			OnlyLocations: []string{"United States"},
		},
		DropRules: []config.DropRule{{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9}},
		TitleSignals: config.TitleSignals{
			Read: []config.TitleRead{{Slot: "seniority", Value: "staff_plus", Match: []string{"Staff"}}},
		},
	}
	p := dropPolicy(cfg, "d1-ultra")
	mk := func(k posting.Key, title, loc string) ledger.Record {
		return ledger.Record{Key: k, Status: posting.Live, Posting: posting.Posting{Key: k, Company: "Acme", Title: title, Location: loc, Description: "jd"}}
	}
	recs := []ledger.Record{
		mk("gh:a:1", "Software Intern", "Austin, TX"),         // unmarked, excluded by title
		mk("gh:a:2", "Marked Intern", "Zzyzxville"),           // marked, excluded by title+unrecognised location -> spared!
		mk("gh:a:3", "Staff Intern", "Austin, TX"),            // marked, matches exclusion AND title rule -> dropped by title!
		mk("gh:a:4", "Software Engineer", "Zzyzxville"),       // unmarked, unrecognised location -> dropped + unrecognised
		mk("gh:a:5", "Staff Software Engineer", "Austin, TX"), // unmarked, dropped by title rule
	}
	marked := func(k posting.Key) bool { return k == "gh:a:2" || k == "gh:a:3" }
	rep := prefilterOf(recs, p, marked, pipeline.ReopenScope{})

	if rep.Live != 5 || rep.Dropped != 4 {
		t.Fatalf("live=%d dropped=%d, want 5 and 4; rows=%+v", rep.Live, rep.Dropped, rep.Rows)
	}
	if rep.Unrecognised != 1 || len(rep.UnrecognisedRows) != 1 || rep.UnrecognisedRows[0].Key != "gh:a:4" {
		t.Fatalf("unrecognised=%d rows=%+v, want only gh:a:4 (marked gh:a:2 spared)", rep.Unrecognised, rep.UnrecognisedRows)
	}
	gotByKey := map[posting.Key]string{}
	for _, r := range rep.Rows {
		gotByKey[r.Key] = r.Reason
	}
	if _, dropped := gotByKey["gh:a:2"]; dropped {
		t.Errorf("marked live posting gh:a:2 was reported dropped: %q", gotByKey["gh:a:2"])
	}
	if !strings.HasPrefix(gotByKey["gh:a:1"], "excluded: ") {
		t.Errorf("gh:a:1 reason = %q, want excluded", gotByKey["gh:a:1"])
	}
	if !strings.Contains(gotByKey["gh:a:3"], `title matched "Staff"`) {
		t.Errorf("marked gh:a:3 reason = %q, want title drop (not exclusion)", gotByKey["gh:a:3"])
	}
	if !strings.Contains(gotByKey["gh:a:5"], `title matched "Staff"`) {
		t.Errorf("gh:a:5 reason = %q, want title drop", gotByKey["gh:a:5"])
	}

	// Unreadable marks (protect always true): zero exclusion drops on Live,
	// only title drops remain.
	failClosed := func(posting.Key) bool { return true }
	repFC := prefilterOf(recs, p, failClosed, pipeline.ReopenScope{})
	if repFC.Dropped != 2 || repFC.Unrecognised != 0 {
		t.Fatalf("fail-closed: dropped=%d unrecognised=%d, want 2 title drops and 0 unrecognised; rows=%+v", repFC.Dropped, repFC.Unrecognised, repFC.Rows)
	}
	for _, r := range repFC.Rows {
		if strings.HasPrefix(r.Reason, "excluded: ") {
			t.Errorf("fail-closed dropped %s by exclusion: %q", r.Key, r.Reason)
		}
	}
}
