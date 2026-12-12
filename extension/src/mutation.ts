// Pure mutation reply parser and failure formatter for popup -> background writes.
// Background message handlers catch rejections and send `{ error }` rather than rejecting
// chrome.runtime.sendMessage (background.ts), so callers must inspect the reply explicitly.
import { isRecord } from "./guards";
import { type FriendlyError, friendlyError } from "./home";

export const DEFAULT_MUTATION_ERROR = "Could not save your change. Try again.";

export type MutationResult<T> =
  | { ok: true; data: T }
  | { ok: false; error: FriendlyError; raw: string };

function rawOf(x: unknown): string {
  try {
    if (x instanceof Error) return x.message;
    if (typeof x === "string") return x;
    if (isRecord(x) && typeof x.message === "string") return x.message;
    return x == null ? "" : String(x);
  } catch {
    return "";
  }
}

/**
 * Parse a reply from chrome.runtime.sendMessage for a mutating request.
 * Treats missing/non-object replies, any `error` field, or `ok: false` as a typed failure.
 */
export function parseMutationReply<T = { ok?: boolean }>(
  reply: unknown,
  fallback = DEFAULT_MUTATION_ERROR,
): MutationResult<T> {
  if (!isRecord(reply)) {
    const raw = reply === undefined || reply === null ? "no reply from background" : rawOf(reply);
    return { ok: false, error: friendlyError(raw, fallback), raw };
  }
  if ("error" in reply && reply.error !== undefined && reply.error !== null && reply.error !== false) {
    const raw = rawOf(reply.error);
    return { ok: false, error: friendlyError(raw, fallback), raw };
  }
  if (reply.ok === false) {
    return { ok: false, error: friendlyError("", fallback), raw: "" };
  }
  return { ok: true, data: reply as T };
}

/**
 * Execute an async mutation call (e.g. chrome.runtime.sendMessage) and normalize both
 * rejected promises and error-shaped replies into a typed MutationResult.
 */
export async function runMutation<T = { ok?: boolean }>(
  call: () => Promise<unknown>,
  fallback = DEFAULT_MUTATION_ERROR,
): Promise<MutationResult<T>> {
  try {
    const reply = await call();
    return parseMutationReply<T>(reply, fallback);
  } catch (err) {
    const raw = rawOf(err);
    return { ok: false, error: friendlyError(err, fallback), raw };
  }
}
