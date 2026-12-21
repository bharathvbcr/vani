package vault

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeleteDistinguishesMissingFromRemoved(t *testing.T) {
	ok := &keyRunner{}
	if err := NewWithRunner(ok).Delete(context.Background(), "email"); err != nil {
		t.Fatalf("removing a present item: %v", err)
	}
	if got := ok.calls[0].args[0]; got != "delete-generic-password" {
		t.Errorf("security verb = %q", got)
	}
	if err := NewWithRunner(&keyRunner{err: exitErr{44}}).Delete(context.Background(), "email"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing item: %v, want ErrNotFound", err)
	}
	if err := NewWithRunner(&keyRunner{err: exitErr{51}}).Delete(context.Background(), "email"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("denied delete: %v, want a failure that is not ErrNotFound", err)
	}
	if err := NewWithRunner(ok).Delete(context.Background(), "not-a-key"); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestDeleteTimesOutOnUnansweredPrompt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := NewWithRunner(&keyRunner{wait: true}).Delete(ctx, "email"); !errors.Is(err, ErrKeychainTimeout) {
		t.Errorf("Delete past its deadline: %v, want ErrKeychainTimeout", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel2()
	if err := NewWithRunner(&keyRunner{wait: true}).DeleteModelKey(ctx2, OpenRouterService, "owner"); !errors.Is(err, ErrKeychainTimeout) {
		t.Errorf("DeleteModelKey past its deadline: %v, want ErrKeychainTimeout", err)
	}
}

func TestDeleteModelKeyRefusals(t *testing.T) {
	f := &keyRunner{}
	v := NewWithRunner(f)
	oversized := strings.Repeat("a", MaxModelServiceBytes-len(modelServiceSuffix)+1) + modelServiceSuffix
	for _, bad := range []string{
		"",
		"someone-elses-service",
		"-api-key",
		"-leading-api-key",
		"trailing--api-key",
		"empty--segment-api-key",
		"Gemini-api-key",
		"foo/bar-api-key",
		"café-api-key",
		"subq-api-key ",
		oversized,
	} {
		if err := v.DeleteModelKey(context.Background(), bad, "owner"); err == nil {
			t.Errorf("invalid service %q was deleted", bad)
		}
	}
	if err := v.DeleteModelKey(context.Background(), OpenRouterService, ""); err == nil {
		t.Error("a delete without an account was attempted")
	}
	if len(f.calls) != 0 {
		t.Fatalf("security ran for refused deletes: %+v", f.calls)
	}
	for _, good := range []string{AnthropicService, "custom-provider-api-key", "my-provider-2-api-key"} {
		okRunner := &keyRunner{}
		if err := NewWithRunner(okRunner).DeleteModelKey(context.Background(), good, "owner"); err != nil {
			t.Errorf("DeleteModelKey(%q): %v", good, err)
		}
		if len(okRunner.calls) != 1 || okRunner.calls[0].args[2] != good {
			t.Errorf("DeleteModelKey(%q): calls = %+v", good, okRunner.calls)
		}
	}
	if err := NewWithRunner(&keyRunner{err: exitErr{44}}).DeleteModelKey(context.Background(), OpenRouterService, "owner"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing model key: %v, want ErrNotFound", err)
	}
	if got := len(ModelServices()); got != len(modelServices) {
		t.Errorf("ModelServices() has %d, want %d", got, len(modelServices))
	}
}
