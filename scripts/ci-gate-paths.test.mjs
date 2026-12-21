import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, test } from "node:test";
import { evaluateChangedPaths, REPO_ROOT, WORKFLOW_TARGETS } from "./ci-gate-paths.mjs";

describe("ci-gate-paths evaluator", () => {
  test("Linux-only Go change runs fresh_install, go_quality, and extension_ci (internal/**), and skips macos_swift_ci", () => {
    const res = evaluateChangedPaths(["internal/config/config.go"]);
    assert.deepEqual(res, {
      extension_ci: true,
      fresh_install: true,
      go_quality: true,
      macos_swift_ci: false,
      security: false,
    });
  });

  test("Extension-only change runs extension_ci and skips macos_swift_ci and Go workflows", () => {
    const res = evaluateChangedPaths(["extension/scripts/typecheck.sh"]);
    assert.deepEqual(res, {
      extension_ci: true,
      fresh_install: false,
      go_quality: false,
      macos_swift_ci: false,
      security: false,
    });
  });

  test(".bun-version change runs extension_ci and security, and skips macos_swift_ci", () => {
    const res = evaluateChangedPaths([".bun-version"]);
    assert.deepEqual(res, {
      extension_ci: true,
      fresh_install: false,
      go_quality: false,
      macos_swift_ci: false,
      security: true,
    });
  });

  test("Docs-only change skips all 5 workflows so ci-gate completes cleanly", () => {
    const res = evaluateChangedPaths(["README.md", "docs/TESTING.md"]);
    assert.deepEqual(res, {
      extension_ci: false,
      fresh_install: false,
      go_quality: false,
      macos_swift_ci: false,
      security: false,
    });
  });

  test("macos/** change triggers macos_swift_ci", () => {
    const res = evaluateChangedPaths(["macos/Sources/VaniApply/App.swift"]);
    assert.equal(res.macos_swift_ci, true);
    assert.equal(res.fresh_install, false);
    assert.equal(res.go_quality, false);
    assert.equal(res.security, false);
  });

  test("bootstrap change triggers macos_swift_ci, fresh_install, go_quality, and extension_ci", () => {
    const res = evaluateChangedPaths(["scripts/bootstrap.sh"]);
    assert.deepEqual(res, {
      extension_ci: true,
      fresh_install: true,
      go_quality: true,
      macos_swift_ci: true,
      security: false,
    });
  });

  test("empty file list skips all workflows", () => {
    const res = evaluateChangedPaths([]);
    assert.deepEqual(res, {
      extension_ci: false,
      fresh_install: false,
      go_quality: false,
      macos_swift_ci: false,
      security: false,
    });
  });
});

describe("CI workflow guardrails", () => {
  // Merge queues need an organization-owned repository; this one is owned by a user account.
  test("no workflow carries merge_group wiring", () => {
    for (const name of readdirSync(join(REPO_ROOT, ".github/workflows"))) {
      const yaml = readFileSync(join(REPO_ROOT, ".github/workflows", name), "utf8");
      assert.doesNotMatch(yaml, /merge_group|merge queue|merge group/i, `${name} mentions merge_group`);
    }
  });

  test("all 5 reusable workflows define workflow_call, schedule, and workflow_dispatch", () => {
    for (const target of WORKFLOW_TARGETS) {
      const yaml = readFileSync(join(REPO_ROOT, target.workflow), "utf8");
      assert.match(yaml, /^  workflow_call:/m, `${target.workflow} missing workflow_call trigger`);
      assert.match(yaml, /^  schedule:/m, `${target.workflow} missing schedule trigger`);
      assert.match(yaml, /^  workflow_dispatch:/m, `${target.workflow} missing workflow_dispatch trigger`);
    }
  });

  test("extension-ci.yml and security.yml pin Bun via bun-version-file: .bun-version", () => {
    for (const wf of [".github/workflows/extension-ci.yml", ".github/workflows/security.yml"]) {
      const yaml = readFileSync(join(REPO_ROOT, wf), "utf8");
      assert.match(yaml, /bun-version-file:\s*\.bun-version/, `${wf} must pin bun-version-file: .bun-version`);
    }
  });

  test("cancel-closed-pr-runs.yml requests only actions: write and guards against cancelling push runs", () => {
    const yaml = readFileSync(join(REPO_ROOT, ".github/workflows/cancel-closed-pr-runs.yml"), "utf8");
    assert.match(yaml, /^  pull_request:\n    types:\s*\[closed\]/m);
    const permMatch = yaml.match(/^permissions:\n((?:  .+\n)+)/m);
    assert.ok(permMatch, "cancel-closed-pr-runs.yml must declare permissions");
    assert.equal(permMatch[1].trim(), "actions: write");
    assert.match(yaml, /event=pull_request/);
    assert.match(yaml, /run\.event !== "pull_request"/);
  });

  test("ci-gate.yml runs on pull_request and publishes a ci-gate summary job", () => {
    const yaml = readFileSync(join(REPO_ROOT, ".github/workflows/ci-gate.yml"), "utf8");
    assert.match(yaml, /^  pull_request:/m);
    assert.match(yaml, /^  ci-gate:\n    name: ci-gate/m);
    assert.match(yaml, /if: always\(\)/);
  });
});
