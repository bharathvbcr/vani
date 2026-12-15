// Shared embedded-state readers and document URL helpers for ATS scrapers and jobinfo.
// Kept free of UI imports so background.js and popup.js never pull in pageui.ts.

import { pageKey } from "./applied";

export const MAX_STATE_CHARS = 1_000_000;

/** Where the page was loaded and where it is now, and which board it is (portal.ts id); without them only the rendered header can show the metadata is stale. */
export interface JobReadContext {
  href?: string;
  loadedHref?: string;
  portal?: string;
}

/**
 * Whether the page moved to another posting's URL since its document loaded (an in-app
 * navigation). URLs are compared as applied.ts's pageKey reduces them (tracking
 * parameters and the fragment dropped, job-id parameters kept); a URL it refuses
 * (about:srcdoc, blob:) is compared as written. An unknown load URL is no change.
 */
export function routeChanged(href: string, loadedHref: string | undefined): boolean {
  if (!loadedHref || href === loadedHref) return false;
  return (pageKey(href) ?? href) !== (pageKey(loadedHref) ?? loadedHref);
}

const TRACKING_QUERY_PARAM = /^(utm_.*|gclid|fbclid|msclkid|ref|refid|trk|trackingid|gh_src|source)$/i;

function normalizedQuery(raw: string): string | null {
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return null;
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  const pairs: string[] = [];
  for (const [k, v] of u.searchParams.entries()) {
    if (TRACKING_QUERY_PARAM.test(k)) continue;
    pairs.push(`${encodeURIComponent(k)}=${encodeURIComponent(v)}`);
  }
  pairs.sort();
  return pairs.join("&");
}

/**
 * Whether non-tracking query parameters changed since the document loaded.
 * Fragments, parameter order, and tracking parameters are ignored; repeated keys
 * (e.g. `departments[]`) preserve multiplicity. Malformed or non-http(s) URLs fall
 * back to string equality without throwing.
 */
export function queryChanged(href: string, loadedHref: string | undefined): boolean {
  if (!loadedHref || href === loadedHref) return false;
  const current = normalizedQuery(href);
  const loaded = normalizedQuery(loadedHref);
  if (current === null || loaded === null) return href !== loadedHref;
  return current !== loaded;
}

/**
 * Extract a JSON object assigned after `marker` (e.g. `window.__appData = {...}` or
 * `window.__remixContext = {...}`) in one bounded linear pass, ignoring braces inside strings.
 */
export function extractAssignedJson(raw: string, marker: string): Record<string, unknown> | null {
  if (raw.length > MAX_STATE_CHARS) return null;
  const idx = raw.indexOf(marker);
  if (idx < 0) return null;
  const eq = raw.indexOf("=", idx + marker.length);
  if (eq < 0) return null;
  const start = raw.indexOf("{", eq + 1);
  if (start < 0) return null;

  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let i = start; i < raw.length; i++) {
    const ch = raw[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (inString) {
      if (ch === "\\") escaped = true;
      else if (ch === '"') inString = false;
      continue;
    }
    if (ch === '"') {
      inString = true;
    } else if (ch === "{") {
      depth++;
    } else if (ch === "}") {
      depth--;
      if (depth === 0) {
        try {
          const parsed = JSON.parse(raw.slice(start, i + 1));
          return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
            ? (parsed as Record<string, unknown>)
            : null;
        } catch {
          return null;
        }
      }
    }
  }
  return null;
}

/**
 * Whether SSR embedded state (`__remixContext`, `__appData`) is safe to read for `doc`.
 * Returns false once the SPA has navigated away from its initial load route, changed
 * non-tracking query parameters (such as pagination or filters), or when hydrated DOM
 * matching `hydratedSelector` is already rendered on screen.
 */
export function canUseEmbeddedState(
  doc: Pick<Document, "querySelector">,
  ctx: Pick<JobReadContext, "href" | "loadedHref"> = {},
  hydratedSelector?: string,
): boolean {
  if (hydratedSelector && doc.querySelector(hydratedSelector)) return false;
  const href = ctx.href ?? "";
  if (routeChanged(href, ctx.loadedHref)) return false;
  if (queryChanged(href, ctx.loadedHref)) return false;
  return true;
}

function httpUrl(raw: string, base?: string): string {
  try {
    const u = new URL(raw, base || undefined);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
  } catch {
    return "";
  }
}

/**
 * Resolve a single-posting URL candidate against `base`, falling back to `base` itself
 * (never `globalThis.location.href`, which belongs to the listing tab when parsing fetched HTML).
 * Only http(s) URLs are accepted; anything else returns "".
 */
export function resolveDocumentUrl(candidate: string | null | undefined, base: string): string {
  const c = typeof candidate === "string" ? candidate.trim() : "";
  return (c ? httpUrl(c, base) : "") || (base ? httpUrl(base) : "");
}
