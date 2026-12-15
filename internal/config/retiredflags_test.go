package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Retired no-op decide flags (field_decisions, skill_pick, embed_rerank) still
// load without error, emit one deprecation warning per present key, and are
// omitted the next time the config is written.
func TestRetiredDecideFlagsWarnAndDropOnUpdate(t *testing.T) {
	clean, err := Parse([]byte(renamedConfig))
	if err != nil {
		t.Fatalf("parse clean config: %v", err)
	}

	// Each key alone (both true and false) loads cleanly and emits one warning.
	for _, key := range []string{"field_decisions", "skill_pick", "embed_rerank"} {
		for _, val := range []string{"true", "false"} {
			t.Run(key+"="+val, func(t *testing.T) {
				raw := strings.Replace(renamedConfig, `"shadow": "openrouter"`, `"shadow": "openrouter", "`+key+`": `+val, 1)
				path := filepath.Join(t.TempDir(), "config.json")
				writeFile(t, path, raw)

				got, warnings, err := LoadWithDeprecations(path)
				if err != nil {
					t.Fatalf("LoadWithDeprecations refused retired key %s=%s: %v", key, val, err)
				}
				if !reflect.DeepEqual(got, clean) {
					t.Fatalf("decoded config differs from clean:\n got %+v\nwant %+v", got, clean)
				}
				if len(warnings) != 1 || !strings.Contains(warnings[0], "decide."+key) || !strings.Contains(warnings[0], "no effect") {
					t.Fatalf("warnings = %q, want one warning naming decide.%s with no effect", warnings, key)
				}
			})
		}
	}

	// All three present together: three warnings, and Update strips every key.
	allThree := strings.Replace(
		renamedConfig,
		`"shadow": "openrouter"`,
		`"shadow": "openrouter", "field_decisions": true, "skill_pick": false, "embed_rerank": true`,
		1,
	)
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, allThree)

	got, warnings, err := LoadWithDeprecations(path)
	if err != nil {
		t.Fatalf("LoadWithDeprecations with all three retired keys: %v", err)
	}
	if !reflect.DeepEqual(got, clean) {
		t.Fatalf("decoded config differs from clean:\n got %+v\nwant %+v", got, clean)
	}
	if len(warnings) != 3 {
		t.Fatalf("got %d warnings %q, want 3", len(warnings), warnings)
	}

	if err := Update(path, func(*Config) error { return nil }); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Decide map[string]json.RawMessage `json:"decide"`
	}
	if err := json.Unmarshal(data, &file); err != nil || file.Decide == nil {
		t.Fatalf("rewritten config: %v", err)
	}
	for _, key := range []string{"field_decisions", "skill_pick", "embed_rerank"} {
		if _, ok := file.Decide[key]; ok {
			t.Errorf("retired decide.%s was written back on Update", key)
		}
	}
	if _, warnings, err := LoadWithDeprecations(path); err != nil || len(warnings) != 0 {
		t.Fatalf("reloaded updated config: err=%v warnings=%q", err, warnings)
	}
}

// Retired keys still validate their JSON type and keep DisallowUnknownFields
// active for any genuinely unknown key under decide.
func TestRetiredDecideFlagsKeepStrictDecoding(t *testing.T) {
	for _, key := range []string{"field_decisions", "skill_pick", "embed_rerank"} {
		badType := strings.Replace(renamedConfig, `"shadow": "openrouter"`, `"shadow": "openrouter", "`+key+`": "yes"`, 1)
		if _, err := Parse([]byte(badType)); err == nil {
			t.Errorf("non-boolean decide.%s was accepted", key)
		}
	}
	for _, typo := range []string{"field_decision", "skill_picks", "embed_reranks", "unknown_flag"} {
		unknown := strings.Replace(renamedConfig, `"shadow": "openrouter"`, `"shadow": "openrouter", "`+typo+`": true`, 1)
		_, err := Parse([]byte(unknown))
		if err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("unknown decide.%s: err=%v, want unknown field", typo, err)
		}
	}
}
