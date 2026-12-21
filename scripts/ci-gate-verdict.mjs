#!/usr/bin/env node
// The final ci-gate verdict. NEEDS_JSON is `toJSON(needs)` of the ci-gate job. A child must have succeeded
// when the path filter said it must run, and must have been skipped when the filter said it must not.
// Anything else, including a missing or unknown value, fails.
import { appendFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { WORKFLOW_TARGETS } from "./ci-gate-paths.mjs";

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

function main() {
  const { rows, failures } = verdict(JSON.parse(process.env.NEEDS_JSON ?? ""));
  const table = [
    "## CI Gate Summary",
    "",
    "| Check | Required | Result |",
    "| --- | --- | --- |",
    ...rows.map(([name, required, result]) => `| ${name} | \`${required ?? "missing"}\` | \`${result ?? "missing"}\` |`),
    "",
  ].join("\n");
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, table);
  for (const failure of failures) console.error(`ci-gate FAILED: ${failure}`);
  if (failures.length > 0) process.exit(1);
  console.log("ci-gate: ok");
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
