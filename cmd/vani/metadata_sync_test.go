package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bharathvbcr/Vani/internal/posting"
)

type productMetadata struct {
	SchemaVersion int    `json:"schema_version"`
	Version       string `json:"version"`
	GoBinary      string `json:"go_binary"`
	AdapterCount  int    `json:"adapter_count"`
	Adapters      []struct {
		Const string `json:"const"`
		Name  string `json:"name"`
		Code  string `json:"code"`
	} `json:"adapters"`
	Extension struct {
		Runtime          string   `json:"runtime"`
		AutorunPlatforms []string `json:"autorun_platforms"`
	} `json:"extension"`
	Screenshots []struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	} `json:"screenshots"`
}

func TestProductMetadataMatchesCode(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "docs", "product-metadata.json"))
	if err != nil {
		t.Fatalf("read docs/product-metadata.json: %v", err)
	}
	var meta productMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("parse docs/product-metadata.json: %v", err)
	}

	if meta.GoBinary != "cmd/vani" {
		t.Errorf("go_binary = %q, want %q", meta.GoBinary, "cmd/vani")
	}
	if meta.Extension.Runtime != "TypeScript" {
		t.Errorf("extension.runtime = %q, want %q", meta.Extension.Runtime, "TypeScript")
	}
	if !slices.Contains(meta.Extension.AutorunPlatforms, "SAP SuccessFactors") {
		t.Errorf("extension.autorun_platforms %v missing SAP SuccessFactors", meta.Extension.AutorunPlatforms)
	}
	if meta.AdapterCount != len(posting.AllATS) || len(meta.Adapters) != len(posting.AllATS) {
		t.Fatalf("adapter_count=%d len(adapters)=%d, want len(posting.AllATS)=%d",
			meta.AdapterCount, len(meta.Adapters), len(posting.AllATS))
	}
	for i, ats := range posting.AllATS {
		if meta.Adapters[i].Code != string(ats) {
			t.Errorf("adapters[%d].code = %q, want %q", i, meta.Adapters[i].Code, string(ats))
		}
	}
	if len(meta.Screenshots) < 2 {
		t.Fatalf("expected at least 2 screenshots, got %d", len(meta.Screenshots))
	}
	for _, shot := range meta.Screenshots {
		info, err := os.Stat(filepath.Join(root, shot.Path))
		if err != nil || info.Size() == 0 {
			t.Errorf("screenshot %s (%s) missing or empty: %v", shot.ID, shot.Path, err)
		}
	}
}
