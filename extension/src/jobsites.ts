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

import { isWorkdaySharedHost } from "./applied";
import { DEFAULT_PROFILE, type UserTargetProfile } from "./relevance";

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

// Canonical aggregator domains held in lockstep with internal/posting/source.go via
// extension/test/vectors/aggregator-hosts.json. A site's own domain and its subdomains match,
// never a lookalike (`notlinkedin.com`, `linkedin.com.evil.io`, `indeed.co.uk.evil.test`).
const SITE_DOMAINS: Record<JobSite, readonly string[]> = {
  linkedin: ["linkedin.com", "linkedin.cn"],
  glassdoor: [
    "glassdoor.com", "glassdoor.co.in", "glassdoor.co.uk", "glassdoor.ca",
    "glassdoor.com.au", "glassdoor.sg", "glassdoor.de", "glassdoor.fr",
    "glassdoor.ie", "glassdoor.nl", "glassdoor.ch", "glassdoor.at",
    "glassdoor.be", "glassdoor.es", "glassdoor.it", "glassdoor.com.br",
    "glassdoor.com.mx", "glassdoor.com.ar", "glassdoor.com.hk", "glassdoor.co.nz",
  ],
  naukri: ["naukri.com"],
};

// All 32 regional Indeed domains (held in lockstep with aggregator-hosts.json via OTHER_AGGREGATOR_DOMAINS).
export const INDEED_DOMAINS: readonly string[] = [
  "indeed.com", "indeed.co.uk", "indeed.ca", "indeed.co.in",
  "indeed.com.au", "indeed.de", "indeed.fr", "indeed.nl",
  "indeed.es", "indeed.it", "indeed.ch", "indeed.at",
  "indeed.be", "indeed.ie", "indeed.co.jp", "indeed.com.sg",
  "indeed.com.br", "indeed.com.mx", "indeed.com.hk", "indeed.com.my",
  "indeed.com.ph", "indeed.com.pk", "indeed.co.za", "indeed.co.nz",
  "indeed.pl", "indeed.pt", "indeed.se", "indeed.dk",
  "indeed.no", "indeed.fi", "indeed.ae", "indeed.co.kr",
];

// Other multi-employer aggregators Vani's daemon does not poll daily (matches internal/posting/source.go).
const OTHER_AGGREGATOR_DOMAINS: readonly string[] = [
  // Indeed
  ...INDEED_DOMAINS,
  // Monster
  "monster.com", "monster.co.uk", "monster.ca", "monster.de",
  "monster.fr", "monster.nl", "monster.es", "monster.it",
  "monster.ch", "monster.at", "monster.be", "monster.ie",
  "monster.se", "monster.fi", "monster.lu", "monster.com.sg",
  "monster.com.my", "monster.com.hk", "monster.com.ph", "monster.co.in",
  "monster.com.au",
  // ZipRecruiter
  "ziprecruiter.com", "ziprecruiter.co.uk", "ziprecruiter.ca",
  "ziprecruiter.com.au", "ziprecruiter.co.nz",
  // Wellfound
  "wellfound.com",
  // Dice
  "dice.com", "dice.co.uk",
  // SimplyHired
  "simplyhired.com", "simplyhired.co.uk", "simplyhired.ca", "simplyhired.co.in",
  "simplyhired.com.au", "simplyhired.de", "simplyhired.fr", "simplyhired.es",
  "simplyhired.it", "simplyhired.nl", "simplyhired.be", "simplyhired.ch",
  "simplyhired.at", "simplyhired.ie", "simplyhired.se", "simplyhired.pt",
  "simplyhired.com.br", "simplyhired.com.mx", "simplyhired.co.jp", "simplyhired.co.za",
];

const UNSUPPORTED_SAVE_DOMAINS: readonly string[] = [
  ...SITE_DOMAINS.linkedin,
  ...SITE_DOMAINS.glassdoor,
  ...SITE_DOMAINS.naukri,
  ...OTHER_AGGREGATOR_DOMAINS,
];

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

function normHost(host: string): string {
  return host.trim().toLowerCase().replace(/\.$/, "");
}

export function matchesDomain(host: string, domain: string): boolean {
  return host === domain || host.endsWith("." + domain);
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
