package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/testutil/fakepath"
	"github.com/bharathvbcr/Vani/internal/testutil/ownermode"
	"github.com/bharathvbcr/decide"
)

// statusOf runs `vani status --json` and decodes the reply, failing on a
// non-zero exit: a facet that cannot be read never fails the command.
func statusOf(t *testing.T) statusJSON {
	t.Helper()
	o, _ := mustCode(t, 0, "status", "--json")
	var s statusJSON
	if err := json.Unmarshal([]byte(o), &s); err != nil {
		t.Fatalf("status --json is not one JSON object: %v\n%s", err, o)
	}
	return s
}

func openRouterItem(t *testing.T, s statusJSON) backendJSON {
	t.Helper()
	for _, b := range s.Backends.Items {
		if b.Kind == "openrouter" {
			return b
		}
	}
	t.Fatalf("no openrouter backend in %+v", s.Backends)
	return backendJSON{}
}

func llmItem(t *testing.T, s statusJSON) backendJSON {
	t.Helper()
	for _, b := range s.Backends.Items {
		if b.Kind == "llm" {
			return b
		}
	}
	t.Fatalf("no llm backend in %+v", s.Backends)
	return backendJSON{}
}

func writeStateFile(t *testing.T, stateDir, rel, content string) {
	t.Helper()
	p := filepath.Join(stateDir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func today() string { return time.Now().UTC().Format("2006-01-02") }

func TestStatusJSONFreshInstallSaysWhatIsMissing(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	s := statusOf(t)

	if !s.Config.OK || s.Config.Boards == nil || *s.Config.Boards != 0 {
		t.Errorf("config: %+v", s.Config)
	}
	// No ledger yet is stated, not passed off as a ledger holding nothing.
	if !s.Ledger.OK || s.Ledger.Exists || s.Ledger.Total != 0 || !strings.Contains(s.Ledger.Reason, "no ledger") {
		t.Errorf("ledger: %+v", s.Ledger)
	}
	if s.LastRun.State != "none" || !s.LastRun.OK || s.LastRun.Reason == "" {
		t.Errorf("last run: %+v", s.LastRun)
	}
	if !s.Schedule.OK || s.Schedule.NextRun.IsZero() || !s.Schedule.NextRun.After(s.GeneratedAt) {
		t.Errorf("schedule: %+v", s.Schedule)
	}
	// A fresh config names the decision model and its notes budget, and no llm.
	if !s.Backends.OK || len(s.Backends.Items) != 2 || s.Backends.Items[0].Kind != "openrouter" ||
		s.Backends.Items[1].Kind != "openrouter_notes" || s.Backends.Day != today() {
		t.Fatalf("backends: %+v", s.Backends)
	}
	for _, b := range s.Backends.Items {
		if !b.OK || b.SpentUSD == nil || *b.SpentUSD != 0 || b.RemainingUSD == nil || *b.RemainingUSD != b.CapUSD || b.Exhausted {
			t.Errorf("backend %s: %+v", b.Kind, b)
		}
	}
	if !s.Decide.OK || s.Decide.LocalConfigured || s.Decide.Shadow != "" {
		t.Errorf("decide: %+v", s.Decide)
	}
	if s.StateDir != stateDir {
		t.Errorf("state dir %q, want %q", s.StateDir, stateDir)
	}
	// Reading the status must not create anything.
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Errorf("status --json created the state dir: %v", err)
	}
}

func TestStatusJSONAnswersWhileTheLedgerIsLocked(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	led, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close() // held open: a daemon mid-run
	at := time.Date(2026, 10, 18, 15, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		key string
		st  posting.Status
	}{{"gh:a:1", posting.Explained}, {"gh:a:2", posting.Explained}, {"gh:a:3", posting.Dead}} {
		p := posting.Posting{Key: posting.Key(c.key), Company: "Acme", Title: "Eng", URL: "https://x.example/" + c.key}
		if err := led.Append(context.Background(), ledger.Event{V: 1, At: at, Key: posting.Key(c.key), Status: c.st, Posting: &p}); err != nil {
			t.Fatal(err)
		}
	}
	s := statusOf(t)
	if !s.Ledger.OK || !s.Ledger.Exists || s.Ledger.Total != 3 || s.Ledger.ByStatus["explained"] != 2 || s.Ledger.ByStatus["dead"] != 1 {
		t.Errorf("ledger while locked: %+v", s.Ledger)
	}
}

func TestStatusJSONUnreadableLedgerIsUnknownNotEmpty(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	// Corruption before the last line: ReadSnapshot refuses it.
	writeStateFile(t, stateDir, "ledger/events.jsonl", "not json\n{\"v\":1}\n")
	s := statusOf(t)
	if s.Ledger.OK || s.Ledger.Reason == "" || s.Ledger.Total != 0 || len(s.Ledger.ByStatus) != 0 {
		t.Errorf("ledger: %+v", s.Ledger)
	}
	if !s.Backends.OK || s.Schedule.NextRun.IsZero() {
		t.Error("an unreadable ledger took the other facets with it")
	}
}

func TestStatusJSONSpendComesFromTheBackendsOwnFiles(t *testing.T) {
	cfgPath, stateDir := setup(t)
	initWithLLM(t, cfgPath)
	cfg := defaultWithLLM()

	// Written by decide's own DailyCap, so a format change fails here.
	capf, err := decide.NewDailyCap(filepath.Join(stateDir, "budget", openRouterBudgetFile), cfg.Decide.DailyUSD.OpenRouter)
	if err != nil {
		t.Fatal(err)
	}
	if err := capf.Charge(context.Background(), openRouterSpendKey, 0.10); err != nil {
		t.Fatal(err)
	}
	// 0.4 settled + 0.1 retained + one 0.2 in flight = 0.7 committed.
	writeStateFile(t, stateDir, "budget/llm-"+today()+".json", `{
  "schema_version": 2, "spent_nano_usd": 400000000, "retained_nano_usd": 100000000,
  "settled": 3, "retained_attempts": 1, "overruns": 0, "next_id": 2,
  "in_flight": [{"id":1,"model":"m","state":"reserved","reserved_nano_usd":200000000,"pid":1,"started_unix":1}]
}`)
	s := statusOf(t)
	or, llm := openRouterItem(t, s), llmItem(t, s)
	if !or.OK || or.SpentUSD == nil || *or.SpentUSD < 0.0999 || *or.SpentUSD > 0.1001 || *or.RemainingUSD < 0.1499 || *or.RemainingUSD > 0.1501 || or.Exhausted {
		t.Errorf("openrouter: %+v", or)
	}
	if !llm.OK || llm.SpentUSD == nil || *llm.SpentUSD < 0.6999 || *llm.SpentUSD > 0.7001 || *llm.RemainingUSD < 0.2999 || *llm.RemainingUSD > 0.3001 || llm.Exhausted {
		t.Errorf("llm: %+v", llm)
	}

	// Past the cap: exhausted, remaining clamped at zero.
	if err := capf.Charge(context.Background(), openRouterSpendKey, 1); err != nil {
		t.Fatal(err)
	}
	or = openRouterItem(t, statusOf(t))
	if !or.Exhausted || or.RemainingUSD == nil || *or.RemainingUSD != 0 {
		t.Errorf("openrouter past its cap: %+v", or)
	}
}

func TestStatusJSONSpendOfAnotherDayDoesNotCount(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	writeStateFile(t, stateDir, "budget/"+openRouterBudgetFile,
		`{"version":1,"days":{"2001-01-01":{"jev":19},"`+today()+`":{"other":5}}}`)
	or := openRouterItem(t, statusOf(t))
	if !or.OK || or.SpentUSD == nil || *or.SpentUSD != 0 {
		t.Errorf("openrouter: %+v", or)
	}
}

// A spend file that cannot be read is unknown with the reason, never $0
// remaining-in-full; the other backend and every other facet still answer.
func TestStatusJSONUnreadableSpendIsUnknownNotZero(t *testing.T) {
	huge := `{"version":1,"days":{},"pad":"` + strings.Repeat("x", maxSpendFile) + `"}`
	for name, tc := range map[string]struct{ file, content string }{
		"corrupt":       {"budget/" + openRouterBudgetFile, "{nope"},
		"empty":         {"budget/" + openRouterBudgetFile, ""},
		"wrong version": {"budget/" + openRouterBudgetFile, `{"version":9,"days":{}}`},
		"trailing data": {"budget/" + openRouterBudgetFile, `{"version":1,"days":{}} {}`},
		"negative":      {"budget/" + openRouterBudgetFile, `{"version":1,"days":{"` + today() + `":{"jev":-1}}}`},
		"unknown field": {"budget/" + openRouterBudgetFile, `{"version":1,"days":{},"x":1}`},
		"oversized":     {"budget/" + openRouterBudgetFile, huge},
	} {
		t.Run(name, func(t *testing.T) {
			cfgPath, stateDir := setup(t)
			initWithLLM(t, cfgPath)
			writeStateFile(t, stateDir, tc.file, tc.content)
			s := statusOf(t)
			or := openRouterItem(t, s)
			if or.OK || or.Reason == "" || or.SpentUSD != nil || or.RemainingUSD != nil || or.Exhausted {
				t.Errorf("openrouter: %+v", or)
			}
			if or.CapUSD <= 0 {
				t.Errorf("the configured cap was lost: %+v", or)
			}
			if l := llmItem(t, s); !l.OK {
				t.Errorf("one bad spend file took the llm backend with it: %+v", l)
			}
			if !s.Ledger.OK || !s.Schedule.OK {
				t.Error("one bad spend file took other facets with it")
			}
		})
	}
}

const llmLedgerFixture = `{"schema_version":2,"spent_nano_usd":400000000,"settled":1,"next_id":1,"in_flight":[]}`

// A budget ledger whose lock is held (a wedged writer) must not hang status: the
// read gives up at statusTimeout and says so, and the other facets still answer.
func TestStatusJSONHeldBudgetLockIsBoundedAndUnknown(t *testing.T) {
	cfgPath, stateDir := setup(t)
	initWithLLM(t, cfgPath)
	rel := "budget/llm-" + today() + ".json"
	writeStateFile(t, stateDir, rel, llmLedgerFixture)
	lock, err := os.OpenFile(filepath.Join(stateDir, rel+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	holdManviLock(t, lock)
	old := statusTimeout
	statusTimeout = 300 * time.Millisecond
	t.Cleanup(func() { statusTimeout = old })

	started := time.Now()
	s := statusOf(t)
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("status waited %v on a held lock", took)
	}
	l := llmItem(t, s)
	if l.OK || l.SpentUSD != nil || l.RemainingUSD != nil || !strings.Contains(l.Reason, "deadline") {
		t.Errorf("llm: %+v", l)
	}
	if o := openRouterItem(t, s); !o.OK {
		t.Errorf("openrouter: %+v", o)
	}
	if !s.Ledger.OK || !s.Schedule.OK {
		t.Error("a held budget lock took other facets with it")
	}
}

// Reading the status leaves every file where it was: the LLM ledger, its lock
// file and the spend file are not rewritten, and nothing is added.
func TestStatusJSONChangesNothingOnDisk(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	writeStateFile(t, stateDir, "budget/llm-"+today()+".json", llmLedgerFixture)
	writeStateFile(t, stateDir, "budget/llm-"+today()+".json.lock", "")
	writeStateFile(t, stateDir, "budget/"+openRouterBudgetFile, `{"version":1,"days":{}}`)
	writeStateFile(t, stateDir, "runs/last.json", `{"v":1,"started_at":"2026-10-18T15:00:00Z","outcome":"ok"}`)
	snapshot := func() map[string]string {
		out := map[string]string{}
		_ = filepath.WalkDir(stateDir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, _ := os.ReadFile(p)
			info, _ := d.Info()
			out[p] = info.ModTime().String() + string(b)
			return nil
		})
		return out
	}
	before := snapshot()
	statusOf(t)
	after := snapshot()
	if len(before) != len(after) {
		t.Fatalf("files before %d, after %d", len(before), len(after))
	}
	for p, v := range before {
		if after[p] != v {
			t.Errorf("%s changed", p)
		}
	}
}

func TestStatusJSONUnreadableLLMBudgetIsUnknown(t *testing.T) {
	for name, content := range map[string]string{
		"corrupt":       "{nope",
		"wrong schema":  `{"schema_version":1,"next_id":1,"in_flight":[]}`,
		"negative":      `{"schema_version":2,"spent_nano_usd":-5,"next_id":1,"in_flight":[]}`,
		"unknown field": `{"schema_version":2,"next_id":1,"in_flight":[],"x":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			cfgPath, stateDir := setup(t)
			initWithLLM(t, cfgPath)
			writeStateFile(t, stateDir, "budget/llm-"+today()+".json", content)
			s := statusOf(t)
			l := llmItem(t, s)
			if l.OK || l.Reason == "" || l.SpentUSD != nil || l.RemainingUSD != nil {
				t.Errorf("llm: %+v", l)
			}
			if o := openRouterItem(t, s); !o.OK {
				t.Errorf("openrouter: %+v", o)
			}
		})
	}
}

func TestStatusJSONWithABrokenConfigStillAnswersTheRest(t *testing.T) {
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	writeStateFile(t, stateDir, "runs/last.json",
		`{"v":1,"pid":1,"started_at":"2026-10-18T15:00:00Z","finished_at":"2026-10-18T15:05:00Z","outcome":"failed","stage":"pipeline","error":"no decision backend is available"}`)
	if err := os.WriteFile(cfgPath, []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := statusOf(t)
	if s.Config.OK || s.Config.Boards != nil || !strings.Contains(s.Config.Reason, "version") {
		t.Errorf("config: %+v", s.Config)
	}
	if s.Backends.OK || len(s.Backends.Items) != 0 || s.Backends.Reason == "" {
		t.Errorf("caps are unknown without a config: %+v", s.Backends)
	}
	if s.Schedule.OK || s.Decide.OK {
		t.Errorf("schedule %+v decide %+v", s.Schedule, s.Decide)
	}
	if s.LastRun.State != "failed" || s.LastRun.Error != "no decision backend is available" {
		t.Errorf("the run record is independent of the config: %+v", s.LastRun)
	}
}

func TestStatusJSONDecideSection(t *testing.T) {
	cfgPath, _ := setup(t)
	mustCode(t, 0, "init")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decide.Shadow = "local"
	cfg.Decide.Local = &config.Local{
		Server: &config.LocalServer{Binary: fakepath.Abs("/opt/homebrew/bin/llama-server"), ModelPath: fakepath.Abs("/tmp/m.gguf")},
		Model:  "d1-3b",
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	d := statusOf(t).Decide
	if !d.OK || !d.LocalConfigured || d.LocalMode != "server" || d.LocalModel != "d1-3b" || d.Shadow != "local" {
		t.Errorf("decide: %+v", d)
	}
	// The binary and model paths are not part of the contract.
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "llama-server") || strings.Contains(string(raw), "gguf") {
		t.Errorf("decide leaks local paths: %s", raw)
	}

	cfg.Decide.Local = &config.Local{Endpoint: "http://127.0.0.1:8080", Model: "d1-3b"}
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if d := statusOf(t).Decide; d.LocalMode != "endpoint" || !d.LocalConfigured {
		t.Errorf("decide: %+v", d)
	}
}

func TestStatusJSONRejectsStrayArguments(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")
	mustCode(t, 2, "status", "--json", "extra")
	mustCode(t, 2, "status", "--nope")
}

// The text status is unchanged by --json existing. It reads the ledger file
// (without its lock), so the fixture is written there.
func TestTextStatusStillCountsByStatus(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	seedLedger(t, stateDir, fixture())
	o, _ := mustCode(t, 0, "status")
	for _, want := range []string{"postings: 4", "explained  1", "dropped    1"} {
		if !strings.Contains(o, want) {
			t.Errorf("status missing %q:\n%s", want, o)
		}
	}
}

// --- the run record ---

func TestRunOnceRecordsSuccessWithLedgerDelta(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l := fixture()
	wire(t, l, &fakeNotifier{}, nil)
	mustCode(t, 0, "run-once")

	r, err := readRunRecord(stateDir)
	if err != nil || r == nil {
		t.Fatalf("record: %v %v", r, err)
	}
	if r.Outcome != outcomeOK || r.Stage != "" || r.Error != "" || r.FinishedAt.IsZero() || r.PID != os.Getpid() {
		t.Errorf("record: %+v", r)
	}
	if r.CountsBefore["explained"] != 1 || r.CountsBefore["unsure"] != 1 {
		t.Errorf("before: %v", r.CountsBefore)
	}
	// publishDigest marked the two kept roles digested.
	if r.CountsAfter["digested"] != 2 || r.CountsAfter["explained"] != 0 {
		t.Errorf("after: %v", r.CountsAfter)
	}
	s := statusOf(t)
	if s.LastRun.State != "ok" || s.LastRun.PostingsBefore == nil || *s.LastRun.PostingsBefore != 4 || *s.LastRun.PostingsAfter != 4 || s.LastRun.DurationSec == nil {
		t.Errorf("status last run: %+v", s.LastRun)
	}
}

func TestRunOnceRecordsAFailureAndItsStage(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	wire(t, fixture(), &fakeNotifier{}, errors.New("no decision backend read any posting:\n20 of 20 unread"))
	mustCode(t, 1, "run-once")

	r, err := readRunRecord(stateDir)
	if err != nil || r == nil {
		t.Fatalf("record: %v %v", r, err)
	}
	if r.Outcome != outcomeFailed || r.Stage != stagePipeline || r.FinishedAt.IsZero() {
		t.Errorf("record: %+v", r)
	}
	if strings.Contains(r.Error, "\n") || !strings.Contains(r.Error, "20 of 20 unread") {
		t.Errorf("error should be one line: %q", r.Error)
	}
	if got := statusOf(t).LastRun; got.State != "failed" || got.Stage != "pipeline" || got.Error != r.Error {
		t.Errorf("status last run: %+v", got)
	}
}

func TestRunOnceRecordsADigestFailureAtTheDigestStage(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l := fixture()
	l.fail = true // the pipeline passes; marking roles digested fails
	wire(t, l, &fakeNotifier{}, nil)
	mustCode(t, 1, "run-once")
	r, _ := readRunRecord(stateDir)
	if r == nil || r.Outcome != outcomeFailed || r.Stage != stageDigest || !strings.Contains(r.Error, "disk full") {
		t.Errorf("record: %+v", r)
	}
}

func TestRunOnceRecordsACancelledRun(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	wire(t, fixture(), &fakeNotifier{}, context.Canceled)
	mustCode(t, 1, "run-once")
	r, _ := readRunRecord(stateDir)
	if r == nil || r.Outcome != outcomeCancelled || r.Stage != stagePipeline {
		t.Errorf("record: %+v", r)
	}
}

// What the pipeline reports about itself (the cap, backend refusals) reaches
// the record and status, on a failed run too: that is when it matters.
func TestRunRecordKeepsAdvanceReportAndBackendErrors(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l := fixture()
	wire(t, l, &fakeNotifier{}, nil)
	sink := newBackendErrors()
	sink.add("anthropic", "http 429", "anthropic: http 429 (request req_1): rate_limit_error")
	sink.add("anthropic", "http 429", "anthropic: http 429 (request req_2): rate_limit_error")
	adv := advanceReport{Eligible: 3027, Limit: 300, Attempted: 20, Unread: 20, Deferred: 3007, Stopped: stopUnreadStreak}
	listed := 35
	boards := boardsReportOf(2, []boardReport{
		{ATS: "gh", Token: "nvidia", Company: "NVIDIA", Outcome: boardRead, Listed: &listed, Reconcile: &reconcileCounts{New: 35}},
		{ATS: "wd", Token: "intel/External", Company: "Intel", Outcome: boardFailed, Error: `workday "intel/External": posting "/job/X_JR1": http 500`},
	})
	old := buildApp
	buildApp = func(config.Config, string, io.Writer) (*App, error) {
		return &App{Ledger: l, Notifier: &fakeNotifier{},
			RunOnce:   func(context.Context) error { return errors.New("no decision backend read 20 postings in a row") },
			RunReport: func() runDetail { return runDetail{Boards: &boards, Advance: &adv, BackendErrors: sink.report()} },
		}, nil
	}
	t.Cleanup(func() { buildApp = old })
	mustCode(t, 1, "run-once")

	r, err := readRunRecord(stateDir)
	if err != nil || r == nil || r.Outcome != outcomeFailed {
		t.Fatalf("record %+v, %v", r, err)
	}
	if r.Advance == nil || *r.Advance != adv {
		t.Errorf("advance %+v, want %+v", r.Advance, adv)
	}
	if r.BackendErrors == nil || len(r.BackendErrors.Causes) != 1 || r.BackendErrors.Causes[0].Count != 2 {
		t.Errorf("backend errors %+v", r.BackendErrors)
	}
	if r.Boards == nil || r.Boards.Read != 1 || r.Boards.Failed != 1 || len(r.Boards.Items) != 2 {
		t.Errorf("boards %+v", r.Boards)
	}
	s := statusOf(t).LastRun
	if s.Advance == nil || s.Advance.Deferred != 3007 || s.BackendErrors == nil || s.BackendErrors.Causes[0].Backend != "anthropic" {
		t.Errorf("status last run %+v", s)
	}
	if s.Boards == nil || s.Boards.Listed != 35 || s.Boards.Items[1].Outcome != boardFailed ||
		!strings.Contains(s.Boards.Items[1].Error, "http 500") || s.Boards.Items[0].Reconcile.New != 35 {
		t.Errorf("status boards %+v", s.Boards)
	}
}

// A ledger with postings but no run record is not "nothing has run".
func TestStatusJSONNoRunRecordWithPostingsSaysSo(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l, err := ledger.Open(filepath.Join(stateDir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	p := posting.Posting{Key: "gh:acme:1", Company: "Acme", Title: "Engineer"}
	if err := l.Append(context.Background(), ledger.Event{V: 1, At: time.Now(), Key: p.Key, Status: posting.Live, Posting: &p, Reason: "new"}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	s := statusOf(t).LastRun
	if s.State != "none" || !strings.Contains(s.Reason, "ledger holds 1 postings") {
		t.Errorf("last run %+v", s)
	}
}

func TestRunRecordIsWrittenBeforeTheRunEnds(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	l := fixture()
	wire(t, l, &fakeNotifier{}, nil)
	var during *runRecord
	var duringProg runProgress
	var duringProgErr error
	old := buildApp // wire's cleanup restores the original after ours runs
	buildApp = func(config.Config, string, io.Writer) (*App, error) {
		return &App{Ledger: l, Notifier: &fakeNotifier{}, RunOnce: func(context.Context) error {
			during, _ = readRunRecord(stateDir)
			duringProg, duringProgErr = readRunProgress(stateDir)
			return nil
		}}, nil
	}
	t.Cleanup(func() { buildApp = old })
	mustCode(t, 0, "run-once")
	if during == nil || during.Outcome != outcomeRunning || !during.FinishedAt.IsZero() || during.PID != os.Getpid() {
		t.Fatalf("record during the run: %+v", during)
	}
	if during.CountsBefore["explained"] != 1 {
		t.Errorf("counts before: %v", during.CountsBefore)
	}
	if duringProgErr != nil || duringProg.Stage != progressStarting || duringProg.ID != runID(*during) || duringProg.PID != during.PID {
		t.Fatalf("progress during the run: %v %+v", duringProgErr, duringProg)
	}
	if _, err := readRunProgress(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("progress file after the run: %v", err)
	}
}

// A run whose process died leaves a record with no end; status must not call
// it healthy or running.
func TestStatusJSONRunningInterruptedAndStale(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	old := pidAlive
	t.Cleanup(func() { pidAlive = old })

	started := time.Now().UTC().Add(-time.Minute)
	rec := runRecord{PID: 4242, StartedAt: started, Outcome: outcomeRunning}
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}
	pidAlive = func(int) bool { return true }
	if st := statusOf(t).LastRun; st.State != "running" || !st.FinishedAt.IsZero() || st.DurationSec != nil {
		t.Errorf("live process: %+v", st)
	}
	pidAlive = func(int) bool { return false }
	if st := statusOf(t).LastRun; st.State != "interrupted" {
		t.Errorf("dead process: %+v", st)
	}
	// A reused pid does not keep a day-old record "running".
	pidAlive = func(int) bool { return true }
	rec.StartedAt = started.Add(-2 * maxRunAge)
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t).LastRun; st.State != "interrupted" {
		t.Errorf("stale record: %+v", st)
	}
}

func TestStatusJSONLiveProgress(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	started := now().Add(-time.Minute)
	rec := runRecord{PID: os.Getpid(), StartedAt: started, Outcome: outcomeRunning}
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t).LastRun; st.State != "running" || st.Progress != nil {
		t.Fatalf("missing file: state %s progress %+v", st.State, st.Progress)
	}
	added := 4
	snap := runProgress{
		V: runProgressVersion, PID: rec.PID, ID: runID(rec), At: now(),
		Stage: progressListing, Phase: progressPhaseListing,
		Index: 2, Total: 5, Done: 1, Read: 1, Listed: 10, Added: &added,
		ATS: "gh", Token: "acme", Company: "Acme",
	}
	if err := writeRunProgress(stateDir, snap); err != nil {
		t.Fatal(err)
	}
	st := statusOf(t).LastRun
	if st.Progress == nil || !st.Progress.OK || st.Progress.Company != "Acme" || st.Progress.Index != 2 || st.Progress.Listed != 10 || st.Progress.Added == nil || *st.Progress.Added != 4 {
		t.Fatalf("live %+v", st.Progress)
	}
	text, _ := mustCode(t, 0, "status")
	if !strings.Contains(text, "run: reading Acme (2 of 5); 1 read, 10 listed, 4 added") {
		t.Fatalf("status text:\n%s", text)
	}

	other := snap
	other.ID = "20260101T000000.000Z-1"
	other.Company = "OtherCo"
	other.At = now()
	if err := writeRunProgress(stateDir, other); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	raw, err := json.Marshal(st.Progress)
	if err != nil {
		t.Fatal(err)
	}
	if st.Progress == nil || st.Progress.OK || st.Progress.Company != "" || !strings.Contains(st.Progress.Reason, "another run") || strings.Contains(string(raw), "OtherCo") {
		t.Fatalf("other run: %s", raw)
	}
	text, _ = mustCode(t, 0, "status")
	if !strings.Contains(text, "run: live progress could not be read: live progress is from another run") || strings.Contains(text, "OtherCo") {
		t.Fatalf("text:\n%s", text)
	}

	stale := snap
	stale.At = started.Add(-2 * time.Minute)
	stale.Company = "StaleCo"
	if err := writeRunProgress(stateDir, stale); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	raw, _ = json.Marshal(st.Progress)
	if st.Progress == nil || st.Progress.OK || strings.Contains(string(raw), "StaleCo") {
		t.Fatalf("stale time: %s", raw)
	}

	outside := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(outside, []byte(`{"company":"SecretPortal"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := runsPath(stateDir, runProgressFile)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	raw, _ = json.Marshal(st)
	if st.State != "running" || st.Progress == nil || st.Progress.OK || st.Progress.Reason == "" || strings.Contains(string(raw), "SecretPortal") {
		t.Fatalf("symlink: %s", raw)
	}
	if secret, err := os.ReadFile(outside); err != nil || string(secret) != `{"company":"SecretPortal"}` {
		t.Fatalf("symlink target changed: %v %q", err, secret)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, stateDir, "runs/progress.json", "{nope")
	st = statusOf(t).LastRun
	if st.State != "running" || st.Progress == nil || st.Progress.OK || st.Progress.Reason == "" {
		t.Fatalf("garbage %+v", st.Progress)
	}

	rec.Outcome = outcomeOK
	rec.FinishedAt = now()
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}
	if err := writeRunProgress(stateDir, snap); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	text, _ = mustCode(t, 0, "status")
	if st.State != outcomeOK || st.Progress != nil || strings.Contains(text, "run: reading") {
		t.Fatalf("finished state %s progress %+v\n%s", st.State, st.Progress, text)
	}

	rec.Outcome = outcomeRunning
	rec.FinishedAt = time.Time{}
	rec.PID = 4242
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}
	snap.PID = 4242
	snap.ID = runID(rec)
	snap.At = now()
	snap.Company = "Hidden"
	if err := writeRunProgress(stateDir, snap); err != nil {
		t.Fatal(err)
	}
	old := pidAlive
	t.Cleanup(func() { pidAlive = old })
	pidAlive = func(int) bool { return false }
	hist := runHistoryPath(stateDir, runID(rec))
	st = statusOf(t).LastRun
	text, _ = mustCode(t, 0, "status")
	if st.State != outcomeInterrupted || st.Progress == nil || !st.Progress.OK || st.Progress.Company != "Hidden" || st.Progress.Added == nil || *st.Progress.Added != 4 || st.Progress.Listed != 10 {
		t.Fatalf("interrupted state %s progress %+v\n%s", st.State, st.Progress, text)
	}
	if !strings.Contains(text, "run: reading Hidden (2 of 5); 1 read, 10 listed, 4 added") {
		t.Fatalf("interrupted text:\n%s", text)
	}
	if _, err := os.Lstat(hist); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status wrote a history record: %v", err)
	}
	// A second read still does not write the record.
	_ = statusOf(t)
	if _, err := os.Lstat(hist); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a second status wrote history: %v", err)
	}

	otherDead := snap
	otherDead.ID = "20260101T000000.000Z-9"
	otherDead.Company = "OtherCo"
	otherDead.At = now()
	if err := writeRunProgress(stateDir, otherDead); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	raw, err = json.Marshal(st.Progress)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != outcomeInterrupted || st.Progress == nil || st.Progress.OK || st.Progress.Company != "" || strings.Contains(string(raw), "OtherCo") {
		t.Fatalf("another run while interrupted: %s", raw)
	}
	text, _ = mustCode(t, 0, "status")
	if strings.Contains(text, "OtherCo") {
		t.Fatalf("text named the other run:\n%s", text)
	}

	if err := os.Remove(runsPath(stateDir, runProgressFile)); err != nil {
		t.Fatal(err)
	}
	st = statusOf(t).LastRun
	if st.State != outcomeInterrupted || st.Progress != nil {
		t.Fatalf("missing snapshot is not a zero report: %+v", st.Progress)
	}
}

func TestStatusJSONUnreadableRunRecordIsUnknown(t *testing.T) {
	for name, content := range map[string]string{
		"corrupt":        "{nope",
		"empty":          "",
		"wrong version":  `{"v":7,"started_at":"2026-10-18T15:00:00Z","outcome":"ok"}`,
		"bad outcome":    `{"v":1,"started_at":"2026-10-18T15:00:00Z","outcome":"great"}`,
		"no start":       `{"v":1,"outcome":"ok"}`,
		"trailing data":  `{"v":1,"started_at":"2026-10-18T15:00:00Z","outcome":"ok"} {}`,
		"oversized":      `{"v":1,"started_at":"2026-10-18T15:00:00Z","outcome":"ok","error":"` + strings.Repeat("x", maxRunRecord) + `"}`,
		"missing fields": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, stateDir := setup(t)
			mustCode(t, 0, "init")
			writeStateFile(t, stateDir, "runs/last.json", content)
			s := statusOf(t)
			if s.LastRun.OK || s.LastRun.State != "unknown" || s.LastRun.Reason == "" {
				t.Errorf("last run: %+v", s.LastRun)
			}
			if !s.Backends.OK {
				t.Error("an unreadable run record took other facets with it")
			}
		})
	}
}

// Not being able to write last.json fails the run. The pipeline's work is in
// the ledger, and the failure is on stderr, but a finished record that never
// landed must not exit 0.
func TestRunRecordWriteFailureFailsTheRun(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	wire(t, fixture(), &fakeNotifier{}, nil)
	writeStateFile(t, stateDir, "runs", "a file where the runs directory should be")
	_, e := mustCode(t, 1, "run-once")
	if !strings.Contains(e, "could not record the run") || !strings.Contains(e, "could not save the finished run record") {
		t.Errorf("stderr %q", e)
	}
}

func TestRunErrorTextIsBounded(t *testing.T) {
	long := errors.New("boom\n" + strings.Repeat("é", 5000) + "\x00\xff")
	got := runErrorText(long)
	if n := len([]rune(got)); n > maxRunErrorRunes+1 || strings.ContainsAny(got, "\n\x00") {
		t.Errorf("error text: %d runes, %q", n, got[:20])
	}
}

func TestRunRecordIsPrivateAndReplacedWhole(t *testing.T) {
	_, stateDir := setup(t)
	for i := 0; i < 3; i++ {
		rec := runRecord{PID: i + 1, StartedAt: time.Now(), Outcome: outcomeOK}
		if err := writeRunRecord(stateDir, rec); err != nil {
			t.Fatal(err)
		}
	}
	st, err := os.Stat(runRecordPath(stateDir))
	if err != nil || (ownermode.Enforced(t) && st.Mode().Perm() != 0o600) {
		t.Fatalf("record mode: %v %v", st, err)
	}
	ents, _ := os.ReadDir(filepath.Dir(runRecordPath(stateDir)))
	if len(ents) != 1 {
		t.Errorf("temp files left behind: %v", ents)
	}
	r, err := readRunRecord(stateDir)
	if err != nil || r.PID != 3 {
		t.Errorf("record: %+v %v", r, err)
	}
}

// A ledger that takes longer to fold than statusTimeout (a 1.1 GB ledger on a
// loaded Mac took 52 s, 2026-11-23, past the app's 15 s) must not hold status:
// the ledger facet says it could not be read in time, never zero, and the rest
// still answer, the spend read included (it runs before the ledger wait).
func TestStatusJSONSlowLedgerReadIsBoundedAndUnknown(t *testing.T) {
	cfgPath, stateDir := setup(t)
	initWithLLM(t, cfgPath)
	writeStateFile(t, stateDir, "budget/llm-"+today()+".json", llmLedgerFixture)
	if err := os.MkdirAll(filepath.Join(stateDir, "ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	done := make(chan struct{})
	var doneOnce sync.Once
	oldRead, oldTimeout := statusLedgerRead, statusTimeout
	statusLedgerRead = func(string) (ledger.Snapshot, error) {
		defer doneOnce.Do(func() { close(done) })
		<-release
		return ledger.Snapshot{}, nil
	}
	statusTimeout = 300 * time.Millisecond
	var startedRead bool
	t.Cleanup(func() {
		close(release)
		if startedRead {
			<-done
		}
		statusLedgerRead, statusTimeout = oldRead, oldTimeout
	})

	startedRead = true
	started := time.Now()
	s := statusOf(t)
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("status waited %v on a slow ledger read", took)
	}
	if s.Ledger.OK || s.Ledger.Total != 0 || !strings.Contains(s.Ledger.Reason, "deadline") {
		t.Errorf("ledger facet = %+v, want not ok, no count, a deadline reason", s.Ledger)
	}
	if l := llmItem(t, s); !l.OK || l.SpentUSD == nil {
		t.Errorf("the slow ledger took the spend read with it: %+v", l)
	}
	if !s.Config.OK || !s.Daemon.OK {
		t.Errorf("other facets: config %+v daemon %+v", s.Config, s.Daemon)
	}
}

// A fold that finished is reported even when the deadline has also passed:
// with both ready, select used to pick either, so a slow spend read made a
// finished ledger read "unknown" about half the time (found by review of
// e28a3332 as a TestStatusJSONHeldBudgetLockIsBoundedAndUnknown flake).
func TestStatusLedgerWaitPrefersAFinishedFold(t *testing.T) {
	_, stateDir := setup(t)
	e := &env{stateDir: stateDir}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 200 {
		r := ledgerRead{dir: filepath.Join(stateDir, "ledger"), done: make(chan ledgerReadResult, 1)}
		r.done <- ledgerReadResult{snap: ledger.Snapshot{}, err: nil}
		if f := e.ledgerFacetOfRead(ctx, r); !f.OK || strings.Contains(f.Reason, "did not finish") {
			t.Fatalf("try %d: a finished fold was reported as %+v", i, f.facet)
		}
	}
	// A fold still running at the deadline stays unknown.
	r := ledgerRead{dir: filepath.Join(stateDir, "ledger"), done: make(chan ledgerReadResult, 1)}
	if f := e.ledgerFacetOfRead(ctx, r); f.OK || !strings.Contains(f.Reason, "did not finish") {
		t.Fatalf("a running fold at the deadline: %+v", f.facet)
	}
}
