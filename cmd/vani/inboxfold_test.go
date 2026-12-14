package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/inbox"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
)

// The fold line's job buckets add up to the job count; whatever no count
// names is printed as unaccounted (negative when the counts overrun), never
// folded into another bucket, and records marked as duplicates (not jobs of
// the batch) are said apart.
func TestInboxFoldLineAddsUp(t *testing.T) {
	for name, tc := range map[string]struct {
		r    drainResult
		want string
	}{
		"every job named": {
			r:    drainResult{Report: inbox.DrainReport{Folded: 2, Jobs: 100}, New: 3, Known: 97},
			want: "inbox: folded 2 batch(es), 100 job(s): 3 new, 97 already known",
		},
		"invalid and repeated": {
			r:    drainResult{Report: inbox.DrainReport{Folded: 1, Jobs: 10}, New: 4, Known: 3, Invalid: 2, Repeated: 1},
			want: "inbox: folded 1 batch(es), 10 job(s): 4 new, 3 already known, 2 invalid, 1 repeated in a batch",
		},
		"listed and marked duplicates": {
			r:    drainResult{Report: inbox.DrainReport{Folded: 1, Jobs: 200}, New: 5, Known: 95, ListedDuplicate: 100, Duplicate: 103},
			want: "inbox: folded 1 batch(es), 200 job(s): 5 new, 95 already known, 100 duplicate of a stored job; 3 other record(s) marked as duplicates",
		},
		"a remainder": {
			r:    drainResult{Report: inbox.DrainReport{Folded: 1, Jobs: 200}, New: 5, Known: 95},
			want: "inbox: folded 1 batch(es), 200 job(s): 5 new, 95 already known, 100 unaccounted",
		},
		"counts overrun": {
			r:    drainResult{Report: inbox.DrainReport{Folded: 1, Jobs: 2}, New: 2, Known: 1},
			want: "inbox: folded 1 batch(es), 2 job(s): 2 new, 1 already known, -1 unaccounted",
		},
	} {
		if got := inboxFoldLine(tc.r); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

// A repeat is a valid key seen earlier in the batch; a posting with no key is
// the fold's Invalid and is never also a repeat.
func TestRepeatedKeys(t *testing.T) {
	a, _ := posting.PageKey("acme", "https://acme.com/jobs/a")
	b, _ := posting.PageKey("acme", "https://acme.com/jobs/b")
	for name, tc := range map[string]struct {
		ps   []posting.Posting
		want int
	}{
		"none":       {nil, 0},
		"distinct":   {[]posting.Posting{{Key: a}, {Key: b}}, 0},
		"one repeat": {[]posting.Posting{{Key: a}, {Key: b}, {Key: a}}, 1},
		"thrice":     {[]posting.Posting{{Key: a}, {Key: a}, {Key: a}}, 2},
		"empty keys": {[]posting.Posting{{}, {}, {Key: "noats"}}, 0},
	} {
		if got := repeatedKeys(tc.ps); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

// The poll's status file, and `vani status`, carry the same split as the log
// line, so the app can say what became of every job.
func TestPollInboxStatusAccountsForEveryJob(t *testing.T) {
	w, _ := openWired(t, config.Default())
	gh, _ := posting.GreenhouseKey("acme", "9")
	if err := w.led.Append(context.Background(), ledger.Event{V: 1, At: time.Now(), Key: gh, Status: posting.Live, Reason: "new",
		Posting: &posting.Posting{Key: gh, ATS: posting.Greenhouse, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: "https://careers.acme.com/jobs/aP123"}}); err != nil {
		t.Fatal(err)
	}
	testHookAdvanceNew = func(context.Context, []ledger.Record) error { return nil }
	t.Cleanup(func() { testHookAdvanceNew = nil })
	spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer", "Data Engineer")
	if err := w.pollInbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := readInboxStatus(w.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Jobs != 2 || st.New != 1 || st.ListedDuplicate != 1 || st.Duplicate != 1 || st.Known != 0 || st.Unaccounted != 0 {
		t.Fatalf("status %+v", st)
	}
	f := (&env{stateDir: w.stateDir}).inboxFacet()
	if f == nil || f.Jobs != 2 || f.ListedDuplicate != 1 || f.New != 1 {
		t.Fatalf("status facet %+v", f)
	}
}

// drainInbox counts every folded job: new ones, ones stored as a duplicate of
// an ATS record, and ones the ledger already held (whatever the fold did to
// them), leaving none unaccounted.
func TestDrainInboxAccountsForEveryJob(t *testing.T) {
	w, _ := openWired(t, config.Default())
	gh, _ := posting.GreenhouseKey("acme", "9")
	if err := w.led.Append(context.Background(), ledger.Event{V: 1, At: time.Now(), Key: gh, Status: posting.Live, Reason: "new",
		Posting: &posting.Posting{Key: gh, ATS: posting.Greenhouse, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: "https://careers.acme.com/jobs/aP123"}}); err != nil {
		t.Fatal(err)
	}
	protect := func(posting.Key) bool { return false }

	spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer", "Data Engineer", "Site Reliability Engineer")
	res, err := drainInbox(t.Context(), w.led, w.stateDir, nil, protect)
	if err != nil {
		t.Fatal(err)
	}
	if res.Report.Jobs != 3 || res.New != 2 || res.ListedDuplicate != 1 || res.Known != 0 || res.Duplicate != 1 || res.unaccounted() != 0 {
		t.Fatalf("first fold: jobs %d new %d listed duplicate %d known %d duplicate %d unaccounted %d",
			res.Report.Jobs, res.New, res.ListedDuplicate, res.Known, res.Duplicate, res.unaccounted())
	}
	if line := inboxFoldLine(res); !strings.HasSuffix(line, "3 job(s): 2 new, 0 already known, 1 duplicate of a stored job") {
		t.Fatalf("line %q", line)
	}

	// The same page again: every job is already known, the duplicate record too.
	spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer", "Data Engineer", "Site Reliability Engineer")
	res, err = drainInbox(t.Context(), w.led, w.stateDir, nil, protect)
	if err != nil {
		t.Fatal(err)
	}
	if res.Report.Jobs != 3 || res.New != 0 || res.Known != 3 || res.unaccounted() != 0 {
		t.Fatalf("second fold: jobs %d new %d known %d unaccounted %d", res.Report.Jobs, res.New, res.Known, res.unaccounted())
	}
	if line := inboxFoldLine(res); !strings.HasSuffix(line, "3 job(s): 0 new, 3 already known") {
		t.Fatalf("line %q", line)
	}
}

// TestDrainInboxRetainsWorkedOnJobBoardSurvivor verifies that drainInbox wires
// WorkedOn through newProtectedReconciler: a Digested job-board posting the
// owner worked on (via an eval label, without a mark) retains survivor status
// when the employer's careers-page listing arrives through the inbox, while an
// unworked Digested job-board posting lets the employer listing stay Live.
func TestDrainInboxRetainsWorkedOnJobBoardSurvivor(t *testing.T) {
	t.Run("worked-on Digested job-board copy retains survivor", func(t *testing.T) {
		w, _ := openWired(t, config.Default())
		const sharedURL = "https://careers.acme.com/jobs/aP123"
		jb := posting.Key("dc:dice:100")
		t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0, Key: jb, Status: posting.Live, Reason: "new",
			Posting: &posting.Posting{Key: jb, ATS: posting.Dice, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: sharedURL}}); err != nil {
			t.Fatal(err)
		}
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0.Add(time.Minute), Key: jb, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}
		// Record owner work via an eval label (not a mark, so Protect returns false).
		putEntry(t, w.stateDir, eval.Entry{Key: jb, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})

		spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer")
		res, err := drainInbox(t.Context(), w.led, w.stateDir, w.cfg.EvalLabelsDirs, func(posting.Key) bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		if res.New != 0 || res.ListedDuplicate != 1 {
			t.Fatalf("drain result = %+v, want New=0 ListedDuplicate=1", res)
		}
		if r, ok := w.led.Get(jb); !ok || r.Status != posting.Digested {
			t.Fatalf("job-board record = %+v (ok=%v), want Digested", r, ok)
		}
	})

	t.Run("unworked Digested job-board copy lets employer scrape stay Live", func(t *testing.T) {
		w, _ := openWired(t, config.Default())
		const sharedURL = "https://careers.acme.com/jobs/aP123"
		jb := posting.Key("dc:dice:101")
		t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0, Key: jb, Status: posting.Live, Reason: "new",
			Posting: &posting.Posting{Key: jb, ATS: posting.Dice, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: sharedURL}}); err != nil {
			t.Fatal(err)
		}
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0.Add(time.Minute), Key: jb, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}

		spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer")
		res, err := drainInbox(t.Context(), w.led, w.stateDir, w.cfg.EvalLabelsDirs, func(posting.Key) bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		if res.New != 1 || res.ListedDuplicate != 0 {
			t.Fatalf("drain result = %+v, want New=1 ListedDuplicate=0", res)
		}
	})
}

// The drain reads labels from the configured extra directories too (ported
// from #400), and a store it cannot read protects every digested job-board
// record and is named on the result rather than read as a pass.
func TestDrainInboxWorkedOnExtraDirsAndUnreadableStore(t *testing.T) {
	const sharedURL = "https://careers.acme.com/jobs/aP123"
	seed := func(t *testing.T, w *wired, jb posting.Key) {
		t.Helper()
		t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0, Key: jb, Status: posting.Live, Reason: "new",
			Posting: &posting.Posting{Key: jb, ATS: posting.Dice, Company: "Acme", Title: "Platform Engineer", Location: "Remote", URL: sharedURL}}); err != nil {
			t.Fatal(err)
		}
		if err := w.led.Append(t.Context(), ledger.Event{V: 1, At: t0.Add(time.Minute), Key: jb, Status: posting.Digested, Reason: "digested"}); err != nil {
			t.Fatal(err)
		}
	}
	noMarks := func(posting.Key) bool { return false }

	t.Run("label in an extra directory protects", func(t *testing.T) {
		w, _ := openWired(t, config.Default())
		jb := posting.Key("dc:dice:200")
		seed(t, w, jb)
		extra := t.TempDir()
		line, err := json.Marshal(eval.Entry{Key: jb, Labels: map[string]string{eval.WouldApply: "yes"}, Source: eval.SourceManual})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extra, eval.LabelsFile), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer")
		res, err := drainInbox(t.Context(), w.led, w.stateDir, []string{extra}, noMarks)
		if err != nil {
			t.Fatal(err)
		}
		if res.New != 0 || res.ListedDuplicate != 1 || res.WorkedOnNote != "" {
			t.Fatalf("drain result = %+v, want New=0 ListedDuplicate=1 and no note", res)
		}
	})

	t.Run("unreadable store protects and is named", func(t *testing.T) {
		w, _ := openWired(t, config.Default())
		jb := posting.Key("dc:dice:201")
		seed(t, w, jb)
		// A directory where the labels file should be: the store cannot be read.
		if err := os.MkdirAll(filepath.Join(w.stateDir, "eval", "labels", eval.LabelsFile), 0o700); err != nil {
			t.Fatal(err)
		}
		spoolBatch(t, w.stateDir, "careers-acme-com", "Platform Engineer")
		res, err := drainInbox(t.Context(), w.led, w.stateDir, nil, noMarks)
		if err != nil {
			t.Fatal(err)
		}
		if res.New != 0 || res.ListedDuplicate != 1 {
			t.Fatalf("drain result = %+v, want New=0 ListedDuplicate=1 (fail closed)", res)
		}
		if !strings.Contains(res.WorkedOnNote, "unreadable") {
			t.Fatalf("WorkedOnNote = %q, want it to name the unread store", res.WorkedOnNote)
		}
	})
}

// A drain outside the daemon reads the config only for its label directories:
// no config file names none, and a config that exists but does not read is an
// error, never a drain without the configured directories.
func TestIngestLabelDirs(t *testing.T) {
	dir := t.TempDir()
	if got, err := ingestLabelDirs(filepath.Join(dir, "missing.json")); err != nil || got != nil {
		t.Fatalf("missing config: %v, %v; want nil, nil", got, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ingestLabelDirs(bad); err == nil {
		t.Fatal("malformed config: no error")
	}
	cfg := config.Default()
	cfg.EvalLabelsDirs = []string{filepath.Join(dir, "labels")}
	good := filepath.Join(dir, "good.json")
	if err := config.Save(good, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := ingestLabelDirs(good)
	if err != nil || len(got) != 1 || got[0] != cfg.EvalLabelsDirs[0] {
		t.Fatalf("good config: %v, %v", got, err)
	}
}
