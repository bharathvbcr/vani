package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/bharathvbcr/Vani/internal/eval/scorecard"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("eval-diff", flag.ContinueOnError)
	fs.SetOutput(stderr)

	basePath := fs.String("base", "", "path to base JSON scorecard file or directory (optional; single-commit mode if omitted or empty)")
	headPath := fs.String("head", "", "path to head JSON scorecard file or directory (required)")
	baseRef := fs.String("base-ref", "", "base git ref/SHA label for Markdown report")
	headRef := fs.String("head-ref", "", "head git ref/SHA label for Markdown report")
	mdOut := fs.String("md-out", "", "optional path to write Markdown report")
	jsonOut := fs.String("json-out", "", "optional path to write JSON diff report")
	defaultTol := fs.Float64("default-tolerance", scorecard.DefaultDiffTolerances().DefaultTolerance, "default allowed metric degradation between base and head")
	note := fs.String("note", "", "optional note displayed in single-commit Markdown summary")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *headPath == "" {
		fmt.Fprintln(stderr, "eval-diff: --head is required")
		return 2
	}

	headBundle, err := scorecard.LoadPath(*headPath)
	if err != nil {
		fmt.Fprintf(stderr, "eval-diff: load head %s: %v\n", *headPath, err)
		return 1
	}
	if len(headBundle) == 0 {
		fmt.Fprintf(stderr, "eval-diff: no JSON scorecards found in head path %s\n", *headPath)
		return 1
	}

	var baseBundle map[string]scorecard.Scorecard
	if *basePath != "" {
		baseBundle, err = scorecard.LoadPath(*basePath)
		if err != nil {
			fmt.Fprintf(stderr, "eval-diff: load base %s: %v\n", *basePath, err)
			return 1
		}
	}

	if len(baseBundle) == 0 {
		effectiveNote := *note
		if *basePath != "" && effectiveNote == "" {
			effectiveNote = "Base commit did not export scorecards; showing head scorecard only."
		}
		md := scorecard.RenderSingleCommitMarkdown(headBundle, *headRef, effectiveNote)
		if err := writeOutputs(md, nil, *mdOut, *jsonOut, stdout); err != nil {
			fmt.Fprintf(stderr, "eval-diff: %v\n", err)
			return 1
		}
		for _, sc := range headBundle {
			if !sc.Passed || sc.Wire.ExternalRequests != 0 {
				return 1
			}
		}
		return 0
	}

	tol := scorecard.DefaultDiffTolerances()
	tol.DefaultTolerance = *defaultTol

	rep, err := scorecard.CompareBundles(baseBundle, headBundle, tol)
	if err != nil {
		fmt.Fprintf(stderr, "eval-diff: compare scorecards: %v\n", err)
		return 1
	}

	md := rep.Markdown(*baseRef, *headRef)
	jsonBytes, err := rep.JSON()
	if err != nil {
		fmt.Fprintf(stderr, "eval-diff: marshal diff report: %v\n", err)
		return 1
	}
	if err := writeOutputs(md, jsonBytes, *mdOut, *jsonOut, stdout); err != nil {
		fmt.Fprintf(stderr, "eval-diff: %v\n", err)
		return 1
	}

	if !rep.Passed {
		fmt.Fprintf(stderr, "eval-diff: %d regression(s) detected:\n", len(rep.Regressions))
		for _, msg := range rep.Regressions {
			fmt.Fprintf(stderr, "  - %s\n", msg)
		}
		return 1
	}
	return 0
}

func writeOutputs(md string, jsonBytes []byte, mdOut, jsonOut string, stdout io.Writer) error {
	if mdOut != "" {
		if err := os.MkdirAll(filepath.Dir(mdOut), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(mdOut), err)
		}
		if err := os.WriteFile(mdOut, []byte(md), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", mdOut, err)
		}
	} else {
		_, _ = io.WriteString(stdout, md)
	}
	if jsonOut != "" && len(jsonBytes) > 0 {
		if err := os.MkdirAll(filepath.Dir(jsonOut), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(jsonOut), err)
		}
		if err := os.WriteFile(jsonOut, jsonBytes, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", jsonOut, err)
		}
	}
	return nil
}
