package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/vault"
)

func himalayasKeychain(t *testing.T, value string, err error) *atomic.Int32 {
	t.Helper()
	t.Setenv(noKeychainEnv, "")
	var n atomic.Int32
	old := keychainRead
	keychainRead = func(_ context.Context, service string) (string, error) {
		n.Add(1)
		if service != vault.HimalayasService {
			t.Errorf("read service %q, want %q", service, vault.HimalayasService)
		}
		return value, err
	}
	t.Cleanup(func() { keychainRead = old })
	return &n
}

func TestHimalayasCredentialsFromEnvironment(t *testing.T) {
	w, _ := keyWired(t)
	n := himalayasKeychain(t, "hml_from_keychain", nil)
	t.Setenv(himalayasAPIKeyEnv, " hml_from_env ")
	key, err := w.himalayasCredentials(context.Background())
	if err != nil || key != "hml_from_env" || n.Load() != 0 {
		t.Fatalf("got %q %v, keychain reads %d", key, err, n.Load())
	}
}

func TestHimalayasCredentialsFromKeychainCached(t *testing.T) {
	w, _ := keyWired(t)
	t.Setenv(himalayasAPIKeyEnv, "")
	n := himalayasKeychain(t, " hml_from_keychain \n", nil)
	for range 2 {
		key, err := w.himalayasCredentials(context.Background())
		if err != nil || key != "hml_from_keychain" {
			t.Fatalf("got %q %v", key, err)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("keychain reads = %d, want 1 (cached)", n.Load())
	}
}

func TestHimalayasCredentialsFallBackToKeylessWhenUnconfigured(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"absent", vault.ErrNotFound},
		{"denied", vault.ErrKeychainDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := keyWired(t)
			t.Setenv(himalayasAPIKeyEnv, "")
			himalayasKeychain(t, "", tc.err)
			key, err := w.himalayasCredentials(context.Background())
			if err != nil || key != "" {
				t.Fatalf("got %q %v, want empty key and nil error (keyless fallback)", key, err)
			}
		})
	}
}

func TestHimalayasCredentialsHonourNoKeychain(t *testing.T) {
	w, _ := keyWired(t)
	t.Setenv(himalayasAPIKeyEnv, "")
	n := himalayasKeychain(t, "hml_from_keychain", nil)
	t.Setenv(noKeychainEnv, "1")
	key, err := w.himalayasCredentials(context.Background())
	if err != nil || key != "" || n.Load() != 0 {
		t.Fatalf("got %q %v, reads %d; want keyless fallback with 0 keychain reads", key, err, n.Load())
	}
}

func TestHimalayasKeyNote(t *testing.T) {
	wl := []sources.Board{
		{ATS: posting.Greenhouse, Token: "acme"},
		{ATS: posting.Himalayas, Token: "himalayas"},
	}
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if n := himalayasKeyNote(wl, get); !strings.Contains(n, himalayasAPIKeyEnv) || !strings.Contains(n, vault.HimalayasService) {
		t.Fatalf("note = %q", n)
	}
	env[himalayasAPIKeyEnv] = "hml_test_value"
	if n := himalayasKeyNote(wl, get); n != "" {
		t.Fatalf("note with env var set: %q", n)
	}
	if n := himalayasKeyNote(wl[:1], func(string) string { return "" }); n != "" {
		t.Fatalf("note without Himalayas board: %q", n)
	}
}
