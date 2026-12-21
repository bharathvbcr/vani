// Canonical registry of built-in ATS, auth, and job-board apply hosts for the extension.
// Synced into extension/static/manifest.json, extension/src/jobsites.ts,
// extension/test/store-build.test.ts, extension/test/content-boot.test.ts,
// and docs/privacy-data-flows.json (verified by unit and drift tests).

export type AtsHostKind =
  | "workday"
  | "greenhouse"
  | "lever"
  | "ashby"
  | "smartrecruiters"
  | "taleo"
  | "icims"
  | "bamboohr"
  | "rippling"
  | "successfactors";

/** Built-in ATS domain suffixes classified by jobsites.ts `classifyHost`. */
export const ATS_HOST_DOMAINS: ReadonlyArray<readonly [AtsHostKind, readonly string[]]> = [
  ["workday", ["myworkdayjobs.com", "workday.com", "myworkday.com"]],
  ["greenhouse", ["greenhouse.io"]],
  ["lever", ["lever.co"]],
  ["ashby", ["ashbyhq.com"]],
  ["smartrecruiters", ["smartrecruiters.com"]],
  ["taleo", ["taleo.net", "oraclecloud.com"]],
  ["icims", ["icims.com"]],
  ["bamboohr", ["bamboohr.com"]],
  ["rippling", ["rippling-ats.com", "rippling.com"]],
  ["successfactors", ["successfactors.com", "successfactors.eu", "sapsf.com", "sapsf.eu"]],
];

/**
 * Narrow static HTTPS host patterns declared in extension/static/manifest.json
 * `host_permissions` and `content_scripts[0].matches`.
 * Excludes broad wildcards (<all_urls>, https://*\/*) and unread sites (Glassdoor, Naukri).
 */
export const STATIC_HOST_PATTERNS: readonly string[] = [
  "https://boards.greenhouse.io/*",
  "https://job-boards.greenhouse.io/*",
  "https://boards.eu.greenhouse.io/*",
  "https://job-boards.eu.greenhouse.io/*",
  "https://jobs.lever.co/*",
  "https://jobs.eu.lever.co/*",
  "https://jobs.ashbyhq.com/*",
  "https://*.myworkdayjobs.com/*",
  "https://*.myworkdaysite.com/*",
  "https://*.workday.com/*",
  "https://*.myworkday.com/*",
  "https://*.smartrecruiters.com/*",
  "https://apply.workable.com/*",
  "https://*.icims.com/*",
  "https://*.bamboohr.com/*",
  "https://jobs.jobvite.com/*",
  "https://*.successfactors.com/*",
  "https://*.successfactors.eu/*",
  "https://*.sapsf.com/*",
  "https://*.sapsf.eu/*",
  "https://*.taleo.net/*",
  "https://*.oraclecloud.com/*",
  "https://*.rippling-ats.com/*",
  "https://ats.rippling.com/*",
  "https://www.linkedin.com/*",
  "https://smartapply.indeed.com/*",
];

/** Opt-in optional host permission scope for user-approved custom career and SSO origins. */
export const OPTIONAL_HOST_PATTERNS: readonly string[] = [
  "https://*/*",
];

/**
 * True when an HTTPS URL or origin matches a Chrome/Safari HTTPS host pattern
 * of the form `https://host/*` or `https://*.domain/*`.
 */
export function matchesHostPattern(urlOrOrigin: string, pattern: string): boolean {
  const m = /^https:\/\/([^/]+)\/\*$/.exec(pattern.trim());
  if (!m) return false;
  let u: URL;
  try {
    u = new URL(urlOrOrigin);
  } catch {
    return false;
  }
  if (u.protocol !== "https:") return false;
  const host = u.hostname.toLowerCase().replace(/\.$/, "");
  if (!host) return false;
  const patHost = m[1]!.toLowerCase();
  if (patHost.startsWith("*.")) {
    const base = patHost.slice(2);
    return host === base || host.endsWith("." + base);
  }
  return host === patHost;
}

/** True when `urlOrOrigin` is already covered by static manifest host permissions. */
export function isStaticHostOrigin(urlOrOrigin: string): boolean {
  return STATIC_HOST_PATTERNS.some(pat => matchesHostPattern(urlOrOrigin, pat));
}
