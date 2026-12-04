package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// decide.field_decisions (the field-selection and field-input questions of
// internal/decide/fielddecide) is off unless the owner turns it on, and a
// config that never set it is written back without the key, so an older vani
// (Parse refuses unknown keys) still reads it.
func TestFieldDecisionsAreOffByDefaultAndWriteNoKeyWhenOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(renamedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Decide.FieldDecisions {
		t.Fatal("decide.field_decisions is on in a config that never set it")
	}
	if err := Update(path, func(*Config) error { return nil }); err != nil {
		t.Fatal(err)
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
	if _, ok := file.Decide["field_decisions"]; ok {
		t.Error("an off decide.field_decisions is written, which an older vani refuses")
	}
	if err := Update(path, func(c *Config) error { c.Decide.FieldDecisions = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || !c.Decide.FieldDecisions {
		t.Fatalf("after turning it on: %v %v", err, c.Decide.FieldDecisions)
	}
}
