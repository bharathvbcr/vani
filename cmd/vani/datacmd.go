package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/datalife"
)

func (e *env) cmdData(args []string) error {
	if len(args) == 0 {
		return usagef("data requires a subcommand: export or wipe")
	}
	switch args[0] {
	case "export":
		return e.cmdDataExport(args[1:])
	case "wipe":
		return e.cmdDataWipe(args[1:])
	default:
		return usagef("unknown data subcommand %q (want export or wipe)", args[0])
	}
}

// datalifeEnv is the lifecycle environment. It fails when the home directory
// is unknown: every destructive path check is relative to it.
func (e *env) datalifeEnv() (datalife.Env, error) {
	if e.dataEnv != nil {
		return e.dataEnv()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return datalife.Env{}, fmt.Errorf("data: the home directory is unknown: %w", err)
	}
	return datalife.DefaultEnv(os.Getenv, home, e.configPath, e.stateDir)
}

func (e *env) cmdDataExport(args []string) error {
	fs := e.newFlags("data export")
	outPath := fs.String("out", "", "destination .tar.gz archive path (required)")
	includeSecrets := fs.Bool("include-secrets", false, "include model and job-board API keys from Keychain")
	extExport := fs.String("extension-export", "", "optional path to browser extension storage JSON snapshot")
	rkbRoot := fs.String("rkb-root", "", "optional path to rkb root directory (defaults to RKB_CODE_ROOT)")
	asJSON := e.jsonFlag(fs, "write export manifest as JSON")
	if err := parse(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*outPath) == "" {
		return usagef("data export requires --out <path>")
	}
	denv, err := e.datalifeEnv()
	if err != nil {
		return err
	}
	manifest, err := datalife.Export(context.Background(), denv, datalife.ExportOptions{
		OutPath:             *outPath,
		IncludeSecrets:      *includeSecrets,
		ExtensionExportPath: *extExport,
		RKBRoot:             *rkbRoot,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(e.stdout, struct {
			Out      string            `json:"out"`
			Manifest datalife.Manifest `json:"manifest"`
		}{Out: *outPath, Manifest: manifest})
	}
	fmt.Fprintf(e.stdout, "Exported %d files across %d stores to %s\n", len(manifest.Files), len(manifest.Stores), *outPath)
	for _, s := range manifest.Stores {
		note := ""
		if s.Note != "" {
			note = " (" + s.Note + ")"
		}
		fmt.Fprintf(e.stdout, "  %-30s %-11s %d files, %d bytes%s\n", s.Name, s.Status, s.FileCount, s.TotalBytes, note)
	}
	for _, w := range manifest.Warnings {
		fmt.Fprintf(e.stdout, "  warning: %s\n", w)
	}
	return nil
}

func (e *env) cmdDataWipe(args []string) error {
	fs := e.newFlags("data wipe")
	scope := fs.String("scope", "", "store to wipe: all|bank|activity|jobs|letters|resumes|keychain")
	dryRun := fs.Bool("dry-run", false, "preview paths and Keychain items without deleting")
	yes := fs.Bool("yes", false, "confirm destructive wipe without interactive prompt")
	asJSON := e.jsonFlag(fs, "write wipe report as JSON")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *scope == "rkb" {
		return usagef("data wipe does not touch the career repository; run rkb data wipe for rkb data")
	}
	if !datalife.ValidScope(*scope) {
		return usagef("data wipe requires --scope <all|bank|activity|jobs|letters|resumes|keychain>")
	}
	if !*dryRun && !*yes {
		return usagef("data wipe is destructive; pass --dry-run to preview or --yes to confirm")
	}
	denv, err := e.datalifeEnv()
	if err != nil {
		return err
	}
	report, wipeErr := datalife.Wipe(context.Background(), denv, datalife.WipeOptions{Scope: *scope, DryRun: *dryRun})
	// An incomplete wipe still prints what it did; any other error removed nothing it can name.
	if wipeErr != nil && !errors.Is(wipeErr, datalife.ErrWipeIncomplete) {
		if len(report.RemovedPaths) > 0 && !report.DryRun {
			fmt.Fprintf(e.stderr, "data wipe: removed before the failure: %s\n", strings.Join(report.RemovedPaths, ", "))
		}
		return wipeErr
	}
	if *asJSON {
		if err := writeJSON(e.stdout, report); err != nil {
			return err
		}
		return wipeErr
	}
	verb := "Removed"
	if report.DryRun {
		verb = "Would remove"
	}
	fmt.Fprintf(e.stdout, "%s scope %q: %d path(s); Keychain: %d removed, %d absent, %d skipped, %d failed, %d planned\n",
		verb, report.Scope, len(report.RemovedPaths),
		report.KeychainCount(datalife.KeychainRemoved), report.KeychainCount(datalife.KeychainAbsent),
		report.KeychainCount(datalife.KeychainSkipped), report.KeychainCount(datalife.KeychainFailed),
		report.KeychainCount(datalife.KeychainPlanned))
	for _, p := range report.RemovedPaths {
		fmt.Fprintf(e.stdout, "  path: %s\n", p)
	}
	for _, k := range report.Keychain {
		reason := ""
		if k.Reason != "" {
			reason = " (" + k.Reason + ")"
		}
		fmt.Fprintf(e.stdout, "  keychain %-8s %s%s\n", k.Status, k.Item, reason)
	}
	return wipeErr
}
