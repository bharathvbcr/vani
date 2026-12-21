import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { describe, test } from "node:test";
import { callerJob, evaluateChangedPaths, GATE_FILES, PATHS_FILE, REPO_ROOT, WORKFLOW_TARGETS } from "./ci-gate-paths.mjs";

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

  test("a change to the gate alone runs every workflow", () => {
    const every = Object.fromEntries(WORKFLOW_TARGETS.map(target => [target.key, true]));
    for (const file of [
      ".github/workflows/ci-gate.yml",
      ".github/ci-paths.json",
      "scripts/ci-gate-paths.mjs",
      "scripts/ci-gate-paths.test.mjs",
      "scripts/ci-gate-verdict.mjs",
    ]) {
      assert.deepEqual(evaluateChangedPaths([file]), every, file);
    }
  });

  test("every gate script and data file is listed as a gate file", () => {
    const scripts = readdirSync(join(REPO_ROOT, "scripts")).filter(name => name.startsWith("ci-gate"));
    for (const name of scripts) assert.ok(GATE_FILES.includes(`scripts/${name}`), name);
    for (const file of GATE_FILES) readFileSync(join(REPO_ROOT, file));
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

  const read = rel => readFileSync(join(REPO_ROOT, rel), "utf8");
  const jobIds = yaml => [...yaml.slice(yaml.indexOf("\njobs:\n")).matchAll(/^  ([A-Za-z0-9_-]+):$/gm)].map(m => m[1]);

  // A job skipped by `if:` reports success, so a child must not start on pull_request by itself.
  test("no reusable workflow has its own pull_request trigger", () => {
    for (const target of WORKFLOW_TARGETS) {
      assert.doesNotMatch(read(target.workflow), /^  pull_request(_target)?:/m, target.workflow);
    }
  });

  test("no job depends on the calling workflow's name, so renaming ci-gate cannot skip it", () => {
    for (const target of WORKFLOW_TARGETS) {
      assert.doesNotMatch(read(target.workflow), /^\s*if:.*github\.workflow\b/m, target.workflow);
    }
  });

  test("no ci-gate job id matches a child job id, so a skipped caller cannot satisfy an old required check", () => {
    const callers = jobIds(read(".github/workflows/ci-gate.yml"));
    const children = WORKFLOW_TARGETS.flatMap(target => jobIds(read(target.workflow)));
    assert.ok(children.includes("fresh-install") && children.includes("macos-swift-ci"), "job ids were not parsed");
    assert.deepEqual(callers.filter(id => children.includes(id)), []);
  });

  test("ci-gate calls every target and waits for every job it defines", () => {
    const yaml = read(".github/workflows/ci-gate.yml");
    const calls = [...yaml.matchAll(/^    uses: \.\/(\S+)$/gm)].map(m => m[1]);
    assert.deepEqual(calls.sort(), WORKFLOW_TARGETS.map(target => target.workflow).sort());
    const needs = yaml.match(/^    needs:\n((?:      - .+\n)+)/m)[1].match(/[A-Za-z0-9_-]+$/gm);
    assert.deepEqual([...needs, "ci-gate"].sort(), jobIds(yaml).sort());
  });

  test("the path table covers exactly the targets, and security's push paths match it", () => {
    const table = JSON.parse(read(PATHS_FILE));
    assert.deepEqual(Object.keys(table).sort(), WORKFLOW_TARGETS.map(target => target.key).sort());
    const push = read(".github/workflows/security.yml").match(/^  push:\n    branches: \[main\]\n    paths:\n((?:      - .+\n)+)/m);
    assert.deepEqual([...push[1].matchAll(/- "(.+)"/g)].map(m => m[1]), table.security);
  });

  test("extension-ci.yml and security.yml pin Bun via bun-version-file: .bun-version", () => {
    for (const wf of [".github/workflows/extension-ci.yml", ".github/workflows/security.yml"]) {
      const yaml = readFileSync(join(REPO_ROOT, wf), "utf8");
      assert.match(yaml, /bun-version-file:\s*\.bun-version/, `${wf} must pin bun-version-file: .bun-version`);
      // typecheck.sh tolerates a patch difference for local use, so CI has to insist on the exact release itself.
      assert.match(yaml, /bun-version-file: \.bun-version\n\n      - name: Require the pinned Bun\n        run: test "\$\(bun --version\)" = "\$\(cat \.bun-version\)"\n/, wf);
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

describe("ci-gate verdict", () => {
  const all = value => Object.fromEntries(WORKFLOW_TARGETS.map(t => [t.key, value]));
  // toJSON(needs) as ci-gate receives it: go_quality must run and succeeded, the rest must not and were skipped.
  const needs = () => ({
    changes: { result: "success", outputs: { ...all("false"), go_quality: "true" } },
    ...Object.fromEntries(WORKFLOW_TARGETS.map(t => [callerJob(t), { result: t.key === "go_quality" ? "success" : "skipped", outputs: {} }])),
  });
  const run = input =>
    spawnSync(process.execPath, [join(REPO_ROOT, "scripts/ci-gate-verdict.mjs")], {
      encoding: "utf8",
      timeout: 10_000,
      env: { PATH: process.env.PATH, NEEDS_JSON: typeof input === "string" ? input : JSON.stringify(input) },
    });
  const fails = (mutate, message) => {
    const input = needs();
    mutate(input);
    const res = run(input);
    assert.equal(res.status, 1, `expected failure: ${message}`);
    assert.match(res.stderr, message);
  };

  test("passes when required children succeeded and the others were skipped", () => {
    const res = run(needs());
    assert.equal(res.status, 0, res.stderr);
    assert.match(res.stdout, /ci-gate: ok/);
  });

  test("a skipped child that should have run fails", () => {
    fails(n => (n["call-go-quality"].result = "skipped"), /call-go-quality: must be 'success'/);
  });

  test("a failed, cancelled, unknown or missing child fails", () => {
    for (const result of ["failure", "cancelled", "neutral", "", undefined]) {
      fails(n => (n["call-go-quality"].result = result), /call-go-quality: must be 'success'/);
      fails(n => (n["call-security"].result = result), /call-security: must be 'skipped'/);
    }
    fails(n => delete n["call-security"], /call-security: must be 'skipped'.*'missing'/);
  });

  test("a child that ran although the filter said no fails", () => {
    fails(n => (n["call-security"].result = "success"), /call-security: must be 'skipped'/);
  });

  test("a failed filter fails even though every child was skipped", () => {
    fails(n => {
      n.changes = { result: "failure", outputs: {} };
      for (const t of WORKFLOW_TARGETS) n[callerJob(t)].result = "skipped";
    }, /changes job result is 'failure'/);
    fails(n => delete n.changes, /changes job result is 'missing'/);
  });

  test("a missing or unexpected filter value fails", () => {
    for (const value of [undefined, "", "True", "yes"]) {
      fails(n => (n.changes.outputs.security = value), /security is '.*', not true or false/);
    }
  });

  test("a needed job without a rule fails, and unreadable input fails", () => {
    fails(n => (n["call-new"] = { result: "failure" }), /call-new: needed by ci-gate but has no rule/);
    for (const input of ["", "not json", "null"]) assert.notEqual(run(input).status, 0, JSON.stringify(input));
  });

  test("the verdict still runs, and fails, when reached through a symlink", () => {
    const dir = mkdtempSync(join(tmpdir(), "vani-gate-link-"));
    try {
      symlinkSync(join(REPO_ROOT, "scripts"), join(dir, "scripts"));
      const res = spawnSync(process.execPath, [join(dir, "scripts/ci-gate-verdict.mjs")], {
        encoding: "utf8",
        timeout: 10_000,
        env: { PATH: process.env.PATH, NEEDS_JSON: "{}" },
      });
      assert.equal(res.status, 1, res.stdout + res.stderr);
      assert.match(res.stderr, /ci-gate FAILED/);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("ci-gate.yml feeds the verdict every needed job, even after a failure", () => {
    const yaml = readFileSync(join(REPO_ROOT, ".github/workflows/ci-gate.yml"), "utf8");
    const gate = yaml.slice(yaml.indexOf("\n  ci-gate:\n"));
    assert.match(gate, /^    if: always\(\)$/m);
    assert.match(gate, /NEEDS_JSON: \$\{\{ toJSON\(needs\) \}\}\n        run: node scripts\/ci-gate-verdict\.mjs\n/);
    for (const target of WORKFLOW_TARGETS) {
      const job = callerJob(target);
      assert.ok(
        yaml.includes(`\n  ${job}:\n    needs: changes\n    if: needs.changes.outputs.${target.key} == 'true'\n    uses: ./${target.workflow}\n`),
        `${job} is not conditioned on its own filter output`,
      );
      assert.ok(yaml.includes(`      ${target.key}: \${{ steps.filter.outputs.${target.key} }}\n`), `${target.key} output missing`);
    }
  });
});

describe("changed paths from git", () => {
  const env = { PATH: process.env.PATH, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" };

  /** A scratch repository holding the real script and path table; `change` is committed on top of `seed`. */
  function filtered(seed, change, args) {
    const repo = mkdtempSync(join(tmpdir(), "vani-gate-"));
    try {
      const git = (...a) =>
        execFileSync("git", ["-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", ...a], {
          encoding: "utf8",
          env,
        });
      const write = (rel, text = `${rel}\n`.repeat(20)) => {
        mkdirSync(join(repo, dirname(rel)), { recursive: true });
        writeFileSync(join(repo, rel), text);
      };
      mkdirSync(join(repo, "scripts"), { recursive: true });
      cpSync(join(REPO_ROOT, "scripts/ci-gate-paths.mjs"), join(repo, "scripts/ci-gate-paths.mjs"));
      mkdirSync(join(repo, ".github"), { recursive: true });
      cpSync(join(REPO_ROOT, PATHS_FILE), join(repo, PATHS_FILE));
      git("init", "-q");
      for (const rel of seed) write(rel);
      git("add", "-A");
      git("commit", "-qm", "base");
      const base = git("rev-parse", "HEAD").trim();
      change({ git, write });
      git("add", "-A");
      git("commit", "-qm", "change", "--allow-empty");
      const output = join(repo, ".git/gate-output");
      const res = spawnSync(process.execPath, [join(repo, "scripts/ci-gate-paths.mjs"), ...(args ?? ["--base", base]), "--github-output", output], {
        encoding: "utf8",
        env,
        timeout: 30_000,
      });
      if (res.status !== 0) return { status: res.status, stderr: res.stderr };
      const flags = Object.fromEntries(readFileSync(output, "utf8").trim().split("\n").map(line => line.split("=")));
      return { status: 0, flags, stdout: res.stdout };
    } finally {
      rmSync(repo, { recursive: true, force: true });
    }
  }

  test("a file renamed out of a watched directory still runs that directory's workflow", () => {
    const res = filtered(["macos/Sources/A.swift"], ({ git }) => {
      git("config", "diff.renames", "true");
      mkdirSync(join(git("rev-parse", "--show-toplevel").trim(), "docs"));
      git("mv", "macos/Sources/A.swift", "docs/A.swift");
    });
    assert.equal(res.flags.macos_swift_ci, "true", res.stdout);
  });

  test("non-ASCII, spaced, padded and newline file names are matched", () => {
    for (const name of ["macos/café.swift", "macos/日本 語.swift", "macos/a\nb/c.swift", "macos/tab\there"]) {
      const res = filtered([], ({ write }) => write(name));
      assert.equal(res.flags.macos_swift_ci, "true", `${JSON.stringify(name)}: ${res.stdout}`);
    }
    // A leading space makes this a different top-level directory, not macos/.
    assert.equal(filtered([], ({ write }) => write(" macos/a.swift")).flags.macos_swift_ci, "false");
  });

  test("an empty diff runs nothing", () => {
    const res = filtered(["README.md"], () => {});
    assert.deepEqual([...new Set(Object.values(res.flags))], ["false"]);
  });

  test("an unusable base fails the filter and writes no verdict", () => {
    for (const args of [["--base", ""], ["--base", "--output=x"], ["--base", "main"], ["--base", "0".repeat(40)], ["--base"], ["--files", "a"]]) {
      const res = filtered(["README.md"], () => {}, args);
      assert.notEqual(res.status, 0, JSON.stringify(args));
    }
  });
});

describe("cancel-closed-pr-runs requests", () => {
  const yaml = readFileSync(join(REPO_ROOT, ".github/workflows/cancel-closed-pr-runs.yml"), "utf8");
  const script = yaml
    .match(/^          node <<'EOF'\n([\s\S]*?)^          EOF$/m)[1]
    .replace(/^          /gm, "");

  /** Runs the workflow's script with `fetch` replaced; timeouts are shortened to 20ms and their length logged. */
  function cancel(fakeFetch) {
    const preload = `
      const timeout = AbortSignal.timeout.bind(AbortSignal);
      AbortSignal.timeout = ms => (console.log("timeout " + ms), timeout(20));
      const hang = signal => new Promise((_, reject) => {
        setInterval(() => {}, 1000);
        signal?.addEventListener("abort", () => reject(signal.reason));
      });
      globalThis.fetch = ${fakeFetch};
    `;
    return spawnSync(process.execPath, ["--import", `data:text/javascript,${encodeURIComponent(preload)}`, "--input-type=module"], {
      input: script,
      encoding: "utf8",
      timeout: 10_000,
      env: { PATH: process.env.PATH, GITHUB_TOKEN: "x", REPO: "o/r", PR_NUMBER: "7", CURRENT_RUN_ID: "1" },
    });
  }

  test("a list request that never answers is aborted and fails the job", () => {
    const res = cancel("(url, init) => hang(init.signal)");
    assert.equal(res.signal, null, "the script was still waiting when the test killed it");
    assert.notEqual(res.status, 0);
    assert.match(res.stdout, /^timeout 15000$/m);
    assert.match(res.stderr, /TimeoutError/);
  });

  test("a cancel request that never answers is counted, and the other runs are still cancelled", () => {
    const res = cancel(`(url, init) => {
      if (init.method !== "POST") {
        const runs = [11, 12].map(id => ({ id, event: "pull_request", pull_requests: [{ number: 7 }] }));
        return Promise.resolve({ ok: true, json: async () => ({ workflow_runs: runs }) });
      }
      return url.includes("/11/") ? hang(init.signal) : Promise.resolve({ status: 202 });
    }`);
    assert.equal(res.signal, null);
    assert.equal(res.status, 1, res.stdout + res.stderr);
    assert.match(res.stderr, /Failed to cancel run 11 .*TimeoutError/);
    assert.match(res.stdout, /Cancelled run 12 /);
  });
});
