package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/vault"
)

func TestHimalayasAPIKeyResolution(t *testing.T) {
	// Env var wins and does not touch Keychain.
	t.Run("env wins", func(t *testing.T) {
		t.Setenv(himalayasAPIKeyEnv, "  hml_from_env  ")
		t.Setenv(noKeychainEnv, "")
		called := false
		orig := keychainRead
		keychainRead = func(_ context.Context, _ string) (string, error) {
			called = true
			return "hml_from_keychain", nil
		}
		t.Cleanup(func() { keychainRead = orig })

		got, err := himalayasAPIKey(context.Background(), &bytes.Buffer{})
		if err != nil || got != "hml_from_env" || called {
			t.Fatalf("got=%q err=%v called=%v", got, err, called)
		}
	})

	// Keychain fallback when env is unset and VANI_NO_KEYCHAIN is unset.
	t.Run("keychain fallback", func(t *testing.T) {
		t.Setenv(himalayasAPIKeyEnv, "")
		t.Setenv(noKeychainEnv, "")
		var gotSvc string
		orig := keychainRead
		keychainRead = func(_ context.Context, service string) (string, error) {
			gotSvc = service
			return "hml_from_keychain", nil
		}
		t.Cleanup(func() { keychainRead = orig })

		got, err := himalayasAPIKey(context.Background(), &bytes.Buffer{})
		if err != nil || got != "hml_from_keychain" || gotSvc != vault.HimalayasService {
			t.Fatalf("got=%q err=%v svc=%q", got, err, gotSvc)
		}
	})

	// VANI_NO_KEYCHAIN=1 skips Keychain and returns empty (keyless).
	t.Run("no keychain opt-out", func(t *testing.T) {
		t.Setenv(himalayasAPIKeyEnv, "")
		t.Setenv(noKeychainEnv, "1")
		called := false
		orig := keychainRead
		keychainRead = func(_ context.Context, _ string) (string, error) {
			called = true
			return "hml_secret", nil
		}
		t.Cleanup(func() { keychainRead = orig })

		got, err := himalayasAPIKey(context.Background(), &bytes.Buffer{})
		if err != nil || got != "" || called {
			t.Fatalf("got=%q err=%v called=%v", got, err, called)
		}
	})

	// Missing Keychain item falls back to keyless silently.
	t.Run("keychain not found", func(t *testing.T) {
		t.Setenv(himalayasAPIKeyEnv, "")
		t.Setenv(noKeychainEnv, "")
		orig := keychainRead
		keychainRead = func(_ context.Context, _ string) (string, error) {
			return "", vault.ErrNotFound
		}
		t.Cleanup(func() { keychainRead = orig })

		var stderr bytes.Buffer
		got, err := himalayasAPIKey(context.Background(), &stderr)
		if err != nil || got != "" || stderr.Len() != 0 {
			t.Fatalf("got=%q err=%v stderr=%q", got, err, stderr.String())
		}
	})

	// Denied Keychain read logs a non-secret warning and continues keyless.
	t.Run("keychain denied warns keyless", func(t *testing.T) {
		t.Setenv(himalayasAPIKeyEnv, "")
		t.Setenv(noKeychainEnv, "")
		orig := keychainRead
		keychainRead = func(_ context.Context, _ string) (string, error) {
			return "", vault.ErrKeychainDenied
		}
		t.Cleanup(func() { keychainRead = orig })

		var stderr bytes.Buffer
		got, err := himalayasAPIKey(context.Background(), &stderr)
		if err != nil || got != "" || !strings.Contains(stderr.String(), "continuing keyless") {
			t.Fatalf("got=%q err=%v stderr=%q", got, err, stderr.String())
		}
	})
}
