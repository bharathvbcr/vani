// Optional host permissions and dynamic content script registration.
// Never stores granted host lists outside browser permission APIs: chrome.permissions.getAll()
// is the single source of truth, so revoking access in browser settings never drifts.
import { createLock } from "./guards";

export const DYNAMIC_SCRIPT_PREFIX = "vani-host-";

/** Exact hosts covered by static content_scripts.matches in static/manifest.json. */
const STATIC_EXACT_HOSTS = new Set([
  "boards.greenhouse.io",
  "job-boards.greenhouse.io",
  "jobs.lever.co",
  "jobs.eu.lever.co",
  "jobs.ashbyhq.com",
  "jobs.smartrecruiters.com",
  "apply.workable.com",
  "jobs.jobvite.com",
]);

/** Wildcard host suffixes covered by static content_scripts.matches in static/manifest.json. */
const STATIC_SUFFIX_HOSTS = [
  ".myworkdayjobs.com",
  ".myworkdaysite.com",
  ".icims.com",
  ".bamboohr.com",
];

/** Optional ATS hosts explicitly listed in manifest optional_host_permissions. */
const OPTIONAL_ATS_EXACT_HOSTS = new Set([
  "boards.eu.greenhouse.io",
  "job-boards.eu.greenhouse.io",
]);

const OPTIONAL_ATS_SUFFIX_HOSTS = [
  ".successfactors.com",
  ".successfactors.eu",
  ".sapsf.com",
  ".sapsf.eu",
];

const WILDCARD_ORIGIN_RE = /^https:\/\/\*\.([a-z0-9-]+(?:\.[a-z0-9-]+)+)\/\*$/i;

function cleanHost(host: string): string {
  return host.trim().toLowerCase().replace(/\.$/, "");
}

/** Whether a hostname is already covered by static manifest.json content_scripts.matches. */
export function isStaticManifestHost(host: string): boolean {
  const h = cleanHost(host);
  if (!h) return false;
  if (STATIC_EXACT_HOSTS.has(h)) return true;
  return STATIC_SUFFIX_HOSTS.some(s => h.endsWith(s) && h.length > s.length);
}

/** Whether a hostname is a known optional ATS host (SuccessFactors or EU Greenhouse). */
export function isOptionalATSHost(host: string): boolean {
  const h = cleanHost(host);
  if (!h) return false;
  if (OPTIONAL_ATS_EXACT_HOSTS.has(h)) return true;
  return OPTIONAL_ATS_SUFFIX_HOSTS.some(s => h === s.slice(1) || (h.endsWith(s) && h.length > s.length));
}

// Convert an https:// URL (or https://host/* pattern) to its canonical origin match pattern
// `https://<hostname>/*`, or null if not a valid HTTPS URL.
export function originPattern(raw: string | undefined): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  let u: URL;
  try {
    u = new URL(trimmed.endsWith("/*") ? trimmed.slice(0, -1) : trimmed);
  } catch {
    return null;
  }
  if (u.protocol !== "https:") return null;
  const host = cleanHost(u.hostname);
  if (!host || host === "*") return null;
  return `https://${host}/*`;
}

// Normalize a granted HTTPS host pattern from chrome.permissions.getAll().
// Accepts exact `https://host/*` (or https URLs) and scoped wildcards like
// `https://*.successfactors.com/*`. Rejects blanket `https://*/*` and non-HTTPS origins.
export function normalizeHostPattern(raw: string | undefined): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.toLowerCase() === "https://*/*") return null;
  const wc = WILDCARD_ORIGIN_RE.exec(trimmed);
  if (wc) return `https://*.${wc[1]!.toLowerCase()}/*`;
  return originPattern(trimmed);
}

/** Whether a URL or host pattern is already covered by static manifest.json matches. */
export function isStaticMatch(urlOrPattern: string | undefined): boolean {
  if (typeof urlOrPattern !== "string") return false;
  const wc = WILDCARD_ORIGIN_RE.exec(urlOrPattern.trim());
  if (wc) {
    const base = `.${wc[1]!.toLowerCase()}`;
    return STATIC_SUFFIX_HOSTS.includes(base);
  }
  const pat = originPattern(urlOrPattern);
  if (!pat) return false;
  const host = pat.slice("https://".length, -2);
  return isStaticManifestHost(host);
}

/** Deterministic, collision-free dynamic content script id for a normalized host pattern. */
export function scriptIdForPattern(pattern: string): string {
  const hostPart = pattern
    .replace(/^https:\/\//i, "")
    .replace(/\/\*$/, "")
    .toLowerCase()
    .replace(/^\*\./, "wildcard.");
  return `${DYNAMIC_SCRIPT_PREFIX}${hostPart}`;
}

/**
 * Collect the deduplicated HTTPS origin patterns to request for a tab and any detected
 * optional ATS iframes (e.g. a white-label career domain embedding SuccessFactors or EU Greenhouse).
 */
export function collectCandidateOrigins(tabUrl: string | undefined, frameUrls: readonly string[] = []): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const add = (raw: string | undefined, requireOptionalATS: boolean): void => {
    const pat = originPattern(raw);
    if (!pat || isStaticMatch(pat) || seen.has(pat)) return;
    if (requireOptionalATS) {
      const host = pat.slice("https://".length, -2);
      if (!isOptionalATSHost(host)) return;
    }
    seen.add(pat);
    out.push(pat);
  };
  add(tabUrl, false);
  for (const f of frameUrls) add(f, true);
  return out;
}

export interface HostPermissionsAPI {
  getAll(): Promise<{ permissions?: string[]; origins?: string[] }>;
}

export interface DynamicScriptingAPI {
  registerContentScripts(scripts: chrome.scripting.RegisteredContentScript[]): Promise<void>;
  getRegisteredContentScripts(filter?: { ids?: string[] }): Promise<chrome.scripting.RegisteredContentScript[]>;
  unregisterContentScripts(filter?: { ids?: string[] }): Promise<void>;
}

export interface HostScriptSyncResult {
  supported: boolean;
  registered: string[];
  unregistered: string[];
  error?: string;
}

export interface HostScriptManager {
  readonly supported: boolean;
  sync(): Promise<HostScriptSyncResult>;
}

function sameScript(
  existing: chrome.scripting.RegisteredContentScript,
  pattern: string,
): boolean {
  return (
    Array.isArray(existing.matches) &&
    existing.matches.length === 1 &&
    existing.matches[0] === pattern &&
    Array.isArray(existing.js) &&
    existing.js.length === 1 &&
    existing.js[0] === "content.js" &&
    existing.allFrames === true &&
    existing.runAt === "document_idle" &&
    existing.persistAcrossSessions === true
  );
}

/**
 * Capability check for dynamic content script registration. Safari Web Extensions
 * have limited support for scripting.registerContentScripts and optional_host_permissions.
 */
export function hasDynamicRegistration(
  perms: { getAll?: unknown } | undefined,
  scripting: {
    registerContentScripts?: unknown;
    getRegisteredContentScripts?: unknown;
    unregisterContentScripts?: unknown;
  } | undefined,
): boolean {
  return (
    typeof perms?.getAll === "function" &&
    typeof scripting?.registerContentScripts === "function" &&
    typeof scripting?.getRegisteredContentScripts === "function" &&
    typeof scripting?.unregisterContentScripts === "function"
  );
}

/**
 * Reconciles browser-granted optional host permissions with persistent dynamic content scripts.
 * Always reads chrome.permissions.getAll() rather than storing granted hosts separately.
 */
export function createHostScriptManager(deps: {
  permissions?: HostPermissionsAPI;
  scripting?: Partial<DynamicScriptingAPI>;
}): HostScriptManager {
  const supported = hasDynamicRegistration(deps.permissions, deps.scripting);
  const locked = createLock();

  return {
    supported,
    sync(): Promise<HostScriptSyncResult> {
      return locked(async () => {
        if (!supported || !deps.permissions || !deps.scripting?.getRegisteredContentScripts || !deps.scripting?.registerContentScripts || !deps.scripting?.unregisterContentScripts) {
          return { supported: false, registered: [], unregistered: [] };
        }
        try {
          const all = await deps.permissions.getAll();
          const origins = Array.isArray(all?.origins) ? all.origins : [];
          const desired = new Map<string, string>();
          for (const raw of origins) {
            const pat = normalizeHostPattern(raw);
            if (!pat || isStaticMatch(pat)) continue;
            desired.set(scriptIdForPattern(pat), pat);
          }

          const existingAll = await deps.scripting.getRegisteredContentScripts();
          const existingOwned = new Map<string, chrome.scripting.RegisteredContentScript>();
          for (const s of existingAll) {
            if (typeof s.id === "string" && s.id.startsWith(DYNAMIC_SCRIPT_PREFIX)) {
              existingOwned.set(s.id, s);
            }
          }

          const toUnregister: string[] = [];
          for (const [id, script] of existingOwned) {
            const want = desired.get(id);
            if (!want || !sameScript(script, want)) {
              toUnregister.push(id);
            }
          }

          const toRegister: chrome.scripting.RegisteredContentScript[] = [];
          for (const [id, pattern] of desired) {
            const cur = existingOwned.get(id);
            if (!cur || !sameScript(cur, pattern)) {
              toRegister.push({
                id,
                matches: [pattern],
                js: ["content.js"],
                allFrames: true,
                runAt: "document_idle",
                persistAcrossSessions: true,
              });
            }
          }

          if (toUnregister.length > 0) {
            await deps.scripting.unregisterContentScripts({ ids: toUnregister });
          }
          if (toRegister.length > 0) {
            await deps.scripting.registerContentScripts(toRegister);
          }

          return {
            supported: true,
            registered: toRegister.map(s => s.id),
            unregistered: toUnregister,
          };
        } catch (e) {
          return {
            supported: false,
            registered: [],
            unregistered: [],
            error: e instanceof Error ? e.message : String(e),
          };
        }
      });
    },
  };
}
