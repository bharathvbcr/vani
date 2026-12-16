package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/autofill/eval"
)

// A live model never sees a persona personal value: the guard refuses the prompt before the
// wrapped asker runs, whatever its case, and passes a clean prompt through unchanged.
func TestGuardPersonalValuesRefusesBeforeTheModelIsCalled(t *testing.T) {
	calls := 0
	inner := func(string) (autofill.Asker, error) {
		return func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
			calls++
			return "ok", nil
		}, nil
	}
	persona := eval.PersonaBankFile{PersonalValues: []string{"Alex Sample", " ", ""}}
	ask, err := eval.GuardPersonalValues(inner, persona)("workday")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"name: Alex Sample", "NAME: ALEX SAMPLE"} {
		if _, err := ask(context.Background(), "system", user, nil); !errors.Is(err, eval.ErrPersonalValueInPrompt) {
			t.Fatalf("prompt %q: err=%v, want ErrPersonalValueInPrompt", user, err)
		}
	}
	if _, err := ask(context.Background(), "Alex Sample in system", "clean", nil); !errors.Is(err, eval.ErrPersonalValueInPrompt) {
		t.Fatalf("system prompt leak: err=%v, want ErrPersonalValueInPrompt", err)
	}
	if calls != 0 {
		t.Fatalf("model called %d time(s) for a prompt carrying a personal value", calls)
	}
	// Blank persona values must not match every prompt.
	if got, err := ask(context.Background(), "system", "years of experience: 5", nil); err != nil || got != "ok" || calls != 1 {
		t.Fatalf("clean prompt: got=%q err=%v calls=%d", got, err, calls)
	}
}

func TestGuardPersonalValuesPassesBuilderError(t *testing.T) {
	want := errors.New("no provider")
	_, err := eval.GuardPersonalValues(func(string) (autofill.Asker, error) { return nil, want }, eval.PersonaBankFile{})("x")
	if !errors.Is(err, want) {
		t.Fatalf("err=%v, want %v", err, want)
	}
}

// The user prompt JSON-encodes its strings (an ampersand becomes \u0026), so the guard also
// matches a persona value in its encoded form.
func TestGuardPersonalValuesMatchesJSONEncodedValues(t *testing.T) {
	calls := 0
	inner := func(string) (autofill.Asker, error) {
		return func(_ context.Context, _, _ string, _ json.RawMessage) (string, error) {
			calls++
			return "ok", nil
		}, nil
	}
	persona := eval.PersonaBankFile{PersonalValues: []string{"Alex & Sample", "Sam <Q> \"Tester\""}}
	ask, err := eval.GuardPersonalValues(inner, persona)("workday")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range persona.PersonalValues {
		enc, err := json.Marshal(map[string]string{"answer": v})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ask(context.Background(), "system", string(enc), nil); !errors.Is(err, eval.ErrPersonalValueInPrompt) {
			t.Fatalf("encoded prompt %s: err=%v, want ErrPersonalValueInPrompt", enc, err)
		}
	}
	if calls != 0 {
		t.Fatalf("model called %d time(s) for a prompt carrying an encoded personal value", calls)
	}
}
