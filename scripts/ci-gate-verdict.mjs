#!/usr/bin/env node
// The final ci-gate verdict (rules: verdict() in ci-gate-paths.mjs). NEEDS_JSON is `toJSON(needs)` of the
// ci-gate job. This file only runs as a command and always judges: it has no "am I the entry point" check
// that could turn it into a silent success.
import { appendFileSync } from "node:fs";
import { verdict } from "./ci-gate-paths.mjs";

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
