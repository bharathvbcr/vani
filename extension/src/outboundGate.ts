// Single browser-to-native trust-boundary gate for all LLM-backed outbound calls:
// direct `draft`, `jobStart` (`draft`, `suggest`, `autofill`, `resume`, `resumeJob`),
// and `contacts` (`op: "choose"`). Every gated operation loads the answer bank and
// live Jarvis contacts through one fail-closed helper so no handler can skip PII
// scrubbing by omission, and adding a new JobKind requires an explicit policy entry
// at compile time.
import {
  AUTOFILL_MAX_DESCRIPTION_CHARS,
  AUTOFILL_MAX_LABEL_CHARS,
  MIN_HELD_CHARS,
  answerExcluded,
  fieldExcluded,
  norm,
  pageUrl,
  personalAnswer,
  personalField,
} from "./personal";
import { NOT_RUN_NOTE } from "./contacts";
import { MAX_COMPANY_CHARS, MAX_DESCRIPTION_CHARS, MAX_TITLE_CHARS, type DraftReply, type JobInfo } from "./draft";
import { clean, clip, isRecord } from "./guards";
import { contactToken, personalShape } from "./legal";
import { sanitizeDraftPayload, sanitizeJobStartPayload, scrubJobStartIdentifying } from "./messages";
import {
  bankIdentifyingWords,
  holdsIdentifying,
  isPersonalQuestion,
  jarvisContactAnswers,
  leaks,
  leaksNamed,
  scrub,
  scrubJobInfo,
  scrubPostingLines,
} from "./privacy";
import type { JobKind } from "./suggestjob";
import type { Answer, Bank, FieldKind } from "./types";

/** Result of loading live Jarvis contacts at the background trust boundary. */
export type ContactsLoadResult =
  | { ok: true; contacts: Record<string, string> }
  | { ok: false; note: string };

/** Dependencies injected by background.ts (and faked in unit tests). */
export interface OutboundGateDeps {
  loadBank: () => Promise<Bank>;
  loadContacts: () => Promise<ContactsLoadResult>;
}

/** Loaded bank + Jarvis containment state shared across outbound gate scrubbers. */
export interface OutboundContainment {
  bank: Bank;
  contacts: Record<string, string>;
  idents: string[];
  personalKeys: Set<string>;
  heldValues: Set<string>;
}

export type ContainmentLoadResult =
  | { ok: true; containment: OutboundContainment }
  | { ok: false; source: "bank" | "contacts"; note: string };

/**
 * Exhaustive trust-boundary scrubbing classification for every `jobStart` kind.
 * Adding a new `JobKind` without an entry here fails TypeScript compilation.
 */
export type JobStartPolicy =
  | "identifying-draft"
  | "identifying-suggest"
  | "identifying-autofill"
  | "contact-tokens-only"
  | "passthrough";

export const JOB_START_POLICY: Readonly<Record<JobKind, JobStartPolicy>> = {
  draft: "identifying-draft",
  suggest: "identifying-suggest",
  autofill: "identifying-autofill",
  resume: "contact-tokens-only",
  resumeJob: "passthrough",
};

/** Runtime type guard for `JobKind` backed by the exhaustive policy table. */
export function isJobKind(kind: unknown): kind is JobKind {
  return typeof kind === "string" && Object.hasOwn(JOB_START_POLICY, kind);
}

/**
 * Compute identifying words, personal answer keys, and normalized held personal values
 * from a bank and live Jarvis contacts.
 */
export function buildOutboundContainment(bank: Bank, contacts: Record<string, string>): OutboundContainment {
  const idents = bankIdentifyingWords(bank, contacts);
  const personalKeys = new Set<string>();
  const heldValues = new Set<string>();
  const jarvisAnswers = jarvisContactAnswers(contacts);
  for (const a of jarvisAnswers) {
    personalKeys.add(a.key);
    for (const v of a.value) {
      const n = norm(v);
      if (n.length >= MIN_HELD_CHARS) heldValues.add(n);
    }
  }
  const all = Object.values(bank.answers ?? {}).filter((a): a is Answer => typeof a === "object" && a !== null);
  for (const a of all) {
    const personal = personalAnswer(a) || (Array.isArray(a.value) && a.value.some(v => typeof v === "string" && holdsIdentifying(v, idents)));
    if (personal) {
      if (typeof a.key === "string") personalKeys.add(a.key);
      for (const v of Array.isArray(a.value) ? a.value : []) {
        const n = typeof v === "string" ? norm(v) : "";
        if (n.length >= MIN_HELD_CHARS) heldValues.add(n);
      }
    }
  }
  return { bank, contacts, idents, personalKeys, heldValues };
}

/**
 * Shared fail-closed loader for the background trust boundary.
 * Loads the answer bank and live Jarvis contacts (never cached, never persisted),
 * computes `bankIdentifyingWords`, `personalKeys`, and `heldValues`, and fails closed
 * on any load error.
 */
export async function loadOutboundContainment(deps: OutboundGateDeps): Promise<ContainmentLoadResult> {
  let bank: Bank;
  try {
    bank = await deps.loadBank();
  } catch {
    return { ok: false, source: "bank", note: "could not read your saved answers" };
  }
  let loaded: ContactsLoadResult;
  try {
    loaded = await deps.loadContacts();
  } catch {
    return { ok: false, source: "contacts", note: NOT_RUN_NOTE };
  }
  if (!loaded.ok) {
    return { ok: false, source: "contacts", note: loaded.note || NOT_RUN_NOTE };
  }
  return { ok: true, containment: buildOutboundContainment(bank, loaded.contacts) };
}

function containmentError(label: string, failed: Extract<ContainmentLoadResult, { ok: false }>): string {
  return failed.source === "bank"
    ? `${label} cancelled: could not read your saved answers.`
    : `${label} cancelled: could not read your Jarvis contacts (${failed.note}).`;
}

function str(x: unknown): string {
  return typeof x === "string" ? x : "";
}

/**
 * Trust-boundary scrubber for `jobStart` (`autofill`) payloads.
 * Enforces full field omission, personal value withholding, `bank` key filtering,
 * and `job` scrubbing against both bank and live Jarvis identifying data, even if a
 * buggy content script skipped local containment.
 */
export function scrubAutofillJobStart(
  request: object,
  containment: OutboundContainment,
): { ok: true; request: object } | { ok: false; error: string; code: "bad_request" } {
  if (!isRecord(request)) return { ok: false, error: "bad job request", code: "bad_request" };
  const { bank, idents, personalKeys, heldValues } = containment;
  const selfId = bank.settings?.captureSelfId === true;
  const out: Record<string, unknown> = {};

  for (const [k, v] of Object.entries(request)) {
    if (k === "bank" || k === "fields" || k === "job") continue;
    if (k === "v" || k === "provider") {
      out[k] = v;
    } else {
      out[k] = scrub(sanitizeJobStartPayload("autofill", { _: v }) as Record<string, unknown>, idents)._;
    }
  }

  const leftOut = new Set<string>();
  if (Array.isArray(request.bank)) {
    const keptBank: Record<string, unknown>[] = [];
    for (const raw of request.bank) {
      if (!isRecord(raw) || typeof raw.key !== "string" || raw.key === "") continue;
      const key = raw.key;
      if (leaksNamed(key, idents)) {
        leftOut.add(key);
        continue;
      }
      const kind: FieldKind = typeof raw.kind === "string" ? (raw.kind as FieldKind) : "text";
      const labels = Array.isArray(raw.labels) ? raw.labels.filter((l): l is string => typeof l === "string") : [];
      const rawValue = Array.isArray(raw.value) ? raw.value.filter((v): v is string => typeof v === "string") : [];
      const storedSensitivity = bank.answers?.[key]?.sensitivity ?? "standard";
      if (answerExcluded({ key, labels, kind, sensitivity: storedSensitivity }, selfId)) {
        leftOut.add(key);
        continue;
      }
      const alreadyWithheld = raw.value_withheld === true;
      const isPersonal = alreadyWithheld
        || personalKeys.has(key)
        || personalAnswer({ key, labels, kind, value: alreadyWithheld ? [] : rawValue, sensitivity: storedSensitivity })
        || rawValue.some(v => holdsIdentifying(v, idents) || heldValues.has(norm(v)));

      const cleanLabels = labels
        .filter(l => l !== "" && l.length <= AUTOFILL_MAX_LABEL_CHARS && !leaksNamed(l, idents))
        .map(l => scrub(l, idents))
        .filter(l => l !== "");

      const entry: Record<string, unknown> = { key };
      if (isPersonal) {
        entry.value_withheld = true;
      } else {
        const cleanVal = rawValue.map(v => scrub(v, idents)).filter(v => v.trim() !== "");
        if (cleanVal.length === 0) continue;
        entry.value = cleanVal;
      }
      if (cleanLabels.length > 0) entry.labels = cleanLabels;
      if (typeof raw.kind === "string" && raw.kind !== "") entry.kind = raw.kind;
      if (typeof raw.updated_at === "string" && raw.updated_at !== "") entry.updated_at = raw.updated_at;
      if (raw.review === true) entry.review = true;
      keptBank.push(entry);
    }
    out.bank = keptBank;
  }

  if (Array.isArray(request.fields)) {
    const keptFields: Record<string, unknown>[] = [];
    for (const raw of request.fields) {
      if (!isRecord(raw)) continue;
      const label = str(raw.label);
      const name = str(raw.name);
      const autocomplete = str(raw.autocomplete);
      const kind: FieldKind = typeof raw.kind === "string" ? (raw.kind as FieldKind) : "text";
      if (label.trim() === "") continue;
      if (fieldExcluded({ kind, label, name, autocomplete }, selfId)) continue;
      const rawOptions = Array.isArray(raw.options) ? raw.options : [];
      if ([label, name, autocomplete, ...rawOptions].some(t => typeof t === "string" && holdsIdentifying(t, idents))) {
        continue;
      }
      const alreadyWithheld = raw.value_withheld === true;
      const rawValue = Array.isArray(raw.value) ? raw.value.filter((v): v is string => typeof v === "string") : [];
      const fillRec = isRecord(raw.fill) ? { ...raw.fill } : undefined;
      const fillKey = typeof fillRec?.key === "string" ? fillRec.key : undefined;
      const withheld = alreadyWithheld
        || personalField({ kind, label, name, autocomplete }, rawValue, fillKey, personalKeys, heldValues)
        || (fillKey !== undefined && leftOut.has(fillKey))
        || rawValue.some(v => holdsIdentifying(v, idents) || heldValues.has(norm(v)));

      if (fillRec && typeof fillRec.key === "string" && (leftOut.has(fillRec.key) || leaksNamed(fillRec.key, idents))) {
        delete fillRec.key;
      }

      const fieldOut: Record<string, unknown> = { ...raw };
      if (fillRec !== undefined) fieldOut.fill = fillRec;
      if (withheld) {
        delete fieldOut.value;
        if (alreadyWithheld || rawValue.some(v => v.trim() !== "")) {
          fieldOut.value_withheld = true;
        }
      } else if (rawValue.length > 0) {
        fieldOut.value = rawValue;
      }
      keptFields.push(scrub(fieldOut, idents));
    }
    if (keptFields.length === 0) {
      return { ok: false, error: "there are no fields on this page that Review may send", code: "bad_request" };
    }
    out.fields = keptFields;
  }

  if (isRecord(request.job)) {
    const company = clip(clean(str(request.job.company)), MAX_COMPANY_CHARS);
    const title = clip(clean(str(request.job.title)), MAX_TITLE_CHARS);
    const description = scrubPostingLines(str(request.job.description), idents, AUTOFILL_MAX_DESCRIPTION_CHARS);
    const cleanedUrl = pageUrl(str(request.job.url));
    out.job = {
      company: leaks(company, idents) ? "" : company,
      title: leaks(title, idents) ? "" : title,
      description,
      url: holdsIdentifying(cleanedUrl, idents) ? "" : cleanedUrl,
    };
  }

  return { ok: true, request: out };
}

/**
 * Trust-boundary gate for direct `draft` messages.
 * Loads bank + live Jarvis contacts (failing closed on errors), sanitizes contact
 * tokens, rejects personal/identifying questions, and scrubs posting metadata.
 */
export async function gateDraft(
  question: string,
  job: Partial<JobInfo>,
  deps: OutboundGateDeps,
): Promise<
  | { ok: true; question: string; job: JobInfo; containment: OutboundContainment }
  | { ok: false; reply: Extract<DraftReply, { ok: false }> }
> {
  const loaded = await loadOutboundContainment(deps);
  if (!loaded.ok) {
    return { ok: false, reply: { ok: false, code: "unavailable", error: containmentError("Draft", loaded) } };
  }
  const safe = sanitizeDraftPayload(str(question), {
    company: str(job.company),
    title: str(job.title),
    description: str(job.description),
  });
  if (isPersonalQuestion(safe.question, loaded.containment.idents)) {
    return { ok: false, reply: { ok: false, code: "bad_request", error: "Vani does not draft personal or contact questions." } };
  }
  const scrubbedJob = scrubJobInfo(safe.job, loaded.containment.idents, MAX_COMPANY_CHARS, MAX_TITLE_CHARS, MAX_DESCRIPTION_CHARS);
  return { ok: true, question: safe.question, job: scrubbedJob, containment: loaded.containment };
}

/**
 * Trust-boundary gate for all `jobStart` messages, dispatched exhaustively through `JOB_START_POLICY`.
 */
export async function gateJobStart(
  kind: JobKind,
  request: object,
  deps: OutboundGateDeps,
): Promise<{ ok: true; request: object } | { ok: false; reply: { error: string; code: "unavailable" | "bad_request" } }> {
  const policy = JOB_START_POLICY[kind];
  switch (policy) {
    case "identifying-draft":
    case "identifying-suggest": {
      const label = kind === "draft" ? "Draft" : "Suggest";
      const loaded = await loadOutboundContainment(deps);
      if (!loaded.ok) {
        return { ok: false, reply: { error: containmentError(label, loaded), code: "unavailable" } };
      }
      const scrubbed = scrubJobStartIdentifying(kind === "draft" ? "draft" : "suggest", request, loaded.containment.idents);
      if (!scrubbed.ok) return { ok: false, reply: { error: scrubbed.error, code: scrubbed.code } };
      return { ok: true, request: scrubbed.request };
    }
    case "identifying-autofill": {
      const loaded = await loadOutboundContainment(deps);
      if (!loaded.ok) {
        return { ok: false, reply: { error: containmentError("Review", loaded), code: "unavailable" } };
      }
      const scrubbed = scrubAutofillJobStart(request, loaded.containment);
      if (!scrubbed.ok) return { ok: false, reply: { error: scrubbed.error, code: scrubbed.code } };
      return { ok: true, request: scrubbed.request };
    }
    case "contact-tokens-only":
    case "passthrough":
      return { ok: true, request: sanitizeJobStartPayload(kind, request) };
    default: {
      const _exhaustive: never = policy;
      return _exhaustive;
    }
  }
}

/**
 * Trust-boundary gate for `contacts` (`op: "choose"`).
 * Rejects labels matching `personalShape`, `contactToken`, or `holdsIdentifying`
 * with `{ status: "skipped" }`, and fails closed with `{ status: "not_run", note }`
 * when the bank or Jarvis contacts cannot be loaded.
 */
export async function gateContactsChoose(
  label: string,
  kind: string,
  deps: OutboundGateDeps,
): Promise<
  | { ok: true; request: { op: "choose"; label: string; kind: string } }
  | { ok: false; reply: { status: "skipped" } | { status: "not_run"; note: string } }
> {
  if (typeof label !== "string" || label.trim() === "" || personalShape(label) || contactToken(label)) {
    return { ok: false, reply: { status: "skipped" } };
  }
  const loaded = await loadOutboundContainment(deps);
  if (!loaded.ok) {
    return { ok: false, reply: { status: "not_run", note: NOT_RUN_NOTE } };
  }
  if (holdsIdentifying(label, loaded.containment.idents)) {
    return { ok: false, reply: { status: "skipped" } };
  }
  return { ok: true, request: { op: "choose", label, kind } };
}
