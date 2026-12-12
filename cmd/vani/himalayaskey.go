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

// The variable an optional Himalayas API key comes from (docs/SETUP.md). The
// Mac app reads the Keychain item and passes it to a run it starts.
const himalayasAPIKeyEnv = "VANI_HIMALAYAS_API_KEY"

// himalayasCredentials returns the owner's optional Himalayas API key for a
// Himalayas board (himalayas.Options.Credentials): VANI_HIMALAYAS_API_KEY when
// set, else, unless VANI_NO_KEYCHAIN is set, the login Keychain item
// vault.HimalayasService, read and cached as modelKey reads a model key. When
// no key is configured, it returns "", nil so the adapter falls back to
// keyless mode. Only the himalayas adapter receives it, and it sends it only
// to https://himalayas.app. No error carries a value.
func (w *wired) himalayasCredentials(_ context.Context) (string, error) {
	if v := strings.TrimSpace(os.Getenv(himalayasAPIKeyEnv)); v != "" {
		return v, nil
	}
	v, _, _ := w.modelKey("himalayas", []string{himalayasAPIKeyEnv}, vault.HimalayasService)
	return strings.TrimSpace(v), nil
}

// himalayasKeyNote is `config check`'s non-fatal reminder when the watchlist
// has a Himalayas board and VANI_HIMALAYAS_API_KEY is not set: the run will
// check the login Keychain item (which config check does not read) and fall
// back to the shared keyless quota otherwise. "" when there is nothing to say.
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
	return fmt.Sprintf("the watchlist has a Himalayas board; set %s or keep a free key in the login Keychain item %q (not read here) for 60 req/min and 10,000 req/day, otherwise runs fall back to the shared keyless quota (docs/SETUP.md)",
		himalayasAPIKeyEnv, vault.HimalayasService)
}
