// JSON-LD JobPosting collection and place formatting shared by the page readers (jobinfo.ts, detail.ts, scraper.ts).
// One light module with no DOM and no ingest imports, so content.js can read a posting without pulling in detail.ts.

import { clean, isRecord } from "./guards";

/** How many JobPostings a collector may keep; `over` counts the ones past it that were seen and left out. */
export interface LdBudget { left: number; over: number }

/** The most places one posting's jobLocation list is read for. */
const MAX_LD_PLACES = 200;
const MAX_LD_DEPTH = 6;

export function isJobPostingType(type: unknown): boolean {
  return type === "JobPosting" || (Array.isArray(type) && type.includes("JobPosting"));
}

/**
 * Collect the JobPostings in a parsed JSON-LD value into `out`: arrays, `@graph` and ItemList entries are followed to
 * depth 6. Past `budget.left` a posting is counted in `budget.over`, not kept.
 */
export function collectJsonLdPostings(node: unknown, out: Record<string, unknown>[], budget: LdBudget, depth = 0): void {
  if (depth > MAX_LD_DEPTH || typeof node !== "object" || node === null) return;
  if (Array.isArray(node)) {
    for (const n of node) collectJsonLdPostings(n, out, budget, depth + 1);
    return;
  }
  const o = node as Record<string, unknown>;
  if (isJobPostingType(o["@type"])) {
    if (budget.left > 0) { budget.left--; out.push(o); } else budget.over++;
  }
  if (o["@type"] === "ItemList" && Array.isArray(o.itemListElement)) {
    for (const it of o.itemListElement) {
      if (isRecord(it)) collectJsonLdPostings(it.item ?? it, out, budget, depth + 1);
    }
  }
  if (o["@graph"]) collectJsonLdPostings(o["@graph"], out, budget, depth + 1);
}

function formatSinglePlace(loc: unknown): string {
  if (typeof loc === "string") return clean(loc);
  if (!isRecord(loc)) return "";
  if (typeof loc.name === "string" && clean(loc.name)) return clean(loc.name);
  const addr = loc.address;
  if (typeof addr === "string") return clean(addr);
  if (isRecord(addr)) {
    const parts: string[] = [];
    for (const k of ["addressLocality", "addressRegion", "addressCountry"]) {
      const v = typeof addr[k] === "string" ? clean(addr[k]) : "";
      if (v && !parts.includes(v)) parts.push(v);
    }
    return parts.join(", ");
  }
  return "";
}

/**
 * A JobPosting's place(s) as one "; "-joined string, or "Remote" for a TELECOMMUTE posting with none. `tidy` is the caller's
 * own clean-up of the joined places (detail.ts bounds and normalizes them for ingest); "" from it counts as no place.
 */
export function formatJsonLdLocation(jobLocation: unknown, jobLocationType?: unknown, tidy: (places: string) => string = s => s): string {
  const rawList = Array.isArray(jobLocation) ? jobLocation : [jobLocation];
  const places: string[] = [];
  for (const item of rawList.slice(0, MAX_LD_PLACES)) {
    const formatted = formatSinglePlace(item);
    if (formatted && !places.includes(formatted)) places.push(formatted);
  }
  const location = tidy(places.join("; "));
  if (location) return location;
  if (typeof jobLocationType === "string" && jobLocationType.trim().toUpperCase() === "TELECOMMUTE") return "Remote";
  return "";
}
