package config

import (
	"path/filepath"
	"testing"
)

func TestFillReportsPathsBesideAppSettings(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "x")
	got := FillReportsPaths(home)
	if len(got) != 2 {
		t.Fatalf("paths = %v, want current then rotated", got)
	}
	dir := filepath.Dir(AppSettingsPath(home))
	if got[0] != filepath.Join(dir, "fill-reports.jsonl") || got[1] != filepath.Join(dir, "fill-reports.1.jsonl") {
		t.Errorf("paths = %v, want fill-reports.jsonl then fill-reports.1.jsonl in %s", got, dir)
	}
	if filepath.Base(dir) != "apply" || filepath.Base(filepath.Dir(dir)) != AppGroup() {
		t.Errorf("dir %s is not <group container>/%s/apply", dir, AppGroup())
	}
}
