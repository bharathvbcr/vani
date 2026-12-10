// Lightweight content-side message/reply validators kept separate from messages.ts so content scripts and popup do not pull background validators (fillreportwire, ingest).
import { isRecord } from "./guards";
import type { CaptureReply, FillReply, ScanReply, ToContent } from "./messages";

export const UNKNOWN_MESSAGE = "unknown message type";
export const MAX_SIMILAR_TEXT = 300;
export const MAX_SIMILAR_TEXTS = 600;

const optBool = (x: unknown) => x === undefined || typeof x === "boolean";
const optOrdinal = (x: unknown) => x === undefined || (typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= 10_000);

export const TO_CONTENT: { [K in ToContent["type"]]: (m: Record<string, unknown>) => boolean } = {
  scan: () => true,
  fill: m => optBool(m.overwrite) && optBool(m.typeahead) && optBool(m.reopen),
  noFields: () => true,
  stillFilling: () => true,
  submitPage: m => m.armed === true,
  capture: () => true,
  clearMarks: () => true,
  appliedShow: () => true,
  scrapeJobs: () => true,
  crawlToVani: m => typeof m.saveSearch === "boolean" &&
    (m.mode === "page" || m.mode === "all" || m.mode === "stop" || m.mode === "status") &&
    (m.urls === undefined || (Array.isArray(m.urls) && m.urls.length <= 200 && m.urls.every(u => typeof u === "string" && u.length <= 2048))),
  getRelevance: () => true,
  jumpToMissed: m => typeof m.index === "number",
  insertTailored: m => typeof m.label === "string" && m.label.length > 0 && m.label.length <= 1000 && typeof m.text === "string" && optOrdinal(m.ordinal) && optBool(m.overwrite),
  draftField: m => typeof m.label === "string" && m.label.length > 0 && m.label.length <= 1000 && optOrdinal(m.ordinal),
  attachResume: m => typeof m.name === "string" && typeof m.pdf === "string" && typeof m.pickedAt === "string",
  resumeNoted: m => typeof m.name === "string" && m.name.length > 0 && m.name.length <= 200,
};

export function checkToContent(m: unknown): { msg: ToContent } | { error: string } {
  if (!isRecord(m) || typeof m.type !== "string" || !Object.hasOwn(TO_CONTENT, m.type)) return { error: UNKNOWN_MESSAGE };
  return TO_CONTENT[m.type as ToContent["type"]](m) ? { msg: m as ToContent } : { error: `malformed ${m.type} message` };
}

export const FILL_EXITS = ["done", "no_fields", "no_bank", "disabled"] as const;
export type FillExit = (typeof FILL_EXITS)[number];

const COUNTS = ["added", "updated", "skippedSecret", "skippedSelfId", "skippedEmpty"] as const;
const isCount = (x: unknown): x is number => typeof x === "number" && Number.isFinite(x) && x >= 0;

export function isFillReply(r: unknown): r is FillReply {
  return isRecord(r) && Array.isArray(r.outcomes) && r.outcomes.every(o => isRecord(o) && typeof o.filled === "boolean") &&
    (r.exit === undefined || (typeof r.exit === "string" && (FILL_EXITS as readonly string[]).includes(r.exit))) &&
    (r.fields === undefined || (typeof r.fields === "number" && Number.isInteger(r.fields) && r.fields >= 0 && r.fields <= 1_000_000));
}

const isStoredRows = (x: unknown): x is number[] =>
  Array.isArray(x) && x.length <= 500 && x.every(i => Number.isInteger(i) && (i as number) >= 0 && (i as number) < 500);

export function isCaptureReply(r: unknown): r is CaptureReply {
  return isRecord(r) && COUNTS.every(k => isCount(r[k])) && (r.unchanged === undefined || isCount(r.unchanged)) && (r.skippedFull === undefined || isCount(r.skippedFull)) && (r.stored === undefined || isStoredRows(r.stored)) && (r.refused === undefined || (typeof r.refused === "string" && r.refused.length <= 500));
}

export function isScanReply(r: unknown): r is ScanReply {
  return isRecord(r) && isCount(r.fields) && isCount(r.matched) && typeof r.host === "string" && typeof r.disabled === "boolean" &&
    (r.coverage === undefined || isRecord(r.coverage));
}
