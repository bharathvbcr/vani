#!/usr/bin/env node
// Zero-dependency GitHub Actions path filter for pull_request workflows.
// Reads newline-delimited GitHub Actions path glob patterns from WATCH_PATHS,
// diffs the PR merge commit (HEAD^1..HEAD) to obtain changed files, and writes
// `run=true` or `run=false` to GITHUB_OUTPUT.
//
// Fails open (`run=true`) if git diff cannot determine changed files so a
// required status check is never erroneously skipped.

import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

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

/** Parse newline-delimited WATCH_PATHS text, ignoring blank lines and `#` comments. */
export function parsePatterns(raw) {
  return String(raw || "")
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0 && !line.startsWith("#"));
}

/** Return the subset of changedFiles matched by patterns. */
export function filterChangedFiles(changedFiles, patterns) {
  return changedFiles.filter((file) => matchesWorkflowPaths(file, patterns));
}

function writeOutput(shouldRun) {
  const value = shouldRun ? "true" : "false";
  const outputPath = process.env.GITHUB_OUTPUT;
  if (outputPath) {
    appendFileSync(outputPath, `run=${value}\n`, "utf8");
  }
  console.log(`run=${value}`);
}

function getChangedFilesFromGit() {
  // On pull_request events, actions/checkout checks out refs/pull/<n>/merge
  // whose first parent (HEAD^1) is the base commit and second parent (HEAD^2) is the PR head.
  execFileSync("git", ["rev-parse", "--verify", "HEAD^2"], { stdio: "ignore" });
  const raw = execFileSync("git", ["diff", "--name-only", "-z", "HEAD^1", "HEAD"], {
    encoding: "utf8",
    maxBuffer: 16 * 1024 * 1024,
  });
  return raw.split("\0").filter((entry) => entry.length > 0);
}

function main() {
  if (process.env.GITHUB_EVENT_NAME && process.env.GITHUB_EVENT_NAME !== "pull_request") {
    console.log(`Event '${process.env.GITHUB_EVENT_NAME}' is not pull_request; running workflow.`);
    writeOutput(true);
    return;
  }

  const patterns = parsePatterns(process.env.WATCH_PATHS);
  if (patterns.length === 0) {
    console.error("WATCH_PATHS is empty; failing open to run=true.");
    writeOutput(true);
    return;
  }

  let changedFiles;
  if (process.env.CHANGED_FILES !== undefined) {
    changedFiles = process.env.CHANGED_FILES.split(/\r?\n/)
      .map((line) => line.trim())
      .filter((line) => line.length > 0);
  } else {
    try {
      changedFiles = getChangedFilesFromGit();
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      console.error(`Unable to determine changed files from git (${msg}); failing open to run=true.`);
      writeOutput(true);
      return;
    }
  }

  const matched = filterChangedFiles(changedFiles, patterns);
  console.log(`Changed files (${changedFiles.length}):`);
  for (const f of changedFiles.slice(0, 50)) {
    console.log(`  - ${f}`);
  }
  if (changedFiles.length > 50) {
    console.log(`  ... and ${changedFiles.length - 50} more`);
  }

  if (matched.length > 0) {
    console.log(`Matched ${matched.length} watched file(s), starting with: ${matched[0]}`);
    writeOutput(true);
  } else {
    console.log("No watched paths matched; skipping downstream jobs.");
    writeOutput(false);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main();
}
