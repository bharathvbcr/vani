package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
)

// makeFakeJarvisFixture creates an executable fake `jarvis` script, a root
// directory, and an executable `build/jarvis-bank` file so resolveJarvis and
// jarvisio.Client can execute real end-to-end stdin/stdout JSON-RPC calls.
func makeFakeJarvisFixture(t *testing.T, secretValue string) (binPath, rootDir, bankPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake jarvis requires Unix")
	}
	dir := t.TempDir()
	rootDir = filepath.Join(dir, "jarvis-root")
	bankDir := filepath.Join(rootDir, "build")
	if err := os.MkdirAll(bankDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bankPath = filepath.Join(bankDir, "jarvis-bank")
	if err := os.WriteFile(bankPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	binPath = filepath.Join(dir, "jarvis")
	script := `#!/bin/sh
read -r _hello
read -r req
printf '{"id":"h","ok":true,"result":{"protocol":1}}\n'
case "$req" in
  *'"op":"jarvis.inputs.list-keys"'*)
    printf '{"id":"c","ok":true,"result":{"keys":["given_name"]}}\n'
    ;;
  *'"op":"jarvis.inputs.get"'*)
    printf '{"id":"c","ok":true,"result":{"key":"given_name","value":{"type":"string","text":"` + secretValue + `"}}}\n'
    ;;
  *'"op":"jarvis.inputs.put"'*)
    printf '{"id":"c","ok":true,"result":{"stored":true}}\n'
    ;;
  *)
    printf '{"id":"c","ok":false,"error":{"code":"E_BAD_REQUEST","message":"unknown op"}}\n'
    ;;
esac
`
	if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binPath, rootDir, bankPath
}

func writeJarvisJSON(t *testing.T, dir string, raw string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, jarvisConfigFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveJarvisAbsent(t *testing.T) {
	_, stateDir := setup(t)
	client, configured, err := resolveJarvis(stateDir)
	if err != nil || configured || client.Binary != "" {
		t.Fatalf("resolveJarvis(absent) = (%+v, %v, %v), want (zero, false, nil)", client, configured, err)
	}

	vals, err := loadJarvisContactMap(context.Background(), stateDir)
	if err != nil || vals != nil {
		t.Fatalf("loadJarvisContactMap(absent) = (%v, %v), want (nil, nil)", vals, err)
	}

	ident, err := loadOwnerIdentity(context.Background(), config.Default(), stateDir, nil)
	if err != nil || ident == nil {
		t.Fatalf("loadOwnerIdentity(absent) = (%v, %v), want non-nil ident", ident, err)
	}

	code, out, _ := runContactsWithState(t, stateDir, `{"op":"get","key":"email"}`)
	if code == 0 {
		t.Fatalf("contacts get with absent Jarvis exited 0: %s", out)
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("bad JSON %q: %v", out, err)
	}
	if reply["code"] != "unsupported" || reply["status"] != "not_run" || reply["jarvis_owns_contacts"] != false {
		t.Fatalf("absent contacts reply = %+v, want code=unsupported status=not_run jarvis_owns_contacts=false", reply)
	}
}

func runContactsWithState(t *testing.T, stateDir, body string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	e := &env{stdout: &out, stderr: &errb, stateDir: stateDir}
	old := contactsInput
	contactsInput = strings.NewReader(body)
	t.Cleanup(func() { contactsInput = old })
	err := e.cmdContacts(nil)
	return exitCode("contacts", err), out.String(), errb.String()
}

func TestResolveJarvisFromStateDirWithoutEnvVars(t *testing.T) {
	const secret = "Zqstateonlyowner"
	bin, root, bank := makeFakeJarvisFixture(t, secret)
	cfgPath, stateDir := setup(t)

	raw, err := json.Marshal(jarvisConfigFileData{Binary: bin, Root: root, Bank: bank})
	if err != nil {
		t.Fatal(err)
	}
	writeJarvisJSON(t, stateDir, string(raw))

	// 1. Direct loader + loadJarvisContactMap + loadOwnerIdentity work without VANI_JARVIS_*.
	vals, err := loadJarvisContactMap(context.Background(), stateDir)
	if err != nil || vals["given_name"] != secret {
		t.Fatalf("loadJarvisContactMap = (%v, %v), want given_name=%q", vals, err, secret)
	}
	ident, err := loadOwnerIdentity(context.Background(), config.Default(), stateDir, nil)
	if err != nil {
		t.Fatalf("loadOwnerIdentity: %v", err)
	}
	if !ident.HasIdentifying("Hello " + secret) {
		t.Fatal("loadOwnerIdentity did not include Jarvis contact from stateDir/jarvis.json")
	}

	// 2. vani contacts list/get/import work without VANI_JARVIS_* and import writes contacts-copied (0600).
	code, out, _ := runContactsWithState(t, stateDir, `{"op":"get","key":"given_name"}`)
	if code != 0 || !strings.Contains(out, secret) {
		t.Fatalf("contacts get: code=%d out=%s", code, out)
	}
	code, out, _ = runContactsWithState(t, stateDir, `{"op":"import","items":[{"key":"given_name","text":"`+secret+`"}]}`)
	if code != 0 || !strings.Contains(out, `"stored":["given_name"]`) {
		t.Fatalf("contacts import: code=%d out=%s", code, out)
	}
	markerInfo, err := os.Stat(filepath.Join(stateDir, contactsCopiedMarker))
	if err != nil {
		t.Fatalf("contacts-copied marker not written: %v", err)
	}
	if got := markerInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("contacts-copied permissions = %#o, want 0600", got)
	}

	// 3. vani resume (resumeConfig) loads Jarvis values from stateDir/jarvis.json without VANI_JARVIS_*.
	cfg := config.Default()
	cfg.KB.Bank = filepath.Join(t.TempDir(), "bank.json")
	cfg.KB.RKB = filepath.Join(t.TempDir(), "rkb")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	wiring, err := e.resumeConfig(context.Background(), false)
	if err != nil {
		t.Fatalf("resumeConfig: %v", err)
	}
	found := false
	for _, s := range wiring.RC.ExtraOwnerStrings {
		if s == secret {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("resumeConfig ExtraOwnerStrings missing Jarvis secret from stateDir/jarvis.json: %v", wiring.RC.ExtraOwnerStrings)
	}

	// 4. vani draft scrubs Jarvis contact loaded from stateDir/jarvis.json without VANI_JARVIS_*.
	p := &draftLLM{text: "I want to build systems at Acme."}
	draftSetup(t, `{"question":"Why Acme?","job":{"company":"Acme","title":"Engineer","description":"Applicant: `+secret+`\nBuild Go services."}}`, p, false)
	// draftSetup creates a new temp stateDir; place jarvis.json there too.
	draftState := os.Getenv("VANI_STATE_DIR")
	writeJarvisJSON(t, draftState, string(raw))
	clearTargetSummaryAndWords(t)
	stdout, stderr := mustCode(t, 0, "draft")
	if len(p.reqs) != 1 {
		t.Fatalf("draft model calls = %d, want 1 (stdout=%s stderr=%s)", len(p.reqs), stdout, stderr)
	}
	if strings.Contains(p.reqs[0].Messages[0].Text(), secret) {
		t.Fatalf("draft prompt leaked Jarvis secret loaded from stateDir/jarvis.json")
	}

	// 5. vani autofill scrubs Jarvis contact loaded from stateDir/jarvis.json without VANI_JARVIS_*.
	ap := &afProvider{text: `{"fields":[]}`}
	afSetup(t, "claude-code", ap, nil)
	afState := os.Getenv("VANI_STATE_DIR")
	writeJarvisJSON(t, afState, string(raw))
	autofillInput = strings.NewReader(`{"v":1,"provider":"claude-code","job":{"company":"Acme","title":"Engineer","description":"Owner: ` + secret + `\nRemote."},"fields":[{"id":"a1","label":"Years of Go","kind":"text","value":["7"],"fill":{"state":"confident","key":"years of go"}}],"bank":[{"key":"years of go","labels":["Years of Go"],"value":["7"]}]}`)
	stdout, _ = mustCode(t, 0, "autofill")
	if len(ap.got) != 1 {
		t.Fatalf("autofill model calls = %d, want 1 (stdout=%s)", len(ap.got), stdout)
	}
	if strings.Contains(ap.got[0].Messages[0].Text(), secret) {
		t.Fatalf("autofill prompt leaked Jarvis secret loaded from stateDir/jarvis.json")
	}

	// 6. vani suggest scrubs Jarvis contact loaded from stateDir/jarvis.json without VANI_JARVIS_*.
	sp := &suggestLLM{kinds: map[string]string{"Why Acme?": "essay"}}
	draftSetup(t, `{"question":"unused","job":{"company":"Acme","title":"Engineer","description":"Build"}}`, &draftLLM{text: "ok"}, false)
	sugState := os.Getenv("VANI_STATE_DIR")
	writeJarvisJSON(t, sugState, string(raw))
	clearTargetSummaryAndWords(t)
	draftProvider = func(_ context.Context, _ *wired) (llm.Provider, error) { return sp, nil }
	suggestInput = strings.NewReader(`{"job":{"company":"Acme","title":"Engineer","description":"Applicant: ` + secret + `"},"fields":[{"id":"q1","label":"Why Acme, ` + secret + `?","kind":"textarea"}]}`)
	stdout, _ = mustCode(t, 0, "suggest")
	sr := suggestOut(t, stdout)
	if sr.Error != "" || len(sr.Fields) != 1 || sr.Fields[0].Status != "manual" {
		t.Fatalf("suggest reply = %+v, want manual for Jarvis-identifying field", sr)
	}
}

func TestResolveJarvisEnvOverridesStateFile(t *testing.T) {
	binState, rootState, bankState := makeFakeJarvisFixture(t, "Zqfromstate")
	binEnv, rootEnv, bankEnv := makeFakeJarvisFixture(t, "Zqfromenv")
	_, stateDir := setup(t)

	raw, _ := json.Marshal(jarvisConfigFileData{Binary: binState, Root: rootState, Bank: bankState})
	writeJarvisJSON(t, stateDir, string(raw))

	t.Setenv("VANI_JARVIS_BINARY", binEnv)
	t.Setenv("VANI_JARVIS_ROOT", rootEnv)
	t.Setenv("VANI_JARVIS_BANK", bankEnv)

	vals, err := loadJarvisContactMap(context.Background(), stateDir)
	if err != nil || vals["given_name"] != "Zqfromenv" {
		t.Fatalf("env override failed: vals=%v err=%v", vals, err)
	}
}

func TestResolveJarvisFailsClosedOnBrokenConfigs(t *testing.T) {
	validBin, validRoot, validBank := makeFakeJarvisFixture(t, "Zqsecret")
	nonExecBin := filepath.Join(t.TempDir(), "non-exec-jarvis")
	if err := os.WriteFile(nonExecBin, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rootNoBank := t.TempDir()
	sensitivePath := "/Users/sensitive-owner-name/private/jarvis"

	cases := []struct {
		name       string
		env        map[string]string
		jarvisJSON string
		marker     bool
	}{
		{
			name:       "invalid_json",
			jarvisJSON: "{not-json",
		},
		{
			name:       "oversized_json",
			jarvisJSON: `{"binary":"` + strings.Repeat("a", maxJarvisConfigBytes+10) + `"}`,
		},
		{
			name:       "incomplete_missing_root",
			jarvisJSON: `{"binary":"` + validBin + `"}`,
		},
		{
			name:       "relative_paths",
			jarvisJSON: `{"binary":"relative/jarvis","root":"relative/root"}`,
		},
		{
			name:       "missing_binary",
			jarvisJSON: `{"binary":"` + sensitivePath + `","root":"` + validRoot + `","bank":"` + validBank + `"}`,
		},
		{
			name:       "non_executable_binary",
			jarvisJSON: `{"binary":"` + nonExecBin + `","root":"` + validRoot + `","bank":"` + validBank + `"}`,
		},
		{
			name:       "missing_root_dir",
			jarvisJSON: `{"binary":"` + validBin + `","root":"` + sensitivePath + `","bank":"` + validBank + `"}`,
		},
		{
			name:       "missing_default_bank",
			jarvisJSON: `{"binary":"` + validBin + `","root":"` + rootNoBank + `"}`,
		},
		{
			name:       "missing_explicit_bank",
			jarvisJSON: `{"binary":"` + validBin + `","root":"` + validRoot + `","bank":"` + sensitivePath + `"}`,
		},
		{
			name:   "contacts_copied_without_jarvis_json",
			marker: true,
		},
		{
			name: "broken_env_override_missing_binary",
			env: map[string]string{
				"VANI_JARVIS_BINARY": sensitivePath,
				"VANI_JARVIS_ROOT":   validRoot,
				"VANI_JARVIS_BANK":   validBank,
			},
		},
		{
			name: "broken_env_override_relative_path",
			env: map[string]string{
				"VANI_JARVIS_BINARY": "bin/jarvis",
				"VANI_JARVIS_ROOT":   validRoot,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, stateDir := setup(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if tc.jarvisJSON != "" {
				writeJarvisJSON(t, stateDir, tc.jarvisJSON)
			}
			if tc.marker {
				if err := os.MkdirAll(stateDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(stateDir, contactsCopiedMarker), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// 1. resolveJarvis must fail closed.
			_, configured, err := resolveJarvis(stateDir)
			if err == nil || !configured {
				t.Fatalf("resolveJarvis = (configured=%v, err=%v), want configured=true and non-nil error", configured, err)
			}
			if strings.Contains(err.Error(), sensitivePath) || strings.Contains(err.Error(), "sensitive-owner-name") {
				t.Fatalf("resolveJarvis error leaked sensitive path: %v", err)
			}

			// 2. loadJarvisContactMap must fail closed.
			if _, err := loadJarvisContactMap(context.Background(), stateDir); err == nil {
				t.Fatal("loadJarvisContactMap did not fail closed")
			}

			// 3. loadOwnerIdentity must fail closed.
			if _, err := loadOwnerIdentity(context.Background(), config.Default(), stateDir, nil); err == nil {
				t.Fatal("loadOwnerIdentity did not fail closed")
			}

			// 4. vani contacts must fail closed with code=unavailable and jarvis_owns_contacts=true.
			code, out, _ := runContactsWithState(t, stateDir, `{"op":"get","key":"email"}`)
			if code == 0 {
				t.Fatalf("contacts get exited 0 on broken Jarvis: %s", out)
			}
			var reply map[string]any
			if err := json.Unmarshal([]byte(out), &reply); err != nil {
				t.Fatalf("bad JSON %q: %v", out, err)
			}
			if reply["code"] != jarvisio.CodeUnavailable || reply["status"] != "not_run" || reply["jarvis_owns_contacts"] != true {
				t.Fatalf("broken contacts reply = %+v, want code=unavailable status=not_run jarvis_owns_contacts=true", reply)
			}
			if strings.Contains(out, sensitivePath) || strings.Contains(out, "sensitive-owner-name") {
				t.Fatalf("contacts reply leaked sensitive path: %s", out)
			}
		})
	}
}

func TestMigrateJarvisFilesFromLegacyAppGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission check requires Unix")
	}
	bin, root, bank := makeFakeJarvisFixture(t, "Zqmigrated")
	_, stateDir := setup(t)
	legacyDir := t.TempDir()

	raw, _ := json.Marshal(jarvisConfigFileData{Binary: bin, Root: root, Bank: bank})
	writeJarvisJSON(t, legacyDir, string(raw))
	if err := os.WriteFile(filepath.Join(legacyDir, contactsCopiedMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	prev := jarvisLegacyDir
	jarvisLegacyDir = func(string) string { return legacyDir }
	t.Cleanup(func() { jarvisLegacyDir = prev })

	// First resolve migrates both files into stateDir with strict permissions.
	c, configured, err := resolveJarvis(stateDir)
	if err != nil || !configured || c.Binary != bin {
		t.Fatalf("resolveJarvis after migration = (%+v, %v, %v)", c, configured, err)
	}

	dirInfo, err := os.Stat(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("stateDir permissions = %#o, want 0700", got)
	}
	for _, name := range []string{jarvisConfigFile, contactsCopiedMarker} {
		info, err := os.Stat(filepath.Join(stateDir, name))
		if err != nil {
			t.Fatalf("migrated %s missing: %v", name, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("migrated %s permissions = %#o, want 0600", name, got)
		}
	}

	// Subsequent migration must NOT overwrite existing jarvis.json in stateDir.
	writeJarvisJSON(t, legacyDir, `{"binary":"/different/legacy","root":"/different"}`)
	c2, configured2, err2 := resolveJarvis(stateDir)
	if err2 != nil || !configured2 || c2.Binary != bin {
		t.Fatalf("migration overwrote existing stateDir/jarvis.json: (%+v, %v, %v)", c2, configured2, err2)
	}
}

func TestAppStateDirMatchesScoping(t *testing.T) {
	home := t.TempDir()
	defState := filepath.Join(home, "Library", "Application Support", "Vani", "state")
	if !config.AppStateDirMatches(home, defState) {
		t.Fatal("AppStateDirMatches should match macOS default state dir")
	}
	if config.AppStateDirMatches(home, t.TempDir()) {
		t.Fatal("AppStateDirMatches must not match unrelated temp dir")
	}

	customState := filepath.Join(home, "custom-vani-state")
	appDir := config.AppGroupApplyDir(home)
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.AppSettingsPath(home), []byte(`{"vaniStateDir":"`+customState+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !config.AppStateDirMatches(home, customState) {
		t.Fatal("AppStateDirMatches should match vaniStateDir from draft-settings.json")
	}
}
