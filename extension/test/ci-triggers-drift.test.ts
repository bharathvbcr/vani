// Guardrail preventing .github/workflows/extension-ci.yml and CI governance drift:
// 1. main pushes must run unfiltered, nightly schedule must exist, on.pull_request must have no paths filter
//    (in-workflow `changes` job handles path filtering so required checks always report success or skipped),
//    and cancel-in-progress must apply only to PRs.
// 2. Every non-extension/ repository file read or imported by extension/test/*.test.ts must match WATCH_PATHS.
// 3. Every local Go package returned by `go list` for ./cmd/autofill-eval must match WATCH_PATHS.
// 4. All 5 core workflows, cancel-closed-pr-runs.yml, .bun-version, and .github/rulesets/main.json stay aligned.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, posix } from "node:path";

const TEST_DIR = import.meta.dir;
const REPO_ROOT = join(TEST_DIR, "..", "..");
const WORKFLOW_REL = ".github/workflows/extension-ci.yml";
const WORKFLOW_PATH = join(REPO_ROOT, WORKFLOW_REL);

interface ParsedWorkflow {
  pushHasPaths: boolean;
  pushBranches: string[];
  prHasPaths: boolean;
  prPaths: string[];
  scheduleCrons: string[];
  cancelInProgress: string;
  hasActionsWrite: boolean;
}

function unquoteYamlScalar(raw: string): string {
  const s = raw.trim();
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    return s.slice(1, -1);
  }
  return s;
}

/** Minimal strict parser for top-level `on:`, `permissions:`, `concurrency:`, and `changes` `WATCH_PATHS`. */
function parseWorkflow(yaml: string): ParsedWorkflow {
  const lines = yaml.split(/\r?\n/);
  let topSection = "";
  let onEvent = "";
  let onSubKey = "";
  let pushHasPaths = false;
  let prHasPaths = false;
  const pushBranches: string[] = [];
  const prPaths: string[] = [];
  const scheduleCrons: string[] = [];
  let cancelInProgress = "";
  let hasActionsWrite = false;
  let watchPathsIndent = -1;

  for (const rawLine of lines) {
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const indent = rawLine.length - rawLine.trimStart().length;

    if (watchPathsIndent >= 0) {
      if (indent > watchPathsIndent) {
        prPaths.push(unquoteYamlScalar(trimmed));
        continue;
      }
      watchPathsIndent = -1;
    }

    if (indent === 0) {
      topSection = trimmed.split(":")[0] ?? "";
      onEvent = "";
      onSubKey = "";
      continue;
    }

    if (topSection === "permissions" && indent === 2) {
      if (/^actions:\s*write\b/.test(trimmed)) hasActionsWrite = true;
      continue;
    }

    if (topSection === "concurrency" && indent === 2) {
      const m = trimmed.match(/^cancel-in-progress:\s*(.+)$/);
      if (m?.[1]) cancelInProgress = unquoteYamlScalar(m[1]);
      continue;
    }

    if (topSection === "jobs") {
      if (/^WATCH_PATHS:\s*\|/.test(trimmed)) {
        watchPathsIndent = indent;
      }
      continue;
    }

    if (topSection !== "on") continue;

    if (indent === 2) {
      onEvent = trimmed.split(":")[0] ?? "";
      onSubKey = "";
      continue;
    }

    if (indent === 4) {
      if (onEvent === "schedule") {
        const cronMatch = trimmed.match(/^-\s*cron:\s*(.+)$/);
        if (cronMatch?.[1]) scheduleCrons.push(unquoteYamlScalar(cronMatch[1]));
        continue;
      }
      const keyMatch = trimmed.match(/^([A-Za-z0-9_-]+):\s*(.*)$/);
      if (keyMatch) {
        onSubKey = keyMatch[1];
        const rest = keyMatch[2].trim();
        if (onEvent === "push" && onSubKey === "paths") pushHasPaths = true;
        if (onEvent === "pull_request" && onSubKey === "paths") prHasPaths = true;
        if (onEvent === "push" && onSubKey === "branches" && rest.startsWith("[") && rest.endsWith("]")) {
          for (const item of rest.slice(1, -1).split(",")) {
            const b = unquoteYamlScalar(item);
            if (b) pushBranches.push(b);
          }
        }
      }
      continue;
    }

    if (indent >= 6 && trimmed.startsWith("- ")) {
      const val = unquoteYamlScalar(trimmed.slice(2));
      if (!val) continue;
      if (onEvent === "push" && onSubKey === "branches") pushBranches.push(val);
      if (onEvent === "pull_request" && onSubKey === "paths") prPaths.push(val);
    }
  }

  return { pushHasPaths, pushBranches, prHasPaths, prPaths, scheduleCrons, cancelInProgress, hasActionsWrite };
}

/** Compile a GitHub Actions `paths` glob pattern to a RegExp. */
function globToRegExp(pattern: string): RegExp {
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
function matchesWorkflowPaths(relPath: string, patterns: readonly string[]): boolean {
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

const KNOWN_TOP_DIRS = ["cmd/", "internal/", "decide/", "rkb/", "macos/", "scripts/", "docs/", ".github/"];
const ROOT_CONTRACT_FILES = new Set(["LICENSE", "NOTICE", "PRIVACY.md", "go.mod", "go.sum"]);

function isExistingNonExtensionRepoFile(relPath: string): boolean {
  const norm = posix.normalize(relPath).replace(/^\.\//, "");
  if (!norm || norm.startsWith("..") || norm.startsWith("/") || norm.startsWith("extension/")) return false;
  const full = join(REPO_ROOT, norm);
  try {
    return existsSync(full) && statSync(full).isFile();
  } catch {
    return false;
  }
}

/**
 * Statically discover non-extension/ repository files read or imported by extension/test/*.test.ts.
 * Recognizes:
 * - `../../<path>` string literals (URL, join, import)
 * - multi-arg `join(<rootVar>, "seg1", "seg2", ...)` / `resolve(<rootVar>, ...)`
 * - repo-relative path literals in test files that reference the repository root
 */
function discoverExternalTestReads(): Map<string, string[]> {
  const discovered = new Map<string, Set<string>>();
  const record = (relPath: string, testFile: string): void => {
    const norm = posix.normalize(relPath).replace(/^\.\//, "");
    if (!isExistingNonExtensionRepoFile(norm)) return;
    let set = discovered.get(norm);
    if (!set) {
      set = new Set();
      discovered.set(norm, set);
    }
    set.add(testFile);
  };

  const testFiles = readdirSync(TEST_DIR)
    .filter(f => f.endsWith(".test.ts") && f !== "ci-triggers-drift.test.ts")
    .sort();
  for (const testFile of testFiles) {
    const src = readFileSync(join(TEST_DIR, testFile), "utf8");

    // 1. Direct ../../<path> literals anywhere in the test file (imports, new URL, join).
    for (const m of src.matchAll(/["'`]\.\.\/\.\.\/([^"'`\n]+)["'`]/g)) {
      record(m[1], testFile);
    }

    // Only scan bare repo-relative literals in files that actually reference the repo root.
    const referencesRepoRoot =
      src.includes("../..") ||
      /["']\.\.["']\s*,\s*["']\.\.["']/.test(src) ||
      src.includes("VANI_ROOT");
    if (!referencesRepoRoot) continue;

    // 2. Multi-argument join/resolve calls with literal path segments: join(repo, "macos", "scripts", "bundle.sh").
    for (const m of src.matchAll(/\b(?:join|resolve)\s*\(\s*[A-Za-z_$][\w$.]*\s*((?:,\s*["'][^"'\n]+["']\s*)+)\)/g)) {
      const segs = [...m[1].matchAll(/["']([^"'\n]+)["']/g)].map(s => s[1]);
      if (segs.length > 0 && !segs.some(s => s === "..")) {
        record(segs.join("/"), testFile);
      }
    }

    // 3. Single string literals referencing a known non-extension repo path or root contract file.
    for (const m of src.matchAll(/["'`]([^"'`\n]+)["'`]/g)) {
      const lit = m[1];
      if (KNOWN_TOP_DIRS.some(d => lit.startsWith(d)) || ROOT_CONTRACT_FILES.has(lit)) {
        record(lit, testFile);
      }
    }
  }

  return new Map([...discovered.entries()].map(([k, v]) => [k, [...v].sort()]));
}

/** Discover local repository Go packages imported by ./cmd/autofill-eval using offline `go list -e`. */
function discoverAutofillEvalLocalGoPackages(): string[] {
  const goMod = readFileSync(join(REPO_ROOT, "go.mod"), "utf8");
  const modMatch = goMod.match(/^module\s+(\S+)/m);
  if (!modMatch?.[1]) throw new Error("Could not parse module path from go.mod");
  const rootModule = modMatch[1];

  const localReplaces: Array<{ mod: string; dir: string }> = [];
  for (const m of goMod.matchAll(/^replace\s+(\S+)(?:\s+\S+)?\s+=>\s+\.\/(\S+)/gm)) {
    localReplaces.push({ mod: m[1], dir: m[2].replace(/\/+$/, "") });
  }

  const listed = spawnSync(
    "go",
    ["list", "-e", "-f", '{{.ImportPath}}{{"\\n"}}{{range .Deps}}{{.}}{{"\\n"}}{{end}}', "./cmd/autofill-eval"],
    {
      cwd: REPO_ROOT,
      encoding: "utf8",
      timeout: 30_000,
      env: { ...process.env, GOPROXY: "off", GOWORK: "off" },
    },
  );
  if (listed.error) throw listed.error;
  if (listed.status !== 0) {
    throw new Error(`go list failed (${listed.status}): ${listed.stderr}`);
  }

  const localDirs = new Set<string>();
  for (const line of listed.stdout.split(/\r?\n/)) {
    const pkg = line.trim();
    if (!pkg) continue;
    if (pkg === rootModule) {
      localDirs.add(".");
    } else if (pkg.startsWith(`${rootModule}/`)) {
      localDirs.add(pkg.slice(rootModule.length + 1));
    } else {
      for (const rep of localReplaces) {
        if (pkg === rep.mod) {
          localDirs.add(rep.dir);
        } else if (pkg.startsWith(`${rep.mod}/`)) {
          localDirs.add(`${rep.dir}/${pkg.slice(rep.mod.length + 1)}`);
        }
      }
    }
  }

  return [...localDirs].sort();
}

describe("extension-ci.yml trigger and path drift guardrails", () => {
  const workflow = parseWorkflow(readFileSync(WORKFLOW_PATH, "utf8"));

  test("main pushes are unfiltered, PR uses in-workflow path filter, nightly schedule exists, and concurrency cancels only pull requests", () => {
    expect(workflow.pushBranches).toContain("main");
    expect(workflow.pushHasPaths).toBe(false);
    expect(workflow.prHasPaths).toBe(false);
    expect(workflow.scheduleCrons.length).toBeGreaterThanOrEqual(1);
    expect(workflow.cancelInProgress).toBe("${{ github.event_name == 'pull_request' }}");
    expect(workflow.prPaths.length).toBeGreaterThan(0);

    for (const required of [
      "go.mod",
      "go.sum",
      "decide/go.mod",
      "decide/go.sum",
      "scripts/bootstrap.sh",
      "scripts/deps.lock",
      "scripts/ci-path-filter.mjs",
      ".bun-version",
      WORKFLOW_REL,
    ]) {
      expect(matchesWorkflowPaths(required, workflow.prPaths), `missing PR path coverage for ${required}`).toBe(true);
    }
  });

  test("every non-extension/ repository file read by extension/test/*.test.ts matches on.pull_request.paths", () => {
    const reads = discoverExternalTestReads();
    // Sanity sentinels so a broken extractor cannot silently pass.
    for (const sentinel of [
      "internal/textfold/accentfold.go",
      "internal/decide/fieldtriage/fieldtriage.go",
      "internal/jobview/testdata/rows.golden.json",
      "internal/jobview/testdata/labels.golden.json",
      "macos/Sources/VaniApplyKit/SourceAttribution.swift",
      "macos/scripts/bundle.sh",
    ]) {
      expect(reads.has(sentinel), `expected external test read sentinel ${sentinel} to be discovered`).toBe(true);
    }

    const unguarded: Array<{ file: string; tests: string[] }> = [];
    for (const [file, tests] of reads.entries()) {
      if (!matchesWorkflowPaths(file, workflow.prPaths)) {
        unguarded.push({ file, tests });
      }
    }
    expect(unguarded).toEqual([]);
  });

  test("every local Go package returned by go list for ./cmd/autofill-eval matches on.pull_request.paths", () => {
    const localPkgs = discoverAutofillEvalLocalGoPackages();
    expect(localPkgs.length).toBeGreaterThanOrEqual(30);
    expect(localPkgs).toContain("cmd/autofill-eval");
    expect(localPkgs).toContain("decide");

    const unguarded: string[] = [];
    for (const pkgDir of localPkgs) {
      const sampleFile = pkgDir === "." ? "main.go" : `${pkgDir}/pkg.go`;
      if (!matchesWorkflowPaths(sampleFile, workflow.prPaths)) {
        unguarded.push(pkgDir);
      }
    }
    expect(unguarded).toEqual([]);
  });

  test("glob matcher detects missing watched paths when an entry is removed", () => {
    const withoutBundle = workflow.prPaths.filter(p => p !== "macos/scripts/bundle.sh");
    expect(matchesWorkflowPaths("macos/scripts/bundle.sh", withoutBundle)).toBe(false);

    const withoutInternal = workflow.prPaths.filter(p => p !== "internal/**");
    expect(matchesWorkflowPaths("internal/decide/llmbackend/scrub.go", withoutInternal)).toBe(false);

    expect(matchesWorkflowPaths("internal/a/b/c.go", ["internal/**"])).toBe(true);
    expect(matchesWorkflowPaths("decide/router.go", ["decide/**"])).toBe(true);
    expect(matchesWorkflowPaths("other/file.go", ["internal/**", "decide/**"])).toBe(false);
  });

  test("all 5 core workflows use in-workflow path filtering, least-privilege permissions, and PR concurrency", () => {
    const coreWorkflows = [
      ".github/workflows/extension-ci.yml",
      ".github/workflows/fresh-install.yml",
      ".github/workflows/go-quality.yml",
      ".github/workflows/macos-swift-ci.yml",
      ".github/workflows/security.yml",
    ];
    for (const rel of coreWorkflows) {
      const raw = readFileSync(join(REPO_ROOT, rel), "utf8");
      const parsed = parseWorkflow(raw);
      expect(parsed.prHasPaths, `${rel} must not use on.pull_request.paths`).toBe(false);
      expect(parsed.hasActionsWrite, `${rel} must not grant actions: write`).toBe(false);
      expect(parsed.cancelInProgress, `${rel} must retain PR cancel-in-progress`).toBe(
        "${{ github.event_name == 'pull_request' }}",
      );
      expect(matchesWorkflowPaths("scripts/ci-path-filter.mjs", parsed.prPaths), `${rel} must watch ci-path-filter.mjs`).toBe(
        true,
      );
      expect(matchesWorkflowPaths("README.md", parsed.prPaths), `${rel} must skip README.md-only PRs`).toBe(false);
    }

    const cancelRaw = readFileSync(join(REPO_ROOT, ".github/workflows/cancel-closed-pr-runs.yml"), "utf8");
    const cancelParsed = parseWorkflow(cancelRaw);
    expect(cancelParsed.hasActionsWrite).toBe(true);
    expect(cancelRaw).toContain("types: [closed]");
  });

  test("Bun is pinned via .bun-version in both extension-ci.yml and security.yml", () => {
    const bunVersion = readFileSync(join(REPO_ROOT, ".bun-version"), "utf8").trim();
    expect(bunVersion).toMatch(/^\d+\.\d+\.\d+$/);
    for (const rel of [".github/workflows/extension-ci.yml", ".github/workflows/security.yml"]) {
      const raw = readFileSync(join(REPO_ROOT, rel), "utf8");
      expect(raw, `${rel} must pin bun-version-file: .bun-version`).toContain("bun-version-file: .bun-version");
    }
  });

  test("main ruleset definition covers all required status checks and linear history", () => {
    const ruleset = JSON.parse(readFileSync(join(REPO_ROOT, ".github/rulesets/main.json"), "utf8")) as {
      target: string;
      enforcement: string;
      conditions: { ref_name: { include: string[] } };
      rules: Array<{ type: string; parameters?: { strict_required_status_checks_policy?: boolean; required_status_checks?: Array<{ context: string }> } }>;
    };
    expect(ruleset.target).toBe("branch");
    expect(ruleset.enforcement).toBe("active");
    expect(ruleset.conditions.ref_name.include).toContain("~DEFAULT_BRANCH");
    const ruleTypes = new Set(ruleset.rules.map(r => r.type));
    for (const reqType of ["deletion", "non_fast_forward", "required_linear_history", "pull_request", "required_status_checks"]) {
      expect(ruleTypes.has(reqType), `ruleset missing rule ${reqType}`).toBe(true);
    }
    const statusRule = ruleset.rules.find(r => r.type === "required_status_checks");
    expect(statusRule?.parameters?.strict_required_status_checks_policy).toBe(true);
    const contexts = (statusRule?.parameters?.required_status_checks ?? []).map(c => c.context).sort();
    expect(contexts).toEqual([
      "extension-browser-and-eval-gate",
      "fresh-install",
      "go-race",
      "gofmt",
      "macos-swift-ci",
    ]);
  });
});
