package main

import (
	"context"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/vault"
)

// The variable a Himalayas board's optional API key comes from.
const himalayasAPIKeyEnv = "VANI_HIMALAYAS_API_KEY"

// himalayasCredentials returns the owner's optional Himalayas API key for
// himalayas.Options.Credentials: VANI_HIMALAYAS_API_KEY when set, else, unless
// VANI_NO_KEYCHAIN is set, the login Keychain item vault.HimalayasService,
// read and cached as modelKey reads a model key. When no key is configured it
// returns ("", nil) so the adapter falls back to keyless requests. Only the
// himalayas adapter receives the key, and it sends it only to
// https://himalayas.app/jobs/api/. No error carries a value.
func (w *wired) himalayasCredentials(_ context.Context) (string, error) {
	if key := strings.TrimSpace(os.Getenv(himalayasAPIKeyEnv)); key != "" {
		return key, nil
	}
	v, _, _ := w.modelKey("himalayas", []string{himalayasAPIKeyEnv}, vault.HimalayasService)
	return strings.TrimSpace(v), nil
}
