package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bharathvbcr/Vani/internal/decide/jdtriage"
)

func TestTriageFixtureVersionValidationAndDefault(t *testing.T) {
	c := Default()
	if c.TriageFixtureVersion != 0 {
		t.Fatalf("Default().TriageFixtureVersion = %d, want 0", c.TriageFixtureVersion)
	}
	if got := c.EffectiveTriageFixtureVersion(); got != jdtriage.FixtureVersionV2 {
		t.Fatalf("EffectiveTriageFixtureVersion() = %d, want %d", got, jdtriage.FixtureVersionV2)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}

	for _, v := range []int{0, jdtriage.FixtureVersionV2, jdtriage.FixtureVersionV3} {
		cfg := Default()
		cfg.TriageFixtureVersion = v
		if err := cfg.Validate(); err != nil {
			t.Errorf("version %d rejected: %v", v, err)
		}
		want := v
		if want == 0 {
			want = jdtriage.FixtureVersionV2
		}
		if got := cfg.EffectiveTriageFixtureVersion(); got != want {
			t.Errorf("version %d: EffectiveTriageFixtureVersion() = %d, want %d", v, got, want)
		}
	}

	for _, bad := range []int{-1, 1, 4, 99} {
		cfg := Default()
		cfg.TriageFixtureVersion = bad
		err := cfg.Validate()
		if err == nil {
			t.Errorf("invalid triage_fixture_version %d accepted", bad)
		} else if !strings.Contains(err.Error(), "triage_fixture_version") {
			t.Errorf("error for %d does not name triage_fixture_version: %v", bad, err)
		}
	}

	// JSON round-trip: 0 is omitted; 3 is preserved.
	raw0, err := json.Marshal(Default())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw0), "triage_fixture_version") {
		t.Errorf("zero triage_fixture_version should be omitted: %s", raw0)
	}
	cfg3 := Default()
	cfg3.TriageFixtureVersion = jdtriage.FixtureVersionV3
	raw3, err := json.Marshal(cfg3)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw3)
	if err != nil {
		t.Fatalf("Parse v3 config: %v", err)
	}
	if parsed.TriageFixtureVersion != jdtriage.FixtureVersionV3 {
		t.Errorf("parsed TriageFixtureVersion = %d, want 3", parsed.TriageFixtureVersion)
	}
}
