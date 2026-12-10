package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// prefilterOf must agree with ApplyExclusions and Runner.Advance on protected
// Live postings: marked ones and all Live postings under unreadable marks skip
// exclusion drops while still reporting title drops, and already-excluded
// postings are not falsely reopened.
func TestPrefilterOfSparesProtectedLivePostings(t *testing.T) {
	kMarked := posting.Key("gh:acme:1")
	kUnmarked := posting.Key("gh:acme:2")
	kMarkedTitleDrop := posting.Key("gh:acme:3")
	kExcluded := posting.Key("gh:acme:4")

	recs := []ledger.Record{
		{Key: kMarked, Status: posting.Live, Posting: posting.Posting{Key: kMarked, Title: "Software Engineer Intern"}},
		{Key: kUnmarked, Status: posting.Live, Posting: posting.Posting{Key: kUnmarked, Title: "Data Engineer Intern"}},
		{Key: kMarkedTitleDrop, Status: posting.Live, Posting: posting.Posting{Key: kMarkedTitleDrop, Title: "Staff Intern"}},
		{Key: kExcluded, Status: posting.Dropped, Annotations: map[string]string{pipeline.AnnExcluded: `excluded: title matches "Intern"`},
			Posting: posting.Posting{Key: kExcluded, Title: "Product Intern"}},
	}

	cfg := config.Default()
	cfg.Exclude = config.Exclude{Titles: []string{"Intern"}}
	cfg.DropRules = []config.DropRule{{Slot: "seniority", Values: []string{"staff_plus"}, MinOpenRouterProb: 0.9}}
	cfg.TitleSignals.Read = []config.TitleRead{{Slot: "seniority", Value: "staff_plus", Match: []string{"Staff"}}}
	p := dropPolicy(cfg, cfg.Decide.DecisionName())

	protect := func(k posting.Key) bool { return k == kMarked || k == kMarkedTitleDrop }
	rep := prefilterOf(recs, p, protect, pipeline.ReopenScope{})

	// kMarked is spared; kUnmarked drops by exclusion; kMarkedTitleDrop drops by title.
	if rep.Live != 3 || rep.Dropped != 2 || len(rep.Rows) != 2 {
		t.Fatalf("marked prefilterOf: live=%d dropped=%d rows=%+v", rep.Live, rep.Dropped, rep.Rows)
	}
	if rep.Rows[0].Key != kUnmarked || !strings.HasPrefix(rep.Rows[0].Reason, "excluded: ") {
		t.Errorf("row 0 = %+v, want unmarked exclusion drop", rep.Rows[0])
	}
	if rep.Rows[1].Key != kMarkedTitleDrop || !strings.HasPrefix(rep.Rows[1].Reason, "slot ") {
		t.Errorf("row 1 = %+v, want marked title drop", rep.Rows[1])
	}
	if len(rep.Reopen) != 0 {
		t.Errorf("unexpected reopen: %+v", rep.Reopen)
	}

	// Unreadable marks (fail-open protect returning true for all keys) spares
	// all exclusion drops on Live postings, still reports title drops, and does
	// not falsely reopen already-excluded postings.
	failOpen := func(posting.Key) bool { return true }
	repFO := prefilterOf(recs, p, failOpen, pipeline.ReopenScope{})
	if repFO.Live != 3 || repFO.Dropped != 1 || len(repFO.Rows) != 1 || repFO.Rows[0].Key != kMarkedTitleDrop {
		t.Fatalf("fail-open prefilterOf: live=%d dropped=%d rows=%+v", repFO.Live, repFO.Dropped, repFO.Rows)
	}
	if len(repFO.Reopen) != 0 {
		t.Errorf("fail-open prefilterOf falsely reopened excluded postings: %+v", repFO.Reopen)
	}
}

// runOnce spares marked Live postings from exclusion drops across ApplyExclusions
// and Runner.Advance, while still dropping unmarked ones with AnnExcluded; and
// when marks are unreadable, spares all Live postings.
func TestRunOnceSparesMarkedAndUnreadableMarksLivePostings(t *testing.T) {
	cfg := charConfig(t)
	cfg.Exclude = config.Exclude{Titles: []string{"Intern"}}

	t.Run("marked", func(t *testing.T) {
		w, warn := openWired(t, cfg)
		kMarked := posting.Key("gh:acme:1")
		kUnmarked := posting.Key("gh:acme:2")
		for _, p := range []posting.Posting{
			{Key: kMarked, ATS: posting.Greenhouse, Company: "Acme", Title: "Software Engineer Intern"},
			{Key: kUnmarked, ATS: posting.Greenhouse, Company: "Acme", Title: "Data Engineer Intern"},
		} {
			if err := w.led.Append(context.Background(), ledger.Event{V: 1, At: time.Now(), Key: p.Key, Status: posting.Live, Reason: "new", Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), kMarked, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}

		if err := w.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v\n%s", err, warn.String())
		}
		gotMarked, ok := w.led.Get(kMarked)
		if !ok || pipeline.Excluded(gotMarked) || gotMarked.Status == posting.Dropped {
			t.Fatalf("marked posting dropped by exclusion: %+v", gotMarked)
		}
		gotUnmarked, ok := w.led.Get(kUnmarked)
		if !ok || !pipeline.Excluded(gotUnmarked) {
			t.Fatalf("unmarked posting not excluded: %+v", gotUnmarked)
		}
	})

	t.Run("unreadable_marks", func(t *testing.T) {
		w, warn := openWired(t, cfg)
		k := posting.Key("gh:acme:1")
		p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Software Engineer Intern"}
		if err := w.led.Append(context.Background(), ledger.Event{V: 1, At: time.Now(), Key: k, Status: posting.Live, Reason: "new", Posting: &p}); err != nil {
			t.Fatal(err)
		}
		// Corrupt marks file so marks.ReadMarks fails and protectMarked fails open.
		if err := os.MkdirAll(marks.Dir(w.stateDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(marks.Dir(w.stateDir), "marks.jsonl"), []byte("{corrupt\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v\n%s", err, warn.String())
		}
		got, ok := w.led.Get(k)
		if !ok || pipeline.Excluded(got) || got.Status == posting.Dropped {
			t.Fatalf("unreadable marks let exclusion drop posting: %+v", got)
		}
		if !strings.Contains(warn.String(), "marks unreadable") {
			t.Errorf("expected unreadable marks warning, got:\n%s", warn.String())
		}
	})
}

// pollInbox attaches mark protection to runner.Policy before Advance, sparing
// marked Live postings and all Live postings when marks are unreadable.
func TestPollInboxSparesMarkedAndUnreadableMarksLivePostings(t *testing.T) {
	cfg := charConfig(t)
	cfg.Exclude = config.Exclude{Titles: []string{"Intern"}}

	t.Run("marked", func(t *testing.T) {
		w, warn := openWired(t, cfg)
		spoolBatch(t, w.stateDir, "careers-acme-com", "Software Engineer Intern", "Data Engineer Intern")
		// Pre-compute the key of the first spooled job by draining into a peek or
		// marking after knowing the fallback key: use a first dry-run-free inbox
		// key derivation by running drain on a separate wired? Simpler: pre-seed
		// the mark for the exact key inbox.Fold produces.
		// Even simpler: drain once without backend? Let's derive via a throwaway ledger.
		tmpW, _ := openWired(t, cfg)
		spoolBatch(t, tmpW.stateDir, "careers-acme-com", "Software Engineer Intern", "Data Engineer Intern")
		res, err := drainInbox(context.Background(), tmpW.led, tmpW.stateDir, nil)
		if err != nil || len(res.Live) != 2 {
			t.Fatalf("key probe: res=%+v err=%v", res, err)
		}
		var kMarked, kUnmarked posting.Key
		for _, k := range res.Live {
			r, _ := tmpW.led.Get(k)
			if r.Posting.Title == "Software Engineer Intern" {
				kMarked = k
			} else {
				kUnmarked = k
			}
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), kMarked, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}

		if err := w.pollInbox(context.Background()); err != nil {
			t.Fatalf("pollInbox: %v\n%s", err, warn.String())
		}
		gotMarked, ok := w.led.Get(kMarked)
		if !ok || pipeline.Excluded(gotMarked) || gotMarked.Status == posting.Dropped {
			t.Fatalf("pollInbox dropped marked posting by exclusion: %+v", gotMarked)
		}
		gotUnmarked, ok := w.led.Get(kUnmarked)
		if !ok || !pipeline.Excluded(gotUnmarked) {
			t.Fatalf("pollInbox did not exclude unmarked posting: %+v", gotUnmarked)
		}
	})

	t.Run("unreadable_marks", func(t *testing.T) {
		w, warn := openWired(t, cfg)
		spoolBatch(t, w.stateDir, "careers-acme-com", "Software Engineer Intern")
		if err := os.MkdirAll(marks.Dir(w.stateDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(marks.Dir(w.stateDir), "marks.jsonl"), []byte("{corrupt\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.pollInbox(context.Background()); err != nil {
			t.Fatalf("pollInbox: %v\n%s", err, warn.String())
		}
		recs := w.led.All()
		if len(recs) != 1 || pipeline.Excluded(recs[0]) || recs[0].Status == posting.Dropped {
			t.Fatalf("pollInbox with unreadable marks excluded posting: %+v", recs)
		}
		if !strings.Contains(warn.String(), "marks unreadable") {
			t.Errorf("expected unreadable marks warning, got:\n%s", warn.String())
		}
	})
}
