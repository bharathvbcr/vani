//go:build unix

package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeBroker(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-broker.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBrokerGetSetAndModelKey(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "")
	storeFile := filepath.Join(t.TempDir(), "stdin.json")
	broker := writeFakeBroker(t, `
body=$(cat)
printf '%s' "$body" > "`+storeFile+`"
case "$body" in
  *'"op":"set"'*)
    printf '{"ok":true}'
    ;;
  *'"service":"openrouter-api-key"'*)
    printf '{"ok":true,"value":"sk-or-test-123\\n"}'
    ;;
  *'"account":"name"'*)
    printf '{"ok":true,"value":"Ada Lovelace"}'
    ;;
  *'"account":"email"'*)
    printf '{"ok":false,"code":"not_found","error":"missing"}'
    ;;
  *)
    printf '{"ok":false,"code":"denied","error":"denied"}'
    ;;
esac
`)

	v := NewWithBroker(broker)
	ctx := context.Background()

	// Set sends value on stdin (not argv) and succeeds.
	if err := v.Set(ctx, "phone", "555-0100"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	stdinBytes, err := os.ReadFile(storeFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdinBytes), `"value":"555-0100"`) {
		t.Fatalf("expected secret in stdin JSON, got: %s", stdinBytes)
	}

	// Get returns value.
	got, err := v.Get(ctx, "name")
	if err != nil || got != "Ada Lovelace" {
		t.Fatalf("Get(name) = %q, %v", got, err)
	}

	// Get maps not_found -> ErrNotFound.
	if _, err := v.Get(ctx, "email"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(email) = %v, want ErrNotFound", err)
	}

	// ModelKey reads via broker and trims newline.
	key, err := v.ModelKey(ctx, OpenRouterService, "alice")
	if err != nil || key != "sk-or-test-123" {
		t.Fatalf("ModelKey = %q, %v", key, err)
	}

	// ModelKey maps denied -> ErrKeychainDenied.
	if _, err := v.ModelKey(ctx, GeminiService, "alice"); !errors.Is(err, ErrKeychainDenied) {
		t.Fatalf("ModelKey(gemini) = %v, want ErrKeychainDenied", err)
	}
}

func TestBrokerHonorsVaniNoKeychain(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	broker := writeFakeBroker(t, `exit 99`)
	v := NewWithBroker(broker)
	if _, err := v.Get(context.Background(), "name"); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("Get with VANI_NO_KEYCHAIN=1: %v, want ErrNoKeychain", err)
	}
	if err := v.Set(context.Background(), "name", "Ada"); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("Set with VANI_NO_KEYCHAIN=1: %v, want ErrNoKeychain", err)
	}
	if _, err := v.ModelKey(context.Background(), OpenRouterService, "alice"); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("ModelKey with VANI_NO_KEYCHAIN=1: %v, want ErrNoKeychain", err)
	}
}

func TestBrokerRejectsEnvOverrideAndRelativePath(t *testing.T) {
	t.Setenv("VANI_NO_KEYCHAIN", "")
	fake := writeFakeBroker(t, `printf '{"ok":true,"value":"leaked"}'`)
	t.Setenv("VANI_KEYCHAIN_BROKER", fake)
	if got := locateBroker(); got == fake {
		t.Fatalf("locateBroker() honored VANI_KEYCHAIN_BROKER env var (%q); must ignore env overrides", got)
	}

	v := NewWithBroker("relative/broker")
	if _, err := v.Get(context.Background(), "name"); err == nil {
		t.Fatalf("expected error for relative broker path, got nil")
	}
}
