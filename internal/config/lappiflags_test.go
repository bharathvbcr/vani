package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// decide.skill_pick and kbmatch.record_readings are off unless the owner turns
// them on, and a config that never set them is written back without the keys,
// so an older vani (Parse refuses unknown keys) still reads it.
func TestSkillPickRecordReadingsAndEmbedRerankAreOffByDefaultAndWriteNoKeyWhenOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(renamedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Decide.SkillPick || c.KBMatch.RecordReadings || c.Decide.EmbedRerank {
		t.Fatal("a flag is on in a config that never set it")
	}
	if err := Update(path, func(*Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Decide  map[string]json.RawMessage `json:"decide"`
		KBMatch map[string]json.RawMessage `json:"kbmatch"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if _, ok := file.Decide["skill_pick"]; ok {
		t.Error("an off decide.skill_pick is written")
	}
	if _, ok := file.Decide["embed_rerank"]; ok {
		t.Error("an off decide.embed_rerank is written")
	}
	if _, ok := file.KBMatch["record_readings"]; ok {
		t.Error("an off kbmatch.record_readings is written")
	}
	on := func(c *Config) error {
		c.Decide.SkillPick, c.KBMatch.RecordReadings, c.Decide.EmbedRerank = true, true, true
		return nil
	}
	if err := Update(path, on); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || !c.Decide.SkillPick || !c.KBMatch.RecordReadings || !c.Decide.EmbedRerank {
		t.Fatalf("after turning them on: %v %+v %+v", err, c.Decide, c.KBMatch)
	}
}
