package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// kbmatch.record_readings is off unless the owner turns it on, and a config
// that never set it is written back without the key, so an older vani (Parse
// refuses unknown keys) still reads it.
func TestKBMatchRecordReadingsIsOffByDefaultAndWritesNoKeyWhenOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(renamedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.KBMatch.RecordReadings {
		t.Fatal("kbmatch.record_readings is on in a config that never set it")
	}
	if err := Update(path, func(*Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		KBMatch map[string]json.RawMessage `json:"kbmatch"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if _, ok := file.KBMatch["record_readings"]; ok {
		t.Error("an off kbmatch.record_readings is written")
	}
	on := func(c *Config) error {
		c.KBMatch.RecordReadings = true
		return nil
	}
	if err := Update(path, on); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || !c.KBMatch.RecordReadings {
		t.Fatalf("after turning it on: %v %+v", err, c.KBMatch)
	}
}
