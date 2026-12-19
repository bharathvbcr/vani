// On-demand diagnostic frame capture entrypoint.
// Bundled into diag-capture.js and injected into eligible frames via chrome.scripting.executeScript
// ONLY when the user explicitly clicks "Export diagnostic bundle" in the popup.
import { classify } from "./classify";
import {
  type DiagFieldEntry,
  type DiagFrameCapture,
  MAX_DIAG_FIELDS,
  MAX_DIAG_HTML_BYTES,
  MAX_DIAG_NODES,
} from "./diagbundle";
import { scanForm } from "./extract";
import { MAX_LABEL, WIDGETS, type WidgetName, cleanIdent, cleanText } from "./fillreportwire";
import { type FixtureViolation, computeDomFingerprint, sanitizeHtml } from "./htmlsanitize";
import { personalShape, personalWording } from "./legal";
import { autocompleteKey } from "./normalize";
import { detectPortal } from "./portal";
import { camelWords, residenceWording } from "./privacy";

export interface RawDiagFrameResult extends DiagFrameCapture {
  violations: FixtureViolation[];
}

const SKIP_TAGS = new Set(["SCRIPT", "NOSCRIPT", "OBJECT", "EMBED", "APPLET", "BASE"]);
const CHOICE_TYPES = new Set(["radio", "checkbox", "submit", "button", "reset", "image"]);
const KIND_RE = /^[a-z-]{0,32}$/;

/** Clone a bounded structural DOM subtree, stripping live user values, selection states, and Vani UI before serialization. */
function cloneBoundedNode(node: Node, doc: Document, state: { count: number; truncated: boolean }): Node | null {
  if (state.count >= MAX_DIAG_NODES) {
    state.truncated = true;
    return null;
  }
  if (node.nodeType === Node.COMMENT_NODE) return null;
  if (node.nodeType === Node.TEXT_NODE) {
    state.count++;
    return doc.createTextNode(node.nodeValue ?? "");
  }
  if (node.nodeType !== Node.ELEMENT_NODE) return null;
  const el = node as Element;
  if (SKIP_TAGS.has(el.tagName) || el.hasAttribute("data-vani-ui")) return null;
  state.count++;

  const clone = el.cloneNode(false) as Element;
  const tag = el.tagName;

  if (tag === "INPUT") {
    const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
    clone.removeAttribute("checked");
    if (!CHOICE_TYPES.has(type) && type !== "hidden") {
      clone.setAttribute("value", "");
    }
  } else if (tag === "OPTION") {
    clone.removeAttribute("selected");
  } else if (tag === "TEXTAREA") {
    // Do not clone user-typed textarea children.
    return clone;
  }

  for (const attr of ["aria-checked", "aria-selected", "aria-pressed"]) {
    const v = clone.getAttribute(attr);
    if (v !== null && /^(?:true|mixed)$/i.test(v.trim())) clone.removeAttribute(attr);
  }

  const ce = clone.getAttribute("contenteditable");
  if (ce !== null && (ce === "" || /^(?:true|plaintext-only)$/i.test(ce.trim()))) {
    return clone;
  }

  for (let child = el.firstChild; child; child = child.nextSibling) {
    if (state.count >= MAX_DIAG_NODES) {
      state.truncated = true;
      break;
    }
    const c = cloneBoundedNode(child, doc, state);
    if (c) clone.appendChild(c);
  }
  return clone;
}

function personalFieldSignal(text: string): boolean {
  if (!text) return false;
  return personalWording(text) || residenceWording(text) || personalShape(text);
}

/** Capture a bounded, sanitized structural DOM snapshot and redacted field inventory for the current frame. */
export function captureDiagFrame(frameId = 0): RawDiagFrameResult {
  const doc = document;
  const state = { count: 0, truncated: false };
  let rawHtml = "";
  if (doc.documentElement) {
    const cloned = cloneBoundedNode(doc.documentElement, doc, state);
    if (cloned && cloned.nodeType === Node.ELEMENT_NODE) {
      rawHtml = `<!doctype html>\n${(cloned as Element).outerHTML}`;
    }
  }

  let htmlTruncated = state.truncated;
  const encoder = new TextEncoder();
  if (encoder.encode(rawHtml).length > MAX_DIAG_HTML_BYTES) {
    htmlTruncated = true;
    // Slice conservatively by code units until UTF-8 byte length is within MAX_DIAG_HTML_BYTES.
    let hi = Math.min(rawHtml.length, MAX_DIAG_HTML_BYTES);
    while (hi > 0 && encoder.encode(rawHtml.slice(0, hi)).length > MAX_DIAG_HTML_BYTES) {
      hi = Math.floor(hi * 0.9);
    }
    rawHtml = rawHtml.slice(0, hi);
  }

  const sanitized = sanitizeHtml(rawHtml, { rejectViolations: false });
  const domFingerprint = computeDomFingerprint(sanitized.html);

  const scan = scanForm(doc);
  const fields: DiagFieldEntry[] = [];
  const totalRefs = scan.refs.length;
  for (const ref of scan.refs.slice(0, MAX_DIAG_FIELDS)) {
    const info = ref.info;
    const kindRaw = typeof info.kind === "string" ? info.kind : "";
    const labelRaw = typeof info.label === "string" ? info.label : "";
    const nameRaw = typeof info.name === "string" ? info.name : "";
    const autoIdRaw = typeof info.automationId === "string" ? info.automationId : "";
    const acRaw = typeof info.autocomplete === "string" ? info.autocomplete : "";
    const cls = classify({ kind: (kindRaw || "other") as typeof info.kind, label: labelRaw, name: nameRaw, autocomplete: acRaw });
    const acMeaning = acRaw !== "" ? autocompleteKey(acRaw) : "";
    const withheld = cls !== "standard"
      || personalFieldSignal(labelRaw.slice(0, 1000))
      || personalFieldSignal(nameRaw)
      || personalFieldSignal(camelWords(nameRaw))
      || personalFieldSignal(autoIdRaw)
      || personalFieldSignal(camelWords(autoIdRaw))
      || personalFieldSignal(acRaw)
      || personalFieldSignal(camelWords(acRaw))
      || (acMeaning !== "" && personalFieldSignal(acMeaning));
    const widget: WidgetName = (WIDGETS as readonly string[]).includes(ref.widget) ? ref.widget as WidgetName : "";
    fields.push({
      kind: KIND_RE.test(kindRaw) ? kindRaw : "",
      widget,
      cls,
      label: withheld ? "" : cleanText(labelRaw, MAX_LABEL),
      name: withheld ? "" : cleanIdent(nameRaw),
      automationId: withheld ? "" : cleanIdent(autoIdRaw),
      autocomplete: withheld ? "" : cleanIdent(acRaw),
      required: info.required === true,
      options: Array.isArray(info.options) ? Math.min(info.options.length, 10_000) : 0,
      hasValue: Array.isArray(info.value) && info.value.some(v => typeof v === "string" && v.trim() !== ""),
    });
  }

  let portal = "other";
  try { portal = detectPortal(doc, location.href).id; } catch { /* default "other" */ }

  return {
    frameId,
    host: (location.hostname || "").toLowerCase(),
    portal,
    domFingerprint,
    html: sanitized.html,
    htmlTruncated,
    nodeCount: state.count,
    fields,
    fieldsDropped: Math.max(0, totalRefs - fields.length),
    violations: sanitized.violations,
  };
}

const g = globalThis as Record<string, unknown>;
if (typeof g.__vaniDiagCapture !== "function") {
  g.__vaniDiagCapture = captureDiagFrame;
}
