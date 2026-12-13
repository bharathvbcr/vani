// Minimal, zero-dependency LinkedIn host/marker helpers and pluggable detail reader hook.
// Allows jobinfo.ts to stay in always-on content.js without statically bundling linkedin.ts,
// detail.ts, or ingest.ts; linkedin.ts registers the full reader when loaded.

import { clean } from "./guards";
import type { IngestSource } from "./ingest";
import type { ScrapedJob } from "./scraper";

export interface LinkedInDetailLite {
  jobId: string;
  title: string;
  company: string;
  location: string;
  url: string;
  description: string;
  salary?: string;
  posted?: string;
}

export type LinkedInDetailReader = (
  doc: Document,
  pageUrl: string,
  opts?: { allowUrlFallback?: boolean },
) => LinkedInDetailLite | null;

const LINKEDIN_HOST = /(^|\.)linkedin\.com$/i;
export const GENERIC_COMPANY = /^(?:company|logo|linkedin|careers?|jobs?|hiring|verified\s+job)$/i;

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

let registeredReader: LinkedInDetailReader | null = null;

export function registerLinkedInDetailReader(fn: LinkedInDetailReader): void {
  registeredReader = fn;
  if (typeof globalThis !== "undefined") {
    (globalThis as unknown as { __vaniLinkedInDetailReader?: LinkedInDetailReader }).__vaniLinkedInDetailReader = fn;
  }
}

export function getLinkedInDetailReader(): LinkedInDetailReader | null {
  if (registeredReader) return registeredReader;
  if (typeof globalThis !== "undefined") {
    const g = (globalThis as unknown as { __vaniLinkedInDetailReader?: LinkedInDetailReader }).__vaniLinkedInDetailReader;
    if (typeof g === "function") return g;
  }
  return null;
}

/** Merge full descriptions/metadata returned by a split-pane capture back into scraped UI cards. */
export function mergeScrapedDescriptions(target: ScrapedJob[], sources: readonly IngestSource[]): void {
  const byUrl = new Map<string, IngestSource>();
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
