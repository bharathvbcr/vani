// Opt-in diagnostic capture pre-stripper, value-free field inventory builder,
// and chunking helper. Invoked only on explicit popup export; never on Fill.
import { scrubContactTokens } from "./legal";
import type { FillReport } from "./fillreportwire";

export const DIAG_CHUNK_BYTES = 256 * 1024;
export const MAX_DIAG_CHUNKS = 16;
export const MAX_DIAG_PAYLOAD_BYTES = 2 * 1024 * 1024;

export interface DiagnosticFieldRow {
  kind: string;
  widget: string;
  cls: string;
  label: string;
  name: string;
  automationId: string;
  autocomplete: string;
  required: boolean;
  options: number;
}

export interface DiagnosticCapturePayload {
  version: 1;
  portal: string;
  host: string;
  captured_at: string;
  html: string;
  inventory: DiagnosticFieldRow[];
  trace?: FillReport;
}

export interface DiagnosticFieldSource {
  info: {
    kind: string;
    label: string;
    name: string;
    automationId: string;
    autocomplete: string;
    options: readonly string[];
    required: boolean;
  };
  widget: string;
}

const STRIP_ATTRS = new Set([
  "value", "checked", "selected", "aria-checked", "aria-selected",
  "aria-valuenow", "aria-valuetext", "data-value", "data-selected-value",
  "data-initial-value", "data-automation-value",
]);
const CHOICE_SEL = "[data-automation-id='selectedItem'],[data-automation-id='selectedItemList'] li,button[aria-haspopup='listbox'],[role='combobox'],[role='option'][aria-selected='true']";

function clearText(n: Node): void {
  for (const c of Array.from(n.childNodes)) {
    if (c.nodeType === 3) c.textContent = "";
    else if (c.nodeType === 1) clearText(c);
  }
}

export function prestripDocument(doc: Document): string {
  const root = doc.documentElement;
  if (!root) return "<!DOCTYPE html><html><body></body></html>";
  const clone = root.cloneNode(true) as HTMLElement;
  for (const el of Array.from(clone.querySelectorAll("script,noscript,template,iframe,object,embed"))) el.remove();
  if (clone.ownerDocument?.createTreeWalker) {
    const w = clone.ownerDocument.createTreeWalker(clone, 128);
    const cs: Node[] = [];
    for (let n = w.nextNode(); n; n = w.nextNode()) cs.push(n);
    for (const c of cs) c.parentNode?.removeChild(c);
  }
  for (const el of [clone, ...Array.from(clone.querySelectorAll("*"))]) {
    for (const a of Array.from(el.attributes)) {
      const k = a.name.toLowerCase();
      if (k.startsWith("on") || STRIP_ATTRS.has(k)
        || ((k === "href" || k === "src" || k === "action" || k === "formaction") && /^\s*javascript:/i.test(a.value))) {
        el.removeAttribute(a.name);
      }
    }
    const tag = el.tagName.toLowerCase();
    if (tag === "textarea") el.textContent = "";
    else if (tag === "input") { const i = el as HTMLInputElement; i.defaultValue = i.value = ""; i.defaultChecked = i.checked = false; }
    else if (tag === "option") { const o = el as HTMLOptionElement; o.defaultSelected = o.selected = false; }
  }
  for (const el of Array.from(clone.querySelectorAll(CHOICE_SEL))) clearText(el);
  return `<!DOCTYPE html>\n${clone.outerHTML}`;
}

export function buildFieldInventory(
  refs: readonly DiagnosticFieldSource[],
  classifySensitivity: (info: DiagnosticFieldSource["info"]) => string,
): DiagnosticFieldRow[] {
  return refs.map(r => ({
    kind: r.info.kind,
    widget: r.widget,
    cls: classifySensitivity(r.info),
    label: scrubContactTokens(r.info.label || "").replace(/\s+/g, " ").trim().slice(0, 120),
    name: (r.info.name || "").slice(0, 80),
    automationId: (r.info.automationId || "").slice(0, 80),
    autocomplete: (r.info.autocomplete || "").slice(0, 64),
    required: !!r.info.required,
    options: r.info.options?.length ?? 0,
  }));
}

export function chunkDiagnosticPayload(json: string, maxBytes = DIAG_CHUNK_BYTES): string[] {
  const enc = new TextEncoder();
  const total = enc.encode(json).byteLength;
  if (total > MAX_DIAG_PAYLOAD_BYTES) throw new Error("diagnostic capture too large");
  if (total <= maxBytes) return [json];
  const out: string[] = [];
  for (let i = 0; i < json.length;) {
    let end = Math.min(json.length, i + maxBytes);
    if (end < json.length && json.charCodeAt(end - 1) >= 0xd800 && json.charCodeAt(end - 1) <= 0xdbff) end--;
    let s = json.slice(i, end);
    while (enc.encode(s).byteLength > maxBytes && end > i + 1) {
      end = i + Math.max(1, Math.floor((end - i) * (maxBytes / enc.encode(s).byteLength) * 0.95));
      if (end < json.length && json.charCodeAt(end - 1) >= 0xd800 && json.charCodeAt(end - 1) <= 0xdbff) end--;
      s = json.slice(i, end);
    }
    out.push(s);
    i = end;
    if (out.length > MAX_DIAG_CHUNKS) throw new Error("diagnostic capture too many chunks");
  }
  return out;
}
