import { type Answer, type Bank, type FieldInfo, type FieldKind, emptyBank, ownAnswer } from "./types";
import { classify } from "./classify";
import { BANK_FULL, BASICS_HOST, MAX_ANSWERS, MAX_VALUE_CHARS, answerKey, hostDisabled, normalizeHost } from "./bankcore";
import { type CaptureResult, MAX_LABELS, MAX_OPTIONS, MAX_SIGNATURES, mergeCapture } from "./bankcapture";
export * from "./bankcore";
export * from "./bankcapture";

/**
 * The disabled list after the owner ticks (`on`) or unticks `host`, compared as hostDisabled does. Unticking removes
 * every entry that matches under normalisation ("Example.com" and "example.com." both go); ticking adds the
 * normalised host only when no entry already matches.
 */
export function withHostDisabled(hosts: readonly string[], host: string, on: boolean): string[] {
  const want = normalizeHost(host);
  const rest = hosts.filter(h => normalizeHost(h) !== want);
  if (!on) return rest;
  return want === "" || rest.length !== hosts.length ? [...hosts] : [...hosts, want];
}

/**
 * Serialized bank cap (safety bound against memory exhaustion).
 * Chunked native-messaging streaming removes the 1 MB message limit.
 */
export const MAX_BANK_BYTES = 50_000_000;

/**
 * Whether `s` is at most `max` UTF-8 bytes. A string's length is in UTF-16 units, and a unit is 1 to 3 bytes (a
 * surrogate pair is 2 units for 4 bytes), so units <= bytes <= 3 * units: the two ends are decided without encoding.
 */
export function utf8Within(s: string, max: number): boolean {
  if (s.length > max) return false;
  if (s.length * 3 <= max) return true;
  return new TextEncoder().encode(s).length <= max;
}

/** UTF-8 size of the bank as it travels (compact JSON). */
export function bankBytes(bank: Bank): number {
  return new TextEncoder().encode(JSON.stringify(bank)).length;
}

/**
 * Combine two banks without losing either side's answers. Per key the later
 * `updatedAt` wins (ISO strings compare lexically; a tie keeps `base`). Keys
 * on one side only are kept, base first, up to MAX_ANSWERS. Settings: base's
 * captureSelfId, and the union of disabled hosts capped at 500.
 */
export function mergeBanks(base: Bank, incoming: Bank): Bank {
  const answers: Record<string, Answer> = {};
  for (const [k, a] of Object.entries(base.answers)) {
    if (Object.keys(answers).length >= MAX_ANSWERS) break;
    answers[k] = a;
  }
  for (const [k, a] of Object.entries(incoming.answers)) {
    const have = ownAnswer(answers, k);
    if (have) {
      if (a.updatedAt > have.updatedAt) answers[k] = a;
    } else if (Object.keys(answers).length < MAX_ANSWERS) {
      answers[k] = a;
    }
  }
  return {
    version: 1,
    answers,
    settings: {
      captureSelfId: base.settings.captureSelfId,
      disabledHosts: [...new Set([...base.settings.disabledHosts, ...incoming.settings.disabledHosts])].slice(0, 500),
    },
  };
}


export interface CaptureDelta {
  upsert: Answer[];
  deleteKeys: string[];
  counts: Omit<CaptureResult, "bank">;
}

/**
 * Computes the minimal delta (upsert and deleteKeys) for granular row-level patching.
 */
export function mergeCaptureDelta(bank: Bank, fields: FieldInfo[], host: string, now: Date, postingKey: string | null = null, submitted = false): CaptureDelta {
  const result = mergeCapture(bank, fields, host, now, postingKey, submitted);
  const upsert: Answer[] = [];
  const deleteKeys: string[] = [];
  for (const [k, a] of Object.entries(result.bank.answers)) {
    if (ownAnswer(bank.answers, k) !== a) {
      upsert.push(a);
    }
  }
  for (const k of Object.keys(bank.answers)) {
    if (!ownAnswer(result.bank.answers, k)) {
      deleteKeys.push(k);
    }
  }
  const { bank: _, ...counts } = result;
  return { upsert, deleteKeys, counts };
}

const KINDS: ReadonlySet<string> = new Set<FieldKind>([
  "text", "email", "tel", "url", "number", "date", "textarea", "select", "radio", "checkbox", "file", "password", "hidden", "other",
]);

function isStrArray(x: unknown, cap: number): x is string[] {
  return Array.isArray(x) && x.length <= cap && x.every(s => typeof s === "string" && s.length <= MAX_VALUE_CHARS);
}

/**
 * Parse an exported bank strictly. Anything malformed is refused whole, never
 * half-imported; a secret-looking answer in the file is dropped (and counted),
 * because a hand-edited export must not smuggle in what capture refuses.
 */
export function parseBank(json: string): { bank: Bank; droppedSecret: number } {
  if (!utf8Within(json, MAX_BANK_BYTES)) throw new Error(`bank file is larger than ${MAX_BANK_BYTES} bytes`);
  const raw: unknown = JSON.parse(json);
  if (!raw || typeof raw !== "object") throw new Error("bank is not an object");
  const r = raw as Record<string, unknown>;
  if (r.version !== 1) throw new Error(`bank version ${String(r.version)}, want 1`);
  const answers = r.answers;
  if (!answers || typeof answers !== "object" || Array.isArray(answers)) throw new Error("bank.answers is not an object");
  const entries = Object.entries(answers as Record<string, unknown>);
  if (entries.length > MAX_ANSWERS) throw new Error(`bank has ${entries.length} answers, max ${MAX_ANSWERS}`);
  const bank = emptyBank();
  const s = r.settings as Record<string, unknown> | undefined;
  if (s && typeof s === "object") {
    bank.settings.captureSelfId = s.captureSelfId === true;
    if (isStrArray(s.disabledHosts, 500)) bank.settings.disabledHosts = s.disabledHosts;
  }
  let droppedSecret = 0;
  for (const [key, v] of entries) {
    const a = v as Record<string, unknown>;
    if (!a || typeof a !== "object" || a.key !== key || typeof key !== "string" || key.length < 2 || key.length > 200) {
      throw new Error(`answer ${JSON.stringify(key).slice(0, 60)} is malformed`);
    }
    // Answers live in a plain object. Assigning "__proto__" would swap its prototype, so that one key is refused
    // (normalizeLabel never produces it). "constructor" and "prototype" are ordinary own keys; readers reach them
    // through ownAnswer, which never answers an absent key with an Object.prototype member.
    if (key === "__proto__") throw new Error(`answer key ${JSON.stringify(key)} is not allowed`);
    if (typeof a.kind !== "string" || !KINDS.has(a.kind)) throw new Error(`answer ${key}: unknown kind`);
    if (!isStrArray(a.value, MAX_OPTIONS) || !isStrArray(a.labels, MAX_LABELS) || !isStrArray(a.signatures, MAX_SIGNATURES)) {
      throw new Error(`answer ${key}: value, labels or signatures malformed`);
    }
    const sens = classify({ kind: a.kind as FieldKind, label: [key, ...(a.labels as string[])].join(" "), name: "", autocomplete: "" });
    if (sens === "secret") { droppedSecret++; continue; }
    bank.answers[key] = {
      key,
      labels: a.labels as string[],
      kind: a.kind as FieldKind,
      value: a.value as string[],
      sensitivity: sens,
      signatures: a.signatures as string[],
      uses: Number.isSafeInteger(a.uses) && (a.uses as number) >= 0 ? (a.uses as number) : 0,
      fills: Number.isSafeInteger(a.fills) && (a.fills as number) >= 0 ? (a.fills as number) : 0,
      updatedAt: typeof a.updatedAt === "string" ? a.updatedAt.slice(0, 40) : new Date(0).toISOString(),
      review: a.review === true,
      ...(typeof a.postingKey === "string" && a.postingKey.length > 0 && a.postingKey.length <= 2048 && !/[\u0000-\u001f]/.test(a.postingKey) ? { postingKey: a.postingKey } : {}),
    };
  }
  const bytes = bankBytes(bank);
  if (bytes > MAX_BANK_BYTES) throw new Error(`bank is ${bytes} bytes, max ${MAX_BANK_BYTES}`);
  return { bank, droppedSecret };
}

export function exportBank(bank: Bank): string {
  return JSON.stringify(bank, null, 2);
}
