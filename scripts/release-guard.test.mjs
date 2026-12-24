import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, test } from "node:test";
import { REQUIRED_WORKFLOWS, problems } from "./release-guard.mjs";

const SHA = "a".repeat(40);
const run = (over = {}) => ({
  head_sha: SHA, head_branch: "main", run_number: 1, status: "completed", conclusion: "success",
  html_url: "https://example.test/run", ...over,
});

// api answers as GitHub would for a good commit; `runs` replaces go-quality's runs, `compare` the comparison.
const api = ({ compare = { ahead_by: 0 }, runs = [run()] } = {}) => async path => {
  const answer = path.startsWith("compare/") ? compare
    : { workflow_runs: path.includes("/go-quality.yml/") ? runs : [run()] };
  if (answer instanceof Error) throw answer;
  return answer;
};
const refusal = async (opts, want) => {
  const found = await problems(SHA, api(opts));
  assert.equal(found.length, 1, found.join("\n"));
  assert.match(found[0], want);
};

describe("release guard", () => {
  test("accepts a commit on main whose checks all passed", async () => {
    assert.deepEqual(await problems(SHA, api()), []);
  });

  test("refuses a commit that is not on main", () => refusal({ compare: { ahead_by: 2 } }, /^not-on-main: .* 2 commit/));

  test("refuses a check that failed, was cancelled, was skipped, or has not finished", async () => {
    for (const conclusion of ["failure", "cancelled", "skipped", "timed_out", null]) {
      await refusal({ runs: [run({ conclusion })] }, /^go-quality\.yml: /);
    }
    for (const status of ["queued", "in_progress"]) {
      await refusal({ runs: [run({ status, conclusion: null })] }, /not finished/);
    }
  });

  test("refuses a missing run, and does not count another commit's or branch's run", async () => {
    await refusal({ runs: [] }, /no run on main/);
    await refusal({ runs: [run({ head_sha: "b".repeat(40) })] }, /no run on main/);
    await refusal({ runs: [run({ head_branch: "v0.1.0" })] }, /no run on main/);
  });

  test("the latest run decides, whatever the order", async () => {
    const old = run({ run_number: 1, conclusion: "cancelled" });
    assert.deepEqual(await problems(SHA, api({ runs: [run({ run_number: 2 }), old] })), []);
    assert.deepEqual(await problems(SHA, api({ runs: [old, run({ run_number: 2 })] })), []);
    await refusal({ runs: [run(), run({ run_number: 2, conclusion: "failure" })] }, /failure/);
  });

  test("an API error or a malformed answer refuses", async () => {
    await refusal({ compare: new Error("HTTP 500") }, /^not-on-main: could not check \(HTTP 500\)/);
    await refusal({ compare: {} }, /could not check/);
    await refusal({ runs: null }, /^go-quality\.yml: could not check/);
  });

  test("a value that is not a commit id is refused without asking GitHub", async () => {
    const get = () => assert.fail("asked GitHub");
    for (const sha of [undefined, "", "main", "../x", SHA.slice(1)]) assert.equal((await problems(sha, get)).length, 1);
  });
});

describe("release workflow wiring", () => {
  const read = name => readFileSync(new URL(`../.github/workflows/${name}`, import.meta.url), "utf8");

  test("every required workflow runs on every push to main", () => {
    for (const name of REQUIRED_WORKFLOWS) {
      assert.match(read(name), /^  push:\n    branches: \[main\]\n  [a-z]/m, `${name} is filtered or not run on main`);
    }
  });

  test("a tag push runs the guard in the job that publishing depends on", () => {
    const yaml = read("release.yml");
    const validate = yaml.slice(yaml.indexOf("\n  validate:"), yaml.indexOf("\n  build:"));
    assert.match(validate, /if: github\.event_name == 'push'\n(?:        .*\n)*        run: node scripts\/release-guard\.mjs$/m);
    assert.match(yaml, /^    needs: \[validate, build\]$/m);
  });
});
