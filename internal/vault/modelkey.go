package vault

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// OpenRouterService is the Keychain service the Mac app keeps the decision
// model's OpenRouter key under, account the user's login name
// (Keychain.openRouterService in macos/Sources/VaniApplyKit/Drafting.swift).
const OpenRouterService = "openrouter-api-key"

// SubQService and GeminiService hold the other decision providers' keys
// (config.KeychainSubQ, config.KeychainGemini). The Gemini item is the AI
// Studio key, which the gemini llm provider uses too.
const (
	SubQService   = "subq-api-key"
	GeminiService = "gemini-api-key"
)

// AdzunaService holds the owner's Adzuna API credentials as one item,
// "APP_ID:APP_KEY" (cmd/vani adzunaCredentials; docs/SETUP.md). It is not a
// model key, but it is read the same way, so ModelKey's table names it.
const AdzunaService = "adzuna-api-key"

// HimalayasService holds the owner's Himalayas API bearer token ("hml_...",
// cmd/vani himalayasCredentials). It is read the same way as AdzunaService.
const HimalayasService = "himalayas-api-key"

// AnthropicService holds a direct Anthropic API key in the login Keychain.
// The anthropic-account Console workspace launcher remains unchanged for users
// who rely on it; direct anthropic-api-key storage is additive.
const AnthropicService = "anthropic-api-key"

// MaxModelServiceBytes bounds a validated "{provider}-api-key" Keychain service name.
const MaxModelServiceBytes = 64

// modelServiceSuffix is the required suffix for every provider-keyed Keychain item.
const modelServiceSuffix = "-api-key"

// ModelKeyTimeout bounds one model-key read: long enough to answer the
// Keychain's access prompt, short enough that an unanswered prompt cannot hold
// a run.
const ModelKeyTimeout = 60 * time.Second

// modelServices lists the known built-in default Keychain services for model
// and job-board API keys managed by Vani.
var modelServices = []string{OpenRouterService, SubQService, GeminiService, AdzunaService, HimalayasService}

// ModelServices returns a copy of the known built-in Keychain service names
// for model and job-board API keys managed by Vani.
func ModelServices() []string { return slices.Clone(modelServices) }

// IsValidModelService reports whether service is a valid provider-keyed
// Keychain service name: a lowercase ASCII slug matching ^[a-z0-9-]+-api-key$
// up to MaxModelServiceBytes (64) bytes, with no empty segments, leading
// hyphens, uppercase letters, whitespace, non-ASCII characters, or path
// separators.
func IsValidModelService(service string) bool {
	if len(service) == 0 || len(service) > MaxModelServiceBytes {
		return false
	}
	slug, ok := strings.CutSuffix(service, modelServiceSuffix)
	if !ok || len(slug) == 0 || slug[0] == '-' || slug[len(slug)-1] == '-' {
		return false
	}
	prevHyphen := false
	for i := 0; i < len(slug); i++ {
		b := slug[i]
		switch {
		case (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9'):
			prevHyphen = false
		case b == '-':
			if prevHyphen {
				return false
			}
			prevHyphen = true
		default:
			return false
		}
	}
	return true
}

var (
	// ErrKeychainTimeout means security(1) did not answer in time, usually an
	// access prompt nobody answered.
	ErrKeychainTimeout = errors.New("vault: the Keychain did not answer in time")
	// ErrKeychainDenied means security(1) exited with an error other than "not
	// found": access denied, the prompt refused, or no user interaction allowed.
	ErrKeychainDenied = errors.New("vault: the Keychain refused the read")
)

// ValidProviderKeychainService reports whether service is a built-in model-key
// service or a valid custom provider Keychain service name (<slug>-api-key,
// never anthropic-api-key).
func ValidProviderKeychainService(service string) bool {
	if slices.Contains(modelServices, service) {
		return true
	}
	if service == "" || service == "anthropic-api-key" || len(service) > 128 || !strings.HasSuffix(service, "-api-key") {
		return false
	}
	prefix := strings.TrimSuffix(service, "-api-key")
	if prefix == "" || !((prefix[0] >= 'a' && prefix[0] <= 'z') || (prefix[0] >= '0' && prefix[0] <= '9')) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

// ProviderKey reads a built-in or custom provider model key from the login
// Keychain after validating the service name. Errors never carry values.
func (v *Vault) ProviderKey(ctx context.Context, service, account string) (string, error) {
	if !ValidProviderKeychainService(service) {
		return "", fmt.Errorf("vault: %q is not a valid provider key service", truncate(service))
	}
	return v.readGenericPassword(ctx, service, account)
}

// ModelKey reads a model key the Mac app keeps in the login Keychain. Errors:
// ErrNoKeychain off macOS, ErrNotFound (exit 44), ErrKeychainTimeout,
// ErrKeychainDenied (another exit status, named), or a refusal of an invalid
// service name or a value with a line break. No error carries the value.
func (v *Vault) ModelKey(ctx context.Context, service, account string) (string, error) {
	if !IsValidModelService(service) {
		return "", fmt.Errorf("vault: %q is not a model-key service", truncate(service))
	}
	return v.readGenericPassword(ctx, service, account)
}

func (v *Vault) readGenericPassword(ctx context.Context, service, account string) (string, error) {
	if account == "" {
		return "", errors.New("vault: model key needs an account")
	}
	if v.err != nil {
		return "", v.err
	}
	out, err := v.r.Run(ctx, securityBin, "find-generic-password", "-s", service, "-a", account, "-w")
	if err != nil {
		var ec exitCoder
		switch {
		case errors.As(err, &ec) && ec.ExitCode() == exitItemNotFound:
			return "", fmt.Errorf("%w: %s", ErrNotFound, service)
		case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
			return "", fmt.Errorf("%w: %s", ErrKeychainTimeout, service)
		case errors.As(err, &ec):
			return "", fmt.Errorf("%w: %s (security exit status %d)", ErrKeychainDenied, service, ec.ExitCode())
		}
		return "", fmt.Errorf("%w: %s", ErrKeychainDenied, service)
	}
	key := strings.TrimSuffix(string(out), "\n")
	if strings.ContainsAny(key, "\r\n") {
		return "", fmt.Errorf("vault: %s holds a value with a line break", service)
	}
	return strings.TrimSpace(key), nil
}

// ModelKeyExists reports whether a login Keychain item exists for (service,
// account) using a metadata-only lookup (find-generic-password without -w), so
// it never reads secret data or triggers a Keychain secret-access prompt.
// Returns (false, nil) on exit 44 (not found), (false, ErrNoKeychain) off
// macOS, and ErrKeychainTimeout / ErrKeychainDenied on timeout or refusal.
func (v *Vault) ModelKeyExists(ctx context.Context, service, account string) (bool, error) {
	if !slices.Contains(modelServices, service) {
		return false, fmt.Errorf("vault: %q is not a model-key service", truncate(service))
	}
	if account == "" {
		return false, errors.New("vault: model key needs an account")
	}
	if v.err != nil {
		return false, v.err
	}
	_, err := v.r.Run(ctx, securityBin, "find-generic-password", "-s", service, "-a", account)
	if err != nil {
		var ec exitCoder
		switch {
		case errors.As(err, &ec) && ec.ExitCode() == exitItemNotFound:
			return false, nil
		case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
			return false, fmt.Errorf("%w: %s", ErrKeychainTimeout, service)
		case errors.As(err, &ec):
			return false, fmt.Errorf("%w: %s (security exit status %d)", ErrKeychainDenied, service, ec.ExitCode())
		}
		return false, fmt.Errorf("%w: %s", ErrKeychainDenied, service)
	}
	return true, nil
}

// DeleteModelKey removes a model or job-board API key item for (service, account).
// A missing item (exit 44) is ErrNotFound, distinct from a removal. Errors never carry values.
func (v *Vault) DeleteModelKey(ctx context.Context, service, account string) error {
	if !IsValidModelService(service) {
		return fmt.Errorf("vault: %q is not a model-key service", truncate(service))
	}
	if account == "" {
		return errors.New("vault: model key needs an account")
	}
	if v.err != nil {
		return v.err
	}
	_, err := v.r.Run(ctx, securityBin, "delete-generic-password", "-s", service, "-a", account)
	if err != nil {
		var ec exitCoder
		switch {
		case errors.As(err, &ec) && ec.ExitCode() == exitItemNotFound:
			return fmt.Errorf("%w: %s", ErrNotFound, service)
		case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("%w: %s", ErrKeychainTimeout, service)
		case errors.As(err, &ec):
			return fmt.Errorf("%w: %s (security exit status %d)", ErrKeychainDenied, service, ec.ExitCode())
		}
		return fmt.Errorf("%w: %s", ErrKeychainDenied, service)
	}
	return nil
}
