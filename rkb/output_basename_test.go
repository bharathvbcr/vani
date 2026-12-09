package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateOutputBasename(t *testing.T) {
	valid := []string{
		"",
		"Sample_Resume",
		"Fixture",
		"resume-2026.v1",
		"my..resume",
		".hidden-stem",
	}
	for _, name := range valid {
		if err := validateOutputBasename(name); err != nil {
			t.Errorf("validateOutputBasename(%q) unexpected error: %v", name, err)
		}
	}

	invalid := []struct {
		name string
		want string
	}{
		{"../escaped-canary", "path separators"},
		{"sub/name", "path separators"},
		{"/leading", "path separators"},
		{"trailing/", "path separators"},
		{`..\name`, "path separators"},
		{`sub\name`, "path separators"},
		{`\leading`, "path separators"},
		{`trailing\`, "path separators"},
		{"C:name", "volume name"},
		{"c:foo", "volume name"},
		{".", "'.' or '..'"},
		{"..", "'.' or '..'"},
		{"   ", "whitespace-only"},
		{"\t\n", "whitespace-only"},
		{"bad\x00name", "NUL"},
	}
	for _, tc := range invalid {
		err := validateOutputBasename(tc.name)
		if err == nil {
			t.Errorf("validateOutputBasename(%q) = nil, want error containing %q", tc.name, tc.want)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("validateOutputBasename(%q) = %q, want substring %q", tc.name, err.Error(), tc.want)
		}
	}
}

func TestComposedBasenameErr(t *testing.T) {
	t.Run("valid explicit basename", func(t *testing.T) {
		c := &Composed{Meta: Meta{OutputBasename: "Sample_Resume"}}
		got, err := c.basenameErr("any/path.json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "Sample_Resume" {
			t.Fatalf("got %q, want Sample_Resume", got)
		}
	})

	t.Run("empty basename falls back to selection filename stem", func(t *testing.T) {
		c := &Composed{}
		got, err := c.basenameErr(filepath.Join("resumes", "Fixture.json"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "Fixture" {
			t.Fatalf("got %q, want Fixture", got)
		}
	})

	t.Run("empty basename rejects unsafe fallback stems", func(t *testing.T) {
		c := &Composed{}
		for _, selPath := range []string{".", "..", "dir/.", "dir/..", ".json", "..json", "...json", "   .json"} {
			if got, err := c.basenameErr(selPath); err == nil {
				t.Errorf("basenameErr(%q) = %q, nil; want error", selPath, got)
			}
		}
	})

	t.Run("defense in depth rejects unsafe explicit basename", func(t *testing.T) {
		for _, bad := range []string{"../escaped-canary", "sub/name", `..\name`, ".", "..", "   ", "a\x00b", "C:drive"} {
			c := &Composed{Meta: Meta{OutputBasename: bad}}
			if got, err := c.basenameErr("resume.json"); err == nil {
				t.Errorf("basenameErr with OutputBasename=%q returned %q, nil; want error", bad, got)
			}
		}
	})
}

func TestJoinSafeOutput(t *testing.T) {
	dir := t.TempDir()
	got, err := joinSafeOutput(dir, "Sample_Resume.txt")
	if err != nil {
		t.Fatalf("joinSafeOutput valid failed: %v", err)
	}
	want := filepath.Join(dir, "Sample_Resume.txt")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	relGot, err := joinSafeOutput("./out", "Fixture.html")
	if err != nil {
		t.Fatalf("joinSafeOutput relative dir failed: %v", err)
	}
	if relGot != filepath.Join("./out", "Fixture.html") {
		t.Fatalf("got %q, want %q", relGot, filepath.Join("./out", "Fixture.html"))
	}

	for _, bad := range []string{
		"../escaped-canary.txt",
		"sub/name.txt",
		`..\name.txt`,
		".",
		"..",
		"   ",
		"bad\x00.txt",
		"C:evil.txt",
	} {
		if p, err := joinSafeOutput(dir, bad); err == nil {
			t.Errorf("joinSafeOutput(%q, %q) = %q, nil; want error", dir, bad, p)
		}
	}
}

func TestLoadResumeErrRejectsInvalidOutputBasename(t *testing.T) {
	badCases := []string{
		`../escaped-canary`,
		`sub/name`,
		`..\\name`,
		`.`,
		`..`,
		`   `,
		`bad\u0000name`,
		`C:drive`,
	}

	for _, bad := range badCases {
		composedJSON := `{"composed":true,"meta":{"target":"test","pages":1,"output_basename":"` + bad + `"},"header":{"name":"Alex Sample"},"sections":[]}`
		p := tmpFile(t, "composed.json", composedJSON)
		if _, errs := loadResumeErr(p); len(errs) == 0 {
			t.Errorf("loadResumeErr(composed, output_basename=%q) succeeded, want error", bad)
		}

		selJSON := `{"bank":"bank.json","meta":{"target":"test","pages":1,"output_basename":"` + bad + `"},"sections":[]}`
		sp := tmpFile(t, "selection.json", selJSON)
		if _, errs := loadResumeErr(sp); len(errs) == 0 {
			t.Errorf("loadResumeErr(selection, output_basename=%q) succeeded, want error", bad)
		}
	}

	validComposed := `{"composed":true,"meta":{"target":"test","pages":1,"output_basename":"Sample_Resume"},"header":{"name":"Alex Sample"},"sections":[]}`
	if c, errs := loadResumeErr(tmpFile(t, "valid.json", validComposed)); len(errs) > 0 || c == nil {
		t.Fatalf("loadResumeErr(valid composed) failed: %v", errs)
	}

	emptyBasenameComposed := `{"composed":true,"meta":{"target":"test","pages":1,"output_basename":""},"header":{"name":"Alex Sample"},"sections":[]}`
	if c, errs := loadResumeErr(tmpFile(t, "fallback.json", emptyBasenameComposed)); len(errs) > 0 || c == nil {
		t.Fatalf("loadResumeErr(empty output_basename) failed: %v", errs)
	}
}

func TestCLIOutputBasenameTraversalBlocked(t *testing.T) {
	work := t.TempDir()
	sub := filepath.Join(work, "work")
	if err := os.MkdirAll(filepath.Join(sub, cfg.CVDir), 0o755); err != nil {
		t.Fatal(err)
	}

	maliciousResume := `{
  "composed": true,
  "meta": {
    "target": "Software Engineer",
    "pages": 1,
    "paper": "letter",
    "output_basename": "../escaped-canary"
  },
  "header": {
    "name": "Alex Sample",
    "contact": ["alex@example.com"]
  },
  "sections": [
    {
      "title": "Experience",
      "kind": "entries",
      "entries": [
        {
          "title": "Engineer",
          "org": "Example Corp",
          "dates": "2024 - Present",
          "bullets": [
            {"id": "b1", "text": "Built deterministic build tooling for sample tests."}
          ]
        }
      ]
    }
  ]
}
`
	claimsJSON := `{
  "generated": "2026-01-01T00:00:00Z",
  "claims": {},
  "statements": {}
}
`
	resumePath := filepath.Join(sub, "resume.json")
	claimsPath := filepath.Join(sub, "claims.json")
	if err := os.WriteFile(resumePath, []byte(maliciousResume), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claimsPath, []byte(claimsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. rkb render must fail with a validation error and create no escaped-canary.* files.
	out, code := runSample(t, sub, "render", "resume.json", "--claims", "claims.json", "--out-dir", "./out")
	if code == 0 {
		t.Fatalf("rkb render unexpectedly succeeded:\n%s", out)
	}
	if !strings.Contains(out, "meta.output_basename") {
		t.Errorf("rkb render output missing validation error:\n%s", out)
	}

	// 2. rkb latex must fail with a validation error and create no escaped-canary.* files.
	out, code = runSample(t, sub, "latex", "resume.json", "--out-dir", "./latex-out")
	if code == 0 {
		t.Fatalf("rkb latex unexpectedly succeeded:\n%s", out)
	}
	if !strings.Contains(out, "meta.output_basename") {
		t.Errorf("rkb latex output missing validation error:\n%s", out)
	}

	// 3. rkb docx must also fail with a validation error.
	out, code = runSample(t, sub, "docx", "resume.json", "--claims", "claims.json", "--out-dir", "./docx-out")
	if code == 0 {
		t.Fatalf("rkb docx unexpectedly succeeded:\n%s", out)
	}
	if !strings.Contains(out, "meta.output_basename") {
		t.Errorf("rkb docx output missing validation error:\n%s", out)
	}

	// Confirm no escaped-canary.* files were created anywhere in work or sub.
	for _, checkDir := range []string{work, sub, filepath.Join(sub, "out"), filepath.Join(sub, "latex-out"), filepath.Join(sub, "docx-out")} {
		matches, _ := filepath.Glob(filepath.Join(checkDir, "escaped-canary*"))
		if len(matches) > 0 {
			t.Fatalf("escaped output file(s) created: %v", matches)
		}
	}

	// 4. Confirm valid composed resume still works for render, latex, and explicit docx --out.
	validResume := strings.Replace(maliciousResume, "../escaped-canary", "Sample_Resume", 1)
	validResumePath := filepath.Join(sub, "valid.json")
	if err := os.WriteFile(validResumePath, []byte(validResume), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, code := runSample(t, sub, "render", "valid.json", "--claims", "claims.json", "--out-dir", "./out"); code != 0 {
		t.Fatalf("valid rkb render failed (exit %d):\n%s", code, out)
	}
	for _, ext := range []string{".txt", ".ascii.txt", ".html"} {
		if _, err := os.Stat(filepath.Join(sub, "out", "Sample_Resume"+ext)); err != nil {
			t.Errorf("expected rendered file Sample_Resume%s: %v", ext, err)
		}
	}

	if out, code := runSample(t, sub, "latex", "valid.json", "--out-dir", "./latex-out"); code != 0 {
		t.Fatalf("valid rkb latex failed (exit %d):\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(sub, "latex-out", "Sample_Resume.tex")); err != nil {
		t.Errorf("expected latex file Sample_Resume.tex: %v", err)
	}

	customDocx := filepath.Join(work, "custom-target.docx")
	if out, code := runSample(t, sub, "docx", "valid.json", "--claims", "claims.json", "--out", customDocx); code != 0 {
		t.Fatalf("valid rkb docx --out failed (exit %d):\n%s", code, out)
	}
	if _, err := os.Stat(customDocx); err != nil {
		t.Errorf("expected explicit --out docx at %s: %v", customDocx, err)
	}
}
