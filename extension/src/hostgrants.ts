// Runtime optional host-permission helpers: cross-origin iframe origin discovery,
// canonical match-pattern normalization, and dynamic content-boot.js registration.

export const MAX_IFRAME_SCAN = 64;
export const MAX_IFRAME_ORIGINS = 16;
export const DYNAMIC_SCRIPT_PREFIX = "vani-opt-";

export interface QueryableIframeDoc {
  querySelectorAll(sel: string): ArrayLike<{ getAttribute(name: string): string | null }>;
}

export interface DynamicScriptingApi {
  registerContentScripts?: (scripts: Array<{
    id: string;
    matches: string[];
    js: string[];
    runAt: "document_idle";
    allFrames: boolean;
    persistAcrossSessions: boolean;
  }>) => Promise<void>;
  unregisterContentScripts?: (filter?: { ids?: string[] }) => Promise<void>;
  getRegisteredContentScripts?: (filter?: { ids?: string[] }) => Promise<Array<{ id: string }>>;
}

// Convert an https:// URL or origin into its exact match pattern (`https://host[:port]/*`), or null.
export function originToMatchPattern(raw: string | undefined | null): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 2048) return null;
  // Reject wildcard host patterns like `https://*/*` or `https://*.example.com/*` for concrete origin grants.
  if (trimmed.includes("*")) {
    const stripped = trimmed.endsWith("/*") ? trimmed.slice(0, -2) : trimmed;
    if (stripped.includes("*")) return null;
    try {
      const u = new URL(stripped);
      if (u.protocol !== "https:" || !u.hostname || u.origin === "null") return null;
      return `${u.origin}/*`;
    } catch {
      return null;
    }
  }
  try {
    const u = new URL(trimmed);
    if (u.protocol !== "https:" || !u.hostname || u.origin === "null") return null;
    return `${u.origin}/*`;
  } catch {
    return null;
  }
}

/** Extract the origin (`https://host[:port]`) from a canonical match pattern or URL, or null. */
export function patternToOrigin(pattern: string): string | null {
  const norm = originToMatchPattern(pattern);
  return norm ? norm.slice(0, -2) : null;
}

// True when a concrete `https://host/*` pattern is already matched by a static manifest pattern.
export function patternCoveredByStatic(pattern: string, staticPatterns: readonly string[]): boolean {
  const norm = originToMatchPattern(pattern);
  if (!norm) return false;
  let host: string;
  try {
    host = new URL(norm.slice(0, -2)).hostname.toLowerCase();
  } catch {
    return false;
  }
  for (const s of staticPatterns) {
    if (typeof s !== "string") continue;
    const m = /^https:\/\/(\*\.)?([^/*]+)\/\*$/i.exec(s.trim());
    if (!m) continue;
    const wildcard = Boolean(m[1]);
    const domain = m[2]!.toLowerCase();
    if (wildcard) {
      if (host === domain || host.endsWith("." + domain)) return true;
    } else if (host === domain) {
      return true;
    }
  }
  return false;
}

/** Deterministic, Chrome-safe script ID for a user-granted origin match pattern. */
export function dynamicScriptId(pattern: string): string {
  const origin = patternToOrigin(pattern) ?? pattern;
  const slug = origin
    .toLowerCase()
    .replace(/^https:\/\//, "")
    .replace(/[^a-z0-9.-]+/g, "_");
  return `${DYNAMIC_SCRIPT_PREFIX}${slug}`;
}

// Filter a list of origin patterns to concrete, deduplicated `https://host[:port]/*` patterns
// not already covered by `staticPatterns`. Rejects broad wildcards (`https://*/*`, `<all_urls>`).
export function normalizeGrantOrigins(
  origins: readonly string[] | undefined,
  staticPatterns: readonly string[] = [],
): string[] {
  if (!Array.isArray(origins)) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of origins) {
    const norm = originToMatchPattern(raw);
    if (!norm || seen.has(norm) || patternCoveredByStatic(norm, staticPatterns)) continue;
    seen.add(norm);
    out.push(norm);
  }
  return out;
}

/**
 * Inspect top-frame `iframe[src]` elements and return unique cross-origin `https://` origins.
 * Same-origin, non-HTTPS, blank, and malformed iframe URLs are ignored.
 */
export function collectCrossOriginIframeOrigins(doc: QueryableIframeDoc, topOrigin: string): string[] {
  if (!topOrigin || topOrigin === "null") return [];
  let els: ArrayLike<{ getAttribute(name: string): string | null }>;
  try {
    els = doc.querySelectorAll("iframe[src]");
  } catch {
    return [];
  }
  const seen = new Set<string>();
  const out: string[] = [];
  const limit = Math.min(els.length, MAX_IFRAME_SCAN);
  for (let i = 0; i < limit && out.length < MAX_IFRAME_ORIGINS; i++) {
    const src = els[i]?.getAttribute("src")?.trim();
    if (!src) continue;
    try {
      const u = new URL(src, topOrigin);
      if (u.protocol !== "https:" || !u.hostname || u.origin === "null" || u.origin === topOrigin) continue;
      if (!seen.has(u.origin)) {
        seen.add(u.origin);
        out.push(u.origin);
      }
    } catch {
      // Ignore unparseable iframe src attributes.
    }
  }
  return out;
}

/** Return cross-origin `https://` iframe origins that have not registered in `frameRegistry`. */
export function unscriptedIframeOrigins(
  iframeOrigins: readonly string[] | undefined,
  registeredOrigins: readonly string[] | undefined,
): string[] {
  if (!Array.isArray(iframeOrigins) || iframeOrigins.length === 0) return [];
  const reg = new Set((registeredOrigins ?? []).map(o => o.toLowerCase()));
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of iframeOrigins) {
    const origin = patternToOrigin(raw);
    if (!origin) continue;
    const key = origin.toLowerCase();
    if (reg.has(key) || seen.has(key)) continue;
    seen.add(key);
    out.push(origin);
  }
  return out;
}

/**
 * Register dynamic `content-boot.js` scripts for user-granted origins.
 * Feature-checked for Safari WebExtension compatibility: returns `false` when
 * `chrome.scripting.registerContentScripts` is unavailable.
 */
export async function syncAddedHostPermissions(
  scripting: DynamicScriptingApi | undefined,
  origins: readonly string[] | undefined,
  staticPatterns: readonly string[] = [],
): Promise<{ supported: boolean; registered: string[] }> {
  if (typeof scripting?.registerContentScripts !== "function") {
    return { supported: false, registered: [] };
  }
  const patterns = normalizeGrantOrigins(origins, staticPatterns);
  if (patterns.length === 0) return { supported: true, registered: [] };

  const entries = patterns.map(pattern => ({
    id: dynamicScriptId(pattern),
    matches: [pattern],
    js: ["content-boot.js"],
    runAt: "document_idle" as const,
    allFrames: true,
    persistAcrossSessions: true,
  }));

  let existingIds = new Set<string>();
  if (typeof scripting.getRegisteredContentScripts === "function") {
    try {
      const existing = await scripting.getRegisteredContentScripts({ ids: entries.map(e => e.id) });
      existingIds = new Set(existing.map(s => s.id));
    } catch {
      // Continue and attempt registration.
    }
  }
  const toRegister = entries.filter(e => !existingIds.has(e.id));
  if (toRegister.length === 0) return { supported: true, registered: [] };
  await scripting.registerContentScripts(toRegister);
  return { supported: true, registered: toRegister.map(e => e.id) };
}

/**
 * Unregister dynamic `content-boot.js` scripts for revoked origins.
 * Feature-checked for Safari WebExtension compatibility.
 */
export async function syncRemovedHostPermissions(
  scripting: DynamicScriptingApi | undefined,
  origins: readonly string[] | undefined,
): Promise<{ supported: boolean; unregistered: string[] }> {
  if (typeof scripting?.unregisterContentScripts !== "function") {
    return { supported: false, unregistered: [] };
  }
  const patterns = normalizeGrantOrigins(origins);
  if (patterns.length === 0) return { supported: true, unregistered: [] };

  let ids = patterns.map(dynamicScriptId);
  if (typeof scripting.getRegisteredContentScripts === "function") {
    try {
      const existing = await scripting.getRegisteredContentScripts({ ids });
      const present = new Set(existing.map(s => s.id));
      ids = ids.filter(id => present.has(id));
    } catch {
      // Fall through and attempt unregister directly.
    }
  }
  if (ids.length === 0) return { supported: true, unregistered: [] };
  await scripting.unregisterContentScripts({ ids });
  return { supported: true, unregistered: ids };
}

// Human-readable host name for a match pattern (`https://host/*` -> `host`).
export function hostLabel(pattern: string): string {
  try {
    return new URL(pattern.endsWith("/*") ? pattern.slice(0, -2) : pattern).hostname;
  } catch {
    return pattern;
  }
}

/** Build the popup prompt copy for requesting runtime access to the site and/or embedded iframes. */
export function formatHostGrantPrompt(
  topPattern: string | null,
  iframePatterns: readonly string[],
): { text: string; button: string } {
  const embedHosts = iframePatterns.map(hostLabel);
  if (topPattern && embedHosts.length > 0) {
    const shown = embedHosts.slice(0, 2).join(", ") + (embedHosts.length > 2 ? ` +${embedHosts.length - 2}` : "");
    return {
      text: `Enable Vani on ${hostLabel(topPattern)} and embedded form (${shown}) to scan and fill without reloading.`,
      button: "Enable site & embed",
    };
  }
  if (embedHosts.length > 0) {
    const shown = embedHosts.slice(0, 2).join(", ") + (embedHosts.length > 2 ? ` +${embedHosts.length - 2}` : "");
    return {
      text: `Embedded form on ${shown} needs permission before Vani can scan and fill it.`,
      button: "Enable embedded form",
    };
  }
  if (topPattern) {
    return {
      text: `Enable Vani on ${hostLabel(topPattern)} so forms scan automatically on future visits.`,
      button: "Enable on this site",
    };
  }
  return { text: "", button: "Enable on this site" };
}
