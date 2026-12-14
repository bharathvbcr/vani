package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/track"
)

// failingTransport fails the test immediately if anything tries to use http.DefaultTransport.
type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Fatalf("unexpected network call to %s", r.URL)
	return nil, http.ErrUseLastResponse
}

func TestSupportBundleRedactionAndWithholding(t *testing.T) {
	oldTransport := http.DefaultTransport
	http.DefaultTransport = failingTransport{t: t}
	t.Cleanup(func() { http.DefaultTransport = oldTransport })

	fakeHome := filepath.Join(t.TempDir(), "aliceuser")
	if err := os.MkdirAll(fakeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	oldHome := autofillHome
	autofillHome = func() (string, error) { return fakeHome, nil }
	t.Cleanup(func() { autofillHome = oldHome })

	stateDir := filepath.Join(t.TempDir(), "state")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.MkdirAll(filepath.Join(stateDir, "tracks"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Identifying-words file with a personal term.
	if err := os.WriteFile(filepath.Join(stateDir, "tracks", track.WordsFile), []byte("AcmeSecretCorp\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a valid minimal config.
	cfg := config.Default()
	cfgData, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write private artifacts that must NEVER be read or included.
	if err := os.WriteFile(filepath.Join(stateDir, "bank.json"), []byte(`{"answers":{"ssn":"999-99-9999","secret_bank_marker":"DO_NOT_LEAK_BANK"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "resumes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "resumes", "r.txt"), []byte("DO_NOT_LEAK_RESUME"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "letters"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "letters", "c.txt"), []byte("DO_NOT_LEAK_COVER"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "notes", "n.txt"), []byte("DO_NOT_LEAK_NOTE"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a run record containing a secret, a home path, an OS username, and an identifying word.
	started := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	rec := runRecord{
		Trigger:    "manual",
		Outcome:    outcomeFailed,
		StartedAt:  started,
		FinishedAt: started.Add(15 * time.Second),
		Error:      "request failed with Authorization: Bearer supersecretvalue123456 and key sk-1234567890abcdef1234 at " + fakeHome + "/vault.json",
		Boards: &boardsReport{
			Configured: 2,
			Read:       1,
			Failed:     1,
			Items: []boardReport{
				{
					ATS:     "gh",
					Token:   "example",
					Company: "Example",
					Outcome: boardFailed,
					Error:   "failed for AcmeSecretCorp api_key=topsecret999",
				},
			},
		},
	}
	if err := writeRunRecord(stateDir, rec); err != nil {
		t.Fatal(err)
	}

	// Write a fill report log with one report containing a page label that must not leak.
	fillLine := issuesLine(t, "2026-12-14T10:00:00Z", "abc", "boards.greenhouse.io", func(_ map[string]any, report map[string]any) {
		if rows, ok := report["rows"].([]any); ok && len(rows) > 0 {
			if row, ok := rows[0].(map[string]any); ok {
				row["label"] = "DO_NOT_LEAK_PAGE_LABEL"
			}
		}
	})
	writeIssuesLog(t, fakeHome, fillLine)

	outFile := filepath.Join(t.TempDir(), "bundle.json")
	var stdout, stderr strings.Builder
	e := &env{
		configPath: cfgPath,
		stateDir:   stateDir,
		stdout:     &stdout,
		stderr:     &stderr,
	}
	if err := e.cmdSupport([]string{"bundle", "--json", "--out", outFile, "--runs", "5"}); err != nil {
		t.Fatalf("cmdSupport bundle failed: %v (stderr: %s)", err, stderr.String())
	}

	var reply supportBundleReply
	if err := json.Unmarshal([]byte(stdout.String()), &reply); err != nil {
		t.Fatalf("unmarshal stdout reply: %v\nstdout: %s", err, stdout.String())
	}
	if reply.Path != outFile {
		t.Errorf("reply.Path = %q, want %q", reply.Path, outFile)
	}
	if reply.Bytes == 0 {
		t.Errorf("reply.Bytes = 0, want > 0")
	}

	rawBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read written bundle: %v", err)
	}
	raw := string(rawBytes)

	// Must not leak secrets, home path, OS username, identifying words, private files, or raw page labels.
	forbidden := []string{
		"supersecretvalue123456",
		"sk-1234567890abcdef1234",
		"topsecret999",
		fakeHome,
		"aliceuser",
		"AcmeSecretCorp",
		"DO_NOT_LEAK_BANK",
		"DO_NOT_LEAK_RESUME",
		"DO_NOT_LEAK_COVER",
		"DO_NOT_LEAK_NOTE",
		"DO_NOT_LEAK_PAGE_LABEL",
	}
	for _, bad := range forbidden {
		if strings.Contains(raw, bad) {
			t.Errorf("bundle leaked forbidden string %q\nbundle:\n%s", bad, raw)
		}
	}

	// Verify structured sections.
	if reply.Bundle.Config.Status != "ok" {
		t.Errorf("config status = %q, want ok", reply.Bundle.Config.Status)
	}
	if reply.Bundle.Runs.Status != "ok" || len(reply.Bundle.Runs.Runs) != 1 {
		t.Errorf("runs section = %+v, want ok with 1 run", reply.Bundle.Runs)
	}
	if reply.Bundle.LatestFailure.Status != "ok" || !reply.Bundle.LatestFailure.HasFailures {
		t.Errorf("latest_failure = %+v, want ok with has_failures=true", reply.Bundle.LatestFailure)
	}
	if !strings.Contains(reply.Bundle.LatestFailure.Text, doctorWithheld) {
		t.Errorf("expected withheld marker in latest_failure.text, got:\n%s", reply.Bundle.LatestFailure.Text)
	}
	if reply.Bundle.FillIssues.Status != "ok" || reply.Bundle.FillIssues.Reports != 1 {
		t.Errorf("fill_issues = %+v, want ok with 1 report", reply.Bundle.FillIssues)
	}
	if !reply.Bundle.Redaction.IdentifyingWordsPersonal {
		t.Errorf("expected identifying_words_personal=true")
	}
	if len(reply.Bundle.Redaction.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", reply.Bundle.Redaction.Warnings)
	}
}

func TestSupportBundleMissingStateAndIdentifyingWordsWarning(t *testing.T) {
	oldTransport := http.DefaultTransport
	http.DefaultTransport = failingTransport{t: t}
	t.Cleanup(func() { http.DefaultTransport = oldTransport })

	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	oldHome := autofillHome
	autofillHome = func() (string, error) { return emptyHome, nil }
	t.Cleanup(func() { autofillHome = oldHome })

	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	outFile := filepath.Join(t.TempDir(), "out", "bundle.json")

	var stdout, stderr strings.Builder
	e := &env{
		configPath: filepath.Join(missingRoot, "config.json"),
		stateDir:   filepath.Join(missingRoot, "state"),
		stdout:     &stdout,
		stderr:     &stderr,
	}
	if err := e.cmdSupport([]string{"bundle", "--out", outFile}); err != nil {
		t.Fatalf("expected missing state to succeed, got: %v", err)
	}

	rawBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	var bundle supportBundle
	if err := json.Unmarshal(rawBytes, &bundle); err != nil {
		t.Fatalf("unmarshal bundle: %v", err)
	}

	if bundle.Config.Status != "unavailable" {
		t.Errorf("config status = %q, want unavailable", bundle.Config.Status)
	}
	if bundle.Runs.Status != "unavailable" {
		t.Errorf("runs status = %q, want unavailable", bundle.Runs.Status)
	}
	if bundle.LatestFailure.Status != "unavailable" {
		t.Errorf("latest_failure status = %q, want unavailable", bundle.LatestFailure.Status)
	}
	if bundle.FillIssues.Status != "unavailable" {
		t.Errorf("fill_issues status = %q, want unavailable", bundle.FillIssues.Status)
	}
	if bundle.Redaction.IdentifyingWordsPersonal {
		t.Errorf("expected identifying_words_personal=false when words file is missing")
	}
	if len(bundle.Redaction.Warnings) == 0 {
		t.Errorf("expected warning when identifying-words.txt is missing")
	}
	if !strings.Contains(strings.ToLower(bundle.Redaction.Warnings[0]), "review") {
		t.Errorf("expected warning to advise reviewing before sharing, got: %q", bundle.Redaction.Warnings[0])
	}
	if !strings.Contains(stdout.String(), "warning:") {
		t.Errorf("expected text output to include warning, got:\n%s", stdout.String())
	}
}

func TestSupportBundleUsageErrors(t *testing.T) {
	var stdout, stderr strings.Builder
	e := &env{stdout: &stdout, stderr: &stderr}

	if err := e.cmdSupport(nil); err == nil {
		t.Errorf("expected usage error with no subcommand")
	}
	if err := e.cmdSupport([]string{"unknown"}); err == nil {
		t.Errorf("expected usage error with unknown subcommand")
	}
	if err := e.cmdSupport([]string{"bundle", "--runs", "0"}); err == nil {
		t.Errorf("expected usage error with --runs 0")
	}
}
