package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
)

func TestDefaultTimezoneDetectsLocalIANA(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	def := config.Default()
	if def.Schedule.Timezone != "America/New_York" {
		t.Fatalf("Default().Schedule.Timezone = %q, want America/New_York", def.Schedule.Timezone)
	}
}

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

func TestStatusDecisionKeyFacetHonorsNoKeychain(t *testing.T) {
	setup(t)
	mustCode(t, 0, "init")

	// With VANI_NO_KEYCHAIN=1 and OPENROUTER_API_KEY unset: keychainRead must NOT be called.
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	t.Setenv("OPENROUTER_API_KEY", "")
	keychainCalled := false
	oldRead := keychainRead
	t.Cleanup(func() { keychainRead = oldRead })
	keychainRead = func(context.Context, string) (string, error) {
		keychainCalled = true
		return "secret-key", nil
	}

	s := statusOf(t)
	if keychainCalled {
		t.Fatal("status called keychainRead while VANI_NO_KEYCHAIN=1")
	}
	if s.DecisionKey == nil || !s.DecisionKey.Configured || s.DecisionKey.Ready {
		t.Fatalf("DecisionKey with no env and VANI_NO_KEYCHAIN=1 = %+v, want configured=true ready=false", s.DecisionKey)
	}

	// With OPENROUTER_API_KEY set: ready from environment, never leaks the value.
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test-value-never-leak")
	rawOut, _ := mustCode(t, 0, "status", "--json")
	if strings.Contains(rawOut, "sk-or-test-value-never-leak") {
		t.Fatal("status --json leaked API key value")
	}
	var parsed statusJSON
	if err := json.Unmarshal([]byte(rawOut), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.DecisionKey == nil || !parsed.DecisionKey.Ready || parsed.DecisionKey.Source != keyFromEnvironment {
		t.Fatalf("DecisionKey with env set = %+v, want ready=true source=environment", parsed.DecisionKey)
	}

	// With VANI_NO_KEYCHAIN unset and env unset: reads from Keychain seam.
	t.Setenv("VANI_NO_KEYCHAIN", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	s = statusOf(t)
	if !keychainCalled || s.DecisionKey == nil || !s.DecisionKey.Ready || s.DecisionKey.Source != keyFromKeychain {
		t.Fatalf("DecisionKey from keychain = %+v (called=%v), want ready=true source=keychain", s.DecisionKey, keychainCalled)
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
	setup(t)
	oldTTY := onboardIsTTY
	t.Cleanup(func() { onboardIsTTY = oldTTY })
	onboardIsTTY = func() bool { return false }

	out, _ := mustCode(t, 0, "onboard",
		"--json",
		"--ats", "gh",
		"--token", "stripe",
		"--company", "Stripe",
		"--target-summary", cleanSummary,
		"--identifying-words", kbTestOwnWord,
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
