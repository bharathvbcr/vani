package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/vault"
)

// himalayasAPIKeyEnv is the optional bearer API key for Himalayas
// (Authorization: Bearer hml_...). When unset, Vani checks the login Keychain
// item vault.HimalayasService unless VANI_NO_KEYCHAIN is set, and falls back
// to keyless requests when no key is configured.
const himalayasAPIKeyEnv = "VANI_HIMALAYAS_API_KEY"

// himalayasAPIKey returns the optional Himalayas API key from
// VANI_HIMALAYAS_API_KEY or, unless VANI_NO_KEYCHAIN is set, the login Keychain
// item vault.HimalayasService. Missing keys return ("", nil) so keyless fetches
// still work. No error or warning ever carries the key value.
func himalayasAPIKey(ctx context.Context, stderr io.Writer) (string, error) {
	if v := strings.TrimSpace(os.Getenv(himalayasAPIKeyEnv)); v != "" {
		return v, nil
	}
	if os.Getenv(noKeychainEnv) != "" {
		return "", nil
	}
	k, err := keychainRead(ctx, vault.HimalayasService)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) || errors.Is(err, vault.ErrNoKeychain) {
			return "", nil
		}
		if stderr != nil {
			fmt.Fprintf(stderr, "vani: himalayas key: Keychain item %q could not be read (%s); continuing keyless\n",
				vault.HimalayasService, keychainFailure(err))
		}
		return "", nil
	}
	return strings.TrimSpace(k), nil
}
