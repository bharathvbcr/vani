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
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/track"
	"github.com/bharathvbcr/decide"
)

// Every identity value here is synthetic.
var summaryIdentSecrets = []string{"ZqSummaryHeader", "ZqSummaryJarvis", "zqsummarysite.example"}

// summaryIdentSetup installs a fake Jarvis and returns the path of a
// letterhead naming the synthetic owner.
func summaryIdentSetup(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(base, []byte(`{"header":{"name":"ZqSummaryHeader"},"sections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	setFakeJarvis(t, &afJarvisStore{
		keys:   []string{"given_name", "website"},
		values: map[string]string{"given_name": "ZqSummaryJarvis", "website": "https://zqsummarysite.example"},
	}, time.Second)
	return base
}

func notEchoed(t *testing.T, what, got, secret string) {
	t.Helper()
	if strings.Contains(strings.ToLower(got), strings.ToLower(secret)) {
		t.Errorf("%s echoes the matched value: %s", what, got)
	}
}

func TestCheckPromptSummaryRefusesLetterheadAndJarvisIdentity(t *testing.T) {
	base := summaryIdentSetup(t)
	for _, secret := range summaryIdentSecrets {
		for _, variant := range []string{secret, strings.ToUpper(secret)} {
			summary := "ML systems engineering roles for " + variant
			_, stateDir, cfg := summaryConfig(t, summary, kbTestOwnWord)
			cfg.KB.BaseSelection = base
			err := checkPromptSummary(cfg, stateDir, false)
			if err == nil {
				t.Fatalf("accepted a summary naming %q", variant)
			}
			notEchoed(t, "the error", err.Error(), variant)

			// The words-list waiver must not waive the identity check.
			_, stateDir, cfg = summaryConfig(t, summary) // no words file
			cfg.KB.BaseSelection = base
			err = checkPromptSummary(cfg, stateDir, true)
			if err == nil || !strings.Contains(err.Error(), "owner-identifying") {
				t.Fatalf("waived words list, summary naming %q: %v", variant, err)
			}
			notEchoed(t, "the waived error", err.Error(), variant)
		}
	}
	_, stateDir, cfg := summaryConfig(t, cleanSummary, kbTestOwnWord)
	cfg.KB.BaseSelection = base
	if err := checkPromptSummary(cfg, stateDir, false); err != nil {
		t.Fatalf("clean summary refused: %v", err)
	}
}

func TestCheckPromptSummaryFailsClosedWhenIdentityUnreadable(t *testing.T) {
	t.Run("malformed letterhead", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stateDir, cfg := summaryConfig(t, cleanSummary, kbTestOwnWord)
		cfg.KB.BaseSelection = bad
		if err := checkPromptSummary(cfg, stateDir, false); err == nil {
			t.Fatal("passed with a letterhead that cannot be read")
		}
	})
	t.Run("jarvis down", func(t *testing.T) {
		setFakeJarvis(t, &afJarvisStore{listErr: &jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis down"}}, time.Second)
		_, stateDir, cfg := summaryConfig(t, cleanSummary, kbTestOwnWord)
		if err := checkPromptSummary(cfg, stateDir, false); err == nil {
			t.Fatal("passed with Jarvis unreadable")
		}
	})
}

func TestDoctorRefusesOwnerIdentityInTargetSummary(t *testing.T) {
	run := func(t *testing.T, summary, base string) (stderr string, built bool) {
		t.Helper()
		doctorSetup(t)
		b := doctorSeams(t, &doctorFake{boards: "echo", drops: "echo"}, 0)
		cfgPath := os.Getenv("VANI_CONFIG")
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.KB.Bank = writeBank(t, 0)
		cfg.KB.BaseSelection, cfg.KB.Selections = base, []string{base}
		cfg.TargetSummary = summary
		writeConfig(t, cfgPath, cfg)
		_, e := mustCode(t, 1, "doctor", "--budget-usd", "5")
		return e, *b
	}
	for _, secret := range summaryIdentSecrets {
		t.Run(secret, func(t *testing.T) {
			e, built := run(t, "ML systems roles for "+secret, summaryIdentSetup(t))
			if built || !strings.Contains(e, "target_summary") || !strings.Contains(e, "nothing is sent") {
				t.Fatalf("built=%v stderr=%q", built, e)
			}
			notEchoed(t, "doctor", e, secret)
		})
	}
	t.Run("unreadable identity", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "bad.json")
		if err := os.WriteFile(bad, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		e, built := run(t, cleanSummary, bad)
		if built || !strings.Contains(e, "nothing is sent") {
			t.Fatalf("built=%v stderr=%q", built, e)
		}
	})
}

func TestSummaryWhatIfTriageNeedsAWordsListUnlessAllowed(t *testing.T) {
	for name, breakWords := range map[string]func(t *testing.T, state string){
		"missing": func(t *testing.T, state string) {
			if err := os.Remove(filepath.Join(state, "tracks", track.WordsFile)); err != nil {
				t.Fatal(err)
			}
		},
		"comments only": func(t *testing.T, state string) { writeKBWords(t, state, "# none yet") },
	} {
		t.Run(name, func(t *testing.T) {
			state := seedMismatchJudgedState(t, 1, 1)
			breakWords(t, state)
			opened := 0
			old := openWhatIfTriager
			t.Cleanup(func() { openWhatIfTriager = old })
			openWhatIfTriager = func(context.Context, config.Config, string, decide.Spend) (decide.Decider, error) {
				opened++
				return fakeWhatIfDecider{fn: func(context.Context, decide.Question) (decide.Answer, error) {
					return decide.Answer{Backend: "fake"}, nil
				}}, nil
			}
			triage := func(draft string, flags ...string) string {
				t.Helper()
				args := append([]string{"relevance", "--json", "--what-if-summary", writeDraft(t, draft), "--what-if-triage"}, flags...)
				o, _ := mustCode(t, 0, args...)
				var r relevanceReply
				if err := json.Unmarshal([]byte(o), &r); err != nil {
					t.Fatal(err)
				}
				if r.SummaryWhatIf == nil || r.SummaryWhatIf.Triage == nil {
					t.Fatalf("no triage result: %s", o)
				}
				return r.SummaryWhatIf.Triage.Error
			}
			if e := triage(cleanSummary); e == "" || opened != 0 {
				t.Fatalf("triage ran without a words list: err=%q opened=%d", e, opened)
			}
			if e := triage(cleanSummary, "--"+kbAllowMissingFlag); e != "" || opened != 1 {
				t.Fatalf("the flag did not allow a clean summary: err=%q opened=%d", e, opened)
			}
			if e := triage("Roles needing H-1B sponsorship", "--"+kbAllowMissingFlag); e == "" || opened != 1 {
				t.Fatalf("the flag waived the built-in terms: err=%q opened=%d", e, opened)
			}
		})
	}
}

func TestDraftAndSuggestRefuseALetterheadTargetSummary(t *testing.T) {
	const secret = "ZqSummaryHeader"
	withSummary := func(t *testing.T) {
		t.Helper()
		base := filepath.Join(t.TempDir(), "base.json")
		if err := os.WriteFile(base, []byte(`{"header":{"name":"`+secret+`"},"sections":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfgPath := os.Getenv("VANI_CONFIG")
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.KB.Bank = writeBank(t, 0)
		cfg.KB.BaseSelection, cfg.KB.Selections = base, []string{base}
		cfg.TargetSummary = "ML inference roles for " + secret
		writeConfig(t, cfgPath, cfg)
	}
	t.Run("draft", func(t *testing.T) {
		p := &draftLLM{text: "should never run"}
		draftSetup(t, goodDraftReq, p, false)
		withSummary(t)
		stdout, _ := mustCode(t, 1, "draft")
		r := draftOut(t, stdout)
		if r.Code != codeConfig || !strings.Contains(r.Error, "target_summary") || len(p.reqs) != 0 {
			t.Fatalf("draft reply = %+v, %d model calls", r, len(p.reqs))
		}
		notEchoed(t, "draft", r.Error, secret)
	})
	t.Run("suggest", func(t *testing.T) {
		sp := &suggestLLM{kinds: map[string]string{"Why Modal?": "essay"}}
		suggestSetup(t, `{"job":{"company":"Modal","title":"Engineer","description":"Build inference systems."},"fields":[{"id":"q1","label":"Why Modal?","kind":"textarea"}]}`, sp)
		withSummary(t)
		stdout, _ := mustCode(t, 1, "suggest")
		r := suggestOut(t, stdout)
		if r.Code != codeConfig || !strings.Contains(r.Error, "target_summary") || len(sp.classify)+len(sp.drafts) != 0 {
			t.Fatalf("suggest reply = %+v", r)
		}
		notEchoed(t, "suggest", r.Error, secret)
	})
}
