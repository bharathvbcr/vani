#!/usr/bin/env node
// Decides which reusable CI workflows ci-gate.yml calls for a pull request, by matching the changed
// paths against .github/ci-paths.json (GitHub `paths` glob syntax).
import { appendFileSync, readFileSync } from "node:fs";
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

  const table = JSON.parse(readFileSync(join(repoRoot, PATHS_FILE), "utf8"));
  const result = {};
  for (const target of WORKFLOW_TARGETS) {
    const patterns = table[target.key];
    if (!Array.isArray(patterns) || patterns.length === 0) {
      throw new Error(`No paths listed for ${target.key} in ${PATHS_FILE}`);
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
