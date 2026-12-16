package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

func writeBankIdentFile(t *testing.T, dir string, raw []byte) string {
	t.Helper()
	p := filepath.Join(dir, bankIdentFileName)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadOwnerIdentityBankIdentifyingWords(t *testing.T) {
	ctx := context.Background()
	cfg := config.Config{}

	t.Run("absent file succeeds", func(t *testing.T) {
		t.Setenv("VANI_APPLY_STORE_DIR", t.TempDir())
		ident, err := loadOwnerIdentity(ctx, cfg, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ident.HasIdentifying("Zephyrine Quicksilver") {
			t.Fatal("absent bank file should not match Zephyrine")
		}
	})

	t.Run("valid artifact merges bank-only terms into scrubber", func(t *testing.T) {
		storeDir := t.TempDir()
		t.Setenv("VANI_APPLY_STORE_DIR", storeDir)
		writeBankIdentFile(t, storeDir, []byte(`{"overflow":false,"v":1,"words":["zephyrine quicksilver","zephyrine","quicksilver"]}`))

		ident, err := loadOwnerIdentity(ctx, cfg, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ident.HasIdentifying("Welcome back Zephyrine") {
			t.Fatal("expected HasIdentifying to match bank-only term")
		}
		if got := ident.Scrubber().Scrub("Role for Zephyrine Quicksilver"); strings.Contains(got, "Zephyrine") {
			t.Fatalf("expected scrubber to redact bank-only term, got %q", got)
		}
	})

	t.Run("corrupt, oversized, wrong-version, unknown-field, overflow, and relative dir fail closed without leaking path or content", func(t *testing.T) {
		secretToken := "UltraSecretBankToken999"
		cases := []struct {
			name  string
			setup func(t *testing.T) string
		}{
			{
				name: "relative store dir",
				setup: func(t *testing.T) string {
					return "relative/apply/dir"
				},
			},
			{
				name: "corrupt json",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					writeBankIdentFile(t, d, []byte(`{"v":1,"words":["`+secretToken))
					return d
				},
			},
			{
				name: "unknown field",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					writeBankIdentFile(t, d, []byte(`{"v":1,"overflow":false,"words":["`+secretToken+`"],"extra":true}`))
					return d
				},
			},
			{
				name: "trailing json token",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					writeBankIdentFile(t, d, []byte(`{"v":1,"overflow":false,"words":[]}{}`))
					return d
				},
			},
			{
				name: "unsupported version",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					writeBankIdentFile(t, d, []byte(`{"v":2,"overflow":false,"words":[]}`))
					return d
				},
			},
			{
				name: "overflow true",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					writeBankIdentFile(t, d, []byte(`{"v":1,"overflow":true,"words":[]}`))
					return d
				},
			},
			{
				name: "oversized file",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					big := strings.Repeat(" ", maxBankIdentBytes+16)
					writeBankIdentFile(t, d, []byte(big))
					return d
				},
			},
			{
				name: "directory instead of regular file",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					if err := os.Mkdir(filepath.Join(d, bankIdentFileName), 0o700); err != nil {
						t.Fatal(err)
					}
					return d
				},
			},
			{
				name: "word with NUL byte",
				setup: func(t *testing.T) string {
					d := t.TempDir()
					raw, _ := json.Marshal(bankIdentFile{V: 1, Words: []string{"bad\x00word"}})
					writeBankIdentFile(t, d, raw)
					return d
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := tc.setup(t)
				t.Setenv("VANI_APPLY_STORE_DIR", dir)
				_, err := loadOwnerIdentity(ctx, cfg, t.TempDir(), nil)
				if err == nil {
					t.Fatalf("expected fail-closed error for %s", tc.name)
				}
				if strings.Contains(err.Error(), secretToken) {
					t.Errorf("error leaked file contents: %v", err)
				}
				if filepath.IsAbs(dir) && strings.Contains(err.Error(), dir) {
					t.Errorf("error leaked bank identity path: %v", err)
				}
				if tc.name == "overflow true" && !errors.Is(err, llmbackend.ErrScrubberOverflow) {
					t.Errorf("overflow error = %v, want ErrScrubberOverflow", err)
				}
			})
		}
	})
}

func TestWiredOwnerIdentityReloadsOnBankFileChange(t *testing.T) {
	ctx := context.Background()
	storeDir := t.TempDir()
	t.Setenv("VANI_APPLY_STORE_DIR", storeDir)
	t.Setenv("VANI_JARVIS_BIN", "")
	t.Setenv("VANI_JARVIS_BANK", "")

	w := &wired{cfg: config.Config{}, stateDir: t.TempDir()}

	// Initial load with term Alpha.
	writeBankIdentFile(t, storeDir, []byte(`{"v":1,"overflow":false,"words":["zqalphaone"]}`))
	id1, err := w.ownerIdentity(ctx)
	if err != nil {
		t.Fatalf("initial ownerIdentity failed: %v", err)
	}
	if !id1.HasIdentifying("hello zqalphaone") {
		t.Fatal("expected initial identity to match zqalphaone")
	}

	// Atomically replace with term Beta (new inode + mtime): wired must reload automatically.
	time.Sleep(10 * time.Millisecond)
	writeBankIdentFile(t, storeDir, []byte(`{"v":1,"overflow":false,"words":["zqbetatwo"]}`))
	id2, err := w.ownerIdentity(ctx)
	if err != nil {
		t.Fatalf("reloaded ownerIdentity failed: %v", err)
	}
	if id2 == id1 {
		t.Fatal("expected ownerIdentity to reload after bank-identifying-words.json replacement")
	}
	if id2.HasIdentifying("hello zqalphaone") || !id2.HasIdentifying("hello zqbetatwo") {
		t.Fatal("reloaded identity did not reflect updated bank words")
	}

	// Removing the file must reload to empty bank terms.
	if err := os.Remove(filepath.Join(storeDir, bankIdentFileName)); err != nil {
		t.Fatal(err)
	}
	id3, err := w.ownerIdentity(ctx)
	if err != nil {
		t.Fatalf("ownerIdentity after delete failed: %v", err)
	}
	if id3.HasIdentifying("hello zqbetatwo") {
		t.Fatal("expected removed bank identity file to stop matching zqbetatwo")
	}

	// Corrupting the file must invalidate cache and fail closed.
	writeBankIdentFile(t, storeDir, []byte(`{corrupt`))
	if _, err := w.ownerIdentity(ctx); err == nil {
		t.Fatal("expected corrupt bank identity file to fail closed")
	}
}

func TestLLMProviderScrubsBankOnlyIdentity(t *testing.T) {
	ctx := context.Background()
	storeDir := t.TempDir()
	t.Setenv("VANI_APPLY_STORE_DIR", storeDir)
	t.Setenv("VANI_JARVIS_BIN", "")
	t.Setenv("VANI_JARVIS_BANK", "")
	writeBankIdentFile(t, storeDir, []byte(`{"v":1,"overflow":false,"words":["zephyrine quicksilver","zephyrine"]}`))

	url, bodies := sseMessages(t, "ok")
	w := anthropicWired(t)
	w.cfg.KB.BaseSelection = ""
	w.cfg.KB.Bank = ""
	t.Setenv("ANTHROPIC_BASE_URL", url)

	prov, err := w.provider(ctx)
	if err != nil {
		t.Fatalf("w.provider failed: %v", err)
	}
	userText := "Trusted context.\n" + llmbackend.BeginMarker + "\nPre-existing posting mentioning Zephyrine Quicksilver on our team.\n" + llmbackend.EndMarker
	req := llm.Request{
		Model:     "claude-opus-5-5",
		MaxTokens: 64,
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock{Text: userText}}}},
	}
	llmbackend.Shape(prov, &req)
	if _, err := llmbackend.Turn(ctx, prov, req); err != nil {
		t.Fatalf("Turn failed: %v", err)
	}
	if len(*bodies) != 1 {
		t.Fatalf("got %d provider requests, want 1", len(*bodies))
	}
	if strings.Contains((*bodies)[0], "Zephyrine") {
		t.Fatalf("outbound LLM request leaked bank-only identity: %s", (*bodies)[0])
	}
	if !strings.Contains((*bodies)[0], llmbackend.RedactedMask) {
		t.Fatalf("outbound LLM request missing redaction mask: %s", (*bodies)[0])
	}
}
