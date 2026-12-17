// Job sites Vani does not search on its own: LinkedIn, Glassdoor and Naukri. Each one's terms forbid
// automated reading:
//   - LinkedIn User Agreement §8.2 (read 2026-11-17): no "software, devices, scripts, robots … (such as
//     crawlers, browser plugins and add-ons …) to scrape or copy the Services".
//   - Naukri's terms: no "automated means to crawl and/or scrape content".
//   - Glassdoor's terms (in excerpts; its page answered 403): no data mining, robots, spiders or
//     similar data-gathering tools.
// So Vani's part ends at opening the site's own search page in a tab, from the user's click, with
// the user's search terms filled in. The user searches and reads the results there.
// `readsPages` is false for Glassdoor and Naukri: the extension's Scrape and Crawl refuse their pages
// (scraper.ts, crawlrun.ts). LinkedIn's existing Scrape reader is kept at the owner's choice
// (2026-11-17), so LinkedIn's is true.
//
// The search URLs come from third-party descriptions of each site's own address bar (2026-11-17), not
// from documentation the sites publish. LinkedIn's `keywords` and `location` are widely described.
// Glassdoor's `sc.keyword` is too, but its plain-text location parameter is reported to be ignored,
// so no location is sent and the user picks one on the site. Naukri reads keyword and city from the
// path (`/data-engineer-jobs-in-hyderabad`), with `k` repeating the keyword.

import { AGGREGATOR_JOB_SITE_DOMAINS, INDEED_DOMAINS, UNSUPPORTED_SAVE_DOMAINS } from "./aggregator_hosts_gen";
import { isWorkdaySharedHost } from "./applied";
import { DEFAULT_PROFILE, type UserTargetProfile } from "./relevance";

export { INDEED_DOMAINS };

export type JobSite = "linkedin" | "glassdoor" | "naukri";

export interface JobSiteInfo {
  id: JobSite;
  name: string;
  /** Whether the extension's Scrape and Crawl read this site's pages. */
  readsPages: boolean;
  /** Whether the search URL carries the location. */
  takesLocation: boolean;
}

export const JOB_SITES: readonly JobSiteInfo[] = [
  { id: "linkedin", name: "LinkedIn", readsPages: true, takesLocation: true },
  { id: "glassdoor", name: "Glassdoor", readsPages: false, takesLocation: false },
  { id: "naukri", name: "Naukri", readsPages: false, takesLocation: true },
];

/** The longest search text and location a search URL carries. */
export const MAX_SEARCH_CHARS = 200;
export const MAX_LOCATION_CHARS = 100;
const MAX_SLUG_CHARS = 100;

// Canonical aggregator domains generated from extension/test/vectors/aggregator-hosts.json
// by scripts/sync-aggregator-hosts.mjs. A site's own domain and its subdomains match,
// never a lookalike (`notlinkedin.com`, `linkedin.com.evil.io`, `indeed.co.uk.evil.test`).
const SITE_DOMAINS: Record<JobSite, readonly string[]> = AGGREGATOR_JOB_SITE_DOMAINS;

export type ClassifiedHost =
  | "workday"
  | "greenhouse"
  | "lever"
  | "ashby"
  | "smartrecruiters"
  | "taleo"
  | "icims"
  | "bamboohr"
  | "rippling"
  | "successfactors"
  | "linkedin"
  | "indeed"
  | "glassdoor"
  | "naukri";

const ATS_DOMAINS: ReadonlyArray<readonly [ClassifiedHost, readonly string[]]> = [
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
 * Recognized hosted ATS domains permitted as cross-origin job URL targets from a company's listing page.
 * Kept aligned with `ATS_DOMAINS`, `macos/Sources/VaniApplyKit/JobIngest.swift`, and `internal/inbox/hostscope.go`.
 */
export const RECOGNIZED_ATS_DOMAINS: readonly string[] = [
  ...ATS_DOMAINS.flatMap(([, domains]) => domains),
  "myworkdaysite.com",
];

const TWO_PART_CC_SLDS: ReadonlySet<string> = new Set([
  "co", "com", "org", "net", "edu", "gov", "ac", "mil", "ne", "or", "gob", "gv", "go",
]);
const IPV4_HOST = /^\d{1,3}(?:\.\d{1,3}){3}$/;

function normHost(host: string): string {
  return host.trim().toLowerCase().replace(/\.+$/, "");
}

export function matchesDomain(host: string, domain: string): boolean {
  return host === domain || host.endsWith("." + domain);
}

/** True when `host` is a recognized hosted ATS domain (or subdomain thereof). */
export function isRecognizedAtsHost(host: string): boolean {
  const h = normHost(host);
  if (!h) return false;
  return isWorkdaySharedHost(h) || RECOGNIZED_ATS_DOMAINS.some(d => matchesDomain(h, d));
}

function registrableDomain(host: string): string | null {
  const h = normHost(host);
  if (!h || h.includes(":") || IPV4_HOST.test(h)) return null;
  const labels = h.split(".");
  if (labels.some(l => l === "")) return null;
  if (labels.length < 2) return null;
  const tld = labels[labels.length - 1]!;
  const sld = labels[labels.length - 2]!;
  if (tld.length === 2 && TWO_PART_CC_SLDS.has(sld)) {
    // A bare 2-part public suffix (e.g. "co.uk") has no registrable domain.
    return labels.length >= 3 ? labels.slice(-3).join(".") : null;
  }
  return labels.slice(-2).join(".");
}

/** True when two hostnames are identical or share the same registrable domain (same-site). */
export function isSameSiteHost(a: string, b: string): boolean {
  const ha = normHost(a);
  const hb = normHost(b);
  if (!ha || !hb) return false;
  if (ha === hb) return true;
  const ra = registrableDomain(ha);
  const rb = registrableDomain(hb);
  return ra !== null && ra === rb;
}

/**
 * True when a scraped job URL's host is allowed for a listing page's host:
 * either same-site (same registrable domain or subdomain) with `pageHost` or a recognized ATS domain.
 */
export function isAllowedJobHost(jobHost: string, pageHost: string): boolean {
  return isSameSiteHost(jobHost, pageHost) || isRecognizedAtsHost(jobHost);
}

/** True when `jobUrl` and `pageUrl` parse as http(s) URLs and `jobUrl`'s host is allowed for `pageUrl`. */
export function isAllowedJobUrl(jobUrl: string, pageUrl: string): boolean {
  try {
    const ju = new URL(jobUrl);
    const pu = new URL(pageUrl);
    if ((ju.protocol !== "http:" && ju.protocol !== "https:") || (pu.protocol !== "http:" && pu.protocol !== "https:")) {
      return false;
    }
    return isAllowedJobHost(ju.hostname, pu.hostname);
  } catch {
    return false;
  }
}

/**
 * Canonical ATS and job-board host classifier backed by `matchesDomain`.
 * Matches exact domains and subdomains (case-insensitive, ignoring trailing dot)
 * and rejects lookalike suffixes such as `linkedin.com.evil.example`.
 */
export function classifyHost(host: string): ClassifiedHost | null {
  const h = normHost(host);
  if (!h) return null;
  if (isWorkdaySharedHost(h)) return "workday";
  for (const [kind, domains] of ATS_DOMAINS) {
    if (domains.some(d => matchesDomain(h, d))) return kind;
  }
  const site = jobSiteOf(h);
  if (site) return site.id;
  return INDEED_DOMAINS.some(d => matchesDomain(h, d)) ? "indeed" : null;
}

/** True when Vani refuses `save_search` for `host` (third-party aggregators where only saved jobs are ingested). */
export function isUnsupportedSaveHost(host: string): boolean {
  const h = normHost(host);
  return h !== "" && UNSUPPORTED_SAVE_DOMAINS.some(d => matchesDomain(h, d));
}

/** The job site a page's host belongs to, or null. */
export function jobSiteOf(host: string): JobSiteInfo | null {
  const h = normHost(host);
  if (!h) return null;
  return JOB_SITES.find(s => SITE_DOMAINS[s.id].some(d => matchesDomain(h, d))) ?? null;
}

/** The job site on `host` whose pages the extension must not read, or null when it may. */
export function unreadSite(host: string): JobSiteInfo | null {
  const s = jobSiteOf(host);
  return s && !s.readsPages ? s : null;
}

/** Why Scrape and Crawl do nothing on an unread site's page, for the user. */
export function unreadSiteText(site: JobSiteInfo): string {
  return `Vani does not read ${site.name} pages: ${site.name}'s terms forbid automated reading. Search there yourself, and open a job's own apply page to use Vani on it.`;
}

/** Text with control characters removed and whitespace collapsed, cut to max characters. */
function tidy(s: string, max: number): string {
  return Array.from(s.replace(/[\u0000-\u001f\u007f]/g, " ").replace(/\s+/g, " ").trim()).slice(0, max).join("").trim();
}

/**
 * What the search boxes start with: the first target title the user saved (not one of the built-in
 * defaults every profile carries) and their preferred location. Both stay editable, and nothing is
 * opened until the user clicks a site.
 */
export function searchDefaults(p: UserTargetProfile): { terms: string; location: string } {
  const own = p.targetTitles.find(t => !DEFAULT_PROFILE.targetTitles.includes(t)) ?? "";
  return { terms: tidy(own, MAX_SEARCH_CHARS), location: tidy(p.preferredLocation ?? "", MAX_LOCATION_CHARS) };
}

/** A path segment of lower-case ASCII letters and digits joined by '-', or "" when none are left. */
function slug(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, MAX_SLUG_CHARS).replace(/-+$/, "");
}

/**
 * The URL of `site`'s own job search for `terms` (and `location` where the site takes one), or null
 * when the terms leave nothing to search for. Nothing here fetches it: the caller opens it in a tab.
 */
export function searchUrl(site: JobSite, terms: string, location = ""): string | null {
  const q = tidy(terms, MAX_SEARCH_CHARS);
  const loc = tidy(location, MAX_LOCATION_CHARS);
  if (!q) return null;
  switch (site) {
    case "linkedin": {
      const p = new URLSearchParams({ keywords: q });
      if (loc) p.set("location", loc);
      return `https://www.linkedin.com/jobs/search/?${p.toString()}`;
    }
    case "glassdoor":
      return `https://www.glassdoor.com/Job/jobs.htm?${new URLSearchParams({ "sc.keyword": q }).toString()}`;
    case "naukri": {
      const k = slug(q);
      if (!k) return null; // the path is the search, and it is ASCII only
      const where = slug(loc);
      return `https://www.naukri.com/${k}-jobs${where ? `-in-${where}` : ""}?${new URLSearchParams({ k: q }).toString()}`;
    }
  }
}
