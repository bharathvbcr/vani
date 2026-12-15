// The submit report: structured lifecycle telemetry for programmatic autofill submissions
// (gate, click, confirm, redirect, abort), sent by the page (content.ts) or background (background.ts)
// to the Mac app's submit-reports.jsonl, which `vani autofill submits` reads.
//
// Never a value or URL: reuses fillreportwire.ts cleaning and meta validation so both contracts
// enforce the exact same scrubbing rules without duplicating code in the bundle.
// validateSubmitReport is held to extension/test/vectors/submit-report.json together with
// macos/Sources/VaniApplyKit/SubmitReports.swift.
import {
  BANDS, CLASSES, DETAILS, MAX_COUNT, MAX_FRAMES, MAX_LABEL, MAX_MESSAGE, MAX_MS, MAX_RAW_CHARS, MAX_ROUNDS,
  ROW_REASONS, VIAS, WIDGETS, cleanIdent, cleanText, validateFillReportMeta,
  type FillReport, type FillReportMeta, type FillReportRow,
} from "./fillreportwire";

export const SUBMIT_REPORT_V = 1;
/** Audit rows per submit report; rows past this are counted in auditRowsDropped. */
export const MAX_AUDIT_ROWS = 20;
/** Maximum submit control labels kept in a single report. */
export const MAX_CONTROL_LABELS = 10;
/** Maximum code points per cleaned control label. */
export const MAX_CONTROL_LABEL = 80;
/** The submit report as JSON, in UTF-8 bytes. */
export const MAX_SUBMIT_REPORT_BYTES = 16 * 1024;

export const SUBMIT_STAGES = ["gate", "click", "confirm", "redirect", "abort"] as const;
export const SUBMIT_OUTCOMES = ["blocked", "clicked", "confirmed", "unconfirmed", "timeout", "aborted", "pending", "error"] as const;
export const SUBMIT_GATES = ["off", "unconfirmed", "audit", "controls", "readback", "cover", "pending", "bad_request"] as const;
export const CONFIRM_VIAS = ["mutation", "url", "poll", "dom", "none"] as const;

export type SubmitStage = typeof SUBMIT_STAGES[number];
export type SubmitOutcome = typeof SUBMIT_OUTCOMES[number];
export type SubmitGateCode = typeof SUBMIT_GATES[number];
export type ConfirmVia = typeof CONFIRM_VIAS[number];
export type SubmitReportMeta = FillReportMeta;

export interface SubmitControls {
  count: number;
  labels: string[];
}

export interface SubmitReport {
  v: 1;
  stage: SubmitStage;
  outcome: SubmitOutcome;
  /** portal.ts PortalId, or "other". */
  portal: string;
  /** Ephemeral non-PII hex hash correlating stages of one attempt, or "" before an attemptId exists. */
  attemptHash: string;
  gate?: SubmitGateCode;
  controls?: SubmitControls;
  confirmVia?: ConfirmVia;
  confirmMs?: number;
  auditRows?: FillReportRow[];
  auditRowsDropped?: number;
  error?: FillReport["error"];
}

const isRecord = (x: unknown): x is Record<string, unknown> => typeof x === "object" && x !== null && !Array.isArray(x);
const strictInt = (x: unknown, max: number): number | null => typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= max ? x : null;
const oneOf = <T extends string>(set: readonly T[], x: unknown): T | null => typeof x === "string" && (set as readonly string[]).includes(x) ? x as T : null;
const onlyKeys = (o: Record<string, unknown>, allowed: readonly string[]): boolean => Object.keys(o).every(k => allowed.includes(k));
const rawString = (x: unknown): string | null => typeof x === "string" && x.length <= MAX_RAW_CHARS ? x : null;
const utf8Bytes = (s: string): number => new TextEncoder().encode(s).length;

const REPORT_KEYS = ["v", "stage", "outcome", "portal", "attemptHash", "gate", "controls", "confirmVia", "confirmMs", "auditRows", "auditRowsDropped", "error"] as const;
const ROW_KEYS = ["reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete", "required", "options", "via", "band", "detail", "round", "ms"] as const;
const PORTAL = /^[a-z0-9_-]{1,32}$/;
const ATTEMPT_HASH = /^(?:|[0-9a-f]{16,64})$/;
const KIND = /^[a-z-]{0,32}$/;
const FRAME = /^[A-Za-z0-9_.-]{1,80}:[0-9]{1,7}:[0-9]{1,7}$/;
const ERROR_NAME = /^[A-Za-z]{1,40}$/;

function validateAuditRow(x: unknown): FillReportRow | null {
  if (!isRecord(x) || !onlyKeys(x, ROW_KEYS)) return null;
  const reason = oneOf(ROW_REASONS, x.reason);
  const widget = oneOf(WIDGETS, x.widget);
  const cls = oneOf(CLASSES, x.cls);
  const kind = typeof x.kind === "string" && KIND.test(x.kind) ? x.kind : null;
  const label = rawString(x.label), name = rawString(x.name), automationId = rawString(x.automationId), autocomplete = rawString(x.autocomplete);
  const options = strictInt(x.options, 10_000);
  if (reason === null || widget === null || cls === null || kind === null || label === null || name === null
    || automationId === null || autocomplete === null || typeof x.required !== "boolean" || options === null) return null;
  const out: FillReportRow = {
    reason, kind, widget, cls,
    label: cleanText(label, MAX_LABEL), name: cleanIdent(name), automationId: cleanIdent(automationId), autocomplete: cleanIdent(autocomplete),
    required: x.required, options,
  };
  if (cls !== "standard" && (out.label !== "" || out.name !== "" || out.automationId !== "" || out.autocomplete !== "")) return null;
  if (x.via !== undefined) { const v = oneOf(VIAS, x.via); if (v === null) return null; out.via = v; }
  if (x.band !== undefined) { const v = oneOf(BANDS, x.band); if (v === null) return null; out.band = v; }
  if (x.detail !== undefined) { const v = oneOf(DETAILS, x.detail); if (v !== null) out.detail = v; }
  if (x.round !== undefined) { const v = strictInt(x.round, MAX_ROUNDS); if (v === null || v === 0) return null; out.round = v; }
  if (x.ms !== undefined) { const v = strictInt(x.ms, MAX_MS); if (v === null) return null; out.ms = v; }
  return out;
}

/**
 * The submit report as kept, or null when anything in it is invalid: unknown key at any level,
 * value outside its set or bounds, string over MAX_RAW_CHARS, withheld self_id/secret attribute,
 * or JSON over MAX_SUBMIT_REPORT_BYTES. Fail-closed: one bad row refuses the whole report.
 */
export function validateSubmitReport(raw: unknown): SubmitReport | null {
  if (!isRecord(raw) || !onlyKeys(raw, REPORT_KEYS) || raw.v !== SUBMIT_REPORT_V) return null;
  let json: string;
  try { json = JSON.stringify(raw); } catch { return null; }
  if (utf8Bytes(json) > MAX_SUBMIT_REPORT_BYTES) return null;
  const stage = oneOf(SUBMIT_STAGES, raw.stage);
  const outcome = oneOf(SUBMIT_OUTCOMES, raw.outcome);
  const portal = typeof raw.portal === "string" && PORTAL.test(raw.portal) ? raw.portal : null;
  const attemptHash = typeof raw.attemptHash === "string" && ATTEMPT_HASH.test(raw.attemptHash) ? raw.attemptHash : null;
  if (stage === null || outcome === null || portal === null || attemptHash === null) return null;
  const out: SubmitReport = { v: 1, stage, outcome, portal, attemptHash };
  if (raw.gate !== undefined) {
    const g = oneOf(SUBMIT_GATES, raw.gate);
    if (g === null) return null;
    out.gate = g;
  }
  if (raw.controls !== undefined) {
    const c = raw.controls;
    if (!isRecord(c) || !onlyKeys(c, ["count", "labels"]) || !Array.isArray(c.labels) || c.labels.length > MAX_CONTROL_LABELS) return null;
    const count = strictInt(c.count, MAX_COUNT);
    if (count === null) return null;
    const labels: string[] = [];
    for (const l of c.labels) {
      const s = rawString(l);
      if (s === null) return null;
      labels.push(cleanText(s, MAX_CONTROL_LABEL));
    }
    out.controls = { count, labels };
  }
  if (raw.confirmVia !== undefined) {
    const v = oneOf(CONFIRM_VIAS, raw.confirmVia);
    if (v === null) return null;
    out.confirmVia = v;
  }
  if (raw.confirmMs !== undefined) {
    const ms = strictInt(raw.confirmMs, MAX_MS);
    if (ms === null) return null;
    out.confirmMs = ms;
  }
  if (raw.auditRows !== undefined) {
    if (!Array.isArray(raw.auditRows) || raw.auditRows.length > MAX_AUDIT_ROWS) return null;
    const rows: FillReportRow[] = [];
    for (const r of raw.auditRows) {
      const v = validateAuditRow(r);
      if (v === null) return null;
      rows.push(v);
    }
    out.auditRows = rows;
  }
  if (raw.auditRowsDropped !== undefined) {
    const dropped = strictInt(raw.auditRowsDropped, MAX_COUNT);
    if (dropped === null) return null;
    out.auditRowsDropped = dropped;
  }
  if (raw.error !== undefined) {
    const e = raw.error;
    if (!isRecord(e) || !onlyKeys(e, ["name", "message", "at"]) || !Array.isArray(e.at) || e.at.length > 10) return null;
    const message = rawString(e.message);
    if (message === null || !e.at.every(a => rawString(a) !== null)) return null;
    const name = typeof e.name === "string" && ERROR_NAME.test(e.name) ? e.name : "Error";
    out.error = { name, message: cleanText(message, MAX_MESSAGE), at: (e.at as string[]).filter(a => FRAME.test(a)).slice(0, MAX_FRAMES) };
  }
  return out;
}

export const validateSubmitReportMeta = validateFillReportMeta;

const clampInt = (x: unknown, min: number, max: number): number => {
  const n = typeof x === "number" && Number.isFinite(x) ? Math.round(x) : 0;
  return Math.min(max, Math.max(min, n));
};

export interface BuildSubmitReportInput {
  stage: SubmitStage;
  outcome: SubmitOutcome;
  portal: string;
  attemptHash?: string;
  gate?: SubmitGateCode;
  controls?: readonly string[];
  confirmVia?: ConfirmVia;
  confirmMs?: number;
  auditRows?: readonly FillReportRow[];
  error?: FillReport["error"];
}

/** Build and validate one SubmitReport, clamping counts/times and bounding audit rows to the wire cap. Never throws. */
export function buildSubmitReport(input: BuildSubmitReportInput): SubmitReport | null {
  try {
    const base: SubmitReport = {
      v: 1,
      stage: input.stage,
      outcome: input.outcome,
      portal: PORTAL.test(input.portal) ? input.portal : "other",
      attemptHash: typeof input.attemptHash === "string" && ATTEMPT_HASH.test(input.attemptHash) ? input.attemptHash : "",
    };
    if (input.gate !== undefined) base.gate = input.gate;
    if (input.controls !== undefined) {
      base.controls = {
        count: clampInt(input.controls.length, 0, MAX_COUNT),
        labels: input.controls.slice(0, MAX_CONTROL_LABELS).map(l => cleanText(String(l).slice(0, MAX_RAW_CHARS), MAX_CONTROL_LABEL)),
      };
    }
    if (input.confirmVia !== undefined) base.confirmVia = input.confirmVia;
    if (input.confirmMs !== undefined) base.confirmMs = clampInt(input.confirmMs, 0, MAX_MS);
    if (input.error !== undefined) base.error = { name: input.error.name, message: input.error.message, at: input.error.at.slice(0, MAX_FRAMES) };

    if (input.auditRows !== undefined && input.auditRows.length > 0) {
      const seen = new Set<string>();
      const unique: FillReportRow[] = [];
      for (const r of input.auditRows) {
        const k = JSON.stringify([r.reason, r.label, r.name, r.automationId, r.widget]);
        if (seen.has(k)) continue;
        seen.add(k);
        unique.push(r);
      }
      let keep = Math.min(unique.length, MAX_AUDIT_ROWS);
      const withRows = (n: number): SubmitReport => ({
        ...base,
        auditRows: unique.slice(0, n),
        ...(unique.length - n > 0 ? { auditRowsDropped: unique.length - n } : {}),
      });
      let report = withRows(keep);
      while (keep > 0 && utf8Bytes(JSON.stringify(report)) > MAX_SUBMIT_REPORT_BYTES) {
        keep = Math.floor(keep / 2);
        report = withRows(keep);
      }
      return validateSubmitReport(report);
    }
    return validateSubmitReport(base);
  } catch {
    return null;
  }
}

/**
 * Ephemeral non-PII hex token for correlating stages of one submit attempt across frames and redirects.
 * Hashes `attemptId` (never a page URL) with SHA-256 truncated to 32 hex chars; falls back to two 32-bit
 * FNV-1a passes (16 hex chars) when SubtleCrypto is unavailable.
 */
export async function hashAttemptId(attemptId: string | undefined): Promise<string> {
  if (typeof attemptId !== "string" || attemptId === "") return "";
  const msg = "vani-submit-v1:" + attemptId;
  try {
    if (typeof crypto !== "undefined" && crypto.subtle && typeof crypto.subtle.digest === "function") {
      const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(msg));
      return Array.from(new Uint8Array(buf).slice(0, 16), b => b.toString(16).padStart(2, "0")).join("");
    }
  } catch { /* fall through */ }
  let h1 = 0x811c9dc5;
  let h2 = 0x9e3779b9;
  for (let i = 0; i < msg.length; i++) {
    const c = msg.charCodeAt(i);
    h1 = Math.imul(h1 ^ c, 0x01000193) >>> 0;
    h2 = Math.imul(h2 ^ (c + i), 0x85ebca6b) >>> 0;
  }
  return h1.toString(16).padStart(8, "0") + h2.toString(16).padStart(8, "0");
}
