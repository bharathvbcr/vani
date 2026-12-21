package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
)

func TestPrefilterOfProtectsMarkedLivePostings(t *testing.T) {
	cfg := config.Config{
		DropRules:    []config.DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
		TitleSignals: config.TitleSignals{Read: []config.TitleRead{{Slot: "seniority", Value: "manager", Match: []string{"Manager"}}}},
		Exclude:      config.Exclude{OnlyLocations: []string{"United States"}},
	}
	p := dropPolicy(cfg, "d1-ultra")

	const (
		unmarkedLive  = posting.Key("gh:acme:1")
		markedLive    = posting.Key("gh:acme:2")
		markedBoth    = posting.Key("gh:acme:3")
		unmarkedKept  = posting.Key("gh:acme:4")
		markedKept    = posting.Key("gh:acme:5")
		unrecognisedL = "Zzyzx, Nowhere"
	)
	rfAnn := map[string]string{
		ledger.AnnTriagePrefix + "role_fit":                                 "strong_fit",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixReading: "answered",
		ledger.AnnTriagePrefix + "role_fit" + ledger.AnnTriageSuffixBackend: "d1-ultra",
	}
	recs := []ledger.Record{
		{Key: unmarkedLive, Status: posting.Live, Posting: posting.Posting{Key: unmarkedLive, Title: "Software Engineer", Location: unrecognisedL}},
		{Key: markedLive, Status: posting.Live, Posting: posting.Posting{Key: markedLive, Title: "Software Engineer", Location: unrecognisedL}},
		{Key: markedBoth, Status: posting.Live, Posting: posting.Posting{Key: markedBoth, Title: "Engineering Manager", Location: unrecognisedL}},
		{Key: unmarkedKept, Status: posting.Explained, Posting: posting.Posting{Key: unmarkedKept, Title: "Backend Engineer", Location: unrecognisedL}, Annotations: rfAnn},
		{Key: markedKept, Status: posting.Explained, Posting: posting.Posting{Key: markedKept, Title: "Frontend Engineer", Location: unrecognisedL}, Annotations: rfAnn},
	}

	protect := func(k posting.Key) bool { return k == markedLive || k == markedBoth || k == markedKept }
	rep := prefilterOf(recs, p, protect, pipeline.ReopenScope{}, nil)

	if rep.Live != 3 {
		t.Fatalf("rep.Live = %d, want 3", rep.Live)
	}
	// unmarkedLive drops by exclusion, markedBoth drops by title rule; markedLive is spared.
	if rep.Dropped != 2 || len(rep.Rows) != 2 {
		t.Fatalf("rep.Dropped=%d rows=%+v, want 2 (unmarkedLive + markedBoth)", rep.Dropped, rep.Rows)
	}
	for _, row := range rep.Rows {
		if row.Key == markedLive {
			t.Errorf("markedLive unexpectedly appeared in rep.Rows: %+v", row)
		}
		if row.Key == markedBoth && strings.HasPrefix(row.Reason, "excluded:") {
			t.Errorf("markedBoth dropped by exclusion instead of title rule: %+v", row)
		}
	}
	// Only unmarkedKept is in rep.Kept; markedKept is protected.
	if len(rep.Kept) != 1 || rep.Kept[0].Key != unmarkedKept {
		t.Fatalf("rep.Kept = %+v, want only unmarkedKept", rep.Kept)
	}
	// Unrecognised counts only unmarkedLive and unmarkedKept (not markedLive, not markedBoth, not markedKept).
	if rep.Unrecognised != 2 || len(rep.UnrecognisedRows) != 2 {
		t.Fatalf("rep.Unrecognised=%d rows=%+v, want 2", rep.Unrecognised, rep.UnrecognisedRows)
	}
	for _, row := range rep.UnrecognisedRows {
		if row.Key == markedLive || row.Key == markedBoth || row.Key == markedKept {
			t.Errorf("protected key %s unexpectedly in UnrecognisedRows", row.Key)
		}
	}
	// Precision reporting for already-read non-Live postings stays intact.
	if rep.Read != 2 || rep.RoleFit["strong_fit"] != 2 || len(rep.Fits) != 2 {
		t.Errorf("precision reporting changed: Read=%d RoleFit=%v Fits=%+v", rep.Read, rep.RoleFit, rep.Fits)
	}

	// Fail-open protect (all keys true): only title-rule drop remains for Live postings,
	// no kept drops, and zero unrecognised location drops.
	failOpen := prefilterOf(recs, p, func(posting.Key) bool { return true }, pipeline.ReopenScope{}, nil)
	if failOpen.Dropped != 1 || len(failOpen.Rows) != 1 || failOpen.Rows[0].Key != markedBoth {
		t.Errorf("fail-open Dropped=%d Rows=%+v, want only markedBoth title drop", failOpen.Dropped, failOpen.Rows)
	}
	if len(failOpen.Kept) != 0 || failOpen.Unrecognised != 0 || len(failOpen.UnrecognisedRows) != 0 {
		t.Errorf("fail-open Kept=%+v Unrecognised=%d", failOpen.Kept, failOpen.Unrecognised)
	}
}

func markProtectConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := charConfig(t)
	cfg.AdvancePerRun = 10
	cfg.Exclude = config.Exclude{Titles: []string{"intern"}}
	cfg.DropRules = []config.DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}}
	cfg.TitleSignals = config.TitleSignals{
		Read: []config.TitleRead{{Slot: "seniority", Value: "manager", Match: []string{"Manager"}}},
	}
	return cfg
}

func TestRunOnceProtectsMarkedAndUnreadableMarks(t *testing.T) {
	t.Run("marked Live postings skip exclusions in runOnce while title rules still drop", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		unmarkedKey := posting.Key("gh:acme:1")
		markedKey := posting.Key("gh:acme:2")
		markedBothKey := posting.Key("gh:acme:3")
		for _, item := range []struct {
			key   posting.Key
			title string
		}{
			{unmarkedKey, "Software Engineer Intern"},
			{markedKey, "Backend Engineer Intern"},
			{markedBothKey, "Engineering Intern Manager"},
		} {
			p := posting.Posting{Key: item.key, ATS: posting.Greenhouse, Company: "Acme", Title: item.title, Location: "Austin, TX"}
			if err := w.led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: p.Key, Status: posting.Live, Reason: "new", Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedKey, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedBothKey, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}

		if err := w.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v\n%s", err, warn.String())
		}

		unmarked, _ := w.led.Get(unmarkedKey)
		if !pipeline.Excluded(unmarked) {
			t.Errorf("unmarked posting should be dropped with AnnExcluded, got status=%s ann=%v", unmarked.Status, unmarked.Annotations)
		}
		marked, _ := w.led.Get(markedKey)
		if pipeline.Excluded(marked) || marked.Annotations[pipeline.AnnExcluded] != "" || marked.Status == posting.Dropped {
			t.Errorf("marked exclusion-only posting was dropped: status=%s ann=%v", marked.Status, marked.Annotations)
		}
		both, _ := w.led.Get(markedBothKey)
		if both.Status != posting.Dropped || pipeline.Excluded(both) || both.Annotations["triage.backend"] != pipeline.TitleBackend {
			t.Errorf("marked exclusion+title posting: status=%s ann=%v, want Dropped via TitleBackend without AnnExcluded", both.Status, both.Annotations)
		}
	})

	t.Run("unreadable marks directory fails open in runOnce while title rules still drop", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		exclOnlyKey := posting.Key("gh:acme:1")
		bothKey := posting.Key("gh:acme:2")
		for _, item := range []struct {
			key   posting.Key
			title string
		}{
			{exclOnlyKey, "Software Engineer Intern"},
			{bothKey, "Engineering Intern Manager"},
		} {
			p := posting.Posting{Key: item.key, ATS: posting.Greenhouse, Company: "Acme", Title: item.title, Location: "Austin, TX"}
			if err := w.led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: p.Key, Status: posting.Live, Reason: "new", Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		// Place a regular file at marks.Dir so marks.ReadMarks fails reliably under any UID.
		if err := os.WriteFile(marks.Dir(w.stateDir), []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.runOnce(context.Background()); err != nil {
			t.Fatalf("runOnce: %v\n%s", err, warn.String())
		}
		if !strings.Contains(warn.String(), "marks unreadable") {
			t.Errorf("expected unreadable marks warning, got:\n%s", warn.String())
		}
		for _, r := range w.led.All() {
			if pipeline.Excluded(r) || r.Annotations[pipeline.AnnExcluded] != "" {
				t.Errorf("%s dropped with AnnExcluded despite unreadable marks: %v", r.Key, r.Annotations)
			}
		}
		exclOnly, _ := w.led.Get(exclOnlyKey)
		if exclOnly.Status == posting.Dropped {
			t.Errorf("exclOnly dropped under unreadable marks: status=%s ann=%v", exclOnly.Status, exclOnly.Annotations)
		}
		both, _ := w.led.Get(bothKey)
		if both.Status != posting.Dropped || both.Annotations["triage.backend"] != pipeline.TitleBackend {
			t.Errorf("both: status=%s ann=%v, want Dropped via TitleBackend", both.Status, both.Annotations)
		}
	})
}

func TestPollInboxProtectsMarkedAndUnreadableMarks(t *testing.T) {
	spoolJobs := func(t *testing.T, stateDir string, jobs []inbox.Job) {
		t.Helper()
		if _, err := inbox.Write(stateDir+"/"+inbox.Dir, inbox.Batch{Token: "careers-acme-com", Company: "Acme", Jobs: jobs}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("marked posting skips exclusion in pollInbox", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		markedURL := "https://careers.acme.com/jobs/marked-intern"
		unmarkedURL := "https://careers.acme.com/jobs/unmarked-intern"
		markedBothURL := "https://careers.acme.com/jobs/marked-intern-mgr"

		markedKey, err := posting.PageKey("careers-acme-com", markedURL)
		if err != nil {
			t.Fatal(err)
		}
		unmarkedKey, err := posting.PageKey("careers-acme-com", unmarkedURL)
		if err != nil {
			t.Fatal(err)
		}
		markedBothKey, err := posting.PageKey("careers-acme-com", markedBothURL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedKey, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedBothKey, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}

		spoolJobs(t, w.stateDir, []inbox.Job{
			{Title: "Software Engineer Intern", Company: "Acme", Location: "Remote", URL: markedURL},
			{Title: "Data Engineer Intern", Company: "Acme", Location: "Remote", URL: unmarkedURL},
			{Title: "Engineering Intern Manager", Company: "Acme", Location: "Remote", URL: markedBothURL},
		})
		if err := w.pollInbox(context.Background()); err != nil {
			t.Fatalf("pollInbox: %v\n%s", err, warn.String())
		}

		marked, ok := w.led.Get(markedKey)
		if !ok || pipeline.Excluded(marked) || marked.Annotations[pipeline.AnnExcluded] != "" || marked.Status == posting.Dropped {
			t.Errorf("marked inbox posting dropped: ok=%v status=%s ann=%v", ok, marked.Status, marked.Annotations)
		}
		unmarked, ok := w.led.Get(unmarkedKey)
		if !ok || !pipeline.Excluded(unmarked) {
			t.Errorf("unmarked excluded inbox posting not dropped with AnnExcluded: ok=%v status=%s ann=%v", ok, unmarked.Status, unmarked.Annotations)
		}
		both, ok := w.led.Get(markedBothKey)
		if !ok || both.Status != posting.Dropped || pipeline.Excluded(both) || both.Annotations["triage.backend"] != pipeline.TitleBackend {
			t.Errorf("marked exclusion+title inbox posting: ok=%v status=%s ann=%v", ok, both.Status, both.Annotations)
		}
	})

	t.Run("unreadable marks directory fails open in pollInbox", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		exclURL := "https://careers.acme.com/jobs/failopen-intern"
		bothURL := "https://careers.acme.com/jobs/failopen-intern-mgr"
		exclKey, err := posting.PageKey("careers-acme-com", exclURL)
		if err != nil {
			t.Fatal(err)
		}
		bothKey, err := posting.PageKey("careers-acme-com", bothURL)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marks.Dir(w.stateDir), []byte("not a dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		spoolJobs(t, w.stateDir, []inbox.Job{
			{Title: "Software Engineer Intern", Company: "Acme", Location: "Remote", URL: exclURL},
			{Title: "Engineering Intern Manager", Company: "Acme", Location: "Remote", URL: bothURL},
		})
		if err := w.pollInbox(context.Background()); err != nil {
			t.Fatalf("pollInbox: %v\n%s", err, warn.String())
		}
		if !strings.Contains(warn.String(), "marks unreadable") {
			t.Errorf("expected unreadable marks warning, got:\n%s", warn.String())
		}
		excl, ok := w.led.Get(exclKey)
		if !ok || pipeline.Excluded(excl) || excl.Status == posting.Dropped {
			t.Errorf("exclOnly dropped under unreadable marks: ok=%v status=%s ann=%v", ok, excl.Status, excl.Annotations)
		}
		both, ok := w.led.Get(bothKey)
		if !ok || both.Status != posting.Dropped || pipeline.Excluded(both) || both.Annotations["triage.backend"] != pipeline.TitleBackend {
			t.Errorf("both: ok=%v status=%s ann=%v, want Dropped via TitleBackend", ok, both.Status, both.Annotations)
		}
	})
}

func TestReopenScopeWiresProtectMarked(t *testing.T) {
	stateDir := t.TempDir()
	markedKey := posting.Key("gh:acme:1")
	unmarkedKey := posting.Key("gh:acme:2")
	if _, err := marks.SetMark(marks.Dir(stateDir), markedKey, marks.Saved, time.Now()); err != nil {
		t.Fatal(err)
	}
	sc := reopenScope(config.Default(), stateDir, nil)
	if sc.Protect == nil {
		t.Fatal("reopenScope did not wire Protect")
	}
	if !sc.Protect(markedKey) {
		t.Error("marked key must be protected")
	}
	if sc.Protect(unmarkedKey) {
		t.Error("unmarked key must not be protected")
	}

	// Unreadable marks directory fails open to protect every key and warns.
	badState := t.TempDir()
	if err := os.WriteFile(marks.Dir(badState), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warned bool
	failOpen := reopenScope(config.Default(), badState, func(string, ...any) { warned = true })
	if !warned {
		t.Error("expected warning when marks directory is unreadable")
	}
	if failOpen.Protect == nil || !failOpen.Protect(unmarkedKey) {
		t.Error("unreadable marks directory must fail open to protect all keys")
	}
}
