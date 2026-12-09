package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderSecurityValidateStyleVar(t *testing.T) {
	valid := []struct {
		k, v string
	}{
		{"--ink", "#000"},
		{"--rule", "#1a2b3c"},
		{"--fs", "10pt"},
		{"--lh", "1.2"},
		{"--sec-gap", "7pt"},
		{"--font", `"Times New Roman", "Nimbus Roman", serif`},
		{"--font-alt", `'Liberation Serif', Georgia, serif`},
		{"--accent-1", "rgb(0, 0, 0)"},
	}
	for _, tc := range valid {
		if err := validateStyleVar(tc.k, tc.v); err != nil {
			t.Errorf("validateStyleVar(%q, %q) unexpectedly failed: %v", tc.k, tc.v, err)
		}
	}

	invalid := []struct {
		name string
		k, v string
	}{
		{"missing double dash", "ink", "#000"},
		{"bare double dash", "--", "#000"},
		{"empty key", "", "#000"},
		{"underscore in key", "--ink_color", "#000"},
		{"breakout in key", "--ink; }</style>", "#000"},
		{"style breakout in value", "--ink", `#000; } </style><div data-rkb-xss-canary="1"></div><style>:root {`},
		{"semicolon in value", "--ink", "#000; color: red"},
		{"open brace", "--ink", "#000 {"},
		{"close brace", "--ink", "#000 }"},
		{"less than", "--ink", "<script>"},
		{"greater than", "--ink", "10pt>"},
		{"backslash escape", "--font", `\003c/style\003e`},
		{"newline", "--ink", "#000\n}"},
		{"carriage return", "--ink", "#000\r}"},
		{"form feed", "--ink", "#000\f}"},
		{"nul byte", "--ink", "#000\x00"},
		{"css comment open", "--ink", "#000 /* comment"},
		{"css comment close", "--ink", "#000 */"},
		{"url lowercase", "--bg", "url(https://example.invalid/a.png)"},
		{"url uppercase", "--bg", "URL(https://example.invalid/a.png)"},
		{"expression lowercase", "--fs", "expression(alert(1))"},
		{"expression mixed case", "--fs", "Expression(1)"},
		{"at-import lowercase", "--fs", `@import "evil.css"`},
		{"at-import uppercase", "--fs", `@IMPORT "evil.css"`},
	}
	for _, tc := range invalid {
		if err := validateStyleVar(tc.k, tc.v); err == nil {
			t.Errorf("%s: validateStyleVar(%q, %q) succeeded, want error", tc.name, tc.k, tc.v)
		}
	}
}

func TestRenderSecurityLoadResumeComposedValidation(t *testing.T) {
	t.Run("rejects style breakout and kind breakout", func(t *testing.T) {
		p := tmpFile(t, "bad.composed.json", `{
  "composed": true,
  "meta": {
    "style": {
      "--ink": "#000; } </style><div data-rkb-xss-canary=\"1\"></div><style>:root {",
      "badkey": "#111"
    }
  },
  "header": {"name": "Sample Person", "contact": ["a@example.invalid"]},
  "sections": [
    {"title": "Summary", "kind": "bullets\" data-kind-canary=\"1", "bullets": []}
  ]
}`)
		c, errs := loadResumeErr(p)
		if c != nil {
			t.Fatalf("expected nil Composed on validation error, got %+v", c)
		}
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, `meta.style["--ink"]`) {
			t.Errorf("expected --ink error, got:\n%s", joined)
		}
		if !strings.Contains(joined, `meta.style key "badkey"`) {
			t.Errorf("expected badkey error, got:\n%s", joined)
		}
		if !strings.Contains(joined, `not bullets, lines or entries`) {
			t.Errorf("expected section kind error, got:\n%s", joined)
		}
	})

	t.Run("rejects unknown section kind in composed resume", func(t *testing.T) {
		p := tmpFile(t, "unknown-kind.composed.json", `{
  "composed": true,
  "header": {"name": "Sample Person", "contact": []},
  "sections": [
    {"title": "Custom", "kind": "custom"}
  ]
}`)
		c, errs := loadResumeErr(p)
		if c != nil || len(errs) == 0 {
			t.Fatalf("expected error for unknown section kind, got c=%v errs=%v", c, errs)
		}
		if !strings.Contains(errs[0], `kind "custom"`) {
			t.Errorf("unexpected error: %v", errs)
		}
	})

	t.Run("accepts valid style vars and allowed section kinds", func(t *testing.T) {
		p := tmpFile(t, "good.composed.json", `{
  "composed": true,
  "meta": {
    "style": {
      "--ink": "#000",
      "--fs": "10pt",
      "--font": "\"Times New Roman\", serif"
    }
  },
  "header": {"name": "Sample Person", "contact": ["a@example.invalid"]},
  "sections": [
    {"title": "Summary", "kind": "bullets", "bullets": []},
    {"title": "Skills", "kind": "lines", "lines": [{"label": "Lang", "text": "Go"}]},
    {"title": "Experience", "kind": "entries", "entries": []},
    {"title": "DefaultKind", "kind": "", "entries": []}
  ]
}`)
		c, errs := loadResumeErr(p)
		if len(errs) > 0 || c == nil {
			t.Fatalf("expected valid composed resume to load, got errs=%v", errs)
		}
		r := renderResume(c, &ClaimsFile{Claims: map[string]*ClaimView{}}, false)
		if !strings.Contains(r.HTML, "  --ink: #000;\n") {
			t.Errorf("expected --ink in rendered HTML")
		}
		if !strings.Contains(r.HTML, `  --font: "Times New Roman", serif;`+"\n") {
			t.Errorf("expected --font in rendered HTML")
		}
	})
}

func TestRenderSecurityLoadResumeSelectionStyleValidation(t *testing.T) {
	dir := t.TempDir()
	bankPath := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(bankPath, []byte(`{
  "headers": {"default": {"name": "Sample Person", "contact": ["a@example.invalid"]}},
  "entries": {},
  "bullets": {"b1": {"text": "Shipped feature."}},
  "lines": {}
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	badSel := filepath.Join(dir, "bad-sel.json")
	if err := os.WriteFile(badSel, []byte(`{
  "bank": "bank.json",
  "meta": {"style": {"--bg": "url(https://example.invalid/x.png)"}},
  "header": "default",
  "sections": [{"title": "Summary", "kind": "bullets", "bullets": ["b1"]}]
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errs := loadResumeErr(badSel)
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), `url(`) {
		t.Fatalf("expected url( validation error on selection, got %v", errs)
	}

	goodSel := filepath.Join(dir, "good-sel.json")
	if err := os.WriteFile(goodSel, []byte(`{
  "bank": "bank.json",
  "meta": {"style": {"--ink": "#000", "--font": "\"Times New Roman\", serif"}},
  "header": "default",
  "sections": [{"title": "Summary", "kind": "bullets", "bullets": ["b1"]}]
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, errs := loadResumeErr(goodSel)
	if len(errs) > 0 || c == nil {
		t.Fatalf("expected valid selection to load, got errs=%v", errs)
	}
}

func TestRenderSecurityRenderResumeDefenseInDepth(t *testing.T) {
	c := &Composed{
		Composed: true,
		Meta: Meta{
			Style: map[string]string{
				"--ink":    "#000",
				"--font":   `"Times New Roman", serif`,
				"--evil":   `#000; } </style><div data-rkb-xss-canary="1"></div><style>:root {`,
				"not-a-cv": "#111",
			},
		},
		Header: Header{Name: "Sample Person", Contact: []string{"a@example.invalid"}},
		Sections: []*Section{
			{
				Title:   "Summary",
				Kind:    `bullets" data-kind-canary="1`,
				Bullets: nil,
			},
		},
	}
	r := renderResume(c, &ClaimsFile{Claims: map[string]*ClaimView{}}, false)

	if strings.Contains(r.HTML, `</style><div data-rkb-xss-canary="1">`) {
		t.Fatalf("style breakout payload was emitted into rendered HTML")
	}
	if strings.Contains(r.HTML, "not-a-cv") {
		t.Fatalf("invalid style key was emitted into rendered HTML")
	}
	if strings.Contains(r.HTML, `<section data-kind="bullets" data-kind-canary="1">`) {
		t.Fatalf("unescaped data-kind attribute breakout was emitted into rendered HTML")
	}
	if !strings.Contains(r.HTML, `<section data-kind="bullets&#34; data-kind-canary=&#34;1">`) {
		t.Fatalf("expected HTML-escaped data-kind attribute in rendered HTML")
	}
	if !strings.Contains(r.HTML, "  --ink: #000;\n") {
		t.Fatalf("expected valid --ink custom property to remain in rendered HTML")
	}
	if !strings.Contains(r.HTML, `  --font: "Times New Roman", serif;`+"\n") {
		t.Fatalf("expected valid --font custom property to remain in rendered HTML")
	}
}
