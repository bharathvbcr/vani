package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/track"
)

type fakeDiagJarvisStore struct {
	values map[string]string
	err    error
}

func (f fakeDiagJarvisStore) List(_ context.Context) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	keys := make([]string, 0, len(f.values))
	for k := range f.values {
		keys = append(keys, k)
	}
	return keys, nil
}

func (f fakeDiagJarvisStore) Get(_ context.Context, key string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.values[key], nil
}

func (f fakeDiagJarvisStore) Put(_ context.Context, _, _ string) error {
	return nil
}

func setupDiagEnv(t *testing.T, identWords string, jarvis contacts.Store, jarvisConfigured bool) (*env, string) {
	t.Helper()
	fakeHome := filepath.Join(t.TempDir(), "diaguser")
	if err := os.MkdirAll(fakeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	oldHome := autofillHome
	autofillHome = func() (string, error) { return fakeHome, nil }
	t.Cleanup(func() { autofillHome = oldHome })

	oldJarvis := autofillJarvisStore
	autofillJarvisStore = func() (contacts.Store, bool) {
		return jarvis, jarvisConfigured
	}
	t.Cleanup(func() { autofillJarvisStore = oldJarvis })

	stateDir := filepath.Join(t.TempDir(), "state")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.MkdirAll(filepath.Join(stateDir, "tracks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if identWords != "" {
		if err := os.WriteFile(filepath.Join(stateDir, "tracks", track.WordsFile), []byte(identWords), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfgData, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, cfgData, 0o600); err != nil {
		t.Fatal(err)
	}
	return &env{
		configPath: cfgPath,
		stateDir:   stateDir,
	}, stateDir
}

func TestSupportDiagnosticBundleSuccessAndSanitization(t *testing.T) {
	jarvis := fakeDiagJarvisStore{
		values: map[string]string{
			"given_name":  "Zylpha",
			"family_name": "Quornton",
		},
	}
	e, _ := setupDiagEnv(t, "AcmeSecretEmployer\n", jarvis, true)

	// Realistic Workday HTML with active scripts, inline handlers, remote URLs, CSRF token,
	// SPA state attr, prefilled input, prefilled textarea, <option selected>, checked,
	// aria-checked/aria-selected, and Workday dropdown button showing a chosen value.
	rawHTML := `<!doctype html>
<html lang="en">
<head>
  <meta name="csrf-token" content="secret-csrf-12345">
  <link rel="stylesheet" href="https://cdn.myworkdayjobs.com/app.css">
  <script>window.__USER__ = "Zylpha Quornton";</script>
</head>
<body data-initial-state='{"user":"Zylpha"}'>
  <form action="https://wd5.myworkdayjobs.com/submit" method="post" onclick="track()">
    <input type="hidden" name="authenticity_token" value="tok_987654321">
    <label for="wd-first">First Name</label>
    <input id="wd-first" name="firstName" type="text" autocomplete="given-name" value="Zylpha">
    <label id="wd-country-label" for="wd-country">Country</label>
    <button id="wd-country" type="button" data-automation-id="countryDropdown" aria-haspopup="listbox" aria-labelledby="wd-country-label">Yes, I require sponsorship</button>
    <label for="wd-degree">Degree</label>
    <select id="wd-degree" name="degree">
      <option value="">Select...</option>
      <option value="MS" selected>Master's Degree</option>
    </select>
    <input id="wd-agree" type="checkbox" checked aria-checked="true">
    <div role="option" aria-selected="true">Full-time</div>
    <ul data-automation-id="selectedItemList"><li>Zylpha Referral</li></ul>
    <label for="wd-why">Why us?</label>
    <textarea id="wd-why" name="why">I worked at AcmeSecretEmployer</textarea>
  </form>
</body>
</html>`

	payload := diagnosticCaptureInput{
		Version:    1,
		Portal:     "workday",
		Host:       "wd5.myworkdayjobs.com",
		CapturedAt: "2026-12-19T12:00:00Z",
		HTML:       rawHTML,
		Inventory: []diagnosticFieldRow{
			{Kind: "text", Widget: "native", Cls: "standard", Label: "First Name", Name: "firstName", Autocomplete: "given-name", Required: true},
			{Kind: "select", Widget: "combobox", Cls: "standard", Label: "Country", AutomationID: "countryDropdown", Options: 6},
			{Kind: "select", Widget: "native", Cls: "self_id", Label: "", Name: "", AutomationID: "", Autocomplete: "", Options: 3},
		},
		Trace:                json.RawMessage(`{"v":1,"trigger":"fill","exit":"done","portal":"workday","scan":{"fields":3,"capped":false,"nodesCapped":false,"unread":0},"filled":2,"rowsDropped":0,"rows":[]}`),
		BankIdentifyingWords: []string{"BankOwnerAlias"},
	}
	inBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "diag-out")
	var stdout, stderr strings.Builder
	e.stdin = strings.NewReader(string(inBytes))
	e.stdout = &stdout
	e.stderr = &stderr

	if err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir}); err != nil {
		t.Fatalf("cmdSupport diagnostic bundle failed: %v (stderr=%s)", err, stderr.String())
	}

	var reply supportBundleReply
	if err := json.Unmarshal([]byte(stdout.String()), &reply); err != nil {
		t.Fatalf("decode reply: %v\nstdout=%s", err, stdout.String())
	}
	if reply.Dir != outDir {
		t.Fatalf("reply.Dir = %q, want %q", reply.Dir, outDir)
	}
	wantFiles := []string{"attempt-trace.json", "field-inventory.json", "fixture.html", "manifest.json", "support-bundle.json"}
	if strings.Join(reply.Files, ",") != strings.Join(wantFiles, ",") {
		t.Fatalf("reply.Files = %v, want %v", reply.Files, wantFiles)
	}

	fixtureBytes, err := os.ReadFile(filepath.Join(outDir, "fixture.html"))
	if err != nil {
		t.Fatalf("read fixture.html: %v", err)
	}
	fixture := string(fixtureBytes)
	for _, forbidden := range []string{
		"<script", "onclick=", "https://", "csrf-token", "authenticity_token",
		"data-initial-state", "Zylpha", "Quornton", "AcmeSecretEmployer", "BankOwnerAlias",
		"Yes, I require sponsorship", `value="MS" selected`, " checked", "aria-checked", "aria-selected",
		"Zylpha Referral",
	} {
		if strings.Contains(fixture, forbidden) {
			t.Errorf("sanitized fixture.html still contains forbidden token %q:\n%s", forbidden, fixture)
		}
	}
	for _, preserved := range []string{
		"Sanitized workday application form fixture (wd5.myworkdayjobs.com)",
		`id="wd-first"`,
		`data-automation-id="countryDropdown"`,
		`<option value="MS">Master's Degree</option>`,
		`value=""`,
	} {
		if !strings.Contains(fixture, preserved) {
			t.Errorf("sanitized fixture.html missing expected structure %q:\n%s", preserved, fixture)
		}
	}

	// Verify manifest.json is compatible with cmd/autofill-eval.
	manifestBytes, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var manifest diagnosticManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	if manifest.Version != 1 || len(manifest.Fixtures) != 1 || manifest.Fixtures[0].Portal != "workday" || manifest.Fixtures[0].DOMFingerprint == "" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Verify bank words were never written to any file in the archive.
	for _, name := range wantFiles {
		b, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "BankOwnerAlias") || strings.Contains(string(b), "Zylpha") || strings.Contains(string(b), "AcmeSecretEmployer") {
			t.Errorf("archive file %s leaked identifying word", name)
		}
	}
}

func TestSupportDiagnosticBundleFailsClosed(t *testing.T) {
	basePayload := func(htmlBody string) diagnosticCaptureInput {
		return diagnosticCaptureInput{
			Version: 1,
			Portal:  "greenhouse",
			Host:    "job-boards.greenhouse.io",
			HTML:    htmlBody,
			Inventory: []diagnosticFieldRow{
				{Kind: "text", Widget: "native", Cls: "standard", Label: "First Name", Name: "first_name"},
			},
			BankIdentifyingWords: []string{"BankUniqueToken"},
		}
	}

	t.Run("missing identifying-words.txt fails closed and writes no files", func(t *testing.T) {
		e, _ := setupDiagEnv(t, "", nil, false)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		inBytes, _ := json.Marshal(basePayload(`<form><label>First Name</label><input name="first_name"></form>`))
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil {
			t.Fatalf("expected fail-closed error when identifying-words.txt is missing")
		}
		if _, statErr := os.Stat(outDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("output dir should not exist on failure, stat err=%v", statErr)
		}
	})

	t.Run("configured Jarvis error fails closed and writes no files", func(t *testing.T) {
		e, _ := setupDiagEnv(t, "OwnerIdentTerm\n", fakeDiagJarvisStore{err: errors.New("jarvis offline")}, true)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		inBytes, _ := json.Marshal(basePayload(`<form><label>First Name</label><input name="first_name"></form>`))
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil || !strings.Contains(stdout.String(), "jarvis") {
			t.Fatalf("expected jarvis fail-closed error, got err=%v stdout=%s", err, stdout.String())
		}
		if _, statErr := os.Stat(outDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("output dir should not exist on Jarvis failure")
		}
	})

	t.Run("residual Jarvis contact name in page text fails closed without echoing name", func(t *testing.T) {
		jarvis := fakeDiagJarvisStore{values: map[string]string{"given_name": "XyloPerson"}}
		e, _ := setupDiagEnv(t, "OwnerIdentTerm\n", jarvis, true)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		inBytes, _ := json.Marshal(basePayload(`<form><h1>Welcome back, XyloPerson</h1><input name="first_name"></form>`))
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil {
			t.Fatalf("expected fail-closed error when Jarvis name remains in HTML")
		}
		if strings.Contains(err.Error(), "XyloPerson") || strings.Contains(stdout.String(), "XyloPerson") {
			t.Fatalf("error output echoed identifying word: err=%v stdout=%s", err, stdout.String())
		}
		if _, statErr := os.Stat(outDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("output dir should not exist when identifying word remains")
		}
	})

	t.Run("residual bank identifying word in inventory fails closed", func(t *testing.T) {
		e, _ := setupDiagEnv(t, "OwnerIdentTerm\n", nil, false)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		p := basePayload(`<form><label>First Name</label><input name="first_name"></form>`)
		p.Inventory[0].Label = "Question for BankUniqueToken"
		inBytes, _ := json.Marshal(p)
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil {
			t.Fatalf("expected fail-closed error when bank identifying word remains in inventory")
		}
		if strings.Contains(err.Error(), "BankUniqueToken") || strings.Contains(stdout.String(), "BankUniqueToken") {
			t.Fatalf("error output echoed bank word: err=%v stdout=%s", err, stdout.String())
		}
	})

	t.Run("residual secret or PII in HTML fails closed", func(t *testing.T) {
		e, _ := setupDiagEnv(t, "OwnerIdentTerm\n", nil, false)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		// Build test secret via concatenation to avoid tripping static secret scanners.
		fakeKey := "sk-" + "abcdefghij1234567890klmn"
		inBytes, _ := json.Marshal(basePayload(`<form><p>Debug ` + fakeKey + `</p><input name="first_name"></form>`))
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil || !strings.Contains(stdout.String(), "[secret]") {
			t.Fatalf("expected secret violation error, got err=%v stdout=%s", err, stdout.String())
		}
		if strings.Contains(err.Error(), fakeKey) || strings.Contains(stdout.String(), fakeKey) {
			t.Fatalf("error output echoed secret: err=%v stdout=%s", err, stdout.String())
		}
	})

	t.Run("residual email in attempt trace fails closed", func(t *testing.T) {
		e, _ := setupDiagEnv(t, "OwnerIdentTerm\n", nil, false)
		outDir := filepath.Join(t.TempDir(), "should-not-exist")
		p := basePayload(`<form><label>First Name</label><input name="first_name"></form>`)
		p.Trace = json.RawMessage(`{"v":1,"error":{"name":"Error","message":"contact person@realcompany.io"}}`)
		inBytes, _ := json.Marshal(p)
		var stdout, stderr strings.Builder
		e.stdin = strings.NewReader(string(inBytes))
		e.stdout = &stdout
		e.stderr = &stderr

		err := e.cmdSupport([]string{"bundle", "--diagnostic-stdin", "--json", "--out-dir", outDir})
		if err == nil || !strings.Contains(stdout.String(), "[pii]") {
			t.Fatalf("expected PII violation error in trace, got err=%v stdout=%s", err, stdout.String())
		}
	})
}
