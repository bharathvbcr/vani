// Zero-dependency host matchers for third-party job sites and aggregators.
// Kept separate from jobsites.ts (which imports DEFAULT_PROFILE from relevance.ts) so background.ts
// and tabcontext.ts can check aggregator hosts without pulling relevance.ts into the background bundle.

export type JobSite = "linkedin" | "glassdoor" | "naukri";

// A site's own domain and its subdomains, never a lookalike (`notlinkedin.com`, `linkedin.com.evil.io`).
export const JOB_SITE_HOSTS: Record<JobSite, RegExp> = {
  linkedin: /(^|\.)linkedin\.com$/,
  // Glassdoor runs country sites: glassdoor.com, .co.in, .co.uk, .ca, .com.au, .sg, .de, …
  glassdoor: /(^|\.)glassdoor\.(com|[a-z]{2}|co\.[a-z]{2}|com\.[a-z]{2})$/,
  naukri: /(^|\.)naukri\.com$/,
};

// Job aggregators Vani's daemon does not poll daily (matches cmd/vani/jobsingest.go).
const UNSUPPORTED_SAVE_HOSTS: readonly RegExp[] = [
  JOB_SITE_HOSTS.linkedin,
  JOB_SITE_HOSTS.glassdoor,
  JOB_SITE_HOSTS.naukri,
  /(^|\.)indeed\.com$/,
  /(^|\.)ziprecruiter\.com$/,
  /(^|\.)wellfound\.com$/,
  /(^|\.)dice\.com$/,
  /(^|\.)monster\.com$/,
  /(^|\.)simplyhired\.com$/,
];

/** True when Vani refuses `save_search` for `host` (third-party aggregators where only saved jobs are ingested). */
export function isUnsupportedSaveHost(host: string): boolean {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  return h !== "" && UNSUPPORTED_SAVE_HOSTS.some(re => re.test(h));
}
