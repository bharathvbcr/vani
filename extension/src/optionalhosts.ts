// On-demand optional host permissions and dynamic content-script registration
// for unlisted custom career domains and embedded cross-origin ATS iframes.
import { unreadSite } from "./jobsites";

export const MAX_DYNAMIC_ORIGINS = 64;
export const MAX_BLOCKED_FRAMES = 16;
export const DYNAMIC_SCRIPT_ID_PREFIX = "vani-opt-";

export interface BlockedFrame {
  /** Exact HTTPS origin (e.g. "https://apply.custom-ats.example"). */
  origin: string;
  /** Bounded HTTPS iframe src URL, used for the "Open form in new tab" fallback. */
  src: string;
  /** Lowercase hostname of the iframe origin. */
  host: string;
}

function iframeVisible(el: Element): boolean {
  if (el.hasAttribute("hidden") || el.getAttribute("aria-hidden") === "true") return false;
  const styleAttr = (el.getAttribute("style") ?? "").toLowerCase();
  if (/display\s*:\s*none|visibility\s*:\s*hidden/.test(styleAttr)) return false;
  if (typeof getComputedStyle === "function") {
    try {
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden" || cs.opacity === "0") return false;
    } catch { /* ignore in mock DOM */ }
  }
  const attrW = el.getAttribute("width");
  const attrH = el.getAttribute("height");
  if ((attrW !== null && /^\d+$/.test(attrW.trim()) && Number(attrW) <= 2) ||
      (attrH !== null && /^\d+$/.test(attrH.trim()) && Number(attrH) <= 2)) {
    return false;
  }
  if (typeof el.getBoundingClientRect === "function") {
    try {
      const r = el.getBoundingClientRect();
      if (r && (r.width > 0 || r.height > 0)) {
        return r.width >= 10 && r.height >= 10;
      }
      const docEl = el.ownerDocument?.documentElement;
      if (docEl && typeof docEl.getBoundingClientRect === "function") {
        const dr = docEl.getBoundingClientRect();
        if (dr && dr.width > 0) return false;
      }
    } catch { /* ignore in mock DOM */ }
  }
  return true;
}

/**
 * Find visible cross-origin HTTPS `iframe[src]` elements across scanned roots.
 * Ignores same-origin frames, non-HTTPS schemes, hidden/tracking iframes, and unread sites.
 */
export function collectCrossOriginIframes(
  roots: readonly ParentNode[],
  pageOrigin: string,
  baseHref?: string,
): BlockedFrame[] {
  const out: BlockedFrame[] = [];
  const seen = new Set<string>();
  const base = baseHref ?? (pageOrigin && pageOrigin !== "null" ? pageOrigin : "https://example.com");
  for (const root of roots) {
    if (out.length >= MAX_BLOCKED_FRAMES) break;
    if (!root || typeof root.querySelectorAll !== "function") continue;
    for (const el of Array.from(root.querySelectorAll("iframe[src]"))) {
      if (out.length >= MAX_BLOCKED_FRAMES) break;
      const rawSrc = el.getAttribute("src")?.trim();
      if (!rawSrc || rawSrc.length > 2048) continue;
      let u: URL;
      try {
        u = new URL(rawSrc, base);
      } catch {
        continue;
      }
      if (u.protocol !== "https:") continue;
      if (pageOrigin && u.origin === pageOrigin) continue;
      const norm = normalizeOptionalOrigin(u.origin);
      if (!norm.ok) continue;
      if (seen.has(norm.origin)) continue;
      if (!iframeVisible(el)) continue;
      seen.add(norm.origin);
      out.push({ origin: norm.origin, src: u.href.slice(0, 2048), host: norm.host });
    }
  }
  return out;
}

export type OptionalOriginResult =
  | { ok: true; origin: string; host: string; pattern: string }
  | { ok: false; error: string };

/**
 * Validate and normalize an origin for optional host permissions.
 * Accepts only exact HTTPS origins, refuses wildcards and unread job sites (Glassdoor, Naukri).
 */
export function normalizeOptionalOrigin(raw: string): OptionalOriginResult {
  if (typeof raw !== "string") return { ok: false, error: "Invalid site origin." };
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 256 || trimmed.includes("*")) {
    return { ok: false, error: "Only exact HTTPS origins are supported." };
  }
  let u: URL;
  try {
    u = new URL(trimmed);
  } catch {
    return { ok: false, error: "Invalid site URL." };
  }
  if (u.protocol !== "https:") {
    return { ok: false, error: "Optional host permissions require HTTPS." };
  }
  const host = u.hostname.toLowerCase().replace(/\.$/, "");
  if (!host || host.length > 253 || host.includes("*")) {
    return { ok: false, error: "Invalid hostname." };
  }
  const unread = unreadSite(host);
  if (unread) {
    return { ok: false, error: `Vani does not request host access for ${unread.name}.` };
  }
  return { ok: true, origin: u.origin, host, pattern: `${u.origin}/*` };
}

/** Deterministic ID for a dynamic content script registered for `origin`. */
export function dynamicScriptId(origin: string): string {
  const u = new URL(origin);
  return `${DYNAMIC_SCRIPT_ID_PREFIX}${u.host.toLowerCase().replace(/[^a-z0-9.-]/g, "_")}`;
}

/** Whether `host` is already matched by one of the static manifest host_permissions patterns. */
export function matchesHostPattern(host: string, pattern: string): boolean {
  const m = /^https:\/\/(\*\.)?([^/*]+)\/\*$/.exec(pattern.trim());
  if (!m) return false;
  const h = host.toLowerCase().replace(/\.$/, "");
  const base = m[2]!.toLowerCase();
  return m[1] ? (h === base || h.endsWith("." + base)) : h === base;
}

function originFromPattern(pattern: string): string | null {
  if (!pattern.endsWith("/*")) return null;
  const norm = normalizeOptionalOrigin(pattern.slice(0, -2));
  return norm.ok ? norm.origin : null;
}

/** List user-granted origins that currently have a dynamic content script registered. */
export async function listOptionalHosts(): Promise<string[]> {
  const scripting = typeof chrome !== "undefined" ? chrome.scripting : undefined;
  const perms = typeof chrome !== "undefined" ? chrome.permissions : undefined;
  if (typeof scripting?.getRegisteredContentScripts !== "function") return [];
  const scripts = await scripting.getRegisteredContentScripts().catch(() => []);
  let grantedSet: Set<string> | null = null;
  if (typeof perms?.getAll === "function") {
    const all = await perms.getAll().catch(() => null);
    if (all && Array.isArray(all.origins)) grantedSet = new Set(all.origins);
  }
  const origins = new Set<string>();
  for (const s of scripts) {
    if (!s.id.startsWith(DYNAMIC_SCRIPT_ID_PREFIX) || !Array.isArray(s.matches)) continue;
    for (const pat of s.matches) {
      if (grantedSet !== null && !grantedSet.has(pat)) continue;
      const o = originFromPattern(pat);
      if (o) origins.add(o);
    }
  }
  return [...origins].sort();
}

export interface RegisterOptionalHostReply {
  ok: boolean;
  origin?: string;
  registered?: boolean;
  error?: string;
}

/** Register a persistent dynamic `content-boot.js` rule for a user-approved HTTPS origin. */
export async function registerOptionalHost(rawOrigin: string): Promise<RegisterOptionalHostReply> {
  const norm = normalizeOptionalOrigin(rawOrigin);
  if (!norm.ok) return { ok: false, error: norm.error };

  const perms = typeof chrome !== "undefined" ? chrome.permissions : undefined;
  if (typeof perms?.contains === "function") {
    const has = await perms.contains({ origins: [norm.pattern] }).catch(() => false);
    if (!has) return { ok: false, error: "Host permission has not been granted for this origin." };
  }

  const scripting = typeof chrome !== "undefined" ? chrome.scripting : undefined;
  if (typeof scripting?.registerContentScripts !== "function") {
    return { ok: true, origin: norm.origin, registered: false };
  }

  const id = dynamicScriptId(norm.origin);
  const existing = typeof scripting.getRegisteredContentScripts === "function"
    ? await scripting.getRegisteredContentScripts().catch(() => [])
    : [];
  const ours = existing.filter(s => s.id.startsWith(DYNAMIC_SCRIPT_ID_PREFIX));
  if (ours.some(s => s.id === id)) {
    return { ok: true, origin: norm.origin, registered: true };
  }
  if (ours.length >= MAX_DYNAMIC_ORIGINS) {
    return { ok: false, error: "Too many custom sites enabled. Revoke an unused site in Settings first." };
  }

  await scripting.registerContentScripts([{
    id,
    matches: [norm.pattern],
    js: ["content-boot.js"],
    runAt: "document_idle",
    allFrames: true,
    persistAcrossSessions: true,
  }]);
  return { ok: true, origin: norm.origin, registered: true };
}

export interface RevokeOptionalHostReply {
  ok: boolean;
  origin?: string;
  removed?: boolean;
  error?: string;
}

/** Unregister the dynamic content script and remove the optional host permission for `rawOrigin`. */
export async function revokeOptionalHost(rawOrigin: string): Promise<RevokeOptionalHostReply> {
  const norm = normalizeOptionalOrigin(rawOrigin);
  if (!norm.ok) return { ok: false, error: norm.error };

  const scripting = typeof chrome !== "undefined" ? chrome.scripting : undefined;
  if (typeof scripting?.unregisterContentScripts === "function") {
    await scripting.unregisterContentScripts({ ids: [dynamicScriptId(norm.origin)] }).catch(() => undefined);
  }

  const perms = typeof chrome !== "undefined" ? chrome.permissions : undefined;
  let removed = false;
  if (typeof perms?.remove === "function") {
    removed = await perms.remove({ origins: [norm.pattern] }).catch(() => false);
  }
  return { ok: true, origin: norm.origin, removed };
}

export interface RequestAndInjectDeps {
  requestPermission?: (pattern: string) => Promise<boolean>;
  registerHost: (origin: string) => Promise<unknown>;
  injectContent: (tabId: number) => Promise<unknown>;
  rescan: () => Promise<unknown>;
}

export type RequestAndInjectResult =
  | { ok: true; origin: string }
  | { ok: false; fallback: boolean; reason: "invalid" | "unavailable" | "denied" | "inject_failed"; error: string };

/**
 * User-gesture flow: request permission for the exact `https://<origin>/*`, register dynamic boot rule,
 * inject `content.js` into the active tab's frames, and re-run the tab scan.
 */
export async function requestAndInjectOptionalOrigin(
  rawOrigin: string,
  tabId: number,
  deps: RequestAndInjectDeps,
): Promise<RequestAndInjectResult> {
  const norm = normalizeOptionalOrigin(rawOrigin);
  if (!norm.ok) return { ok: false, fallback: false, reason: "invalid", error: norm.error };

  if (typeof deps.requestPermission !== "function") {
    return {
      ok: false,
      fallback: true,
      reason: "unavailable",
      error: "On-demand host permissions are unavailable in this browser. Open the form in a new tab instead.",
    };
  }

  let granted = false;
  try {
    granted = await deps.requestPermission(norm.pattern);
  } catch {
    return {
      ok: false,
      fallback: true,
      reason: "unavailable",
      error: "Could not request host permission in this browser. Open the form in a new tab instead.",
    };
  }

  if (!granted) {
    return {
      ok: false,
      fallback: true,
      reason: "denied",
      error: "Permission was declined. You can open the form in a new tab instead.",
    };
  }

  await deps.registerHost(norm.origin).catch(() => undefined);
  try {
    await deps.injectContent(tabId);
  } catch {
    return {
      ok: false,
      fallback: true,
      reason: "inject_failed",
      error: "Could not inject Vani into the embedded frame. Open the form in a new tab instead.",
    };
  }
  await deps.rescan();
  return { ok: true, origin: norm.origin };
}
