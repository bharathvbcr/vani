package main

import (
	"context"
	"sync/atomic"
	"testing"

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
	n := himalayasKeychain(t, "hml_from_kc", nil)
	t.Setenv(himalayasAPIKeyEnv, "  hml_from_env  ")
	key, err := w.himalayasCredentials(context.Background())
	if err != nil || key != "hml_from_env" || n.Load() != 0 {
		t.Fatalf("got %q %v, keychain reads %d", key, err, n.Load())
	}
}

func TestHimalayasCredentialsFromKeychain(t *testing.T) {
	w, _ := keyWired(t)
	t.Setenv(himalayasAPIKeyEnv, "")
	n := himalayasKeychain(t, " hml_from_kc \n", nil)
	for range 2 {
		key, err := w.himalayasCredentials(context.Background())
		if err != nil || key != "hml_from_kc" {
			t.Fatalf("got %q %v", key, err)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("keychain reads = %d, want 1 (cached)", n.Load())
	}
}

func TestHimalayasCredentialsFallBackToKeyless(t *testing.T) {
	t.Run("not found in keychain", func(t *testing.T) {
		w, _ := keyWired(t)
		t.Setenv(himalayasAPIKeyEnv, "")
		himalayasKeychain(t, "", vault.ErrNotFound)
		key, err := w.himalayasCredentials(context.Background())
		if err != nil || key != "" {
			t.Fatalf("got %q %v, want keyless empty string", key, err)
		}
	})

	t.Run("honours VANI_NO_KEYCHAIN", func(t *testing.T) {
		w, _ := keyWired(t)
		t.Setenv(himalayasAPIKeyEnv, "")
		n := himalayasKeychain(t, "hml_from_kc", nil)
		t.Setenv(noKeychainEnv, "1")
		key, err := w.himalayasCredentials(context.Background())
		if err != nil || key != "" || n.Load() != 0 {
			t.Fatalf("got %q %v, reads %d; want keyless with 0 keychain reads", key, err, n.Load())
		}
	})
}
