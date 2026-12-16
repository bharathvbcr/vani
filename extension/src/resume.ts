// The resume chosen for one job. The owner binds a PDF to a job's application
// page from the popup (the Mac app keeps a copy, keyed by the page's pageKey); on
// Fill, the file input that reads as a resume gets that PDF and nothing else. A
// job with nothing bound gets no file and a reason: there is no "default" resume,
// because a resume meant for another job is the wrong one. No DOM here, so
// `bun test` covers it; fill.ts attaches the bytes.
//
// The PDF goes from the Mac app to the tab being filled and nowhere else. Its
// file name (which carries the owner's name) is shown on the page and in the
// popup, and never logged.
import { isRecord } from "./guards";
import type { FieldInfo } from "./types";
import type { JobInfo } from "./draft";
import { canonicalKeyPath, legacyPostingKey, linkedInLegacyKey, pageKey, postingKey } from "./applied";
import { JOB_HELP } from "./suggestjob";

/**
 * The largest resume accepted. Native messaging replies are capped at 1 MiB and
 * base64 adds a third, so 512 KiB leaves room for the envelope. ResumeStore.maxBytes
 * (macos/Sources/VaniApplyKit/ResumeStore.swift) is the same number.
 */
export const MAX_RESUME_BYTES = 512 * 1024;
const MAX_NAME_CHARS = 200;
const MAX_DETAIL = 200;
/** Only this much of a label or name is read: a page can put anything in one. */
const MAX_READ = 300;

export type ResumeFetch =
  | { ok: true; name: string; bytes: Uint8Array; pickedAt: string; version?: number }
  | { ok: false; reason: "no_resume" | "resume_unavailable"; detail: string };

/** What the popup shows for the active job: the bound file, none, or why it cannot say.
 *  `key` is the posting key of the file that was found (the top page, or the one embed that has one).
 *  `several` means more than one frame of the tab has a resume, so none is shown as the page's. */
export type ResumeInfo =
  | { found: true; name: string; bytes: number; pickedAt: string; key?: string }
  | { found: false; several?: boolean }
  | { error: string };

const RESUME_WORDS = new Set(["resume", "resumes", "cv", "cvs"]);
/** A box for another document, or for several: never given the resume. */
const OTHER_WORDS = new Set([
  "cover", "letter", "other", "additional", "transcript", "transcripts", "portfolio", "sample", "samples",
  "supporting", "reference", "references", "certificate", "certificates", "writing", "photo", "headshot",
  // A box that reads a resume instead of holding one (Ashby's "Autofill from resume"): attaching there runs the
  // page's parser over the fields Vani just filled.
  "autofill", "autofilled", "prefill", "prefilled", "parse", "parser", "parsing", "import",
]);

function words(s: string): string[] {
  return s.slice(0, MAX_READ).normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase().split(/[^a-z]+/).filter(Boolean);
}

/** camelCase names (resumeUpload) split before lower-casing. */
function nameWords(s: string): string[] {
  return words(s.slice(0, MAX_READ).replace(/([a-z])([A-Z])/g, "$1 $2"));
}

/**
 * A file input for the resume: its label, name or test id has the word resume,
 * résumé, CV or "curriculum vitae", and none of them names another document
 * (cover letter, other attachments, transcript...). "Resume or cover letter" is
 * two documents in one box, so it is not filled either.
 */
export function isResumeField(info: Pick<FieldInfo, "kind" | "label" | "name" | "automationId">): boolean {
  if (info.kind !== "file") return false;
  const all = [...words(info.label), ...nameWords(info.name), ...nameWords(info.automationId)];
  const resume = all.some(w => RESUME_WORDS.has(w)) || all.some((w, i) => w === "curriculum" && all[i + 1] === "vitae");
  return resume && !all.some(w => OTHER_WORDS.has(w));
}

/**
 * The key a resume is bound under: the posting's key (applied.ts postingKey, one per posting even on
 * Workday's several routes), or null for a page that has none. The Mac app treats it as an opaque URL.
 */
export function resumeKey(url: unknown): string | null {
  return postingKey(url);
}

/**
 * The key a resume was bound under before Workday's routes shared one: this page's own pageKey.
 * Null when it is the same as resumeKey. Only a resume bound on the route being looked up is
 * recovered this way; one stored under another route's key is not (the Mac app would have to re-key it).
 */
export function legacyResumeKey(url: unknown): string | null {
  const legacy = pageKey(url);
  return legacy !== null && legacy !== resumeKey(url) ? legacy : null;
}

/**
 * The key main bound a Workday resume under before ID segments were kept in the posting key (applied.ts
 * legacyPostingKey), when it differs from resumeKey and legacyResumeKey; else null. Never read or deleted
 * automatically (same-title requisitions shared it); surfaced only as an explicit opt-in reuse candidate.
 */
export function mainEraResumeKey(url: unknown): string | null {
  const old = legacyPostingKey(url);
  return old !== null && old !== resumeKey(url) && old !== legacyResumeKey(url) ? old : null;
}

/**
 * mainEraResumeKey when it is verifiably the same posting as resumeKey: it differs only in the percent-escapes a
 * segment kept (Engineer%2DII_JR1001 against Engineer-II_JR1001), so no requisition segment or query was stripped,
 * or it is a LinkedIn key from before the routes folded that names this posting's ID itself (linkedInLegacyKey:
 * /jobs/view/<slug>-<id>, never a shared search key). Those bindings are read and removed with the posting like its
 * own route key; the others stay opt-in.
 */
export function sameIdentityMainEraKey(url: unknown): string | null {
  const old = mainEraResumeKey(url);
  const key = resumeKey(url);
  if (old === null || key === null) return null;
  return canonicalKeyPath(old) === key || linkedInLegacyKey(url) === old ? old : null;
}

export function isPdf(b: Uint8Array): boolean {
  return b.length >= 5 && b[0] === 0x25 && b[1] === 0x50 && b[2] === 0x44 && b[3] === 0x46 && b[4] === 0x2d; // %PDF-
}

/** A bounded, printable file name ending in .pdf, trimmed; null otherwise. */
export function checkResumeName(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  const s = raw.trim();
  if (s.length > MAX_NAME_CHARS || !/\.pdf$/i.test(s) || s.length <= 4) return null;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f/\\]/.test(s)) return null;
  // Shown in the page and the popup: no format characters (bidi overrides/isolates/marks, zero-width, BOM), no line or
  // paragraph separators and no unpaired surrogate, any of which can disguise or break the text around it.
  if (/[\p{Cf}\u2028\u2029]/u.test(s) || /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/.test(s)) return null;
  return s;
}

export function toBase64(b: Uint8Array): string {
  let s = "";
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000));
  return btoa(s);
}

/** Strict base64 (no whitespace, correct padding), or null. */
export function fromBase64(s: unknown): Uint8Array | null {
  if (typeof s !== "string" || s.length % 4 !== 0 || !/^[A-Za-z0-9+/]*={0,2}$/.test(s)) return null;
  let bin: string;
  try { bin = atob(s); } catch { return null; }
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

const clip = (s: string) => (s.length > MAX_DETAIL ? `${s.slice(0, MAX_DETAIL - 1)}…` : s);
const unavailable = (detail: string): ResumeFetch => ({ ok: false, reason: "resume_unavailable", detail: clip(detail) });

/**
 * The Mac app's resumeGet reply (through the background, which turns an
 * unreachable app into `{error, code: "unreachable"}`). Anything but a checked
 * PDF is a reason; nothing is ever passed on unchecked.
 */
export function parseResumeGet(r: unknown): ResumeFetch {
  if (!isRecord(r)) return unavailable("the Vani Apply Mac app sent no reply about the resume");
  if (typeof r.error === "string") {
    const why = r.code === "unreachable" ? "the Vani Apply Mac app isn't reachable" : `the Vani Apply Mac app could not read the resume: ${r.error}`;
    return unavailable(why);
  }
  if (r.found === false) return { ok: false, reason: "no_resume", detail: "no resume chosen for this job (choose one in the Vani Apply popup)" };
  if (r.found !== true) return unavailable("the Vani Apply Mac app's resume reply was not understood");
  const name = checkResumeName(r.name);
  const bytes = fromBase64(r.pdf);
  if (!name) return unavailable("the resume's file name was refused");
  if (!bytes) return unavailable("the resume arrived damaged");
  if (bytes.length > MAX_RESUME_BYTES) return unavailable(`the resume is over ${MAX_RESUME_BYTES / 1024} KB`);
  if (!isPdf(bytes)) return unavailable("the resume is not a PDF");
  if (r.bytes !== bytes.length) return unavailable("the resume arrived incomplete");
  return { ok: true, name, bytes, pickedAt: typeof r.pickedAt === "string" ? r.pickedAt.slice(0, 40) : "" };
}

/** The resume the Mac app bound most recently, for any job: its display name and date, never its bytes. */
export interface RecentResume { name: string; pickedAt: string }

/** The Mac app's resumeRecent reply: the checked name and date, or null (none, an error, or a name that is refused). Anything else in the reply is dropped. */
export function parseResumeRecent(r: unknown): RecentResume | null {
  if (!isRecord(r) || r.found !== true) return null;
  const name = checkResumeName(r.name);
  if (!name) return null;
  return { name, pickedAt: typeof r.pickedAt === "string" ? r.pickedAt.slice(0, 40) : "" };
}

export type ResumeMessage =
  | { type: "resumeGet" | "resumeInfo" | "resumeDelete" | "resumeOpen" | "resumeUseRecent"; url: string }
  | { type: "resumeRecent" }
  | { type: "resumePut"; url: string; name: string; pdf: string };

/** What opening a resume in Preview answered. The PDF itself is never in this reply.
 *  `changed` means the tab is no longer the posting the popup asked for, so nothing was opened.
 *  `several` means more than one frame of the tab has a resume, so none was opened. */
export type ResumeOpenResult =
  | { ok: true; name: string; bytes: number }
  | { found: false; changed?: boolean; several?: boolean }
  | { error: string };

/** base64 of MAX_RESUME_BYTES plus padding slack: a longer string is refused before it is decoded. */
const MAX_BASE64 = Math.ceil(MAX_RESUME_BYTES / 3) * 4 + 8;

/**
 * The native request for a resume message, checked here so a bad file is refused with a
 * reason before it crosses to the Mac app (which checks it again).
 */
export function resumeOp(m: ResumeMessage): Record<string, unknown> | { error: string; code: "bad_request" | "too_large" } {
  if (m.type === "resumeRecent") return { op: "resumeRecent" }; // no job: the newest resume the Mac app holds, by name only
  const key = resumeKey(m.url);
  if (!key) return { error: "this page has no job address a resume can be chosen for", code: "bad_request" };
  if (m.type !== "resumePut") return { op: m.type, key };
  const file = checkResumeFile(m.name, m.pdf);
  if ("error" in file) return file;
  return { op: "resumePut", key, name: file.name, pdf: m.pdf };
}

/**
 * A resume as it crosses a message (a resumePut, or an attachResume to a page): a bounded .pdf name and
 * base64 that decodes to a PDF of at most MAX_RESUME_BYTES (exactly that many is fine). The one check
 * every path runs before the bytes are stored or placed in a page.
 */
export function checkResumeFile(rawName: unknown, pdf: unknown): { name: string; bytes: Uint8Array } | { error: string; code: "bad_request" | "too_large" } {
  const name = checkResumeName(rawName);
  if (!name) return { error: `choose a .pdf file with a name of at most ${MAX_NAME_CHARS} characters`, code: "bad_request" };
  if (typeof pdf !== "string") return { error: "the file could not be read", code: "bad_request" };
  if (pdf.length > MAX_BASE64) return { error: `the resume is over ${MAX_RESUME_BYTES / 1024} KB`, code: "too_large" };
  const bytes = fromBase64(pdf);
  if (!bytes || bytes.length === 0) return { error: "the file could not be read", code: "bad_request" };
  if (bytes.length > MAX_RESUME_BYTES) return { error: `the resume is over ${MAX_RESUME_BYTES / 1024} KB`, code: "too_large" };
  if (!isPdf(bytes)) return { error: "that file is not a PDF", code: "bad_request" };
  return { name, bytes };
}

const isError = (r: unknown): boolean => isRecord(r) && typeof r.error === "string";

/**
 * One resume message end to end: the native call under the posting's key (`resumeKey`) and, for a page
 * whose route-specific key differs (Workday), this page's own exact-route key (`legacyResumeKey`), which
 * keeps the full requisition path and query parameters, and a `mainEraResumeKey` only when it is verifiably the
 * same posting (`sameIdentityMainEraKey`: percent-escapes differ, or a LinkedIn slug key naming this posting's ID). Other `mainEraResumeKey`
 * bindings are never read or deleted here; they are offered only via explicit reuse (`legacyResumeInfo` / `reuseLegacyResume`).
 *  - get / info / open: not found under `resumeKey` falls back to `legacyResumeKey`; a failed lookup is
 *    returned as the failure, never as "not found".
 *  - delete: removes `resumeKey`, `legacyResumeKey` and a same-identity main-era key, never an ambiguous `mainEraResumeKey`.
 *  - put / useRecent: binds `resumeKey`, then retires `legacyResumeKey` so one job holds one slot.
 *  - recent: no job, one call.
 */
export async function runResume(m: ResumeMessage, native: (op: object) => Promise<unknown>): Promise<unknown> {
  const op = resumeOp(m);
  if ("error" in op) return op;
  if (m.type === "resumeRecent") return native(op);
  const olds = [sameIdentityMainEraKey(m.url), legacyResumeKey(m.url)].filter((k): k is string => k !== null);
  const own = legacyResumeKey(m.url);
  const r = await native(op);
  if (olds.length === 0 || isError(r)) return r;
  switch (m.type) {
    case "resumeGet":
    case "resumeInfo":
    case "resumeOpen": {
      let out = r;
      for (const key of olds) {
        if (!isRecord(out) || out.found !== false) break;
        out = await native({ op: m.type, key });
      }
      return out;
    }
    case "resumeDelete": {
      let removed = false;
      for (const key of olds) {
        const o = await native({ op: "resumeDelete", key });
        if (isError(o)) return o;
        if (isRecord(o) && o.removed === true) removed = true;
      }
      return isRecord(r) && removed ? { ...r, removed: true } : r;
    }
    default: {
      // The new binding stands even if the old one cannot be retired.
      if (own !== null) await native({ op: "resumeDelete", key: own }).catch(() => undefined);
      return r;
    }
  }
}

/**
 * Look up metadata for an ambiguous pre-#366 Workday legacy resume (`mainEraResumeKey`), without
 * fetching PDF bytes. Returns `{ found: false }` when the URL has no distinct `mainEraResumeKey`.
 */
export async function legacyResumeInfo(url: unknown, native: (op: object) => Promise<unknown>): Promise<unknown> {
  const legacy = mainEraResumeKey(url);
  if (!legacy) return { found: false };
  return native({ op: "resumeInfo", key: legacy });
}

/**
 * Explicit opt-in reuse of a `mainEraResumeKey` resume: reads the PDF from `mainEraResumeKey`,
 * validates it, and binds a copy onto the current posting's `resumeKey` via `resumePut`, leaving
 * the `mainEraResumeKey` entry untouched for other same-title requisitions.
 */
export async function reuseLegacyResume(url: string, native: (op: object) => Promise<unknown>): Promise<unknown> {
  if (!resumeKey(url)) return { error: "this page has no job address a resume can be chosen for", code: "bad_request" };
  const legacy = mainEraResumeKey(url);
  if (!legacy) return { found: false };
  const got = await native({ op: "resumeGet", key: legacy });
  if (isError(got) || !isRecord(got) || got.found !== true) return got;
  const file = checkResumeFile(got.name, got.pdf);
  if ("error" in file) return file;
  const put = await runResume({ type: "resumePut", url, name: file.name, pdf: got.pdf as string }, native);
  if (isError(put)) return put;
  const pickedAt = (isRecord(put) && typeof put.pickedAt === "string" ? put.pickedAt : typeof got.pickedAt === "string" ? got.pickedAt : "");
  return { found: true, name: file.name, bytes: file.bytes.length, pickedAt, pdf: got.pdf };
}

// --- building one (the offer on a form with no resume chosen) ---------------------------
// Two jobs in the Vani Apply agent build a PDF for the job with rkb in the owner's own
// resume template (the model picks which of the owner's approved bullets fit this posting;
// rkb lays them out and checks them):
//  - "resume" (`vani resume`) is stateless, for a page Vani does not track: the request is
//    the posting as the page shows it, and nothing is kept.
//  - "resumeJob" (`vani jobs resume build`, then `use`) is for a tracked posting: the request
//    is its key only (the posting's text is Vani's own), and the PDF is saved as the next
//    version of that job's resume, the one the Mac app's Studio shows.
// Neither request carries the owner's name or contact lines: rkb prints its own header.

/** The agent allows a stateless resume job 375 s; leave room for start-up and the last poll. */
export const RESUME_JOB_TIMEOUT_MS = 390_000;
/** A keyed job is a build (375 s) and a use (25 s) in the agent. The extension must outwait both, or a version is marked used that nobody attaches. */
export const RESUME_KEYED_TIMEOUT_MS = 415_000;
/** The request is capped at 128 KiB by the agent; a long posting fits well under it. */
const MAX_JOB_DESCRIPTION = 100_000;
const MAX_JOB_LINE = 300;

/** The stateless `vani resume` request; throws when the page has no job description to build from. */
export function buildResumeRequest(job: JobInfo): object {
  const description = job.description.trim().slice(0, MAX_JOB_DESCRIPTION);
  if (!description) throw new Error("this page has no job description to build a resume from");
  const one = (s: string) => s.replace(/\s+/g, " ").trim().slice(0, MAX_JOB_LINE);
  return { job: { company: one(job.company), title: one(job.title), description } };
}

/** The keyed request for a tracked posting: its key and nothing else (the agent refuses any other field). */
export function buildResumeJobRequest(key: string): object {
  return { key };
}

/** Codes whose text from vani itself says more than the shared job help does (no_model names why; ineligible names the bullet). */
const OWN_TEXT = new Set(["config", "kb", "render", "lint", "fit", "pages", "too_large", "bad_request", "no_model", "ineligible", "bad_edit", "not_usable"]);

/** A built resume from `vani resume` or the keyed job's reply (through runJob), checked like a stored one; or why not. */
export function parseBuiltResume(r: unknown): ResumeFetch {
  if (!isRecord(r)) return unavailable("Vani sent no resume");
  if (typeof r.error === "string") {
    const code = typeof r.code === "string" ? r.code : "";
    const why = (!OWN_TEXT.has(code) && JOB_HELP[code] ? JOB_HELP[code]! : r.error).trim();
    // A paid build that saved a version and then could not be attached says so: that version is not lost.
    const saved = typeof r.version === "number" && Number.isSafeInteger(r.version) && r.version > 0 ? ` (saved as v${r.version} in Vani)` : "";
    return unavailable(`${clip(why).slice(0, MAX_DETAIL - saved.length)}${saved}`);
  }
  const name = checkResumeName(r.name);
  const bytes = fromBase64(r.pdf);
  if (!name) return unavailable("the built resume's file name was refused");
  if (!bytes || bytes.length === 0) return unavailable("the built resume arrived damaged");
  if (bytes.length > MAX_RESUME_BYTES) return unavailable(`the built resume is over ${MAX_RESUME_BYTES / 1024} KB`);
  if (!isPdf(bytes)) return unavailable("the built resume is not a PDF");
  if (r.bytes !== bytes.length) return unavailable("the built resume arrived incomplete");
  const version = typeof r.version === "number" && Number.isSafeInteger(r.version) && r.version > 0 ? r.version : undefined;
  return { ok: true, name, bytes, pickedAt: new Date().toISOString(), ...(version ? { version } : {}) };
}

/**
 * The Mac app's resumeOpen / resumeOpenData reply. A missing file is `found: false`.
 * Anything else that is not `{ok, name, bytes}` is an error, and the error text is clipped.
 */
export function parseResumeOpen(r: unknown): ResumeOpenResult {
  if (!isRecord(r)) return { error: "the Vani Apply Mac app sent no reply" };
  if (typeof r.error === "string") return { error: clip(r.error) };
  if (r.found === false) {
    const out: { found: false; changed?: true; several?: true } = { found: false };
    if (r.changed === true) out.changed = true;
    if (r.several === true) out.several = true;
    return out;
  }
  const name = checkResumeName(r.name);
  if (r.ok === true && name && typeof r.bytes === "number" && Number.isSafeInteger(r.bytes) && r.bytes > 0 && r.bytes <= MAX_RESUME_BYTES) {
    return { ok: true, name, bytes: r.bytes };
  }
  return { error: "the Vani Apply Mac app's reply was not understood" };
}

/**
 * Ask the Mac app to open a PDF this page already holds. Success closes a fallback
 * preview left up by an earlier failure. Anything else shows that preview. The
 * reply's own bytes are ignored: this page already has the file.
 */
export async function openHeldResume(
  file: { name: string; bytes: Uint8Array },
  send: (msg: { type: "resumeShow"; name: string; pdf: string }) => Promise<unknown>,
  preview: { close(): void; show(name: string, bytes: Uint8Array): void },
): Promise<{ error?: string }> {
  let why = "Preview did not open";
  try {
    const parsed = parseResumeOpen(await send({ type: "resumeShow", name: file.name, pdf: toBase64(file.bytes) }));
    if ("ok" in parsed) {
      preview.close();
      return {};
    }
    why = "error" in parsed ? parsed.error : "Preview did not open";
  } catch (e) {
    why = e instanceof Error ? e.message : String(e);
  }
  preview.show(file.name, file.bytes);
  return { error: why };
}

/** The Mac app's resumeInfo reply, for the popup. */
export function parseResumeInfo(r: unknown): ResumeInfo {
  if (!isRecord(r)) return { error: "the Vani Apply Mac app sent no reply" };
  if (typeof r.error === "string") return { error: clip(r.error) };
  if (r.found === false) return r.several === true ? { found: false, several: true } : { found: false };
  const name = checkResumeName(r.name);
  if (r.found === true && name && typeof r.bytes === "number" && Number.isSafeInteger(r.bytes) && r.bytes >= 0) {
    const key = typeof r.key === "string" && resumeKey(r.key) === r.key ? r.key : undefined;
    return { found: true, name, bytes: r.bytes, pickedAt: typeof r.pickedAt === "string" ? r.pickedAt.slice(0, 40) : "", ...(key ? { key } : {}) };
  }
  return { error: "the Vani Apply Mac app's reply was not understood" };
}
