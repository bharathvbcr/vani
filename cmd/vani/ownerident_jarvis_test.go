package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/contacts"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/decide"
)

func TestOwnerIdentityAndContactMapShareFailClosedRules(t *testing.T) {
	cfg := config.Default()
	stateDir := t.TempDir()

	// 1. Absent Jarvis: all VANI_JARVIS_* empty -> both loadOwnerIdentity and loadJarvisContactMap succeed.
	t.Run("absent", func(t *testing.T) {
		t.Setenv("VANI_JARVIS_BINARY", "")
		t.Setenv("VANI_JARVIS_ROOT", "")
		t.Setenv("VANI_JARVIS_BANK", "")

		if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, jarvisFromEnv()); err != nil {
			t.Fatalf("loadOwnerIdentity with absent Jarvis failed: %v", err)
		}
		vals, err := loadJarvisContactMap(context.Background())
		if err != nil {
			t.Fatalf("loadJarvisContactMap with absent Jarvis failed: %v", err)
		}
		if len(vals) != 0 {
			t.Fatalf("expected empty map for absent Jarvis, got %d entries", len(vals))
		}
	})

	// 2. Broken / partial VANI_JARVIS_* env configs -> both fail closed identically.
	fakeJarvisBankMissing := filepath.Join(t.TempDir(), "jarvis-bank-missing")
	bankMissingScript := "#!/bin/sh\n" +
		"read -r _\n" +
		"printf '{\"id\":\"h\",\"ok\":true,\"result\":{}}\\n'\n" +
		"read -r _\n" +
		"printf '{\"id\":\"c\",\"ok\":false,\"error\":{\"code\":\"E_JARVIS\",\"message\":\"inputs read failed: bank executable is missing\"}}\\n'\n"
	if err := os.WriteFile(fakeJarvisBankMissing, []byte(bankMissingScript), 0o700); err != nil {
		t.Fatal(err)
	}
	rootDir := t.TempDir()

	cases := []struct {
		name   string
		binary string
		root   string
		bank   string
	}{
		{
			name:   "missing_binary",
			binary: filepath.Join(t.TempDir(), "does-not-exist"),
			root:   rootDir,
		},
		{
			name:   "relative_binary",
			binary: "bin/jarvis",
			root:   rootDir,
		},
		{
			name:   "relative_root",
			binary: fakeJarvisBankMissing,
			root:   "relative/root",
		},
		{
			name:   "partial_binary_only",
			binary: fakeJarvisBankMissing,
		},
		{
			name: "partial_root_only",
			root: rootDir,
		},
		{
			name: "partial_bank_only",
			bank: filepath.Join(rootDir, "bank"),
		},
		{
			name:   "missing_bank",
			binary: fakeJarvisBankMissing,
			root:   rootDir,
			bank:   filepath.Join(rootDir, "missing-bank"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VANI_JARVIS_BINARY", tc.binary)
			t.Setenv("VANI_JARVIS_ROOT", tc.root)
			t.Setenv("VANI_JARVIS_BANK", tc.bank)

			if _, err := loadOwnerIdentity(context.Background(), cfg, stateDir, jarvisFromEnv()); err == nil {
				t.Fatalf("loadOwnerIdentity should fail closed for %s", tc.name)
			}
			if _, err := loadJarvisContactMap(context.Background()); err == nil {
				t.Fatalf("loadJarvisContactMap should fail closed for %s", tc.name)
			}
		})
	}
}

func TestContactsChooseAndSuggestFailClosedOnBrokenJarvisEnv(t *testing.T) {
	fakeJarvisBankMissing := filepath.Join(t.TempDir(), "jarvis-bank-missing")
	bankMissingScript := "#!/bin/sh\n" +
		"read -r _\n" +
		"printf '{\"id\":\"h\",\"ok\":true,\"result\":{}}\\n'\n" +
		"read -r _\n" +
		"printf '{\"id\":\"c\",\"ok\":false,\"error\":{\"code\":\"E_JARVIS\",\"message\":\"inputs read failed: bank executable is missing\"}}\\n'\n"
	if err := os.WriteFile(fakeJarvisBankMissing, []byte(bankMissingScript), 0o700); err != nil {
		t.Fatal(err)
	}
	rootDir := t.TempDir()

	cases := []struct {
		name   string
		binary string
		root   string
		bank   string
	}{
		{name: "missing_binary", binary: filepath.Join(t.TempDir(), "missing"), root: rootDir},
		{name: "relative_path", binary: "relative/jarvis", root: rootDir},
		{name: "missing_bank", binary: fakeJarvisBankMissing, root: rootDir, bank: filepath.Join(rootDir, "missing-bank")},
	}

	for _, tc := range cases {
		t.Run("contacts_choose/"+tc.name, func(t *testing.T) {
			t.Setenv("VANI_JARVIS_BINARY", tc.binary)
			t.Setenv("VANI_JARVIS_ROOT", tc.root)
			t.Setenv("VANI_JARVIS_BANK", tc.bank)

			models := 0
			prevModels := contactModels
			contactModels = func(context.Context, *env) (contacts.Asker, contacts.Asker, error) {
				models++
				return &scriptAsk{rd: decide.SlotReading{Reading: decide.Answered, Value: "email"}}, nil, nil
			}
			t.Cleanup(func() { contactModels = prevModels })

			code, out, _ := runContacts(t, `{"op":"choose","label":"Email address","kind":"text"}`)
			if code != 0 || models != 0 {
				t.Fatalf("expected code=0 models=0, got code=%d models=%d out=%s", code, models, out)
			}
			var reply contactChoice
			if err := json.Unmarshal([]byte(out), &reply); err != nil {
				t.Fatalf("decode reply %q: %v", out, err)
			}
			if reply.Status != string(contacts.NotRun) || reply.Detail != "owner identity unavailable" {
				t.Fatalf("expected not_run owner identity unavailable, got %+v", reply)
			}
		})

		t.Run("suggest/"+tc.name, func(t *testing.T) {
			t.Setenv("VANI_JARVIS_BINARY", tc.binary)
			t.Setenv("VANI_JARVIS_ROOT", tc.root)
			t.Setenv("VANI_JARVIS_BANK", tc.bank)

			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			cfg := config.Default()
			cfg.LLM.Provider = "anthropic"
			cfg.LLM.Model = "claude-sonnet-4-6"
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}

			var stdout, stderr bytes.Buffer
			e := &env{
				configPath: cfgPath,
				stateDir:   t.TempDir(),
				stdout:     &stdout,
				stderr:     &stderr,
			}
			oldInput := suggestInput
			suggestInput = strings.NewReader(`{"fields":[{"id":"f1","label":"Why Acme?","kind":"textarea"}]}`)
			t.Cleanup(func() { suggestInput = oldInput })

			if err := e.cmdSuggest(nil); err == nil {
				t.Fatalf("expected suggest to fail closed for %s, stdout=%s", tc.name, stdout.String())
			}
			if !strings.Contains(stdout.String(), `"error"`) {
				t.Fatalf("expected JSON error reply on stdout, got %q", stdout.String())
			}
		})
	}
}

func TestJarvisNotInstalledNarrow(t *testing.T) {
	if !jarvisNotInstalled(&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve is not configured"}) {
		t.Fatal("expected unconfigured error to report jarvisNotInstalled=true")
	}
	for _, err := range []error{
		&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis executable is missing"},
		&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis binary and root must be absolute paths"},
		&jarvisio.Error{Code: jarvisio.CodeJarvis, Message: "inputs read failed: bank executable is missing"},
		&jarvisio.Error{Code: jarvisio.CodeUnavailable, Message: "jarvis serve did not answer"},
	} {
		if jarvisNotInstalled(err) {
			t.Fatalf("expected jarvisNotInstalled(%v)=false", err)
		}
	}
}
