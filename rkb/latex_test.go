package main

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSanitizeTeXComment(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Staff Backend Engineer", "Staff Backend Engineer"},
		{"Backend Role\n\\def\\rkbCanary{INJECTED}", "Backend Role \\def\\rkbCanary{INJECTED}"},
		{"Line1\r\nLine2\rLine3\nLine4", "Line1 Line2 Line3 Line4"},
		{"Unicode\u2028Break\u2029Next\u0085End", "Unicode Break Next End"},
		{"Null\x00Byte", "NullByte"},
	}
	for _, tc := range cases {
		if got := sanitizeTeXComment(tc.in); got != tc.want {
			t.Fatalf("sanitizeTeXComment(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildLatexSanitizesCommentsAndLinks(t *testing.T) {
	c := &Composed{
		Composed: true,
		Meta: Meta{
			Target: "Backend Role\n\\def\\rkbCanary{INJECTED}",
		},
		Sections: []*Section{
			{
				Title: "Experience",
				Kind:  "bullets",
				Bullets: []*Bullet{
					{
						ID:   "b1",
						Text: `See [site](https://example.com/}\def\rkbLinkCanary{INJECTED}{) for details.`,
					},
					{
						ID:   "b2",
						Text: "Check [docs](https://example.com/a%20b?x=1&y=2#top) for reference.",
					},
				},
			},
		},
	}

	selPath := "/tmp/role\n\\def\\rkbSelCanary{INJECTED}.json"
	tex := buildLatex(c, selPath)

	for _, line := range strings.Split(tex, "\n") {
		if line == `\def\rkbCanary{INJECTED}` {
			t.Fatalf("target newline injection emitted raw TeX line: %q", line)
		}
		if line == `\def\rkbSelCanary{INJECTED}.json — do not edit; edit the bank and regenerate.` || strings.HasPrefix(line, `\def\rkbSelCanary`) {
			t.Fatalf("selPath newline injection emitted raw TeX line: %q", line)
		}
	}
	if strings.Contains(tex, `\href{https://example.com/}\def\rkbLinkCanary`) {
		t.Fatalf("link URL injection emitted raw \\href breakout:\n%s", tex)
	}
	if !strings.Contains(tex, `% Target: Backend Role \def\rkbCanary{INJECTED}`) {
		t.Fatalf("expected sanitized single-line target comment in:\n%s", tex)
	}
	if !strings.Contains(tex, `\href{https://example.com/a\%20b?x=1&y=2\#top}{docs}`) {
		t.Fatalf("expected valid URL with %%, &, # to remain a valid \\href in:\n%s", tex)
	}
}

func TestPDFLatexArgsIncludeNoShellEscape(t *testing.T) {
	got := pdflatexArgs("/tmp/out", "generated/resume.tex")
	if !slices.Contains(got, "-no-shell-escape") {
		t.Fatalf("pdflatexArgs missing -no-shell-escape: %v", got)
	}
}

func TestLatexCLISanitizesProofInputsAndNoShellEscape(t *testing.T) {
	root := t.TempDir()
	cvDir := filepath.Join(root, cfg.CVDir)
	if err := os.MkdirAll(cvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(root, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	composed := Composed{
		Composed: true,
		Meta: Meta{
			OutputBasename: "proof",
			Target:         "Backend Role\n\\def\\rkbCanary{INJECTED}",
		},
		Sections: []*Section{
			{
				Title: "Experience",
				Kind:  "bullets",
				Bullets: []*Bullet{
					{
						ID:   "b1",
						Text: `See [site](https://example.com/}\def\rkbLinkCanary{INJECTED}{) for details.`,
					},
				},
			},
		},
	}
	raw, err := json.Marshal(composed)
	if err != nil {
		t.Fatal(err)
	}
	resumeJSON := filepath.Join(root, "proof.json")
	if err := os.WriteFile(resumeJSON, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	out, rc := runSample(t, root, "latex", resumeJSON, "--out-dir", outDir)
	if rc != 0 {
		t.Fatalf("rkb latex failed (rc=%d):\n%s", rc, out)
	}
	texBytes, err := os.ReadFile(filepath.Join(outDir, "proof.tex"))
	if err != nil {
		t.Fatalf("expected generated proof.tex: %v", err)
	}
	tex := string(texBytes)
	for _, line := range strings.Split(tex, "\n") {
		if line == `\def\rkbCanary{INJECTED}` {
			t.Fatalf("generated .tex contains raw injected \\def line")
		}
	}
	if strings.Contains(tex, `\href{https://example.com/}\def\rkbLinkCanary`) {
		t.Fatalf("generated .tex contains raw injected \\href payload:\n%s", tex)
	}

	if runtime.GOOS == "windows" {
		return
	}
	// Verify cmdLatex --compile actually passes -no-shell-escape to pdflatex.
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "pdflatex-args.txt")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsLog + "\nexit 1\n"
	stubPath := filepath.Join(binDir, "pdflatex")
	if err := os.WriteFile(stubPath, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(builtRKB(t), "latex", resumeJSON, "--out-dir", outDir, "--compile")
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"TMPDIR=" + os.TempDir(),
		"RKB_CODE_ROOT=" + root,
	}
	_, _ = cmd.CombinedOutput()
	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("stub pdflatex was not invoked: %v", err)
	}
	if !slices.Contains(strings.Split(strings.TrimSpace(string(logged)), "\n"), "-no-shell-escape") {
		t.Fatalf("cmdLatex invoked pdflatex without -no-shell-escape; args:\n%s", string(logged))
	}
}
