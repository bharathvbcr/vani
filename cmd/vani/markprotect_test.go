package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/jobview"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/marks"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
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
	rep := prefilterOf(recs, p, protect, pipeline.ReopenScope{})

	if rep.Live != 3 {
		t.Fatalf("rep.Live = %d, want 3", rep.Live)
	}
	// Only unmarkedLive drops; markedLive and markedBoth are bypassed and reported separately.
	if rep.Dropped != 1 || len(rep.Rows) != 1 || rep.Rows[0].Key != unmarkedLive {
		t.Fatalf("rep.Dropped=%d rows=%+v, want 1 (only unmarkedLive)", rep.Dropped, rep.Rows)
	}
	if rep.Bypassed != 2 || len(rep.BypassedRows) != 2 {
		t.Fatalf("rep.Bypassed=%d rows=%+v, want 2 (markedLive + markedBoth)", rep.Bypassed, rep.BypassedRows)
	}
	for _, row := range rep.BypassedRows {
		if row.Protection != string(pipeline.ProtectionMarked) || row.Backend != pipeline.ExcludeBackend {
			t.Errorf("unexpected bypassed row: %+v", row)
		}
	}
	var textBuf bytes.Buffer
	writePrefilter(&textBuf, rep, len(recs), true)
	if !strings.Contains(textBuf.String(), "protected bypasses: 2 live protected posting(s)") {
		t.Errorf("writePrefilter missing protected bypasses section:\n%s", textBuf.String())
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

	// Fail-open protect (all keys fail_open): zero live drops, all 3 live postings
	// reported as bypassed with fail_open protection, no kept drops, zero unrecognised drops.
	failOpen := prefilterOfWithMode(recs, p, func(posting.Key) pipeline.ProtectionMode { return pipeline.ProtectionFailOpen }, pipeline.ReopenScope{})
	if failOpen.Dropped != 0 || len(failOpen.Rows) != 0 {
		t.Errorf("fail-open Dropped=%d Rows=%+v, want 0", failOpen.Dropped, failOpen.Rows)
	}
	if failOpen.Bypassed != 3 || len(failOpen.BypassedRows) != 3 {
		t.Errorf("fail-open Bypassed=%d BypassedRows=%+v, want 3", failOpen.Bypassed, failOpen.BypassedRows)
	}
	for _, row := range failOpen.BypassedRows {
		if row.Protection != string(pipeline.ProtectionFailOpen) {
			t.Errorf("fail-open bypassed row protection = %q, want fail_open", row.Protection)
		}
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
	t.Run("marked Live postings bypass exclusions and title rules in runOnce with bypass annotations", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		unmarkedKey := posting.Key("gh:acme:1")
		markedKey := posting.Key("gh:acme:2")
		markedTitleKey := posting.Key("gh:acme:3")
		for _, item := range []struct {
			key   posting.Key
			title string
		}{
			{unmarkedKey, "Software Engineer Intern"},
			{markedKey, "Backend Engineer Intern"},
			{markedTitleKey, "Engineering Manager"},
		} {
			p := posting.Posting{Key: item.key, ATS: posting.Greenhouse, Company: "Acme", Title: item.title, Location: "Austin, TX"}
			if err := w.led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: p.Key, Status: posting.Live, Reason: "new", Posting: &p}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedKey, marks.Saved, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := marks.SetMark(marks.Dir(w.stateDir), markedTitleKey, marks.Saved, time.Now()); err != nil {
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
		if marked.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionMarked) ||
			marked.Annotations[pipeline.AnnPrefilterBypassedBackend] != pipeline.ExcludeBackend {
			t.Errorf("marked exclusion bypass annotations missing: %v", marked.Annotations)
		}
		markedTitle, _ := w.led.Get(markedTitleKey)
		if markedTitle.Status == posting.Dropped || pipeline.Excluded(markedTitle) {
			t.Errorf("marked title posting was dropped: status=%s ann=%v", markedTitle.Status, markedTitle.Annotations)
		}
		if markedTitle.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionMarked) ||
			markedTitle.Annotations[pipeline.AnnPrefilterBypassedBackend] != pipeline.TitleBackend {
			t.Errorf("marked title bypass annotations missing: %v", markedTitle.Annotations)
		}
	})

	t.Run("unreadable marks directory fails open in runOnce for exclusions and title rules with FailOpen telemetry", func(t *testing.T) {
		w, warn := openWired(t, markProtectConfig(t))
		exclOnlyKey := posting.Key("gh:acme:1")
		titleOnlyKey := posting.Key("gh:acme:2")
		for _, item := range []struct {
			key   posting.Key
			title string
		}{
			{exclOnlyKey, "Software Engineer Intern"},
			{titleOnlyKey, "Engineering Manager"},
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
			if r.Status == posting.Dropped || pipeline.Excluded(r) || r.Annotations[pipeline.AnnExcluded] != "" {
				t.Errorf("%s dropped despite unreadable marks: status=%s ann=%v", r.Key, r.Status, r.Annotations)
			}
			if r.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionFailOpen) {
				t.Errorf("%s missing fail_open bypass annotation: %v", r.Key, r.Annotations)
			}
		}
		if w.advance == nil || w.advance.FailOpen.MarksUnreadableExclude != 1 || w.advance.FailOpen.MarksUnreadableTitle != 1 {
			t.Errorf("advance FailOpen = %+v, want MarksUnreadableExclude=1 MarksUnreadableTitle=1", w.advance)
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
		if !ok || both.Status == posting.Dropped || pipeline.Excluded(both) {
			t.Errorf("marked exclusion+title inbox posting dropped: ok=%v status=%s ann=%v", ok, both.Status, both.Annotations)
		}
		if both.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionMarked) {
			t.Errorf("marked exclusion+title inbox posting missing bypass annotation: %v", both.Annotations)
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
			{Title: "Engineering Manager", Company: "Acme", Location: "Remote", URL: bothURL},
		})
		if err := w.pollInbox(context.Background()); err != nil {
			t.Fatalf("pollInbox: %v\n%s", err, warn.String())
		}
		if !strings.Contains(warn.String(), "marks unreadable") {
			t.Errorf("expected unreadable marks warning, got:\n%s", warn.String())
		}
		excl, ok := w.led.Get(exclKey)
		if !ok || pipeline.Excluded(excl) || excl.Status == posting.Dropped || excl.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionFailOpen) {
			t.Errorf("exclOnly under unreadable marks: ok=%v status=%s ann=%v", ok, excl.Status, excl.Annotations)
		}
		both, ok := w.led.Get(bothKey)
		if !ok || both.Status == posting.Dropped || pipeline.Excluded(both) || both.Annotations[pipeline.AnnPrefilterBypassed] != string(pipeline.ProtectionFailOpen) {
			t.Errorf("title-match under unreadable marks: ok=%v status=%s ann=%v", ok, both.Status, both.Annotations)
		}
	})
}

func TestEnrichUntriagedProtectsMarkedFromTitleAndExclude(t *testing.T) {
	cfg := config.Config{
		DropRules:    []config.DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}},
		TitleSignals: config.TitleSignals{Read: []config.TitleRead{{Slot: "seniority", Value: "manager", Match: []string{"Manager"}}}},
		Exclude:      config.Exclude{Titles: []string{"intern"}},
	}
	p := dropPolicy(cfg, "d1-ultra")
	in := &insight{drop: &p}

	titleRec := ledger.Record{Key: "gh:acme:1", Status: posting.Live, Posting: posting.Posting{Key: "gh:acme:1", Title: "Engineering Manager"}}
	exclRec := ledger.Record{Key: "gh:acme:2", Status: posting.Live, Posting: posting.Posting{Key: "gh:acme:2", Title: "Software Intern"}}

	// Unmarked postings report PrefilterDrop.
	unmarkedTitle := jobview.Job{Key: titleRec.Key}
	in.enrichUntriaged(&unmarkedTitle, titleRec)
	if unmarkedTitle.PrefilterDrop != "title" {
		t.Errorf("unmarked title PrefilterDrop = %q, want title", unmarkedTitle.PrefilterDrop)
	}
	unmarkedExcl := jobview.Job{Key: exclRec.Key}
	in.enrichUntriaged(&unmarkedExcl, exclRec)
	if unmarkedExcl.PrefilterDrop != "excluded" {
		t.Errorf("unmarked excluded PrefilterDrop = %q, want excluded", unmarkedExcl.PrefilterDrop)
	}

	// Marked postings are never reported as PrefilterDrop.
	markedTitle := jobview.Job{Key: titleRec.Key, Mark: marks.Saved}
	in.enrichUntriaged(&markedTitle, titleRec)
	if markedTitle.PrefilterDrop != "" {
		t.Errorf("marked title PrefilterDrop = %q, want empty", markedTitle.PrefilterDrop)
	}
	markedExcl := jobview.Job{Key: exclRec.Key, Mark: marks.Saved}
	in.enrichUntriaged(&markedExcl, exclRec)
	if markedExcl.PrefilterDrop != "" {
		t.Errorf("marked excluded PrefilterDrop = %q, want empty", markedExcl.PrefilterDrop)
	}
}

func TestRetriagePolicyDropsReportsProtectedBypasses(t *testing.T) {
	cfg := config.Default()
	cfg.AllowedHosts = append(cfg.AllowedHosts, "boards-api.greenhouse.io")
	cfg.Watchlist = []sources.Board{{ATS: posting.Greenhouse, Token: "acme", Company: "Acme"}}
	cfg.DropRules = []config.DropRule{{Slot: "seniority", Values: []string{"manager"}, MinOpenRouterProb: 0.9}}
	cfg.TitleSignals = config.TitleSignals{
		Read: []config.TitleRead{{Slot: "seniority", Value: "manager", Match: []string{"Manager"}}},
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	const (
		markedKey   = posting.Key("gh:acme:1")
		unmarkedKey = posting.Key("gh:acme:2")
	)
	for _, k := range []posting.Key{markedKey, unmarkedKey} {
		p := posting.Posting{Key: k, ATS: posting.Greenhouse, Company: "Acme", Title: "Engineering Manager", Description: "Enough text for retriage."}
		if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: k, Status: posting.Live, Posting: &p}); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(context.Background(), ledger.Event{V: ledger.SchemaVersion, At: time.Now(), Key: k, Status: posting.Dropped,
			Annotations: map[string]string{
				ledger.AnnTriagePrefix + "backend":                                   pipeline.TitleBackend,
				ledger.AnnTriagePrefix + "seniority":                                 "manager",
				ledger.AnnTriagePrefix + "seniority" + ledger.AnnTriageSuffixReading: "answered",
			}, Reason: "title drop"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := marks.SetMark(marks.Dir(stateDir), markedKey, marks.Saved, time.Now()); err != nil {
		t.Fatal(err)
	}

	// JSON dry-run reports bypassed protected posting.
	var stdout, stderr bytes.Buffer
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &stdout, stderr: &stderr}
	if err := e.cmdRetriage([]string{"--policy-drops", "--dry-run", "--json"}); err != nil {
		t.Fatalf("cmdRetriage --json: %v\n%s", err, stderr.String())
	}
	var reply retriageRunReply
	if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil {
		t.Fatalf("decode reply: %v\n%s", err, stdout.String())
	}
	if reply.Returned != 1 || reply.BypassedCount == nil || *reply.BypassedCount != 1 || len(reply.Bypassed) != 1 {
		t.Fatalf("reply = %+v, want Returned=1 BypassedCount=1", reply)
	}
	if b := reply.Bypassed[0]; b.Key != markedKey || b.Protection != pipeline.ProtectionMarked || b.Backend != pipeline.TitleBackend {
		t.Errorf("bypass = %+v", b)
	}

	// Text dry-run prints protected bypasses section.
	stdout.Reset()
	stderr.Reset()
	if err := e.cmdRetriage([]string{"--policy-drops", "--dry-run"}); err != nil {
		t.Fatalf("cmdRetriage text: %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "protected postings bypassing prefilter rules: 1") {
		t.Errorf("text output missing protected bypasses:\n%s", stdout.String())
	}
}
