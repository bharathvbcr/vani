// Versioned schema, bounds, and background trust-boundary screener for on-demand diagnostic bundles.
import { contactToken } from "./legal";
import { IDENT_OVERFLOW, holdsIdentifying } from "./privacy";
import { type FieldClass, type FillReport, type WidgetName, validateFillReport } from "./fillreportwire";

export const DIAG_BUNDLE_V = 1;
export const DIAG_BUNDLE_KIND = "vani-diag-bundle" as const;

export const MAX_DIAG_FRAMES = 5;
export const MAX_DIAG_NODES = 4000;
export const MAX_DIAG_HTML_BYTES = 256 * 1024;
export const MAX_DIAG_TOTAL_HTML_BYTES = 512 * 1024;
export const MAX_DIAG_FIELDS = 150;

export interface DiagFieldEntry {
  kind: string;
  widget: WidgetName;
  cls: FieldClass;
  label: string;
  name: string;
  automationId: string;
  autocomplete: string;
  required: boolean;
  options: number;
  hasValue: boolean;
}

export interface DiagFrameCapture {
  frameId: number;
  host: string;
  portal: string;
  domFingerprint: string;
  html: string;
  htmlTruncated: boolean;
  nodeCount: number;
  fields: DiagFieldEntry[];
  fieldsDropped: number;
}

export interface DiagnosticBundle {
  v: 1;
  kind: typeof DIAG_BUNDLE_KIND;
  capturedAt: string;
  meta: {
    version: string;
    build: string;
    userAgent: string;
    topHost: string;
    portal: string;
    frameCount: number;
    truncated: boolean;
  };
  domFingerprint: string;
  frames: DiagFrameCapture[];
  trace: FillReport | null;
}

export interface ScreenResult {
  ok: boolean;
  reasons: string[];
}

const decodeEnt = (s: string): string =>
  s
    .replace(/&#x([0-9a-f]+);?/gi, (_, h: string) => String.fromCodePoint(Number.parseInt(h, 16) & 0x10ffff))
    .replace(/&#(\d+);?/g, (_, d: string) => String.fromCodePoint(Number.parseInt(d, 10) & 0x10ffff))
    .replace(/&commat;/gi, "@")
    .replace(/&period;/gi, ".");

const SECRET_PII_RE = /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b|\bAKIA[0-9A-Z]{16}\b|\bgh[pousr]_[A-Za-z0-9]{20,}\b|\b(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}\b|\bsk-[A-Za-z0-9_-]{20,}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\bAIza[0-9A-Za-z_-]{35}\b|\bBearer\s+[A-Za-z0-9._~+/=-]{20,}\b|\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}|\bSet-Cookie\s*:\s*[^;\r\n]{8,}|\b\d{3}-\d{2}-\d{4}\b|\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b/i;
const HTML_BAD_RE = /<script\b|<iframe\b[^>]*\bsrcdoc\s*=|\s\bon[a-z]+\s*=|\b(?:href|src|action|formaction)\s*=\s*["']?\s*(?:javascript|vbscript):|<option\b[^>]*\bselected\b|<input\b[^>]*\bchecked\b|\baria-(?:checked|selected|pressed)\s*=\s*["']?(?:true|mixed)\b/i;
const SAFE_PLACEHOLDER_CONTACT_RE = /\b[A-Za-z0-9._%+-]+@example\.(?:com|org|net)\b|(?:\+?1[-.\s]?)?(?:\(555\)|555)[-.\s]?01\d{2}\b/gi;

function checkStr(s: string, idents: readonly string[], at: string, out: string[]): void {
  if (!s) return;
  if (holdsIdentifying(s, idents)) out.push(`${at}:ident`);
  if (SECRET_PII_RE.test(s)) out.push(`${at}:secret_or_pii`);
  if (contactToken(s.replace(SAFE_PLACEHOLDER_CONTACT_RE, " "))) out.push(`${at}:contact`);
}

function walkStr(v: unknown, fn: (s: string) => void): void {
  if (typeof v === "string") fn(v);
  else if (Array.isArray(v)) for (const x of v) walkStr(x, fn);
  else if (v && typeof v === "object") for (const x of Object.values(v)) walkStr(x, fn);
}

/** Background trust-boundary screener: fails closed on IDENT_OVERFLOW, bank/Jarvis words, contact shapes, secrets, or retained selection state. */
export function screenDiagnosticBundle(bundle: DiagnosticBundle, idents: readonly string[]): ScreenResult {
  const out: string[] = [];
  if (idents.includes(IDENT_OVERFLOW)) return { ok: false, reasons: ["ident_overflow"] };
  if (!Array.isArray(bundle.frames) || !bundle.frames.length || bundle.frames.length > MAX_DIAG_FRAMES) return { ok: false, reasons: ["frames"] };

  let bytes = 0;
  const enc = new TextEncoder();
  for (let i = 0; i < bundle.frames.length; i++) {
    const f = bundle.frames[i]!;
    const p = `f${i}`;
    bytes += enc.encode(f.html).length;
    if (HTML_BAD_RE.test(f.html)) out.push(`${p}:html`);
    checkStr(decodeEnt(f.html), idents, p, out);
    if (!Array.isArray(f.fields) || f.fields.length > MAX_DIAG_FIELDS) { out.push(`${p}:fields`); continue; }
    for (const fld of f.fields) {
      if (fld.cls !== "standard" && (fld.label || fld.name || fld.automationId || fld.autocomplete)) out.push(`${p}:cls`);
      checkStr(`${fld.label} ${fld.name} ${fld.automationId} ${fld.autocomplete}`, idents, p, out);
    }
  }
  if (bytes > MAX_DIAG_TOTAL_HTML_BYTES) out.push("size");
  if (bundle.trace !== null) {
    if (validateFillReport(bundle.trace) === null) out.push("trace");
    else walkStr(bundle.trace, s => checkStr(s, idents, "trace", out));
  }
  return out.length === 0 ? { ok: true, reasons: [] } : { ok: false, reasons: out };
}
