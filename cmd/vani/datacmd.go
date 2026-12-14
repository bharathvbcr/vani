package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/bharathvbcr/Vani/internal/datalife"
)

func (e *env) cmdData(args []string) error {
	if len(args) == 0 {
		return usagef("data requires a subcommand: export, wipe, or uninstall")
	}
	switch args[0] {
	case "export":
		return e.cmdDataExport(args[1:])
	case "wipe":
		return e.cmdDataWipe(args[1:])
	case "uninstall":
		return e.cmdDataUninstall(args[1:])
	default:
		return usagef("unknown data subcommand %q (want export, wipe, or uninstall)", args[0])
	}
}

func (e *env) datalifeEnv() (datalife.Env, error) {
	home, _ := os.UserHomeDir()
	return datalife.DefaultEnv(os.Getenv, home, e.configPath, e.stateDir), nil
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
	return nil
}

func (e *env) cmdDataWipe(args []string) error {
	fs := e.newFlags("data wipe")
	scope := fs.String("scope", "", "store to wipe: all|bank|activity|jobs|letters|resumes|keychain|rkb")
	dryRun := fs.Bool("dry-run", false, "preview paths and Keychain items without deleting")
	yes := fs.Bool("yes", false, "confirm destructive wipe without interactive prompt")
	rkbRoot := fs.String("rkb-root", "", "optional path to rkb root directory (defaults to RKB_CODE_ROOT)")
	asJSON := e.jsonFlag(fs, "write wipe report as JSON")
	if err := parse(fs, args); err != nil {
		return err
	}
	if !datalife.ValidScope(*scope) {
		return usagef("data wipe requires --scope <all|bank|activity|jobs|letters|resumes|keychain|rkb>")
	}
	if !*dryRun && !*yes {
		return usagef("data wipe is destructive; pass --dry-run to preview or --yes to confirm")
	}
	denv, err := e.datalifeEnv()
	if err != nil {
		return err
	}
	report, err := datalife.Wipe(context.Background(), denv, datalife.WipeOptions{
		Scope:   *scope,
		DryRun:  *dryRun,
		RKBRoot: *rkbRoot,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(e.stdout, report)
	}
	verb := "Removed"
	if report.DryRun {
		verb = "Would remove"
	}
	fmt.Fprintf(e.stdout, "%s scope %q: %d path(s), %d Keychain item(s)\n", verb, report.Scope, len(report.RemovedPaths), len(report.RemovedKeychain))
	for _, p := range report.RemovedPaths {
		fmt.Fprintf(e.stdout, "  path: %s\n", p)
	}
	for _, k := range report.RemovedKeychain {
		fmt.Fprintf(e.stdout, "  keychain: %s\n", k)
	}
	return nil
}

func (e *env) cmdDataUninstall(args []string) error {
	fs := e.newFlags("data uninstall")
	dryRun := fs.Bool("dry-run", false, "preview every LaunchAgent, manifest, Keychain item, and directory without deleting")
	yes := fs.Bool("yes", false, "confirm uninstall without interactive prompt")
	includeRKB := fs.Bool("include-rkb", false, "also delete rkb configuration and knowledge-base files")
	rkbRoot := fs.String("rkb-root", "", "optional path to rkb root directory (defaults to RKB_CODE_ROOT)")
	asJSON := e.jsonFlag(fs, "write uninstall report as JSON")
	if err := parse(fs, args); err != nil {
		return err
	}
	if !*dryRun && !*yes {
		return usagef("data uninstall removes agents, Keychain items, and all local data; pass --dry-run to preview or --yes to confirm")
	}
	denv, err := e.datalifeEnv()
	if err != nil {
		return err
	}
	report, err := datalife.Uninstall(context.Background(), denv, datalife.UninstallOptions{
		DryRun:     *dryRun,
		IncludeRKB: *includeRKB,
		RKBRoot:    *rkbRoot,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(e.stdout, report)
	}
	header := "Uninstall complete"
	if report.DryRun {
		header = "Uninstall dry-run (nothing modified)"
	}
	fmt.Fprintln(e.stdout, header)
	printSection := func(title string, items []string) {
		fmt.Fprintf(e.stdout, "  %s (%d):\n", title, len(items))
		for _, item := range items {
			fmt.Fprintf(e.stdout, "    - %s\n", item)
		}
	}
	printSection("LaunchAgents", report.LaunchAgents)
	printSection("NativeMessagingHosts manifests", report.NativeMessagingManifests)
	printSection("Keychain items", report.KeychainItems)
	printSection("App Group paths", report.AppGroupPaths)
	printSection("CLI paths", report.CLIPaths)
	fmt.Fprintf(e.stdout, "  UserDefaults domain: %s\n", report.UserDefaultsDomain)
	printSection("rkb paths", report.RKBPaths)
	printSection("Manual steps", report.ManualSteps)
	return nil
}
