// Refuses a tag release unless the tagged commit is on main and its checks on main passed.
// Used by .github/workflows/release.yml; every doubt (no run, unfinished run, API error) refuses.
//   GITHUB_REPOSITORY=owner/repo GITHUB_SHA=<commit> GH_TOKEN=<read token> node scripts/release-guard.mjs
import { pathToFileURL } from "node:url";

// Workflows that run on every push to main. security.yml is left out: it runs only when dependency files change.
export const REQUIRED_WORKFLOWS = ["extension-ci.yml", "fresh-install.yml", "go-quality.yml", "macos-swift-ci.yml"];

const REQUEST_TIMEOUT_MS = 30_000;

// problems returns the reasons to refuse `sha`; `get` maps an API path under the repository to parsed JSON.
export async function problems(sha, get) {
  if (!/^[0-9a-f]{40}$/.test(sha ?? "")) return [`commit: ${JSON.stringify(sha)} is not a full commit id`];
  const out = [];
  const attempt = async (label, check) => {
    try {
      const reason = await check();
      if (reason) out.push(`${label}: ${reason}`);
    } catch (err) {
      out.push(`${label}: could not check (${err.message})`);
    }
  };

  // ahead_by counts commits reachable from sha but not from main: 0 means main contains it.
  await attempt("not-on-main", async () => {
    const { ahead_by } = await get(`compare/main...${sha}`);
    if (!Number.isInteger(ahead_by)) throw new Error("no ahead_by in the comparison");
    return ahead_by === 0 ? "" : `${sha} has ${ahead_by} commit(s) that main does not`;
  });

  for (const workflow of REQUIRED_WORKFLOWS) {
    await attempt(workflow, async () => {
      const { workflow_runs } = await get(`actions/workflows/${workflow}/runs?branch=main&head_sha=${sha}&per_page=100`);
      if (!Array.isArray(workflow_runs)) throw new Error("no workflow_runs in the answer");
      const runs = workflow_runs.filter(r => r.head_sha === sha && r.head_branch === "main");
      if (runs.length === 0) return "no run on main for this commit";
      const latest = runs.reduce((a, b) => (b.run_number > a.run_number ? b : a));
      if (latest.status !== "completed") return `not finished (${latest.status}): ${latest.html_url}`;
      return latest.conclusion === "success" ? "" : `${latest.conclusion}: ${latest.html_url}`;
    });
  }
  return out;
}

async function main() {
  const { GITHUB_REPOSITORY: repo, GITHUB_SHA: sha, GH_TOKEN: token } = process.env;
  if (!repo || !token) throw new Error("GITHUB_REPOSITORY and GH_TOKEN are required");
  const get = async path => {
    const res = await fetch(`https://api.github.com/repos/${repo}/${path}`, {
      headers: { accept: "application/vnd.github+json", authorization: `Bearer ${token}` },
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return res.json();
  };
  const found = await problems(sha, get);
  if (found.length > 0) {
    console.error(`release: refusing ${sha}:\n${found.map(p => `  - ${p}`).join("\n")}`);
    console.error("If a check has not finished or was cancelled, get it to pass on main, then re-run this workflow's failed jobs.");
    process.exit(1);
  }
  console.log(`release: ${sha} is on main and passed ${REQUIRED_WORKFLOWS.join(", ")}`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch(err => {
    console.error(`release: refusing: ${err.message}`);
    process.exit(1);
  });
}
