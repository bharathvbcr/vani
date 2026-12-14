// Lightweight LinkedIn host detection, logo-alt cleaning, posting marker, and
// runtime reader bridge so content.js and jobinfo.ts do not bundle linkedin.ts.
import { clean } from "./guards";

const LINKEDIN_HOST = /(^|\.)linkedin\.com$/i;
export const GENERIC_COMPANY = /^(?:company|logo|linkedin|careers?|jobs?|hiring|verified\s+job)$/i;

export interface LinkedInDetailSummary {
  company: string;
  title: string;
  description: string;
}

export type LinkedInDetailReader = (doc: Document, pageUrl: string) => LinkedInDetailSummary | null;

const READER_KEY = "__vaniLinkedInReader";

/** True when `host` is linkedin.com or one of its subdomains (never lookalikes). */
export function isLinkedInHost(host: string): boolean {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  return h !== "" && LINKEDIN_HOST.test(h);
}

/**
 * Clean a company logo's alt attribute (e.g. "Company logo for, Deloitte." -> "Deloitte",
 * "Anthropic Logo" -> "Anthropic"). Returns "" if empty or generic.
 */
export function cleanCompanyLogoAlt(alt: string): string {
  let t = clean(alt);
  if (!t) return "";
  t = t
    .replace(/^(?:company\s+)?logo(?:\s+for|\s+of)?\s*[,:–—-]?\s*/i, "")
    .replace(/\s+logo$/i, "")
    .replace(/[.,:;!?]+$/g, "");
  t = clean(t);
  if (t.length < 2 || GENERIC_COMPANY.test(t)) return "";
  return t;
}

function attrOf(el: Element, name: string): string {
  return typeof el.getAttribute === "function" ? (el.getAttribute(name) ?? "") : "";
}

/** Locate the LinkedIn SDUI "About the job" root using a scoped id-prefix query (never `[id]`). */
export function findAboutTheJobRoot(doc: Document): Element | null {
  const withId = Array.from(doc.querySelectorAll('[id^="JobDetails_AboutTheJob_"]'));
  for (const el of withId) {
    if (/^JobDetails_AboutTheJob_\d+$/.test(attrOf(el, "id"))) return el;
  }
  return null;
}

/**
 * Cache key fragment for LinkedIn SPA split-pane transitions so switching the active card
 * immediately invalidates jobinfo cache even if window.location hasn't settled yet.
 */
export function linkedInPostingMarker(doc: Document): string {
  const about = findAboutTheJobRoot(doc);
  const aboutId = about ? attrOf(about, "id") : "";
  const box = (about ?? doc).querySelector('[data-testid="expandable-text-box"]') ?? doc.querySelector('[id="job-details"], .jobs-description__content');
  const boxText = box?.textContent ?? "";
  const titleLink = doc.querySelector('[data-sdui-screen*="SemanticJobDetails"] a[href*="/jobs/view/"]');
  const titleHref = titleLink ? attrOf(titleLink, "href") : "";
  return [aboutId, titleHref, boxText.length, boxText.slice(0, 120)].filter(Boolean).join("|");
}

/** True when the current URL or DOM is a LinkedIn job posting / search page. */
export function isLinkedInJobDom(doc: Document, href?: string): boolean {
  let host = "";
  if (href) {
    try { host = new URL(href).hostname; } catch { host = ""; }
  }
  return isLinkedInHost(host) || doc.querySelector('[data-sdui-screen*="SemanticJobDetails"]') !== null;
}

/** Register the full LinkedIn detail reader (called by linkedin.ts / crawler.js on load). */
export function registerLinkedInDetailReader(reader: LinkedInDetailReader): void {
  (globalThis as Record<string, unknown>)[READER_KEY] = reader;
}

/** Return the registered LinkedIn detail reader if crawler.js / linkedin.ts has loaded. */
export function getLinkedInDetailReader(): LinkedInDetailReader | null {
  const fn = (globalThis as Record<string, unknown>)[READER_KEY];
  return typeof fn === "function" ? (fn as LinkedInDetailReader) : null;
}

export interface ScrapedJobLike {
  url: string;
  company: string;
  location: string;
  posted?: string;
  description?: string;
}

export interface DescriptionSourceLike {
  url: string;
  company?: string;
  location?: string;
  posted?: string;
  snippet?: string;
}

/** Merge full descriptions/metadata returned by a split-pane capture back into scraped UI cards. */
export function mergeScrapedDescriptions<T extends ScrapedJobLike>(target: T[], sources: readonly DescriptionSourceLike[]): void {
  const byUrl = new Map<string, DescriptionSourceLike>();
  for (const s of sources) {
    const key = s.url.replace(/\/$/, "").toLowerCase();
    if (key) byUrl.set(key, s);
  }
  for (let i = 0; i < target.length; i++) {
    const cur = target[i]!;
    const hit = byUrl.get(cur.url.replace(/\/$/, "").toLowerCase());
    if (!hit) continue;
    target[i] = {
      ...cur,
      company: hit.company || cur.company,
      location: hit.location || cur.location,
      posted: hit.posted ?? cur.posted,
      ...(hit.snippet ? { description: hit.snippet } : {}),
    };
  }
}
