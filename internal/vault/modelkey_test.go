package vault

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// keyRunner answers find-generic-password for OpenRouterService.
type keyRunner struct {
	calls []call
	out   string
	err   error
	wait  bool // block until ctx is done, as an unanswered prompt does
}

func (f *keyRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, call{name, args})
	if f.wait {
		<-ctx.Done()
		return nil, exitErr{-1} // killed by CommandContext
	}
	if f.err != nil {
		return nil, f.err
	}
	return []byte(f.out), nil
}

func TestModelKeyArgsAndValue(t *testing.T) {
	f := &keyRunner{out: "  sk-or-test  \n"}
	got, err := NewWithRunner(f).ModelKey(context.Background(), OpenRouterService, "owner")
	if err != nil || got != "sk-or-test" {
		t.Fatalf("ModelKey = %q, %v", got, err)
	}
	want := call{"/usr/bin/security", []string{"find-generic-password", "-s", "openrouter-api-key", "-a", "owner", "-w"}}
	if !reflect.DeepEqual(f.calls, []call{want}) {
		t.Fatalf("calls = %+v", f.calls)
	}
}

func TestModelKeyErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		r    *keyRunner
		want error
	}{
		{"not found", &keyRunner{err: exitErr{44}}, ErrNotFound},
		{"denied", &keyRunner{err: exitErr{36}}, ErrKeychainDenied},
		{"no interaction allowed", &keyRunner{err: exitErr{51}}, ErrKeychainDenied},
		{"other failure", &keyRunner{err: errors.New("exec: boom -w " + secret)}, ErrKeychainDenied},
	} {
		_, err := NewWithRunner(c.r).ModelKey(context.Background(), OpenRouterService, "owner")
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error carries the command's text: %v", c.name, err)
		}
	}
}

func TestModelKeyTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := NewWithRunner(&keyRunner{wait: true}).ModelKey(ctx, OpenRouterService, "owner")
	if !errors.Is(err, ErrKeychainTimeout) {
		t.Fatalf("err = %v, want ErrKeychainTimeout", err)
	}
}

// The table holds exactly the three decision-provider keys and the keyed
// job-board API credentials; the Anthropic key stays with anthropic-account.
func TestModelKeyReadsEachProviderService(t *testing.T) {
	if !reflect.DeepEqual(modelServices, []string{"openrouter-api-key", "subq-api-key", "gemini-api-key", "adzuna-api-key", "himalayas-api-key"}) {
		t.Fatalf("modelServices = %v", modelServices)
	}
	maxValid := strings.Repeat("a", MaxModelServiceBytes-len(modelServiceSuffix)) + modelServiceSuffix
	for _, svc := range []string{SubQService, GeminiService, AdzunaService, HimalayasService, AnthropicService, "custom-provider-api-key", "my-provider-2-api-key", "a-api-key", maxValid} {
		f := &keyRunner{out: "k\n"}
		if got, err := NewWithRunner(f).ModelKey(context.Background(), svc, "owner"); err != nil || got != "k" {
			t.Errorf("%s: %q %v", svc, got, err)
		}
		if len(f.calls) != 1 || f.calls[0].args[2] != svc {
			t.Errorf("%s: calls = %+v", svc, f.calls)
		}
	}
}

func TestModelKeyRefusals(t *testing.T) {
	f := &keyRunner{out: "x"}
	v := NewWithRunner(f)
	oversized := strings.Repeat("a", MaxModelServiceBytes-len(modelServiceSuffix)+1) + modelServiceSuffix
	for _, svc := range []string{
		"",
		"vani",
		"-api-key",
		"-leading-api-key",
		"trailing--api-key",
		"empty--segment-api-key",
		"openrouter-api-key-other",
		"subq-api-key ",
		" subq-api-key",
		"sub q-api-key",
		"Gemini-api-key",
		"ANTHROPIC-api-key",
		"foo/bar-api-key",
		"foo\\bar-api-key",
		"café-api-key",
		"under_score-api-key",
		oversized,
	} {
		if _, err := v.ModelKey(context.Background(), svc, "owner"); err == nil {
			t.Errorf("service %q read", svc)
		}
	}
	if _, err := v.ModelKey(context.Background(), OpenRouterService, ""); err == nil {
		t.Error("empty account read")
	}
	if len(f.calls) != 0 {
		t.Fatalf("security ran for a refused read: %+v", f.calls)
	}
	for _, bad := range []string{"sk-first\nsk-second\n", "sk-a\rsk-b"} {
		got, err := NewWithRunner(&keyRunner{out: bad}).ModelKey(context.Background(), OpenRouterService, "owner")
		if err == nil || got != "" || strings.Contains(err.Error(), "sk-") {
			t.Errorf("%q: %q, %v", bad, got, err)
		}
	}
}

func TestModelKeyOffMacOS(t *testing.T) {
	f := &keyRunner{out: "x"}
	v := &Vault{r: f, err: noKeychain("linux")}
	if _, err := v.ModelKey(context.Background(), OpenRouterService, "owner"); !errors.Is(err, ErrNoKeychain) {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatal("security ran off macOS")
	}
}

func TestModelKeyExistsMetadataOnly(t *testing.T) {
	f := &keyRunner{out: "keychain: \"/Users/owner/Library/Keychains/login.keychain-db\"\n"}
	ok, err := NewWithRunner(f).ModelKeyExists(context.Background(), OpenRouterService, "owner")
	if err != nil || !ok {
		t.Fatalf("ModelKeyExists = %v, %v, want true, nil", ok, err)
	}
	want := call{"/usr/bin/security", []string{"find-generic-password", "-s", "openrouter-api-key", "-a", "owner"}}
	if !reflect.DeepEqual(f.calls, []call{want}) {
		t.Fatalf("calls = %+v, want metadata-only call without -w", f.calls)
	}
}

func TestModelKeyExistsStatesAndRefusals(t *testing.T) {
	// Not found (exit 44) returns (false, nil).
	ok, err := NewWithRunner(&keyRunner{err: exitErr{44}}).ModelKeyExists(context.Background(), SubQService, "owner")
	if err != nil || ok {
		t.Fatalf("not found = %v, %v, want false, nil", ok, err)
	}
	// Denied / no interaction allowed returns ErrKeychainDenied.
	for _, code := range []int{36, 51} {
		ok, err := NewWithRunner(&keyRunner{err: exitErr{code}}).ModelKeyExists(context.Background(), GeminiService, "owner")
		if ok || !errors.Is(err, ErrKeychainDenied) {
			t.Errorf("exit %d: %v, %v, want false, ErrKeychainDenied", code, ok, err)
		}
	}
	// Timeout returns ErrKeychainTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	ok, err = NewWithRunner(&keyRunner{wait: true}).ModelKeyExists(ctx, OpenRouterService, "owner")
	if ok || !errors.Is(err, ErrKeychainTimeout) {
		t.Fatalf("timeout = %v, %v, want false, ErrKeychainTimeout", ok, err)
	}
	// Off macOS returns ErrNoKeychain without running security.
	f := &keyRunner{}
	v := &Vault{r: f, err: noKeychain("linux")}
	ok, err = v.ModelKeyExists(context.Background(), OpenRouterService, "owner")
	if ok || !errors.Is(err, ErrNoKeychain) || len(f.calls) != 0 {
		t.Fatalf("off macOS = %v, %v, calls=%d", ok, err, len(f.calls))
	}
	// Refused service and empty account do not invoke security.
	f = &keyRunner{}
	v = NewWithRunner(f)
	if _, err := v.ModelKeyExists(context.Background(), "anthropic-api-key", "owner"); err == nil {
		t.Error("anthropic-api-key should be refused")
	}
	if _, err := v.ModelKeyExists(context.Background(), OpenRouterService, ""); err == nil {
		t.Error("empty account should be refused")
	}
	if len(f.calls) != 0 {
		t.Fatalf("security ran for refused call: %+v", f.calls)
	}
}

func TestProviderKeyAllowsValidatedCustomServiceAndRefusesAnthropic(t *testing.T) {
	f := &keyRunner{out: "  sk-custom  \n"}
	got, err := NewWithRunner(f).ProviderKey(context.Background(), "my-gateway-api-key", "owner")
	if err != nil || got != "sk-custom" {
		t.Fatalf("ProviderKey(my-gateway-api-key) = %q, %v", got, err)
	}
	for _, bad := range []string{"anthropic-api-key", "vani", "", "anything-else", "My-Key-api-key", "-bad-api-key"} {
		if ValidProviderKeychainService(bad) {
			t.Errorf("ValidProviderKeychainService(%q) = true, want false", bad)
		}
		if _, err := NewWithRunner(&keyRunner{out: "x"}).ProviderKey(context.Background(), bad, "owner"); err == nil {
			t.Errorf("ProviderKey(%q) succeeded, want error", bad)
		}
	}
}
