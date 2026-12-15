package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/track"
)

func TestConfigCheckFlagsMissingIdentifyingWordsWhenTargetSummarySet(t *testing.T) {
	summaryConfig(t, cleanSummary) // no identifying-words.txt written
	_, stderr := mustCode(t, 1, "config", "check")
	if !strings.Contains(stderr, "identifying-words.txt") {
		t.Fatalf("config check stderr = %q, want mention of identifying-words.txt", stderr)
	}

	// Once identifying-words.txt is created, config check passes.
	cfgPath, stateDir := setup(t)
	mustCode(t, 0, "init")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TargetSummary = cleanSummary
	writeConfig(t, cfgPath, cfg)
	writeKBWords(t, stateDir, kbTestOwnWord)
	mustCode(t, 0, "config", "check")
}

func TestRunOnceListOnlyBypassesMissingIdentifyingWords(t *testing.T) {
	summaryConfig(t, cleanSummary) // target_summary set, no identifying-words.txt
	// --list-only with 0 boards succeeds without calling any model or failing on identifying-words.txt.
	mustCode(t, 0, "run-once", "--list-only", "--no-digest")
}

func TestConfigTargetSummaryReadSetAndWords(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")

	// Initial read: empty summary, missing identifying-words.txt.
	out, _ := mustCode(t, 0, "config", "target-summary")
	var rep targetSummaryReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if rep.TargetSummary != "" || rep.IdentifyingWordsOK || !rep.IdentifyingWordsMissing {
		t.Fatalf("initial reply = %+v", rep)
	}

	// Setting target_summary without identifying-words.txt is refused.
	oldIn := targetSummaryInput
	t.Cleanup(func() { targetSummaryInput = oldIn })
	targetSummaryInput = strings.NewReader(cleanSummary + "\n")
	mustCode(t, 1, "config", "target-summary", "--set")

	// Writing identifying words succeeds without echoing the word.
	targetSummaryInput = strings.NewReader(kbTestOwnWord + "\n")
	out, _ = mustCode(t, 0, "config", "target-summary", "--set-words")
	if strings.Contains(strings.ToLower(out), kbTestOwnWord) {
		t.Fatalf("set-words echoed identifying term: %s", out)
	}
	wordsPath := filepath.Join(stateDir, "tracks", "identifying-words.txt")
	info, err := os.Stat(wordsPath)
	if err != nil {
		t.Fatalf("stat words file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("words file mode = %o, want 0600", info.Mode().Perm())
	}

	// Now setting a clean summary succeeds.
	targetSummaryInput = strings.NewReader(cleanSummary + "\n")
	out, _ = mustCode(t, 0, "config", "target-summary", "--set")
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if rep.TargetSummary != cleanSummary || !rep.IdentifyingWordsOK {
		t.Fatalf("after set reply = %+v", rep)
	}
}

func TestOnboardNonTTYRequiresFlags(t *testing.T) {
	setup(t)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	_, stderr := mustCode(t, 1, "onboard")
	if !strings.Contains(stderr, "not a TTY") {
		t.Fatalf("stderr = %q, want non-TTY error", stderr)
	}
}

func TestOnboardNonInteractiveFlagsFullFlow(t *testing.T) {
	_, stateDir := setup(t)
	writeKBWords(t, stateDir, kbTestOwnWord)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	out, _ := mustCode(t, 0, "onboard",
		"--json",
		"--ats", "gh",
		"--token", "stripe",
		"--company", "Stripe",
		"--target-summary", cleanSummary,
		"--skip-fetch",
	)
	var rep onboardReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal onboard reply: %v\n%s", err, out)
	}
	if !rep.ConfigCreated || rep.BoardAdded != "gh/stripe" || rep.Boards != 1 || !rep.TargetSummarySet || !rep.IdentifyingWordsOK || !rep.ConfigCheckOK {
		t.Fatalf("unexpected onboard reply: %+v", rep)
	}
	// Config check passes cleanly after onboard.
	mustCode(t, 0, "config", "check")
}

func TestOnboardInteractiveTTYFlow(t *testing.T) {
	setup(t)
	oldTTY, oldIn := onboardIsTTY, onboardInput
	t.Cleanup(func() { onboardIsTTY, onboardInput = oldTTY, oldIn })
	onboardIsTTY = func() bool { return true }
	onboardInput = strings.NewReader("gh\nstripe\nStripe\n" + cleanSummary + "\n" + kbTestOwnWord + "\n")

	out, _ := mustCode(t, 0, "onboard", "--skip-fetch")
	if !strings.Contains(out, "onboard complete:") {
		t.Fatalf("stdout = %q, want onboard complete", out)
	}
	mustCode(t, 0, "config", "check")
}

func ownerTerms(t *testing.T, stateDir string) []string {
	t.Helper()
	w, err := track.LoadWords(filepath.Join(stateDir, "tracks"))
	if err != nil {
		t.Fatal(err)
	}
	return w.OwnerTerms()
}

func hasTerm(terms []string, want string) bool {
	for _, x := range terms {
		if strings.EqualFold(x, want) {
			return true
		}
	}
	return false
}

// --set-words adds to the list that is there; only --replace overwrites it.
func TestConfigTargetSummarySetWordsMergesAndReplaces(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	writeKBWords(t, stateDir, "zzalpha", "zzbeta")
	oldIn := targetSummaryInput
	t.Cleanup(func() { targetSummaryInput = oldIn })

	// C is new, B is listed in another letter case: A, B, C and no second B.
	targetSummaryInput = strings.NewReader("zzgamma\nZZBETA\n# comment\n\n")
	out, _ := mustCode(t, 0, "config", "target-summary", "--set-words")
	if strings.Contains(strings.ToLower(out), "zzgamma") {
		t.Fatalf("set-words echoed a term: %s", out)
	}
	terms := ownerTerms(t, stateDir)
	if len(terms) != 3 || !hasTerm(terms, "zzalpha") || !hasTerm(terms, "zzbeta") || !hasTerm(terms, "zzgamma") {
		t.Fatalf("terms after merge = %v, want zzalpha, zzbeta, zzgamma once each", terms)
	}

	// A second identical merge changes nothing.
	targetSummaryInput = strings.NewReader("zzgamma\n")
	mustCode(t, 0, "config", "target-summary", "--set-words")
	if got := ownerTerms(t, stateDir); len(got) != 3 {
		t.Fatalf("terms after repeat merge = %v, want 3", got)
	}

	// Input with no term is refused and leaves the list alone.
	targetSummaryInput = strings.NewReader("# only a comment\n\n")
	mustCode(t, 1, "config", "target-summary", "--set-words")
	if got := ownerTerms(t, stateDir); len(got) != 3 {
		t.Fatalf("terms after empty merge = %v, want 3", got)
	}

	// --replace is the one way to drop the old terms.
	targetSummaryInput = strings.NewReader("zzdelta\n")
	mustCode(t, 0, "config", "target-summary", "--set-words", "--replace")
	got := ownerTerms(t, stateDir)
	if len(got) != 1 || !hasTerm(got, "zzdelta") {
		t.Fatalf("terms after --replace = %v, want zzdelta only", got)
	}

	// --replace without --set-words is a usage error.
	mustCode(t, 2, "config", "target-summary", "--replace")
}

// A merge never overwrites a list it cannot read.
func TestConfigTargetSummarySetWordsKeepsUnreadableList(t *testing.T) {
	_, stateDir := setup(t)
	mustCode(t, 0, "init")
	dir := filepath.Join(stateDir, "tracks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bad := []byte{0xff, 0xfe, 0x00, 0x00}
	path := filepath.Join(dir, "identifying-words.txt")
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	oldIn := targetSummaryInput
	t.Cleanup(func() { targetSummaryInput = oldIn })
	targetSummaryInput = strings.NewReader("zzgamma\n")
	mustCode(t, 1, "config", "target-summary", "--set-words")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(bad) {
		t.Fatalf("unreadable list was rewritten: %q, %v", got, err)
	}
}

// A summary carrying an identifying term is refused inside the update and is
// not saved.
func TestOnboardRefusesIdentifyingSummaryAndDoesNotSave(t *testing.T) {
	cfgPath, stateDir := setup(t)
	writeKBWords(t, stateDir, kbTestOwnWord)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	_, stderr := mustCode(t, 1, "onboard", "--skip-board", "--skip-fetch",
		"--target-summary", "Roles for "+kbTestOwnWord+" in ML systems")
	if strings.Contains(strings.ToLower(stderr), kbTestOwnWord) {
		t.Fatalf("stderr quotes the identifying term: %s", stderr)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TargetSummary != "" {
		t.Fatalf("refused summary was saved: %q", cfg.TargetSummary)
	}
}

// Off a terminal onboard takes no identifying terms from argv, and with no
// list a summary is refused and not saved.
func TestOnboardTakesNoIdentifyingWordsFromArgv(t *testing.T) {
	cfgPath, stateDir := setup(t)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	mustCode(t, 2, "onboard", "--skip-board", "--skip-fetch", "--identifying-words", kbTestOwnWord)
	mustCode(t, 1, "onboard", "--skip-board", "--skip-fetch", "--target-summary", cleanSummary)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TargetSummary != "" {
		t.Fatalf("summary saved with no identifying-words.txt: %q", cfg.TargetSummary)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "tracks", "identifying-words.txt")); err == nil {
		t.Fatal("onboard wrote identifying-words.txt from argv or without terms")
	}
}

// identifying_words_ok is what LoadWords reports, not a constant: an onboard
// with no summary and no list says false.
func TestOnboardIdentifyingWordsOKReflectsList(t *testing.T) {
	_, stateDir := setup(t)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	out, _ := mustCode(t, 0, "onboard", "--json", "--skip-board", "--skip-fetch")
	var rep onboardReply
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if !rep.ConfigCheckOK || rep.IdentifyingWordsOK {
		t.Fatalf("reply with no identifying-words.txt = %+v, want config_check_ok and not identifying_words_ok", rep)
	}

	writeKBWords(t, stateDir, kbTestOwnWord)
	out, _ = mustCode(t, 0, "onboard", "--json", "--skip-board", "--skip-fetch")
	rep = onboardReply{}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if !rep.IdentifyingWordsOK {
		t.Fatalf("reply with a list = %+v, want identifying_words_ok", rep)
	}
}

// Onboard writes the host's timezone into the config it creates; Default and
// init do not read the environment.
func TestOnboardDetectsTimezoneDefaultDoesNot(t *testing.T) {
	cfgPath, _ := setup(t)
	t.Setenv("TZ", "America/New_York")
	if got := config.Default().Schedule.Timezone; got != "America/Los_Angeles" {
		t.Fatalf("Default().Schedule.Timezone = %q, want the fixed America/Los_Angeles", got)
	}
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	mustCode(t, 0, "onboard", "--skip-board", "--skip-fetch")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schedule.Timezone != "America/New_York" {
		t.Fatalf("onboard timezone = %q, want America/New_York", cfg.Schedule.Timezone)
	}
}

// A --list-only run makes no model call, so a summary the identifying-words
// list cannot vouch for does not stop it, in the reload or in the steps; the
// same run without --list-only is refused.
func TestDailyStepsListOnlySkipsSummaryGate(t *testing.T) {
	e, cfgPath, start, _ := advEnv(t)
	start.TargetSummary = cleanSummary
	writeConfig(t, cfgPath, start)
	// no identifying-words.txt
	runs := 0
	_, app := lifecycleApp(t, start)
	app.RunOnce = func(context.Context) error { runs++; return nil }
	app.Tune = func(runOptions) {}

	job := e.dailyJob(app, start, triggerManual, runOptions{ListOnly: true})
	if err := job(context.Background()); err != nil || runs != 1 {
		t.Fatalf("list-only: err %v, runs %d; want the run to go ahead", err, runs)
	}
	job = e.dailyJob(app, start, triggerManual, runOptions{})
	if err := job(context.Background()); err == nil || runs != 1 {
		t.Fatalf("model run: err %v, runs %d; want a refusal and no run", err, runs)
	}
}
