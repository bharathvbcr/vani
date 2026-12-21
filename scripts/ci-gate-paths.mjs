#!/usr/bin/env node
// Evaluates changed repository file paths against the on.pull_request.paths filters
// declared in each reusable CI workflow so ci-gate.yml stays in sync with zero pattern drift.
import { appendFileSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = dirname(fileURLToPath(import.meta.url));
export const REPO_ROOT = resolve(__dirname, "..");

export const WORKFLOW_TARGETS = [
  { key: "extension_ci", workflow: ".github/workflows/extension-ci.yml" },
  { key: "fresh_install", workflow: ".github/workflows/fresh-install.yml" },
  { key: "go_quality", workflow: ".github/workflows/go-quality.yml" },
  { key: "macos_swift_ci", workflow: ".github/workflows/macos-swift-ci.yml" },
  { key: "security", workflow: ".github/workflows/security.yml" },
];

function unquoteYamlScalar(raw) {
  const s = raw.trim();
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    return s.slice(1, -1);
  }
  return s;
}

/** Extract on.pull_request.paths entries from a GitHub Actions workflow YAML file. */
export function parsePullRequestPaths(yaml) {
  const lines = yaml.split(/\r?\n/);
  let topSection = "";
  let onEvent = "";
  let onSubKey = "";
  const prPaths = [];

  for (const rawLine of lines) {
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const indent = rawLine.length - rawLine.trimStart().length;

    if (indent === 0) {
      topSection = trimmed.split(":")[0] ?? "";
      onEvent = "";
      onSubKey = "";
      continue;
    }

    if (topSection !== "on") continue;

    if (indent === 2) {
      onEvent = trimmed.split(":")[0] ?? "";
      onSubKey = "";
      continue;
    }

    if (indent === 4) {
      const keyMatch = trimmed.match(/^([A-Za-z0-9_-]+):\s*(.*)$/);
      if (keyMatch) {
        onSubKey = keyMatch[1];
      }
      continue;
    }

    if (indent >= 6 && trimmed.startsWith("- ") && onEvent === "pull_request" && onSubKey === "paths") {
      const val = unquoteYamlScalar(trimmed.slice(2));
      if (val) prPaths.push(val);
    }
  }

  return prPaths;
}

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
  return new RegExp(re);
}

/** Evaluate GitHub Actions `paths` patterns (including optional `!` negations) against a repo-relative path. */
export function matchesWorkflowPaths(relPath, patterns) {
  const normalized = relPath.replace(/\\/g, "/").replace(/^\.\//, "");
  let matched = false;
  for (const raw of patterns) {
    const negated = raw.startsWith("!");
    const pat = negated ? raw.slice(1) : raw;
    if (globToRegExp(pat).test(normalized)) {
      matched = !negated;
    }
  }
  return matched;
}

/** Evaluate a list of changed repo-relative paths and return boolean flags per workflow. */
export function evaluateChangedPaths(changedFiles, repoRoot = REPO_ROOT) {
  const normalizedFiles = changedFiles
    .map(f => f.trim().replace(/\\/g, "/").replace(/^\.\//, ""))
    .filter(Boolean);

  const result = {};
  for (const target of WORKFLOW_TARGETS) {
    const yaml = readFileSync(join(repoRoot, target.workflow), "utf8");
    const patterns = parsePullRequestPaths(yaml);
    if (patterns.length === 0) {
      throw new Error(`No on.pull_request.paths entries found in ${target.workflow}`);
    }
    result[target.key] = normalizedFiles.some(file => matchesWorkflowPaths(file, patterns));
  }
  return result;
}

async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

async function main() {
  const args = process.argv.slice(2);
  let githubOutput = "";
  let filesFrom = "";
  const cliFiles = [];

  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--github-output") {
      githubOutput = args[i + 1] ?? "";
      i++;
    } else if (args[i] === "--files-from") {
      filesFrom = args[i + 1] ?? "";
      i++;
    } else if (args[i] === "--files") {
      for (let j = i + 1; j < args.length; j++) {
        cliFiles.push(args[j]);
      }
      break;
    } else {
      cliFiles.push(args[i]);
    }
  }

  let changedFiles = cliFiles;
  if (filesFrom) {
    changedFiles = readFileSync(filesFrom, "utf8").split(/\r?\n/).filter(Boolean);
  } else if (changedFiles.length === 0 && !process.stdin.isTTY) {
    const stdin = await readStdin();
    changedFiles = stdin.split(/\r?\n/).filter(Boolean);
  }

  const result = evaluateChangedPaths(changedFiles);

  if (githubOutput) {
    const lines = Object.entries(result)
      .map(([k, v]) => `${k}=${v ? "true" : "false"}`)
      .join("\n");
    appendFileSync(githubOutput, `${lines}\n`, "utf8");
  }

  process.stdout.write(`${JSON.stringify(result, null, 2)}\n`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  await main();
}
