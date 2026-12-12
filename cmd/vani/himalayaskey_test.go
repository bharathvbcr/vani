package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
)

func TestHimalayasCredentialsFromEnv(t *testing.T) {
	t.Setenv(himalayasAPIKeyEnv, "hml_live_secret_token")
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	w := &wired{warn: &bytes.Buffer{}}
	key, err := w.himalayasCredentials(context.Background())
	if err != nil {
		t.Fatalf("himalayasCredentials: %v", err)
	}
	if key != "hml_live_secret_token" {
		t.Fatalf("key = %q, want %q", key, "hml_live_secret_token")
	}
}

func TestHimalayasCredentialsKeylessFallbackWhenNoKeychain(t *testing.T) {
	t.Setenv(himalayasAPIKeyEnv, "")
	t.Setenv("VANI_NO_KEYCHAIN", "1")
	w := &wired{warn: &bytes.Buffer{}}
	key, err := w.himalayasCredentials(context.Background())
	if err != nil {
		t.Fatalf("himalayasCredentials: %v", err)
	}
	if key != "" {
		t.Fatalf("key = %q, want empty keyless fallback", key)
	}
}

func TestHimalayasKeyNote(t *testing.T) {
	wl := []sources.Board{{ATS: posting.Himalayas, Token: "remote"}}
	if note := himalayasKeyNote(wl, func(string) string { return "" }); !strings.Contains(note, himalayasAPIKeyEnv) {
		t.Fatalf("note = %q, want mention of %s", note, himalayasAPIKeyEnv)
	}
	if note := himalayasKeyNote(wl, func(k string) string {
		if k == himalayasAPIKeyEnv {
			return "tok"
		}
		return ""
	}); note != "" {
		t.Fatalf("note = %q, want empty when key is set", note)
	}
	other := []sources.Board{{ATS: posting.Greenhouse, Token: "acme"}}
	if note := himalayasKeyNote(other, func(string) string { return "" }); note != "" {
		t.Fatalf("note = %q, want empty when no hm board is watched", note)
	}
}
