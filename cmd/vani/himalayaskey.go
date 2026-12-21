package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/vault"
)

// himalayasAPIKeyEnv is the environment variable holding the owner's optional
// Himalayas API bearer token ("hml_...").
const himalayasAPIKeyEnv = "VANI_HIMALAYAS_API_KEY"

// himalayasCredentials returns the owner's Himalayas API bearer token when
// configured (VANI_HIMALAYAS_API_KEY, else login Keychain item
// vault.HimalayasService unless VANI_NO_KEYCHAIN is set). Unlike Adzuna,
// Himalayas supports keyless reads, so an absent key returns ("", nil).
func (w *wired) himalayasCredentials(ctx context.Context) (string, error) {
	if key := strings.TrimSpace(os.Getenv(himalayasAPIKeyEnv)); key != "" {
		return key, nil
	}
	v, _, _ := w.modelKey(ctx, "himalayas", []string{himalayasAPIKeyEnv}, vault.HimalayasService)
	return strings.TrimSpace(v), nil
}

// himalayasKeyNote is `config check`'s reminder when the watchlist has a
// Himalayas board and VANI_HIMALAYAS_API_KEY is unset: keyless reads share a
// global quota that frequently returns HTTP 429.
func himalayasKeyNote(wl []sources.Board, getenv func(string) string) string {
	has := false
	for _, b := range wl {
		if b.ATS == posting.Himalayas {
			has = true
			break
		}
	}
	if !has || strings.TrimSpace(getenv(himalayasAPIKeyEnv)) != "" {
		return ""
	}
	return fmt.Sprintf("the watchlist has a Himalayas board; keyless reads share a global quota that often returns HTTP 429; set %s or keep a free bearer token in the login Keychain item %q (not read here) for 60 req/min",
		himalayasAPIKeyEnv, vault.HimalayasService)
}
