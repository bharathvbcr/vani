#!/usr/bin/env node
/**
 * Syncs canonical product version and build number from version.json to:
 *   1. macos/Support/App-Info.plist (CFBundleShortVersionString, CFBundleVersion)
 *   2. macos/Support/Extension-Info.plist (CFBundleShortVersionString, CFBundleVersion)
 *   3. extension/static/manifest.json (version)
 *
 * Preserves existing XML indentation, key order, and JSON formatting in place.
 * Uses only Node/Bun built-in APIs with zero third-party packages.
 *
 * Usage:
 *   node scripts/sync-version.mjs [--check]
 */

import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const HERE = dirname(fileURLToPath(import.meta.url));
export const VANI_ROOT = resolve(HERE, "..");
export const VERSION_PATH = resolve(VANI_ROOT, "version.json");
export const APP_INFO_PLIST_PATH = resolve(VANI_ROOT, "macos/Support/App-Info.plist");
export const EXTENSION_INFO_PLIST_PATH = resolve(VANI_ROOT, "macos/Support/Extension-Info.plist");
export const EXTENSION_MANIFEST_PATH = resolve(VANI_ROOT, "extension/static/manifest.json");

const SEMVER_RE = /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/;
const BUILD_NUMBER_RE = /^[1-9][0-9]*$/;

export function validateVersion(data) {
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    throw new Error("version.json must be a JSON object");
  }
  const { marketingVersion, buildNumber } = data;
  if (typeof marketingVersion !== "string" || !SEMVER_RE.test(marketingVersion)) {
    throw new Error(
      `version.json marketingVersion must be semver MAJOR.MINOR.PATCH, got ${JSON.stringify(marketingVersion)}`,
    );
  }
  if (typeof buildNumber !== "string" || !BUILD_NUMBER_RE.test(buildNumber)) {
    throw new Error(
      `version.json buildNumber must be a positive integer string, got ${JSON.stringify(buildNumber)}`,
    );
  }
  return { marketingVersion, buildNumber };
}

export function loadVersion(versionPath = VERSION_PATH) {
  return validateVersion(JSON.parse(readFileSync(versionPath, "utf8")));
}

function replacePlistString(content, key, value, fileLabel) {
  const re = new RegExp(`(<key>${key}</key>\\s*<string>)([^<]*)(</string>)`);
  if (!re.test(content)) {
    throw new Error(`${fileLabel} is missing <key>${key}</key><string>...</string>`);
  }
  return content.replace(re, `$1${value}$3`);
}

/**
 * Updates CFBundleShortVersionString and CFBundleVersion in a plist XML string
 * while preserving existing indentation, key order, and formatting.
 */
export function updatePlistContent(content, version, fileLabel = "Info.plist") {
  const { marketingVersion, buildNumber } = validateVersion(version);
  let out = replacePlistString(content, "CFBundleShortVersionString", marketingVersion, fileLabel);
  out = replacePlistString(out, "CFBundleVersion", buildNumber, fileLabel);
  return out;
}

/**
 * Updates the top-level "version" field in extension/static/manifest.json
 * while preserving existing formatting and key order.
 */
export function updateManifestContent(content, version, fileLabel = "extension/static/manifest.json") {
  const { marketingVersion } = validateVersion(version);
  let parsed;
  try {
    parsed = JSON.parse(content);
  } catch (err) {
    throw new Error(`${fileLabel} is not valid JSON: ${err.message}`);
  }
  if (!parsed || typeof parsed !== "object" || typeof parsed.version !== "string") {
    throw new Error(`${fileLabel} is missing a string "version" field`);
  }
  const re = /^([ \t]*"version"[ \t]*:[ \t]*")([^"]*)(")/m;
  if (!re.test(content)) {
    throw new Error(`${fileLabel} is missing a top-level "version" property`);
  }
  const updated = content.replace(re, `$1${marketingVersion}$3`);
  const verify = JSON.parse(updated);
  if (verify.version !== marketingVersion) {
    throw new Error(`${fileLabel} version update did not set top-level "version"`);
  }
  return updated;
}

export function getTargets(root = VANI_ROOT) {
  return [
    {
      relPath: "macos/Support/App-Info.plist",
      path: resolve(root, "macos/Support/App-Info.plist"),
      update: updatePlistContent,
    },
    {
      relPath: "macos/Support/Extension-Info.plist",
      path: resolve(root, "macos/Support/Extension-Info.plist"),
      update: updatePlistContent,
    },
    {
      relPath: "extension/static/manifest.json",
      path: resolve(root, "extension/static/manifest.json"),
      update: updateManifestContent,
    },
  ];
}

export function syncVersions({ root = VANI_ROOT, check = false } = {}) {
  const versionPath = resolve(root, "version.json");
  const version = loadVersion(versionPath);
  const targets = getTargets(root);
  const drift = [];
  const updated = [];

  for (const target of targets) {
    if (!existsSync(target.path)) {
      if (check) {
        drift.push(`${target.relPath} is missing (expected sync with version.json)`);
        continue;
      }
      throw new Error(`target file does not exist: ${target.relPath}`);
    }
    const actual = readFileSync(target.path, "utf8");
    const expected = target.update(actual, version, target.relPath);
    if (actual !== expected) {
      if (check) {
        drift.push(`${target.relPath} is out of sync with version.json`);
      } else {
        writeFileSync(target.path, expected, "utf8");
        updated.push(target.relPath);
      }
    }
  }

  return { version, drift, updated };
}

function main() {
  const args = process.argv.slice(2);
  let check = false;
  for (const arg of args) {
    if (arg === "--check") {
      check = true;
    } else {
      console.error(`Unknown argument: ${arg}`);
      console.error("Usage: node scripts/sync-version.mjs [--check]");
      process.exit(2);
    }
  }

  const { version, drift, updated } = syncVersions({ root: VANI_ROOT, check });

  if (check) {
    if (drift.length > 0) {
      for (const msg of drift) console.error(`DRIFT: ${msg}`);
      console.error("Run `node scripts/sync-version.mjs` to sync.");
      process.exit(1);
    }
    console.log(
      `Versions are in sync (v${version.marketingVersion}, build ${version.buildNumber}).`,
    );
    return;
  }

  if (updated.length === 0) {
    console.log(
      `Versions are already in sync (v${version.marketingVersion}, build ${version.buildNumber}).`,
    );
    return;
  }
  for (const relPath of updated) {
    console.log(`Wrote ${relative(VANI_ROOT, resolve(VANI_ROOT, relPath))}`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
