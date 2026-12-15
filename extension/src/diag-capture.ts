// On-demand selector synthesis and redacted DOM snapshot capture.
// Bundled only into diag-capture.js (injected lazily via chrome.scripting.executeScript)
// so heavy DOM serialization never enters content.js, popup.js, or background.js.
import { scanForm } from "./extract";
import type { FieldSelectorSet, RedactedDomSnapshot } from "./fillreportwire";

const MAX_SNAPSHOT_NODES = 4000;
const MAX_SNAPSHOT_BYTES = 256 * 1024;
const MAX_TEXT_LEN = 120;

const SKIP_TAGS = new Set(["script", "style", "noscript", "svg", "canvas", "video", "audio", "iframe", "object", "embed", "template"]);
const VOID_TAGS = new Set(["area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr"]);

/** Structural attributes safe to keep in a redacted snapshot (values still PII-redacted). */
const SAFE_ATTRS = new Set([
  "id", "name", "type", "role", "class", "for", "autocomplete", "required", "disabled",
  "multiple", "checked", "selected", "readonly", "maxlength", "minlength", "pattern",
  "data-automation-id", "data-qa", "data-testid", "data-step", "data-field",
  "aria-label", "aria-labelledby", "aria-describedby", "aria-required", "aria-disabled",
  "aria-expanded", "aria-selected", "aria-checked", "aria-current", "aria-haspopup",
  "aria-controls", "aria-owns", "aria-invalid", "aria-multiline", "aria-multiselectable",
  "placeholder", "title", "tabindex",
]);

const CSRF_NAME_RE = /(?:^|[_.\-[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|__viewstate|__eventvalidation|viewstate|captcha|turnstile|nonce|signature|session_?id|jwt|bearer|auth_?token|access_?token|id_?token)(?:$|[_.\-\]])/i;
const EMAIL_RE = /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g;
const PHONE_RE = /(?<!\d)(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}(?!\d)/g;
const SSN_RE = /\b\d{3}-\d{2}-\d{4}\b/g;
const CARD_RE = /\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b/g;
const TOKEN_RE = /\b(?:eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|Bearer\s+[A-Za-z0-9._~+/=-]{20,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9_-]{20,}|(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35})\b/gi;
const URL_RE = /https?:\/\/[^\s"'<>]+/gi;
const DYNAMIC_ID_RE = /[0-9a-f]{16}|^([A-Za-z]+)-\d+--/;

function escapeAttr(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function escapeText(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

/** Redact PII, tokens, and URLs in text or attribute values into safe type tokens. */
export function redactText(raw: string, replaceFreeText = false): string {
  let s = raw.replace(/\s+/g, " ").trim();
  if (!s) return "";
  s = s
    .replace(TOKEN_RE, "[token]")
    .replace(EMAIL_RE, "[email]")
    .replace(SSN_RE, "[ssn]")
    .replace(CARD_RE, "[number]")
    .replace(PHONE_RE, "[phone]")
    .replace(URL_RE, "[url]");
  if (replaceFreeText) {
    if (/^\[(email|phone|ssn|token|number|url)\]$/.test(s)) return s;
    return "[text]";
  }
  return s.slice(0, MAX_TEXT_LEN);
}

function cssEscape(val: string): string {
  return val.replace(/([^A-Za-z0-9_-])/g, "\\$1");
}

function nthOfTypePath(el: Element): string {
  const parts: string[] = [];
  let cur: Element | null = el;
  for (let depth = 0; cur && depth < 5; depth++) {
    const tag = cur.localName || "div";
    if (cur.id && !DYNAMIC_ID_RE.test(cur.id)) {
      parts.unshift(`#${cssEscape(cur.id)}`);
      break;
    }
    let idx = 1;
    let sib = cur.previousElementSibling;
    while (sib) {
      if (sib.localName === tag) idx++;
      sib = sib.previousElementSibling;
    }
    parts.unshift(`${tag}:nth-of-type(${idx})`);
    cur = cur.parentElement;
    if (!cur || cur.localName === "body" || cur.localName === "html") break;
  }
  return parts.join(" > ");
}

/** Synthesize a stable primary CSS selector plus fallback selectors for a form control. */
export function synthesizeSelectors(el: HTMLElement): { primary: string; fallbacks: string[] } {
  const candidates: string[] = [];
  const tag = el.localName || "input";

  for (const attr of ["data-automation-id", "data-qa", "data-testid"] as const) {
    const v = el.getAttribute(attr)?.trim();
    if (v && v.length <= 80) candidates.push(`${tag}[${attr}="${cssEscape(v)}"]`);
  }

  if (el.id && el.id.length <= 80 && !DYNAMIC_ID_RE.test(el.id)) {
    candidates.push(`#${cssEscape(el.id)}`);
  }

  const name = el.getAttribute("name")?.trim();
  if (name && name.length <= 80 && !CSRF_NAME_RE.test(name)) {
    const type = tag === "input" ? el.getAttribute("type")?.toLowerCase() : null;
    candidates.push(type ? `${tag}[name="${cssEscape(name)}"][type="${cssEscape(type)}"]` : `${tag}[name="${cssEscape(name)}"]`);
  }

  const ariaLabel = el.getAttribute("aria-label")?.trim();
  if (ariaLabel && ariaLabel.length <= 80) {
    const safe = redactText(ariaLabel, false);
    if (safe && !/\[(email|phone|ssn|token)\]/.test(safe)) {
      candidates.push(`${tag}[aria-label="${cssEscape(safe)}"]`);
    }
  }

  const pathSel = nthOfTypePath(el);
  if (pathSel) candidates.push(pathSel);

  const unique = [...new Set(candidates)];
  return {
    primary: unique[0] ?? tag,
    fallbacks: unique.slice(1, 4),
  };
}

/** Deterministic 64-bit FNV-1a hex fingerprint over structural DOM controls (stable across prose/whitespace changes). */
export function computeStructuralFingerprint(html: string): string {
  const tokens: string[] = [];
  const tagRe = /<(form|fieldset|input|select|textarea|button|label|section|div)\b([^>]*)>/gi;
  let m: RegExpExecArray | null;
  while ((m = tagRe.exec(html)) !== null) {
    const tag = m[1]!.toLowerCase();
    const attrs = m[2] ?? "";
    const keep: string[] = [tag];
    for (const attr of ["type", "name", "role", "data-automation-id", "data-qa", "data-testid", "autocomplete"]) {
      const am = new RegExp(`\\b${attr}\\s*=\\s*"([^"]*)"`, "i").exec(attrs);
      if (am && am[1]) keep.push(`${attr}=${am[1].toLowerCase().slice(0, 48)}`);
    }
    if (tag !== "div" || keep.length > 1) tokens.push(keep.join("|"));
  }
  let h1 = 0x811c9dc5n;
  let h2 = 0xcbf29ce484222325n;
  const payload = tokens.join("\n");
  for (let i = 0; i < payload.length; i++) {
    const c = BigInt(payload.charCodeAt(i));
    h1 ^= c;
    h1 = (h1 * 0x01000193n) & 0xffffffffn;
    h2 ^= c;
    h2 = (h2 * 0x100000001b3n) & 0xffffffffffffffffn;
  }
  return h2.toString(16).padStart(16, "0");
}

function isChoiceInput(el: Element): boolean {
  const t = (el.getAttribute("type") ?? "").toLowerCase();
  return el.localName === "input" && (t === "radio" || t === "checkbox");
}

function isLabelLikeElement(el: Element): boolean {
  const tag = el.localName;
  return tag === "label" || tag === "legend" || tag === "option" || tag === "h1" || tag === "h2" || tag === "h3" || tag === "h4" || tag === "button";
}

function pickFormRoot(doc: Document): Element {
  const forms = Array.from(doc.querySelectorAll("form"));
  if (forms.length === 1) return forms[0]!;
  if (forms.length > 1) {
    let best = forms[0]!;
    let bestCount = best.querySelectorAll("input,select,textarea,[role='combobox']").length;
    for (const f of forms.slice(1)) {
      const c = f.querySelectorAll("input,select,textarea,[role='combobox']").length;
      if (c > bestCount) { best = f; bestCount = c; }
    }
    return best;
  }
  return doc.querySelector("main, [role='main']") ?? doc.body ?? doc.documentElement;
}

/** Serialize a redacted DOM snapshot of the form region, stripping all input values, free text, tokens, and PII. */
export function captureRedactedSnapshot(
  root: ParentNode,
  opts: { maxNodes?: number; maxBytes?: number } = {},
): RedactedDomSnapshot {
  const maxNodes = opts.maxNodes ?? MAX_SNAPSHOT_NODES;
  const maxBytes = opts.maxBytes ?? MAX_SNAPSHOT_BYTES;
  const startEl = "body" in root ? pickFormRoot(root as Document) : (root as Element);

  let nodes = 0;
  let truncated = false;
  let bytes = 0;
  const chunks: string[] = [];

  const push = (s: string): boolean => {
    if (bytes + s.length > maxBytes) { truncated = true; return false; }
    chunks.push(s);
    bytes += s.length;
    return true;
  };

  const serializeNode = (node: Node, insideLabel: boolean): void => {
    if (truncated) return;
    if (node.nodeType === 3) {
      const raw = node.textContent ?? "";
      if (!raw.trim()) return;
      const redacted = redactText(raw, !insideLabel);
      if (redacted) push(escapeText(redacted));
      return;
    }
    if (node.nodeType !== 1) return;
    const el = node as Element;
    const tag = (el.localName || "div").toLowerCase();
    if (SKIP_TAGS.has(tag)) return;
    // Skip Vani's own injected UI host.
    if (el.hasAttribute("data-vani-ui")) return;
    // Skip CSRF / hidden token inputs completely.
    const nameAttr = el.getAttribute("name") ?? "";
    const typeAttr = (el.getAttribute("type") ?? "").toLowerCase();
    if (tag === "input" && (typeAttr === "hidden" || CSRF_NAME_RE.test(nameAttr))) return;

    if (++nodes > maxNodes) { truncated = true; return; }

    let open = `<${tag}`;
    const attrs = el.attributes ? Array.from(el.attributes) : [];
    for (const a of attrs) {
      const an = a.name.toLowerCase();
      if (!SAFE_ATTRS.has(an)) continue;
      if (an === "value") continue;
      const av = an === "placeholder" || an === "title" || an === "aria-label"
        ? redactText(a.value, false)
        : redactText(a.value, false);
      if (an === "required" || an === "disabled" || an === "multiple" || an === "readonly") {
        open += ` ${an}`;
      } else if (av !== "") {
        open += ` ${an}="${escapeAttr(av)}"`;
      }
    }
    if (isChoiceInput(el)) {
      const val = redactText(el.getAttribute("value") ?? "", false);
      if (val) open += ` value="${escapeAttr(val)}"`;
    } else if (tag === "input" && typeAttr !== "submit" && typeAttr !== "button" && typeAttr !== "reset") {
      const rawVal = (el as HTMLInputElement).value ?? el.getAttribute("value") ?? "";
      if (rawVal.trim() !== "") {
        const token = typeAttr === "email" ? "[email]" : typeAttr === "tel" ? "[phone]" : "[text]";
        open += ` data-redacted-value="${token}"`;
      }
    }
    open += ">";
    if (!push(open)) return;

    if (VOID_TAGS.has(tag)) return;
    if (tag === "textarea") {
      const rawVal = (el as HTMLTextAreaElement).value ?? el.textContent ?? "";
      if (rawVal.trim() !== "") push("[text]");
      push(`</${tag}>`);
      return;
    }

    const nextInsideLabel = insideLabel || isLabelLikeElement(el);
    for (const child of Array.from(el.childNodes)) {
      if (truncated) break;
      serializeNode(child, nextInsideLabel);
    }
    push(`</${tag}>`);
  };

  if (startEl) serializeNode(startEl, false);
  const html = chunks.join("");
  const domFingerprint = computeStructuralFingerprint(html);
  return {
    html,
    domFingerprint,
    nodeCount: nodes,
    truncated,
  };
}

/** Capture both redacted DOM snapshot and synthesized selectors for every field (including disabled). */
export function capturePageDiagnostics(doc: Document = document): {
  snapshot: RedactedDomSnapshot;
  selectors: FieldSelectorSet[];
  domFingerprint: string;
} {
  const scan = scanForm(doc, { includeDisabled: true });
  const selectors: FieldSelectorSet[] = scan.refs.map((ref, index) => {
    const el = ref.els[0];
    const sel = el ? synthesizeSelectors(el) : { primary: "", fallbacks: [] };
    return {
      index,
      primary: sel.primary,
      fallbacks: sel.fallbacks,
      ...(ref.framePath ? { framePath: ref.framePath } : {}),
      ...(ref.shadowPath ? { shadowPath: ref.shadowPath } : {}),
    };
  });
  const snapshot = captureRedactedSnapshot(doc);
  return {
    snapshot,
    selectors,
    domFingerprint: snapshot.domFingerprint,
  };
}
