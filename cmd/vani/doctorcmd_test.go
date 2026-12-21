package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/eval"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/ledger"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/track"
)

type doctorStream struct {
	text string
	done bool
}

func (s *doctorStream) Next() (llm.Chunk, error) {
	if !s.done {
		s.done = true
		return llm.Chunk{Kind: llm.ChunkText, Text: s.text}, nil
	}
	return llm.Chunk{}, io.EOF
}
func (s *doctorStream) Response() (llm.Response, error) {
	return llm.Response{Message: llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock{Text: s.text}}}, StopReason: llm.StopEndTurn}, nil
}
func (s *doctorStream) Close() error { return nil }

// doctorFake answers each part with a fixed reply and keeps what was sent.
type doctorFake struct {
	boards, drops string
	sent          []string
}

func (f *doctorFake) Name() string { return "fake" }
func (f *doctorFake) Capability(model string) (llm.Capability, bool) {
	return llm.Capability{Provider: "fake", Model: model, MaxOutputTokens: 64000}, true
}
func (f *doctorFake) Stream(_ context.Context, req llm.Request) (llm.Stream, error) {
	all := req.System + "\n" + req.Messages[0].Text()
	f.sent = append(f.sent, all)
	reply := f.boards
	if strings.Contains(req.System, "audit the drop decisions") {
		reply = f.drops
	}
	if reply == "echo" {
		reply = doctorEcho(strings.Contains(req.System, "audit the drop decisions"), req.Messages[0].Text())
	}
	return &doctorStream{text: reply}, nil
}

const doctorSponsorTitle = "Engineer Needing Sponsorship Review"

// doctorSetup writes a config (with a sponsorship drop rule), three runs in
// which gh:acme read nothing, their logs (naming the home directory), and a
// ledger of dropped postings, one of them dropped on sponsorship.
func doctorSetup(t *testing.T) (state string, home string) {
	t.Helper()
	return doctorSetupDrops(t, true)
}

// doctorSetupDrops is doctorSetup; leftOut says whether the ledger also holds
// the two drops the sample leaves out (the sponsorship one and the owner's
// exclusion).
func doctorSetupDrops(t *testing.T, leftOut bool) (state string, home string) {
	t.Helper()
	cfgPath, state := setup(t)
	fixedNow(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.Default()
	cfg.TargetSummary = "early-career ML systems roles"
	cfg.LLM = config.LLM{Provider: "anthropic", Model: "claude-test", InputNanoUSDPerToken: 3000, OutputNanoUSDPerToken: 15000}
	cfg.Decide.DailyUSD.LLM = 5
	cfg.Watchlist = []sources.Board{{ATS: "gh", Token: "acme", Company: "Acme"}, {ATS: "gh", Token: "quiet", Company: "Quiet"}, {ATS: "gh", Token: "loud", Company: "Loud"}}
	cfg.DropRules = []config.DropRule{
		{Slot: "role_fit", Values: []string{"mismatch_domain"}, MinOpenRouterProb: 0.9},
		{Slot: "sponsorship", Values: []string{"no_sponsorship"}, MinOpenRouterProb: 0.9},
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "boards-api.greenhouse.io")
	writeConfig(t, cfgPath, cfg)
	// The owner's identifying words: a made-up name stands in for theirs.
	if err := os.MkdirAll(filepath.Join(state, "tracks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "tracks", track.WordsFile), []byte(doctorOwnerWord+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	zero := 0
	for i := range 3 {
		r := runRecord{V: 1, PID: 100 + i, StartedAt: time.Date(2026, 11, 10+i, 9, 0, 0, 0, time.UTC), Outcome: "ok"}
		// gh:quiet was read but the record's size bound left it unnamed;
		// gh:loud failed with an error naming a work-authorization page.
		r.Boards = &boardsReport{Configured: 3, Read: 2, Failed: 1, Unrecorded: 1, Items: []boardReport{
			{ATS: "gh", Token: "acme", Company: "Acme", Outcome: boardRead, Listed: &zero},
			{ATS: "gh", Token: "loud", Company: "Loud", Outcome: boardFailed, Error: "loud: the visa sponsorship page timed out"},
		}}
		if err := writeRunHistory(state, r); err != nil {
			t.Fatal(err)
		}
		log := "vani: board gh/acme: details {Listed:0 Requests:1 Prefiltered:0}\n" +
			"vani: board gh/acme: failed reading " + filepath.Join(home, "Library", "x.json") + ": permission denied\n" +
			"vani: board gh/acme: answer failed for " + doctorOwnerWord + "'s resume: timed out\n" +
			"vani: inbox: work authorization check failed\n" +
			"vani: board gh/acme: {New:0 Unchanged:0 Missed:0 Dead:0}\n" +
			"vani: board gh/quiet: {New:1 Unchanged:11 Missed:0 Dead:0}\n"
		if err := os.WriteFile(filepath.Join(state, runRecordDir, runHistoryDir, runID(r)+".log"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	l, err := ledger.Open(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	add := func(key, title string, ann map[string]string) {
		p := posting.Posting{Key: posting.Key(key), ATS: "gh", Company: "Acme", Title: title, Description: "Build things for " + title}
		if err := l.Append(context.Background(), ledger.Event{V: 1, At: jobsT0, Key: p.Key, Status: posting.Dropped, Posting: &p, Annotations: ann}); err != nil {
			t.Fatal(err)
		}
	}
	add("gh:acme:1", "Account Executive", map[string]string{"triage.backend": "title", "triage.role_fit": "mismatch_domain"})
	add("gh:acme:2", "Welder", map[string]string{"triage.backend": "d1-ultra", "triage.role_fit": "mismatch_domain", "triage.role_fit.p": "0.97"})
	if leftOut {
		add("gh:acme:3", doctorSponsorTitle, map[string]string{"triage.backend": "d1-ultra", "triage.sponsorship": "no_sponsorship", "triage.sponsorship.p": "0.95"})
		add("gh:acme:4", doctorExcludedTitle, map[string]string{"triage.backend": eval.ExcludeBackend, eval.AnnExcludeMatched: "description: no clearance"})
	}
	return state, home
}

const (
	doctorOwnerWord     = "zorblaxquill" // stands for the owner's name in identifying-words.txt
	doctorExcludedTitle = "Engineer Dropped By An Owner Exclusion"
)

// doctorEcho answers every board and posting a request's user message sent
// (the system prompt's schema examples are not data), as a model that did its
// job would, so a test can tell a complete review from a partial one.
func doctorEcho(drops bool, req string) string {
	if drops {
		var ds []string
		for _, m := range regexp.MustCompile(`"key":"([^"]+)"`).FindAllStringSubmatch(req, -1) {
			ds = append(ds, `{"key":"`+m[1]+`","verdict":"correct_drop","cause":"none","why":"fine"}`)
		}
		return `{"drops":[` + strings.Join(ds, ",") + `],"patterns":[]}`
	}
	var bs []string
	for _, m := range regexp.MustCompile(`"board":"([^"]+)"`).FindAllStringSubmatch(req, -1) {
		bs = append(bs, `{"board":"`+m[1]+`","verdict":"unclear","confidence":"low","evidence":"e","next_step":"n"}`)
	}
	return `{"boards":[` + strings.Join(bs, ",") + `],"patterns":[]}`
}

// doctorSeams replaces the provider and the spend reader; built reports
// whether a provider was asked for.
func doctorSeams(t *testing.T, f *doctorFake, spent int64) (built *bool) {
	t.Helper()
	b := false
	oldP, oldS := doctorProvider, doctorSpent
	doctorProvider = func(context.Context, *wired) (llm.Provider, error) { b = true; return f, nil }
	doctorSpent = func(context.Context, string) (int64, error) { return spent, nil }
	t.Cleanup(func() { doctorProvider, doctorSpent = oldP, oldS })
	return &b
}

func TestDoctorDryRunSendsAndWritesNothing(t *testing.T) {
	state, home := doctorSetup(t)
	built := doctorSeams(t, &doctorFake{}, 0)
	out, _ := mustCode(t, 0, "doctor", "--dry-run", "--show")
	if *built {
		t.Fatal("a dry run built a provider")
	}
	if _, err := os.Stat(filepath.Join(state, doctorReportDir)); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote a report: %v", err)
	}
	// gh:quiet, unnamed by every record, is read back from the logs (3 runs),
	// so it is not reported as a board no run reached; gh:acme, which the
	// records name, is not read back twice.
	if strings.Contains(out, `"board":"gh:quiet"`) {
		t.Errorf("a board recovered from the logs was signalled:\n%s", out)
	}
	for _, want := range []string{"3 board reads the records left unnamed recovered from run logs", "boards tripped a signal", "dropped postings sampled", "worst case", "zero_every_run", "Listed:0 Requests:1 Prefiltered:0"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	doctorNoPersonal(t, out, home)
}

// doctorNoPersonal fails when sent text carries anything about work
// authorization or names the owner's home directory or user name.
func doctorNoPersonal(t *testing.T, sent, home string) {
	t.Helper()
	low := strings.ToLower(sent)
	for _, bad := range []string{"sponsor", "visa", "work authorization", "clearance", doctorOwnerWord,
		strings.ToLower(home), strings.ToLower(filepath.Base(home)), strings.ToLower(doctorExcludedTitle)} {
		if strings.Contains(low, bad) {
			t.Errorf("sent text carries %q", bad)
		}
	}
	if !strings.Contains(sent, "~") {
		t.Error("the home path was not folded to ~")
	}
}

// The text report says how many dropped postings the sample left out, in the
// words of the sampled line beside it, and says nothing when none were left
// out. The count alone: the classes are the owner's own rules and stay in the
// JSON plan (drops_left_out), so no personal word reaches the text.
func TestDoctorTextReportNamesTheDropsLeftOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		leftOut  bool
		wantLine string
	}{
		{"with left-out drops", true, "doctor: 2 dropped posting(s) left out of the sample (their class is decided by the owner's own rules and is never sent)"},
		{"without", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, home := doctorSetupDrops(t, tc.leftOut)
			doctorSeams(t, &doctorFake{}, 0)
			out, _ := mustCode(t, 0, "doctor", "--dry-run", "--show")
			if !strings.Contains(out, "dropped postings sampled") {
				t.Fatalf("no sampled line:\n%s", out)
			}
			if tc.wantLine == "" {
				if strings.Contains(out, "left out of the sample") {
					t.Errorf("a plan with no left-out drops reported some:\n%s", out)
				}
			} else if !strings.Contains(out, tc.wantLine) {
				t.Errorf("text report lacks %q:\n%s", tc.wantLine, out)
			}
			doctorNoPersonal(t, out, home)
		})
	}
}

func TestDoctorRefusesBeforeBuildingAProvider(t *testing.T) {
	doctorSetup(t)
	built := doctorSeams(t, &doctorFake{}, 0)
	mustCode(t, 2, "doctor") // no --budget-usd
	mustCode(t, 2, "doctor", "--budget-usd", "1000")
	mustCode(t, 2, "doctor", "--show", "--budget-usd", "5")
	mustCode(t, 2, "doctor", "--dry-run", "--sample", "999")
	if _, e := mustCode(t, 1, "doctor", "--budget-usd", "0.01"); !strings.Contains(e, "over --budget-usd") {
		t.Errorf("stderr %q", e)
	}
	*built = false
	doctorSeams(t, &doctorFake{}, 4_900_000_000) // $4.90 of the $5 cap spent
	if _, e := mustCode(t, 1, "doctor", "--budget-usd", "5"); !strings.Contains(e, "headroom") {
		t.Errorf("stderr %q", e)
	}
	if *built {
		t.Fatal("a refused run built a provider")
	}
}

// A reply that judges nothing it was sent is a partial review: the report is
// written, everything is named as not examined, and the command fails.
func TestDoctorPartialReviewFailsTheCommand(t *testing.T) {
	state, _ := doctorSetup(t)
	doctorSeams(t, &doctorFake{boards: `{"boards":[],"patterns":[]}`, drops: `{"drops":[],"patterns":[]}`}, 0)
	_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
	if !strings.Contains(e, "boards: judged 0 of the") || !strings.Contains(e, "drops: judged 0 of the") {
		t.Fatalf("stderr %q", e)
	}
	mds, _ := filepath.Glob(filepath.Join(state, doctorReportDir, "*.md"))
	if len(mds) != 1 {
		t.Fatalf("reports %v", mds)
	}
	if md, _ := os.ReadFile(mds[0]); !strings.Contains(string(md), "Not examined (signalled, but not judged") || !strings.Contains(string(md), "gh:acme") {
		t.Fatalf("report:\n%s", md)
	}
	// The JSON reply of a partial review says it failed and still names the
	// report, so the Mac app can open what was judged.
	out, _ := mustCode(t, 1, "doctor", "--json", "--budget-usd", "5")
	var reply struct {
		Report, Error, Code string
		Worst               float64 `json:"worst_case_usd"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if !strings.HasSuffix(reply.Report, ".md") || !strings.Contains(reply.Error, "judged 0 of the") || reply.Code != codeRuntime || reply.Worst <= 0 {
		t.Fatalf("%+v", reply)
	}
	if _, err := os.Stat(strings.TrimSuffix(reply.Report, ".md") + ".json"); err != nil {
		t.Fatalf("the named report has no .json: %v", err)
	}
}

func TestDoctorRealRunWritesTheReport(t *testing.T) {
	state, home := doctorSetup(t)
	f := &doctorFake{boards: "echo", drops: "echo"}
	doctorSeams(t, f, 0)
	out, _ := mustCode(t, 0, "doctor", "--budget-usd", "5")
	if len(f.sent) != 2 {
		t.Fatalf("%d requests", len(f.sent))
	}
	doctorNoPersonal(t, strings.Join(f.sent, "\n"), home)
	if strings.Contains(strings.Join(f.sent, "\n"), doctorSponsorTitle) {
		t.Fatal("a posting dropped on sponsorship was sampled")
	}
	mds, _ := filepath.Glob(filepath.Join(state, doctorReportDir, "*.md"))
	jss, _ := filepath.Glob(filepath.Join(state, doctorReportDir, "*.json"))
	if len(mds) != 1 || len(jss) != 1 || !strings.Contains(out, "report written to") {
		t.Fatalf("reports %v %v\n%s", mds, jss, out)
	}
	md, _ := os.ReadFile(mds[0])
	// Every board and drop was judged: none is named as not examined, and the
	// withheld lines are counted.
	if strings.Contains(string(md), "Not examined") || !strings.Contains(string(md), "| gh:acme | unclear |") ||
		!strings.Contains(string(md), "were withheld for an identifying word") {
		t.Fatalf("report:\n%s", md)
	}
	// gh:loud's error names a visa page: the board is judged, its error withheld.
	if sent := strings.Join(f.sent, "\n"); !strings.Contains(sent, `"board":"gh:loud"`) || !strings.Contains(sent, doctorWithheld) {
		t.Fatalf("gh:loud not sent with its error withheld:\n%s", sent)
	}
}

// Nothing is sent when the identifying-word list cannot be read, when the
// target summary holds an identifying word, or when no run record can be read.
func TestDoctorRefusesWhatItCannotScreenOrJudge(t *testing.T) {
	t.Run("words unreadable", func(t *testing.T) {
		state, _ := doctorSetup(t)
		built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		p := filepath.Join(state, "tracks", track.WordsFile)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o700); err != nil { // a directory cannot be read as the list
			t.Fatal(err)
		}
		if _, e := mustCode(t, 1, "doctor", "--budget-usd", "5"); !strings.Contains(e, "identifying-word list is unreadable") || *built {
			t.Fatalf("stderr %q, built %v", e, *built)
		}
	})
	// doctor has no override flag: with no personal terms to screen against, the
	// summary, log lines and drops cannot be checked, so nothing is sent.
	for name, write := range map[string]func(p string) error{
		"words file missing": os.Remove,
		"words file empty":   func(p string) error { return os.WriteFile(p, []byte("\n"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			state, _ := doctorSetup(t)
			built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
			if err := write(filepath.Join(state, "tracks", track.WordsFile)); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"doctor", "--budget-usd", "5"}, {"doctor", "--dry-run"}} {
				_, e := mustCode(t, 1, args...)
				if !strings.Contains(e, track.WordsFile) || !strings.Contains(e, "nothing is sent") || *built {
					t.Fatalf("%v: stderr %q, built %v", args, e, *built)
				}
			}
		})
	}
	t.Run("target names the owner", func(t *testing.T) {
		state, _ := doctorSetup(t)
		built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		cfgPath := os.Getenv("VANI_CONFIG")
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TargetSummary = "roles fit for " + doctorOwnerWord
		writeConfig(t, cfgPath, cfg)
		_ = state
		if _, e := mustCode(t, 1, "doctor", "--budget-usd", "5"); !strings.Contains(e, "target_summary holds") || *built {
			t.Fatalf("stderr %q, built %v", e, *built)
		}
	})
	t.Run("no history", func(t *testing.T) {
		state, _ := doctorSetup(t)
		built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		files, _ := filepath.Glob(filepath.Join(state, runRecordDir, runHistoryDir, "*.json"))
		for _, f := range files {
			if err := os.WriteFile(f, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, e := mustCode(t, 1, "doctor", "--dry-run"); !strings.Contains(e, "no run record could be read") || *built {
			t.Fatalf("stderr %q", e)
		}
	})
}

// A part that fails exits non-zero, and the report is still written with the failure in it.
func TestDoctorFailedPartFailsTheCommand(t *testing.T) {
	state, _ := doctorSetup(t)
	doctorSeams(t, &doctorFake{boards: `{"boards":[],"patterns":[]}`, drops: "I will not answer in JSON."}, 0)
	_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
	if !strings.Contains(e, "drops: doctor: the reply holds no JSON object") {
		t.Fatalf("stderr %q", e)
	}
	mds, _ := filepath.Glob(filepath.Join(state, doctorReportDir, "*.md"))
	if len(mds) != 1 {
		t.Fatalf("reports %v", mds)
	}
	if md, _ := os.ReadFile(mds[0]); !strings.Contains(string(md), "The drop review did not complete") {
		t.Fatalf("report hides the failure:\n%s", md)
	}
}

func TestReadTailBounds(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := readTail(filepath.Join(dir, "missing.log"), 10); err == nil {
		t.Error("a missing log read")
	}
	if _, _, err := readTail(dir, 10); err == nil {
		t.Error("a directory read as a log")
	}
	p := filepath.Join(dir, "big.log")
	if err := os.WriteFile(p, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, cut, err := readTail(p, 6)
	if err != nil || !cut || string(b) != "abcdef" {
		t.Fatalf("%q %v %v", b, cut, err)
	}
	b, cut, err = readTail(p, 100)
	if err != nil || cut || len(b) != 16 {
		t.Fatalf("%q %v %v", b, cut, err)
	}
	if err := os.Symlink(p, filepath.Join(dir, "link.log")); err != nil {
		t.Fatal(err)
	}
	if b, _, err := readTail(filepath.Join(dir, "link.log"), 10); err == nil {
		t.Errorf("a symlinked leaf was read as a log: %q", b)
	}
}

func TestDoctorRedactorFoldsHomeAndUser(t *testing.T) {
	t.Setenv("HOME", "/Users/someone")
	t.Setenv("USERPROFILE", "/Users/someone") // the home os.UserHomeDir reads on Windows
	r := doctorRedactor()
	got := r("open /Users/someone/Library/x: denied; SomeOne's access_token=abc123")
	if strings.Contains(strings.ToLower(got), "someone") || !strings.Contains(got, "~/Library/x") || strings.Contains(got, "abc123") {
		t.Fatalf("%q", got)
	}
	// A character whose lower case is longer ("İ") once switched the fold off
	// for the whole line.
	got = r("İstanbul board failed for SOMEONE and someone")
	if strings.Contains(strings.ToLower(got), "someone") {
		t.Fatalf("non-ASCII line kept the user name: %q", got)
	}
}

func TestSponsorshipSlotCoversWorkAuthorizationNames(t *testing.T) {
	for _, s := range []string{"sponsorship", "model:sponsorship", "work_authorization", "citizenship", "security_clearance", "h1b_status", "title:opt", "visa_type", "green_card"} {
		if !sponsorshipSlot(s) {
			t.Errorf("%q not treated as work authorization", s)
		}
	}
	for _, s := range []string{"role_fit", "seniority", "model:other", "title:options", "category", "work_mode"} {
		if sponsorshipSlot(s) {
			t.Errorf("%q treated as work authorization", s)
		}
	}
}

func TestDoctorEnforcesUnifiedOwnerIdentityOnTargetSummary(t *testing.T) {
	basePath := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(basePath, []byte(`{"header":{"name":"ZqDoctorHeader"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, secret := range []string{"ZqDoctorHeader", "ZqDoctorJarvis", "zqdoctorsite.example"} {
		t.Run("rejects_"+secret, func(t *testing.T) {
			doctorSetup(t)
			built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
			setFakeJarvis(t, &afJarvisStore{
				keys:   []string{"given_name", "website"},
				values: map[string]string{"given_name": "ZqDoctorJarvis", "website": "https://zqdoctorsite.example"},
			}, time.Second)
			cfgPath := os.Getenv("VANI_CONFIG")
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg.KB.Bank = writeBank(t, 0)
			cfg.KB.BaseSelection = basePath
			cfg.KB.Selections = []string{basePath}
			cfg.TargetSummary = "ML systems roles for " + secret
			writeConfig(t, cfgPath, cfg)

			_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
			if *built {
				t.Fatalf("doctor built a provider despite %q in target_summary", secret)
			}
			if !strings.Contains(e, "target_summary") || !strings.Contains(e, "nothing is sent") {
				t.Fatalf("unexpected refusal for %q: %q", secret, e)
			}
			if strings.Contains(strings.ToLower(e), strings.ToLower(secret)) {
				t.Errorf("doctor refusal echoed matched term %q: %q", secret, e)
			}
		})
	}

	t.Run("malformed_letterhead_fails_closed", func(t *testing.T) {
		doctorSetup(t)
		built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		badBase := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(badBase, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfgPath := os.Getenv("VANI_CONFIG")
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.KB.Bank = writeBank(t, 0)
		cfg.KB.BaseSelection = badBase
		cfg.KB.Selections = []string{badBase}
		writeConfig(t, cfgPath, cfg)

		_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
		if *built || !strings.Contains(e, "nothing is sent") {
			t.Fatalf("expected fail-closed refusal on malformed letterhead; built=%v stderr=%q", *built, e)
		}
	})

	t.Run("jarvis_error_fails_closed", func(t *testing.T) {
		doctorSetup(t)
		built := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		setFakeJarvis(t, &afJarvisStore{
			listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"},
		}, time.Second)

		_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
		if *built || !strings.Contains(e, "nothing is sent") {
			t.Fatalf("expected fail-closed refusal on Jarvis error; built=%v stderr=%q", *built, e)
		}
	})
}
