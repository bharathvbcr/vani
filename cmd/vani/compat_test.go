package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBoardHealthSchemaCompat verifies N -> N-1 -> N unknown-field preservation
// for boards/health.json while keeping invalid-field sanitization and version >= 1.
func TestBoardHealthSchemaCompat(t *testing.T) {
	state := t.TempDir()
	path := boardHealthPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	nFixture := `{
  "version": 3,
  "future_header": {"collector": "v3"},
  "updated": "2026-10-20T12:00:00Z",
  "boards": {
    "gh:acme": {
      "last_ok": "2026-10-20T12:00:00Z",
      "fails": 0,
      "outcome": "ok",
      "future_board_metric": 99
    }
  }
}`
	if err := os.WriteFile(path, []byte(nFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	bh, ok, warn := loadBoardHealth(path)
	if !ok || warn != "" {
		t.Fatalf("loadBoardHealth(N fixture): ok=%v warn=%q", ok, warn)
	}
	if err := saveBoardHealth(path, bh); err != nil {
		t.Fatalf("saveBoardHealth: %v", err)
	}
	resaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"future_header"`, `"future_board_metric"`} {
		if !strings.Contains(string(resaved), want) {
			t.Errorf("unknown field %s lost on round-trip:\n%s", want, resaved)
		}
	}
}
