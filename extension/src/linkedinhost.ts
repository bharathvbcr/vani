// Lightweight LinkedIn host/logo helpers and pluggable detail reader so jobinfo.ts does not eagerly bundle linkedin.ts/detail.ts into content-core.js.
import { clean } from "./guards";
import type { LinkedInDetail } from "./linkedin";

const LINKEDIN_HOST = /^(?:[a-z0-9-]+\.)*linkedin\.com$/i;
const GENERIC_COMPANY = /^(?:company|logo|linkedin|careers?|jobs?|hiring|verified\s+job)$/i;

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

export interface LinkedInReader {
  linkedInPostingMarker(doc: Document): string;
  readLinkedInDetail(doc: Document, pageUrl: string): LinkedInDetail | null;
}

const READER_KEY = "__vaniLinkedInReader";

/** Registered by linkedin.ts when loaded (either eagerly in tests or lazily via content-crawl.js). */
export function registerLinkedInReader(r: LinkedInReader): void {
  (globalThis as Record<string, unknown>)[READER_KEY] = r;
}

export function getLinkedInReader(): LinkedInReader | null {
  return ((globalThis as Record<string, unknown>)[READER_KEY] as LinkedInReader | undefined) ?? null;
}
