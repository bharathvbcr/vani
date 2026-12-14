// Non-sensitive outbound AI call telemetry log stored locally in chrome.storage.local.
// Strictly records only timestamp, provider name, action type, and source — never prompt
// text, question labels, page URLs, or saved answer values.
import { isRecord } from "./guards";
import type { LocalArea } from "./store";

export const AI_ACTIVITY_KEY = "vaniAiActivityLog";
export const MAX_AI_ACTIVITY_ENTRIES = 50;
export const PRIVACY_POLICY_URL = "https://bharath.vbcr.dev/vani/privacy";

export const AI_ACTIONS = ["draft", "suggest", "review", "resume", "cover"] as const;
export type AiAction = (typeof AI_ACTIONS)[number];

export interface AiActivityEntry {
  at: string;
  provider: string;
  action: AiAction;
  source: "extension" | "mac-app";
}

const VALID_ACTIONS = new Set<string>(AI_ACTIONS);
const PROVIDER_SAFE_RE = /^[a-z0-9._:/ -]{1,64}$/i;

/** Sanitize a provider label so arbitrary untrusted text or prompts can never enter the log. */
export function sanitizeProviderName(raw: unknown): string {
  if (typeof raw !== "string") return "default";
  const trimmed = raw.trim();
  if (!trimmed) return "default";
  if (!PROVIDER_SAFE_RE.test(trimmed)) return "custom";
  return trimmed;
}

export function isAiAction(raw: unknown): raw is AiAction {
  return typeof raw === "string" && VALID_ACTIONS.has(raw);
}

/** Validate and strip any unknown fields so only non-sensitive metadata is kept. */
export function sanitizeAiActivityEntry(raw: unknown): AiActivityEntry | null {
  if (!isRecord(raw)) return null;
  if (typeof raw.at !== "string" || raw.at.length === 0 || raw.at.length > 40) return null;
  if (!isAiAction(raw.action)) return null;
  const source = raw.source === "mac-app" ? "mac-app" : "extension";
  return {
    at: raw.at,
    provider: sanitizeProviderName(raw.provider),
    action: raw.action,
    source,
  };
}

function defaultLocalArea(): LocalArea | undefined {
  if (typeof chrome === "undefined" || !chrome.storage?.local) return undefined;
  return {
    get: k => chrome.storage.local.get(k),
    set: i => chrome.storage.local.set(i),
    remove: k => chrome.storage.local.remove(k),
  };
}

export async function readAiActivity(local: LocalArea | undefined = defaultLocalArea()): Promise<AiActivityEntry[]> {
  if (!local) return [];
  try {
    const raw = (await local.get(AI_ACTIVITY_KEY))[AI_ACTIVITY_KEY];
    if (!Array.isArray(raw)) return [];
    const out: AiActivityEntry[] = [];
    for (const item of raw) {
      const clean = sanitizeAiActivityEntry(item);
      if (clean) out.push(clean);
      if (out.length >= MAX_AI_ACTIVITY_ENTRIES) break;
    }
    return out;
  } catch {
    return [];
  }
}

export async function recordAiActivity(
  entry: { provider?: unknown; action: AiAction; source?: "extension" | "mac-app"; at?: string },
  local: LocalArea | undefined = defaultLocalArea(),
): Promise<AiActivityEntry | null> {
  if (!local) return null;
  const clean: AiActivityEntry = {
    at: typeof entry.at === "string" && entry.at.length > 0 && entry.at.length <= 40 ? entry.at : new Date().toISOString(),
    provider: sanitizeProviderName(entry.provider),
    action: entry.action,
    source: entry.source === "mac-app" ? "mac-app" : "extension",
  };
  try {
    const existing = await readAiActivity(local);
    const next = [clean, ...existing].slice(0, MAX_AI_ACTIVITY_ENTRIES);
    await local.set({ [AI_ACTIVITY_KEY]: next });
    return clean;
  } catch {
    return null;
  }
}

export async function clearAiActivity(local: LocalArea | undefined = defaultLocalArea()): Promise<void> {
  if (!local) return;
  try {
    await local.remove(AI_ACTIVITY_KEY);
  } catch {
    /* ignore storage errors */
  }
}
