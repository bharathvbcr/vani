//go:build tessl && darwin && arm64

package semantic

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// optionPicksFixture is the extension's record of what the model says about a
// saved value and a dropdown's options (extension/test/vectors/option-picks.json).
// The extension's unit tests replay its cosines through similar.ts pickOption;
// this test is what keeps those cosines the model's: a model, prompt or
// embedding change that moves them fails here instead of leaving the
// extension's tests passing on numbers the model no longer gives.
type optionPickCase struct {
	Value   string    `json:"value"`
	Options []string  `json:"options"`
	Want    *string   `json:"want"`
	Cos     []float64 `json:"cos"`
}

type optionPicksFixture struct {
	Model        string           `json:"model"`
	MinCos       float64          `json:"min_cos"`
	Margin       float64          `json:"margin"`
	Cases        []optionPickCase `json:"cases"`
	HoldoutCases []optionPickCase `json:"holdout_cases,omitempty"`
}

// The fixture records cosines to four places; anything past this is drift.
const optionCosTolerance = 0.002

func TestRealOptionPicksFixtureIsTheModels(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "option-picks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx optionPicksFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Cases) == 0 || fx.MinCos <= 0 || fx.Margin <= 0 {
		t.Fatalf("fixture has %d cases, min_cos %v, margin %v", len(fx.Cases), fx.MinCos, fx.Margin)
	}
	e := openCalibrationModel(t)
	if e.Model() != fx.Model {
		t.Fatalf("model is %s, the fixture was measured on %s: re-measure it", e.Model(), fx.Model)
	}
	right, none := 0, 0
	for _, c := range fx.Cases {
		if len(c.Cos) != len(c.Options) {
			t.Fatalf("%q: %d cosines for %d options", c.Value, len(c.Cos), len(c.Options))
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		ps, rep, err := SimilarCross(ctx, e, nil, append([]string{c.Value}, c.Options...), 1, -1)
		cancel()
		if err != nil {
			t.Fatalf("%q: %v %+v", c.Value, err, rep)
		}
		got := make([]float64, len(c.Options))
		for i := range got {
			got[i] = math.NaN()
		}
		for _, p := range ps {
			got[p.B-1] = p.Cos
		}
		for i, want := range c.Cos {
			if math.IsNaN(got[i]) || math.Abs(got[i]-want) > optionCosTolerance {
				t.Errorf("%q ~ %q: cos %.4f, the fixture records %.4f", c.Value, c.Options[i], got[i], want)
			}
		}
		// The extension's rule on today's cosines: never a wrong option.
		best, second := -1, -1
		for i := range got {
			if best < 0 || got[i] > got[best] {
				best, second = i, best
			} else if second < 0 || got[i] > got[second] {
				second = i
			}
		}
		if got[best] < fx.MinCos || (second >= 0 && got[best]-got[second] < fx.Margin) {
			none++
			continue
		}
		if c.Want == nil || c.Options[best] != *c.Want {
			t.Errorf("%q: the rule picks %q (%.4f), which is wrong", c.Value, c.Options[best], got[best])
			continue
		}
		right++
	}
	t.Logf("%d cases: %d right, %d left alone, at min %.2f margin %.2f", len(fx.Cases), right, none, fx.MinCos, fx.Margin)
}

// TestRealOptionPicksHoldout evaluates live embeddinggemma-2 generalization on holdout_cases
// in extension/test/vectors/option-picks.json, enforcing zero wrong picks.
func TestRealOptionPicksHoldout(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "test", "vectors", "option-picks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx optionPicksFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.HoldoutCases) == 0 {
		t.Fatal("option-picks.json has no holdout_cases")
	}
	e := openCalibrationModel(t)
	right, none := 0, 0
	for _, c := range fx.HoldoutCases {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		ps, rep, err := SimilarCross(ctx, e, nil, append([]string{c.Value}, c.Options...), 1, -1)
		cancel()
		if err != nil {
			t.Fatalf("%q: %v %+v", c.Value, err, rep)
		}
		got := make([]float64, len(c.Options))
		for i := range got {
			got[i] = math.NaN()
		}
		for _, p := range ps {
			got[p.B-1] = p.Cos
		}
		best, second := -1, -1
		for i := range got {
			if best < 0 || got[i] > got[best] {
				best, second = i, best
			} else if second < 0 || got[i] > got[second] {
				second = i
			}
		}
		if got[best] < fx.MinCos || (second >= 0 && got[best]-got[second] < fx.Margin) {
			none++
			continue
		}
		if c.Want == nil || c.Options[best] != *c.Want {
			t.Errorf("holdout %q: picked %q (%.4f), want %v", c.Value, c.Options[best], got[best], c.Want)
			continue
		}
		right++
	}
	t.Logf("holdout %d cases: %d right, %d left alone, at min %.2f margin %.2f", len(fx.HoldoutCases), right, none, fx.MinCos, fx.Margin)
}
