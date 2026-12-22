#!/usr/bin/env node
// Decides which reusable CI workflows ci-gate.yml calls for a pull request, by matching the changed
// paths against .github/ci-paths.json (GitHub `paths` glob syntax).
//
// Usage: ci-gate-paths.mjs --base <commit sha> [--github-output <file>]
import { execFileSync } from "node:child_process";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = dirname(fileURLToPath(import.meta.url));
export const REPO_ROOT = resolve(__dirname, "..");

export const PATHS_FILE = ".github/ci-paths.json";

export const WORKFLOW_TARGETS = [
  { key: "extension_ci", workflow: ".github/workflows/extension-ci.yml" },
  { key: "fresh_install", workflow: ".github/workflows/fresh-install.yml" },
  { key: "go_quality", workflow: ".github/workflows/go-quality.yml" },
  { key: "macos_swift_ci", workflow: ".github/workflows/macos-swift-ci.yml" },
  { key: "security", workflow: ".github/workflows/security.yml" },
];

/**
 * The gate itself: a change to any of these calls every workflow, so an edit to the gate is exercised against
 * all of them. Kept here rather than in the path table so that editing the table cannot drop it.
 */
export const GATE_FILES = [
  ".github/workflows/ci-gate.yml",
  PATHS_FILE,
  "scripts/ci-gate-paths.mjs",
  "scripts/ci-gate-paths.test.mjs",
  "scripts/ci-gate-verdict.mjs",
];

/** Compile a GitHub Actions `paths` glob pattern to a RegExp. */
export function globToRegExp(pattern) {
  let re = "^";
  for (let i = 0; i < pattern.length; i++) {
    const ch = pattern[i];
    if (ch === "*") {
      if (pattern[i + 1] === "*") {
        if (pattern[i + 2] === "/") {
          re += "(?:.*/)?";
          i += 2;
        } else {
          re += ".*";
          i += 1;
        }
      } else {
        re += "[^/]*";
      }
    } else if (ch === "?") {
      re += "[^/]";
    } else if ("\\.^$+{}()|[]".includes(ch)) {
      re += `\\${ch}`;
    } else {
      re += ch;
    }
  }
  re += "$";
  // "s": a file name may contain a newline, which `**` must still cross.
  return new RegExp(re, "s");
}

/** Evaluate GitHub Actions `paths` patterns (including optional `!` negations) against a repo-relative path. */
export function matchesWorkflowPaths(relPath, patterns) {
  let matched = false;
  for (const raw of patterns) {
    const negated = raw.startsWith("!");
    const pat = negated ? raw.slice(1) : raw;
    if (globToRegExp(pat).test(relPath)) {
      matched = !negated;
    }
  }
  return matched;
}

/** Evaluate a list of changed repo-relative paths and return boolean flags per workflow. */
export function evaluateChangedPaths(changedFiles, repoRoot = REPO_ROOT) {
  const table = JSON.parse(readFileSync(join(repoRoot, PATHS_FILE), "utf8"));
  const gateChanged = changedFiles.some(file => GATE_FILES.includes(file));
  const result = {};
  for (const target of WORKFLOW_TARGETS) {
    const patterns = table[target.key];
    if (!Array.isArray(patterns) || patterns.length === 0) {
      throw new Error(`No paths listed for ${target.key} in ${PATHS_FILE}`);
    }
    result[target.key] = gateChanged || changedFiles.some(file => matchesWorkflowPaths(file, patterns));
  }
  return result;
}

/**
 * Every path that differs between `base` and HEAD, exactly as git stores it. NUL separators keep non-ASCII and
 * unusual names unquoted; without rename detection a moved file is listed under both its old and new path.
 */
export function changedFilesSince(base, repoRoot = REPO_ROOT) {
  if (!/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(base)) {
    throw new Error(`--base must be a full commit sha, got '${base}'`);
  }
  const out = execFileSync("git", ["-C", repoRoot, "diff", "--name-only", "-z", "--no-renames", base, "HEAD"], {
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
    timeout: 60_000,
  });
  return out.split("\0").filter(Boolean);
}

function main() {
  const options = { "--base": "", "--github-output": "" };
  const args = process.argv.slice(2);
  for (let i = 0; i < args.length; i += 2) {
    if (!(args[i] in options) || args[i + 1] === undefined) {
      throw new Error(`unknown or incomplete argument '${args[i]}'`);
    }
    options[args[i]] = args[i + 1];
  }

  const changedFiles = changedFilesSince(options["--base"]);
  console.log(`Changed paths (${changedFiles.length}):`);
  for (const file of changedFiles) console.log(`  ${JSON.stringify(file)}`);
  const result = evaluateChangedPaths(changedFiles);

  if (options["--github-output"]) {
    const lines = Object.entries(result)
      .map(([k, v]) => `${k}=${v ? "true" : "false"}`)
      .join("\n");
    appendFileSync(options["--github-output"], `${lines}\n`, "utf8");
  }

  process.stdout.write(`${JSON.stringify(result, null, 2)}\n`);
}

/** The caller job id in ci-gate.yml for a target's reusable workflow. */
export const callerJob = target => `call-${target.workflow.split("/").pop().replace(/\.yml$/, "")}`;

const WANTED_RESULT = new Map([["true", "success"], ["false", "skipped"]]);

export function verdict(needs) {
  const failures = [];
  const rows = [];
  const changes = needs?.changes;
  rows.push(["changes", "", changes?.result]);
  if (changes?.result !== "success") {
    failures.push(`changes job result is '${changes?.result ?? "missing"}'`);
  }
  for (const target of WORKFLOW_TARGETS) {
    const job = callerJob(target);
    const required = changes?.outputs?.[target.key];
    const result = needs?.[job]?.result;
    rows.push([job, required, result]);
    const wanted = WANTED_RESULT.get(required);
    if (wanted === undefined) {
      failures.push(`${job}: path filter output ${target.key} is '${required ?? "missing"}', not true or false`);
    } else if (result !== wanted) {
      failures.push(`${job}: must be '${wanted}' (filter output ${required}), result is '${result ?? "missing"}'`);
    }
  }
  const known = new Set(["changes", ...WORKFLOW_TARGETS.map(callerJob)]);
  for (const job of Object.keys(needs ?? {})) {
    if (!known.has(job)) failures.push(`${job}: needed by ci-gate but has no rule here`);
  }
  return { rows, failures };
}

/** True when `url` is the script node was started with, however it was reached (symlinked checkouts included). */
export const isEntryPoint = url => Boolean(process.argv[1]) && realpathSync(process.argv[1]) === fileURLToPath(url);

if (isEntryPoint(import.meta.url)) {
  main();
}
