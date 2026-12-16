#!/usr/bin/env node
/**
 * Syncs canonical Vani privacy disclosures from docs/privacy-data-flows.json to:
 *   1. PRIVACY.md (in vani)
 *   2. a JS module for a website (only when --portfolio-out <path> is passed; nothing outside this repo is
 *      read or written otherwise)
 *
 * Usage:
 *   node scripts/sync-privacy-manifest.mjs [--check] [--portfolio-out <path>]
 */

import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const HERE = dirname(fileURLToPath(import.meta.url));
export const VANI_ROOT = resolve(HERE, "..");
export const MANIFEST_PATH = resolve(VANI_ROOT, "docs/privacy-data-flows.json");
export const PRIVACY_MD_PATH = resolve(VANI_ROOT, "PRIVACY.md");

const escapeMdCell = (value) => String(value ?? "").replace(/\|/g, "\\|").replace(/\n/g, " ");

/**
 * Renders PRIVACY.md deterministically from the canonical manifest object.
 */
export function renderPrivacyMarkdown(manifest) {
  const lines = [
    "<!-- AUTO-GENERATED from docs/privacy-data-flows.json -->",
    "<!-- Do not edit manually. Run `node scripts/sync-privacy-manifest.mjs` to update. -->",
    "",
    `# ${manifest.productName} Privacy Policy`,
    "",
    `> **Manifest version:** \`${manifest.manifestVersion}\`  `,
    `> **Canonical hosted URL:** <${manifest.canonicalPrivacyUrl}>  `,
    `> **License & source notices:** [docs/LEGAL.md](docs/LEGAL.md)`,
    "",
    "## Summary",
    "",
    manifest.summary,
    "",
    "## Data Categories",
    "",
    "| Category | Description | Local Storage | External Sharing |",
    "| --- | --- | --- | --- |",
    ...manifest.dataCategories.map(
      (item) =>
        `| **${escapeMdCell(item.name)}** | ${escapeMdCell(item.description)} | ${escapeMdCell(item.storageLocation)} | ${escapeMdCell(item.sharedExternally)} |`,
    ),
    "",
    "## Local Storage Paths & Disk Protection",
    "",
    "| Surface | Path | Format & Protection | Retention |",
    "| --- | --- | --- | --- |",
    ...manifest.localStoragePaths.map(
      (item) =>
        `| **${escapeMdCell(item.surface)}** | \`${escapeMdCell(item.path)}\` | ${escapeMdCell(item.format)} | ${escapeMdCell(item.retention)} |`,
    ),
    "",
    "## Opt-In Form Submission",
    "",
    `- **Default behavior:** ${manifest.optInSubmissionRule.defaultBehavior}`,
    `- **Opt-in mechanism:** ${manifest.optInSubmissionRule.optInMechanism}`,
    `- **Safeguards:** ${manifest.optInSubmissionRule.safeguards}`,
    "",
    "## Secret Exclusions & Personal Data Protection",
    "",
    ...manifest.secretExclusionRules.map((rule) => `- ${rule}`),
    "",
    "## External Network Traffic & Third-Party Destinations",
    "",
    "The browser extension requires no account and sends nothing to a Vani server. Network traffic comes from the local `vani` CLI/daemon, from a listing crawl you start in the extension, and from AI actions you invoke:",
    "",
    "| Feature / Flow | Category | When It Runs | Destination | Data Leaving Device | Retention |",
    "| --- | --- | --- | --- | --- | --- |",
    ...manifest.externalNetworkFlows.map(
      (flow) =>
        `| **${escapeMdCell(flow.name)}** | ${escapeMdCell(flow.category)} | ${escapeMdCell(flow.defaultState)} | ${escapeMdCell(flow.destination)} | ${escapeMdCell(flow.dataLeavingDevice)} | ${escapeMdCell(flow.retentionWindow)} |`,
    ),
    "",
    `## Supported ATS & Job-Board Platforms (${manifest.atsAndJobBoardPlatforms.length})`,
    "",
    "When you configure boards for `vanid` ingestion, Vani sends read-only HTTP requests to public career pages, ATS APIs, or job-search endpoints across these built-in platforms:",
    "",
    "| Code | Platform | Endpoint / Host Pattern |",
    "| --- | --- | --- |",
    ...manifest.atsAndJobBoardPlatforms.map(
      (platform) =>
        `| \`${escapeMdCell(platform.code)}\` | ${escapeMdCell(platform.name)} | \`${escapeMdCell(platform.endpoint)}\` |`,
    ),
    "",
    `## Browser Extension Host Permissions (${manifest.extensionHostPermissions.length})`,
    "",
    "The Chrome and Safari WebExtension requests upfront content-script access only for the following built-in ATS host patterns (plus `activeTab` when you invoke it on another page):",
    "",
    ...manifest.extensionHostPermissions.map((pattern) => `- \`${pattern}\``),
    "",
    ...(Array.isArray(manifest.extensionOptionalHostPermissions) && manifest.extensionOptionalHostPermissions.length > 0
      ? [
          "### Optional Per-Site Runtime Host Grants",
          "",
          `The manifest declares \`optional_host_permissions\` (${manifest.extensionOptionalHostPermissions.map((p) => `\`${p}\``).join(", ")}) so you can explicitly grant access to a custom company career domain or embedded cross-origin ATS iframe by clicking the permission prompt in the popup. Vani never requests all-sites access upfront or without your click, registers \`content-boot.js\` only for the exact origins you approve, and you can revoke any granted site in your browser's extension settings.`,
          "",
        ]
      : []),
    "## Retention Windows",
    "",
    "| Scope | Retention Window |",
    "| --- | --- |",
    ...manifest.retentionWindows.map(
      (item) => `| **${escapeMdCell(item.scope)}** | ${escapeMdCell(item.window)} |`,
    ),
    "",
    "## Contact & Takedown Requests",
    "",
    `- **GitHub Issues:** <${manifest.contact.issuesUrl}>`,
    `- **Notes:** ${manifest.contact.takedownNote}`,
    "",
  ];
  return `${lines.join("\n")}`;
}

/**
 * Renders Portfolio-VBCR/src/data/vaniPrivacyDisclosures.js deterministically.
 */
export function renderPortfolioModule(manifest) {
  const json = (value) => JSON.stringify(value, null, 2);
  return [
    "// AUTO-GENERATED from vani/docs/privacy-data-flows.json",
    "// Do not edit manually. Run `node scripts/sync-privacy-manifest.mjs` in vani to update.",
    "",
    `export const VANI_PRIVACY_MANIFEST_VERSION = ${json(manifest.manifestVersion)};`,
    `export const VANI_PRIVACY_CANONICAL_URL = ${json(manifest.canonicalPrivacyUrl)};`,
    `export const VANI_PRIVACY_SOURCE_REPO = ${json(manifest.sourceRepoUrl)};`,
    `export const VANI_PRIVACY_LEGAL_DOC_URL = ${json(manifest.legalDocUrl)};`,
    `export const VANI_PRIVACY_CONTACT = ${json(manifest.contact)};`,
    `export const VANI_PRIVACY_SUMMARY = ${json(manifest.summary)};`,
    "",
    `export const VANI_DATA_CATEGORIES = ${json(manifest.dataCategories)};`,
    "",
    `export const VANI_LOCAL_STORAGE_PATHS = ${json(manifest.localStoragePaths)};`,
    "",
    `export const VANI_SECRET_EXCLUSION_RULES = ${json(manifest.secretExclusionRules)};`,
    "",
    `export const VANI_OPT_IN_SUBMISSION_RULE = ${json(manifest.optInSubmissionRule)};`,
    "",
    `export const VANI_RETENTION_WINDOWS = ${json(manifest.retentionWindows)};`,
    "",
    `export const VANI_EXTERNAL_NETWORK_FLOWS = ${json(manifest.externalNetworkFlows)};`,
    "",
    `export const VANI_AUTOFILL_REVIEW_PROVIDERS = ${json(manifest.autofillReviewProviders)};`,
    "",
    `export const VANI_EXTENSION_HOST_PERMISSIONS = ${json(manifest.extensionHostPermissions)};`,
    "",
    ...(Array.isArray(manifest.extensionOptionalHostPermissions)
      ? [`export const VANI_EXTENSION_OPTIONAL_HOST_PERMISSIONS = ${json(manifest.extensionOptionalHostPermissions)};`, ""]
      : []),
    `export const VANI_ATS_AND_JOB_BOARD_PLATFORMS = ${json(manifest.atsAndJobBoardPlatforms)};`,
    "",
  ].join("\n");
}

export function loadPrivacyManifest(manifestPath = MANIFEST_PATH) {
  return JSON.parse(readFileSync(manifestPath, "utf8"));
}

function main() {
  const args = process.argv.slice(2);
  const check = args.includes("--check");
  let portfolioOut = null;
  const outIdx = args.indexOf("--portfolio-out");
  if (outIdx !== -1) {
    if (!args[outIdx + 1] || args[outIdx + 1].startsWith("--")) {
      console.error("--portfolio-out requires a file path");
      process.exit(2);
    }
    portfolioOut = resolve(process.cwd(), args[outIdx + 1]);
  }

  const manifest = loadPrivacyManifest(MANIFEST_PATH);
  const expectedMd = renderPrivacyMarkdown(manifest);
  const expectedPortfolioJs = renderPortfolioModule(manifest);

  const drift = [];

  if (check) {
    const actualMd = existsSync(PRIVACY_MD_PATH) ? readFileSync(PRIVACY_MD_PATH, "utf8") : "";
    if (actualMd !== expectedMd) {
      drift.push(`PRIVACY.md is out of sync with docs/privacy-data-flows.json`);
    }
    if (portfolioOut) {
      const actualJs = existsSync(portfolioOut) ? readFileSync(portfolioOut, "utf8") : "";
      if (actualJs !== expectedPortfolioJs) {
        drift.push(`${portfolioOut} is out of sync with docs/privacy-data-flows.json`);
      }
    }
    if (drift.length > 0) {
      for (const msg of drift) console.error(`DRIFT: ${msg}`);
      console.error("Run `node scripts/sync-privacy-manifest.mjs` to regenerate.");
      process.exit(1);
    }
    console.log(`Privacy disclosures are in sync (manifest ${manifest.manifestVersion}).`);
    return;
  }

  writeFileSync(PRIVACY_MD_PATH, expectedMd, "utf8");
  console.log(`Wrote ${PRIVACY_MD_PATH}`);

  if (portfolioOut) {
    writeFileSync(portfolioOut, expectedPortfolioJs, "utf8");
    console.log(`Wrote ${portfolioOut}`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
