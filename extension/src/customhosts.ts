// Opt-in dynamic host permission and content-boot.js registration for custom career and SSO origins.
import { isStaticHostOrigin } from "./hostregistry";

export const DYNAMIC_SCRIPT_PREFIX = "vani-host-";
export const DYNAMIC_BOOT_SCRIPT = "content-boot.js";

export interface CustomOriginInfo {
  /** Normalized HTTPS origin, e.g. `https://careers.acme.com`. */
  origin: string;
  /** Lowercased hostname, e.g. `careers.acme.com`. */
  host: string;
  /** Chrome/Safari match pattern, e.g. `https://careers.acme.com/*`. */
  pattern: string;
}

/**
 * Parse and validate an HTTPS URL, origin, or exact-origin match pattern (`https://host/*`).
 * Rejects non-HTTPS schemes, wildcards, empty hostnames, and malformed URLs.
 */
export function normalizeCustomOrigin(input: string): CustomOriginInfo | null {
  const raw = input.trim();
  if (!raw) return null;
  const candidate = raw.endsWith("/*") ? raw.slice(0, -1) : raw;
  let u: URL;
  try {
    u = new URL(candidate);
  } catch {
    return null;
  }
  if (u.protocol !== "https:") return null;
  const host = u.hostname.toLowerCase().replace(/\.$/, "");
  if (!host || host.includes("*")) return null;
  if (!u.origin || u.origin === "null") return null;
  const origin = u.port ? `https://${host}:${u.port}` : `https://${host}`;
  return { origin, host, pattern: `${origin}/*` };
}

/** Deterministic ASCII content-script ID for an exact HTTPS origin or pattern. */
export function dynamicScriptId(originOrPattern: string): string {
  const info = normalizeCustomOrigin(originOrPattern);
  if (!info) throw new Error(`Invalid custom origin: ${originOrPattern}`);
  return `${DYNAMIC_SCRIPT_PREFIX}${info.origin.slice("https://".length).replace(/:/g, "_")}`;
}

/** True when `originOrUrl` is a valid HTTPS origin not already covered by static manifest host permissions. */
export function isCustomOriginEligible(originOrUrl: string): CustomOriginInfo | null {
  const info = normalizeCustomOrigin(originOrUrl);
  if (!info) return null;
  if (isStaticHostOrigin(info.origin)) return null;
  return info;
}

/** Check whether the browser already holds host permission for `originOrPattern`. */
export async function hasCustomOriginPermission(originOrPattern: string): Promise<boolean> {
  const info = normalizeCustomOrigin(originOrPattern);
  if (!info || typeof chrome === "undefined" || typeof chrome.permissions?.contains !== "function") {
    return false;
  }
  return chrome.permissions.contains({ origins: [info.pattern] });
}

/** Return sorted, deduplicated custom HTTPS origin patterns currently granted in the browser (excluding static hosts). */
export async function listGrantedCustomOrigins(): Promise<string[]> {
  if (typeof chrome === "undefined" || typeof chrome.permissions?.getAll !== "function") {
    return [];
  }
  const all = await chrome.permissions.getAll();
  const origins = Array.isArray(all?.origins) ? all.origins : [];
  const seen = new Set<string>();
  for (const raw of origins) {
    if (typeof raw !== "string") continue;
    const info = isCustomOriginEligible(raw);
    if (info) seen.add(info.pattern);
  }
  return [...seen].sort();
}

function scriptMatchesSpec(
  script: chrome.scripting.RegisteredContentScript,
  pattern: string,
): boolean {
  return (
    Array.isArray(script.matches) &&
    script.matches.length === 1 &&
    script.matches[0] === pattern &&
    Array.isArray(script.js) &&
    script.js.length === 1 &&
    script.js[0] === DYNAMIC_BOOT_SCRIPT &&
    script.runAt === "document_idle" &&
    script.allFrames === true &&
    script.persistAcrossSessions === true
  );
}

function buildDynamicScript(pattern: string): chrome.scripting.RegisteredContentScript {
  return {
    id: dynamicScriptId(pattern),
    matches: [pattern],
    js: [DYNAMIC_BOOT_SCRIPT],
    runAt: "document_idle",
    allFrames: true,
    persistAcrossSessions: true,
  };
}

/** Register `content-boot.js` dynamically for an already-granted custom origin pattern (idempotent). */
export async function registerCustomOriginScript(originOrPattern: string): Promise<void> {
  const info = isCustomOriginEligible(originOrPattern);
  if (!info) throw new Error(`Origin is not eligible for dynamic registration: ${originOrPattern}`);
  if (typeof chrome === "undefined" || typeof chrome.scripting?.registerContentScripts !== "function") {
    throw new Error("Dynamic content script registration is unavailable in this browser.");
  }
  const id = dynamicScriptId(info.pattern);
  const existing = typeof chrome.scripting.getRegisteredContentScripts === "function"
    ? await chrome.scripting.getRegisteredContentScripts({ ids: [id] }).catch(() => [])
    : [];
  const current = existing.find(s => s.id === id);
  if (current && scriptMatchesSpec(current, info.pattern)) return;
  if (current && typeof chrome.scripting.unregisterContentScripts === "function") {
    await chrome.scripting.unregisterContentScripts({ ids: [id] }).catch(() => undefined);
  }
  await chrome.scripting.registerContentScripts([buildDynamicScript(info.pattern)]);
}

/**
 * Request persistent host permission for a custom HTTPS origin (MUST be called inside a direct user gesture)
 * and register `content-boot.js` dynamically if granted.
 */
export async function requestAndRegisterCustomOrigin(
  originOrPattern: string,
): Promise<{ granted: boolean; registered: boolean; pattern: string }> {
  const info = isCustomOriginEligible(originOrPattern);
  if (!info) throw new Error(`Origin is not eligible for opt-in permission: ${originOrPattern}`);
  if (typeof chrome === "undefined" || typeof chrome.permissions?.request !== "function") {
    throw new Error("Optional host permissions are unavailable in this browser.");
  }
  const granted = await chrome.permissions.request({ origins: [info.pattern] });
  if (!granted) return { granted: false, registered: false, pattern: info.pattern };
  await registerCustomOriginScript(info.pattern);
  return { granted: true, registered: true, pattern: info.pattern };
}

/** Unregister the dynamic `content-boot.js` script and remove browser host permission for `originOrPattern`. */
export async function revokeCustomOrigin(originOrPattern: string): Promise<boolean> {
  const info = normalizeCustomOrigin(originOrPattern);
  if (!info) return false;
  const id = dynamicScriptId(info.pattern);
  if (typeof chrome !== "undefined" && typeof chrome.scripting?.unregisterContentScripts === "function") {
    await chrome.scripting.unregisterContentScripts({ ids: [id] }).catch(() => undefined);
  }
  if (typeof chrome === "undefined" || typeof chrome.permissions?.remove !== "function") {
    return false;
  }
  return chrome.permissions.remove({ origins: [info.pattern] });
}

/**
 * Reconcile registered `vani-host-*` content scripts against currently granted custom origins.
 * Unregisters any dynamic script whose origin permission was revoked (e.g. via browser settings)
 * and registers any granted custom origin missing a dynamic script.
 */
export async function reconcileDynamicHostScripts(): Promise<{ registered: string[]; unregistered: string[] }> {
  const registered: string[] = [];
  const unregistered: string[] = [];
  if (
    typeof chrome === "undefined" ||
    typeof chrome.permissions?.getAll !== "function" ||
    typeof chrome.scripting?.getRegisteredContentScripts !== "function" ||
    typeof chrome.scripting?.registerContentScripts !== "function" ||
    typeof chrome.scripting?.unregisterContentScripts !== "function"
  ) {
    return { registered, unregistered };
  }

  const grantedPatterns = await listGrantedCustomOrigins();
  const expectedById = new Map<string, string>();
  for (const pattern of grantedPatterns) {
    expectedById.set(dynamicScriptId(pattern), pattern);
  }

  const existing = await chrome.scripting.getRegisteredContentScripts();
  const managed = existing.filter(s => typeof s.id === "string" && s.id.startsWith(DYNAMIC_SCRIPT_PREFIX));
  const validIds = new Set<string>();
  const staleIds: string[] = [];

  for (const s of managed) {
    const expectedPattern = expectedById.get(s.id);
    if (expectedPattern && scriptMatchesSpec(s, expectedPattern)) {
      validIds.add(s.id);
    } else {
      staleIds.push(s.id);
    }
  }

  if (staleIds.length > 0) {
    await chrome.scripting.unregisterContentScripts({ ids: staleIds });
    unregistered.push(...staleIds);
  }

  for (const [id, pattern] of expectedById) {
    if (validIds.has(id)) continue;
    try {
      await chrome.scripting.registerContentScripts([buildDynamicScript(pattern)]);
      registered.push(pattern);
    } catch {
      // One invalid or transiently unavailable origin must not block reconciling the rest.
    }
  }

  return { registered, unregistered };
}
