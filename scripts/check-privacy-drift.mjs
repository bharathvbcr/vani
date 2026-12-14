#!/usr/bin/env node
/**
 * Privacy disclosure drift checker for Vani.
 *
 * Verifies:
 *  1. docs/privacy-data-flows.json is valid and has all required fields.
 *  2. Manifests, READMEs, and docs/LEGAL.md do not contain contradicted absolute
 *     claims listed in docs/privacy-data-flows.json (forbiddenClaims).
 *  3. Key user-facing docs reference the canonical privacy policy URL.
 */

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");

const MANIFEST_PATH = path.join(ROOT, "docs", "privacy-data-flows.json");
const CHECKED_FILES = [
  "extension/static/manifest.json",
  "macos/Support/Extension-Info.plist",
  "extension/README.md",
  "macos/README.md",
  "docs/LEGAL.md",
];
const URL_REQUIRED_FILES = [
  "docs/LEGAL.md",
  "extension/README.md",
  "macos/README.md",
  "extension/static/popup.html",
  "macos/Sources/VaniApply/SettingsView.swift",
];

function fail(errors) {
  for (const err of errors) {
    console.error(`[privacy-drift] ERROR: ${err}`);
  }
  process.exit(1);
}

const errors = [];

if (!fs.existsSync(MANIFEST_PATH)) {
  fail([`Missing canonical privacy manifest: ${MANIFEST_PATH}`]);
}

let manifest;
try {
  manifest = JSON.parse(fs.readFileSync(MANIFEST_PATH, "utf8"));
} catch (err) {
  fail([`Invalid JSON in docs/privacy-data-flows.json: ${err.message}`]);
}

if (typeof manifest.version !== "string" || !manifest.version) {
  errors.push("docs/privacy-data-flows.json: missing string 'version'");
}
if (typeof manifest.privacyPolicyUrl !== "string" || !manifest.privacyPolicyUrl.startsWith("https://")) {
  errors.push("docs/privacy-data-flows.json: missing valid https 'privacyPolicyUrl'");
}
if (!Array.isArray(manifest.networkFlows) || manifest.networkFlows.length === 0) {
  errors.push("docs/privacy-data-flows.json: missing non-empty 'networkFlows'");
}
if (!Array.isArray(manifest.storageModes) || manifest.storageModes.length === 0) {
  errors.push("docs/privacy-data-flows.json: missing non-empty 'storageModes'");
}
if (!Array.isArray(manifest.forbiddenClaims) || manifest.forbiddenClaims.length === 0) {
  errors.push("docs/privacy-data-flows.json: missing non-empty 'forbiddenClaims'");
}

const policyUrl = manifest.privacyPolicyUrl;
const forbidden = Array.isArray(manifest.forbiddenClaims) ? manifest.forbiddenClaims : [];

for (const rel of CHECKED_FILES) {
  const full = path.join(ROOT, rel);
  if (!fs.existsSync(full)) {
    errors.push(`Missing checked file: ${rel}`);
    continue;
  }
  const text = fs.readFileSync(full, "utf8");
  for (const claim of forbidden) {
    if (text.includes(claim)) {
      errors.push(`${rel} contains contradicted claim: ${JSON.stringify(claim)}`);
    }
  }
}

for (const rel of URL_REQUIRED_FILES) {
  const full = path.join(ROOT, rel);
  if (!fs.existsSync(full)) {
    errors.push(`Missing required policy-URL file: ${rel}`);
    continue;
  }
  const text = fs.readFileSync(full, "utf8");
  if (!text.includes(policyUrl)) {
    errors.push(`${rel} must reference canonical privacy policy URL: ${policyUrl}`);
  }
}

if (errors.length > 0) {
  fail(errors);
}

console.log(`[privacy-drift] OK (manifest v${manifest.version}, ${manifest.networkFlows.length} flows, ${CHECKED_FILES.length} files verified)`);
