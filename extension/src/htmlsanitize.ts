// Pure, browser- and CLI-safe HTML sanitization, violation scanning, and structural DOM
// fingerprinting shared by `extension/src/diag-capture-entry.ts` (on-demand diagnostic bundle
// capture) and `extension/scripts/sanitize-fixture.ts` (local CLI fixture import).
// Zero Node-only imports and zero DOM globals.
import { IDENT_OVERFLOW, holdsIdentifying } from "./privacy";

export const ALL_ATS_PORTALS = [
  "greenhouse",
  "workday",
  "lever",
  "ashby",
  "smartrecruiters",
  "bamboohr",
  "workable",
  "jobvite",
  "icims",
  "successfactors",
  "taleo",
  "rippling",
  "linkedin",
  "indeed",
] as const;

export type AtsPortal = (typeof ALL_ATS_PORTALS)[number];

export type FixtureSourceKind = "real_capture" | "synthetic";

export interface FixtureViolation {
  kind: "script" | "remote_url" | "csrf_token" | "secret" | "pii" | "embedded_state";
  detail: string;
}

export interface SanitizeOptions {
  portal?: string;
  host?: string;
  capturedAt?: string;
  /** If true (default), throw when residual PII or forbidden patterns remain after sanitization. */
  rejectViolations?: boolean;
  /** Optional allowlist of exact email addresses (e.g. corporate legal contact in a fixture). */
  allowedEmails?: string[];
  /** Optional bank + Jarvis identifying words to scan for after sanitization (fail-closed on IDENT_OVERFLOW). */
  identifyingWords?: readonly string[];
  /** If true, strip unrelated marketing chrome (<header>, <footer>, <nav>, <aside>) that holds no form controls. */
  pruneChrome?: boolean;
  /** If true, run `annotateHtml` (when provided) to attach declarative `data-eval-widget` descriptors. */
  annotateWidgets?: boolean;
  /** Optional widget-annotator hook injected by the CLI (`annotateEvalWidgets`) so extension bundles never pull test code. */
  annotateHtml?: (html: string) => { html: string; annotated: number };
}

export interface SanitizeResult {
  html: string;
  stats: {
    scriptsRemoved: number;
    eventHandlersRemoved: number;
    remoteUrlsStripped: number;
    csrfTokensRemoved: number;
    valuesCleared: number;
    stateBlocksRemoved: number;
    chromePruned: number;
    widgetsAnnotated: number;
  };
  violations: FixtureViolation[];
}

export interface ScanViolationOptions {
  /** Optional allowlist of exact strings (e.g. corporate legal contact in a pre-existing fixture). */
  allowedEmails?: string[];
  /** Optional bank + Jarvis identifying words to scan for (fail-closed on IDENT_OVERFLOW). */
  identifyingWords?: readonly string[];
}

const CHOICE_INPUT_TYPES = new Set(["radio", "checkbox", "submit", "button", "reset", "image"]);
const CSRF_NAME_RE = /(?:^|[_.\-[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|__viewstate|__eventvalidation|viewstate|samlrequest|relaystate|g-recaptcha-response|h-captcha-response|cf-turnstile-response|captcha|turnstile|nonce|signature|session_?id|jsessionid|phpsessid|li_at|jwt|bearer|auth_?token|access_?token|id_?token)(?:$|[_.\-\]])/i;
const PERSONAL_INPUT_NAME_RE = /(?:first|last|full|given|family|email|mail|phone|tel|mobile|cell|address|street|city|zip|postal|ssn|social|linkedin|github|portfolio|website|name)/i;

// Data attributes that commonly carry serialized SPA hydration state, GraphQL/Apollo caches,
// or logged-in user/candidate profile payloads in modern ATS frontends.
const STATE_ATTR_NAMES_RE = /\s+\b(data-(?:react-props|props|initial-state|state|hydration|apollo-state|page|user|current-user|session|profile|candidate|applicant|auth|config|bootstrap|preloaded-state|nuxt|next))\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi;
const SENSITIVE_STATE_ATTR_SCAN_RE = /\s\b(data-(?:user|current-user|session|profile|candidate|applicant|auth|initial-state|apollo-state|preloaded-state|hydration))\s*=/i;

export const SECRET_PATTERNS: Array<{ name: string; re: RegExp }> = [
  { name: "JWT", re: /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b/g },
  { name: "AWS access key", re: /\bAKIA[0-9A-Z]{16}\b/g },
  { name: "GitHub token", re: /\bgh[pousr]_[A-Za-z0-9]{20,}\b/g },
  { name: "API key", re: /\bsk-[A-Za-z0-9_-]{20,}\b/g },
  { name: "Stripe key", re: /\b(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}\b/g },
  { name: "Slack token", re: /\bxox[baprs]-[A-Za-z0-9-]{10,}\b/g },
  { name: "Google API key", re: /\bAIza[0-9A-Za-z_-]{35}\b/g },
  { name: "Bearer token", re: /\bBearer\s+[A-Za-z0-9._~+/=-]{20,}\b/gi },
  { name: "Session cookie", re: /\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}/gi },
  { name: "Set-Cookie header", re: /\bSet-Cookie\s*:\s*[^;\r\n]{8,}/gi },
];

export const SSN_RE = /\b\d{3}-\d{2}-\d{4}\b/g;
export const CREDIT_CARD_RE = /\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b/g;
export const EMAIL_RE = /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g;
export const PHONE_RE = /(?<!\d)(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}(?!\d)/g;

/** Neutral placeholder labels permitted inside listbox/dropdown buttons after redaction. */
const SAFE_SELECT_PLACEHOLDER_RE = /^(?:|select(?:\s+one|\s+an?\s+option|\.\.\.)?|choose(?:\s+one|\s+an?\s+option|\.\.\.)?|none|--|—|-)$/i;

/** Workday/custom dropdown button automation-id hints whose button text echoes the user's selected value. */
const DROPDOWN_AUTOID_RE = /(?:dropdown|selectwidget|select-?button|combobox|listbox|gender|ethnicity|race|veteran|disability|sponsorship|workauth|country)/i;

interface TagAttr {
  /** Lower-cased attribute name. */
  name: string;
  /** Raw value text, or null for a bare attribute with no "=". */
  value: string | null;
  /** Offsets of the whole attribute (name through value and closing quote) within the tag. */
  start: number;
  end: number;
}

// Tokenizes a start tag's attributes the way an HTML parser does: a quoted value is consumed whole, so text inside
// one attribute's value (title="pick type=radio", data-x="value=1") is never read as another attribute.
function parseTagAttrs(tag: string): TagAttr[] {
  const attrs: TagAttr[] = [];
  const n = tag.length;
  const isSpace = (c: string) => c === " " || c === "\t" || c === "\n" || c === "\r" || c === "\f";
  let i = 0;
  if (tag[i] === "<") {
    i++;
    while (i < n && !isSpace(tag[i]!) && tag[i] !== "/" && tag[i] !== ">") i++;
  }
  while (i < n) {
    while (i < n && (isSpace(tag[i]!) || tag[i] === "/")) i++;
    if (i >= n || tag[i] === ">") break;
    const start = i;
    i++;
    while (i < n && !isSpace(tag[i]!) && tag[i] !== "/" && tag[i] !== ">" && tag[i] !== "=") i++;
    const name = tag.slice(start, i).toLowerCase();
    let j = i;
    while (j < n && isSpace(tag[j]!)) j++;
    if (tag[j] !== "=") {
      attrs.push({ name, value: null, start, end: i });
      continue;
    }
    j++;
    while (j < n && isSpace(tag[j]!)) j++;
    const q = tag[j];
    if (q === '"' || q === "'") {
      const close = tag.indexOf(q, j + 1);
      const valueEnd = close < 0 ? n : close;
      attrs.push({ name, value: tag.slice(j + 1, valueEnd), start, end: close < 0 ? n : close + 1 });
      i = close < 0 ? n : close + 1;
    } else {
      let k = j;
      while (k < n && !isSpace(tag[k]!) && tag[k] !== ">") k++;
      attrs.push({ name, value: tag.slice(j, k), start, end: k });
      i = k;
    }
  }
  return attrs;
}

/** The first attribute named `name` (as a browser keeps the first of duplicates), read quote-aware. */
function findAttr(tag: string, name: string): TagAttr | undefined {
  const want = name.toLowerCase();
  return parseTagAttrs(tag).find(a => a.name === want);
}

function attrValue(tag: string, name: string): string | null {
  return findAttr(tag, name)?.value ?? null;
}

/** Remove all occurrences of an attribute name from a start tag using quote-aware parsing. */
function removeTagAttr(tag: string, name: string): { tag: string; removed: boolean } {
  const want = name.toLowerCase();
  const attrs = parseTagAttrs(tag).filter(a => a.name === want);
  if (attrs.length === 0) return { tag, removed: false };
  let out = tag;
  for (let i = attrs.length - 1; i >= 0; i--) {
    const a = attrs[i]!;
    let start = a.start;
    while (start > 0 && /\s/.test(out[start - 1]!)) start--;
    out = out.slice(0, start) + out.slice(a.end);
  }
  return { tag: out, removed: true };
}

const NAMED_ENTITIES: Record<string, string> = {
  colon: ":",
  tab: "\t",
  newline: "\n",
  sol: "/",
  amp: "&",
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  commat: "@",
  period: ".",
  plus: "+",
};

export function decodeHtmlEntities(input: string): string {
  return input
    .replace(/&#x([0-9a-f]+);?/gi, (_, hex: string) => {
      const cp = Number.parseInt(hex, 16);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : "";
    })
    .replace(/&#(\d+);?/g, (_, dec: string) => {
      const cp = Number.parseInt(dec, 10);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : "";
    })
    .replace(/&([a-z]+);/gi, (whole, name: string) => NAMED_ENTITIES[name.toLowerCase()] ?? whole);
}

function normalizeUriForSchemeCheck(rawVal: string): string {
  return decodeHtmlEntities(rawVal).replace(/[\u0000-\u0020]+/g, "").toLowerCase();
}

function isDangerousScriptUri(rawVal: string): boolean {
  const norm = normalizeUriForSchemeCheck(rawVal);
  return norm.startsWith("javascript:") || norm.startsWith("vbscript:") || norm.startsWith("data:text/html");
}

function isRemoteAssetUrl(rawVal: string, allowEmbedded = false): boolean {
  const decoded = decodeHtmlEntities(rawVal).trim();
  const norm = normalizeUriForSchemeCheck(rawVal);
  if (norm.startsWith("http:") || norm.startsWith("https:") || norm.startsWith("//")) return true;
  return allowEmbedded && /https?:\/\//i.test(decoded);
}

/** Quote-aware start tag body matcher: a > inside a quoted attribute value does not end the tag. */
const TAG_BODY = `(?:[^>"']|"[^"]*"|'[^']*')*`;

/** Page chrome --prune-chrome may drop: a block of these holding no application control. */
const CHROME_TAGS = "header|footer|nav|aside";
const CHROME_TAG_RE = new RegExp(`<(/?)(${CHROME_TAGS})\\b${TAG_BODY}>`, "gi");
const APPLICATION_CONTROL =
  /<(?:form|input|select|textarea|button)\b|\bcontenteditable\s*=\s*(?:"(?:true|plaintext-only|)"|'(?:true|plaintext-only|)'|true|plaintext-only)|\brole\s*=\s*["']?(?:radiogroup|radio|combobox|listbox|option|checkbox|switch|textbox|searchbox|spinbutton|slider|button|menuitemcheckbox|menuitemradio)\b/i;

function pruneChromeBlocks(html: string): { html: string; removed: number } {
  let out = html;
  let removed = 0;
  let from = 0;
  for (;;) {
    CHROME_TAG_RE.lastIndex = from;
    let open: RegExpExecArray | null = null;
    for (let m = CHROME_TAG_RE.exec(out); m; m = CHROME_TAG_RE.exec(out)) {
      if (m[1] === "") { open = m; break; }
    }
    if (!open) break;
    const name = open[2]!.toLowerCase();
    let depth = 1;
    let end = -1;
    for (let m = CHROME_TAG_RE.exec(out); m; m = CHROME_TAG_RE.exec(out)) {
      if (m[2]!.toLowerCase() !== name) continue;
      depth += m[1] === "/" ? -1 : 1;
      if (depth === 0) { end = m.index + m[0].length; break; }
    }
    const afterOpen = open.index + open[0].length;
    if (end < 0) { from = afterOpen; continue; }
    if (APPLICATION_CONTROL.test(out.slice(open.index, end))) { from = afterOpen; continue; }
    out = out.slice(0, open.index) + out.slice(end);
    removed++;
    from = open.index;
  }
  return { html: out, removed };
}

/** Whether a <button> tag is a custom dropdown/listbox/combobox button whose text echoes the user's selected value. */
function isChoiceEchoButton(openTag: string): boolean {
  const haspopup = (attrValue(openTag, "aria-haspopup") ?? "").toLowerCase().trim();
  if (haspopup === "listbox" || haspopup === "true") return true;
  const role = (attrValue(openTag, "role") ?? "").toLowerCase().trim();
  if (role === "combobox" || role === "listbox") return true;
  const autoId = (attrValue(openTag, "data-automation-id") ?? "").trim();
  if (autoId !== "" && DROPDOWN_AUTOID_RE.test(autoId)) {
    const type = (attrValue(openTag, "type") ?? "button").toLowerCase().trim();
    if (type !== "submit" && type !== "reset") return true;
  }
  return false;
}

/** Strip inner HTML tags to read visible text of a button/container. */
function plainInnerText(inner: string): string {
  return decodeHtmlEntities(inner.replace(/<[^>]*>/g, " ")).replace(/\s+/g, " ").trim();
}

const TARGET_CONTAINER_RE = new RegExp(`<(/?)(ul|ol|div|span|p)\\b${TAG_BODY}>`, "gi");

/**
 * Empty inner content of Workday selected-item chip lists (`selectedItemList`/`selectedItem`),
 * uploaded file previews (`file-upload-item`/`file-preview`), and `contenteditable` regions.
 * Uses tag-depth scanning so nested targets inside wrapper `<div>`s are never skipped.
 */
function clearTargetedContainers(html: string): { html: string; cleared: number } {
  let out = html;
  let cleared = 0;
  let from = 0;
  for (;;) {
    TARGET_CONTAINER_RE.lastIndex = from;
    let open: RegExpExecArray | null = null;
    for (let m = TARGET_CONTAINER_RE.exec(out); m; m = TARGET_CONTAINER_RE.exec(out)) {
      if (m[1] !== "") continue;
      const openTag = m[0];
      const autoId = (attrValue(openTag, "data-automation-id") ?? "").toLowerCase().trim();
      const cls = (attrValue(openTag, "class") ?? "").toLowerCase();
      const ce = attrValue(openTag, "contenteditable");
      const isSelectedList = autoId === "selecteditemlist" || autoId === "selecteditem" || autoId === "file-upload-item" || /\bfile-preview\b/.test(cls);
      const isEditable = ce !== null && (ce === "" || /^(?:true|plaintext-only)$/i.test(ce.trim()));
      if (isSelectedList || isEditable) { open = m; break; }
    }
    if (!open) break;
    const tagName = open[2]!.toLowerCase();
    const afterOpen = open.index + open[0].length;
    let depth = 1;
    let closeStart = -1;
    let closeEnd = -1;
    for (let m = TARGET_CONTAINER_RE.exec(out); m; m = TARGET_CONTAINER_RE.exec(out)) {
      if (m[2]!.toLowerCase() !== tagName) continue;
      depth += m[1] === "" ? 1 : -1;
      if (depth === 0) {
        closeStart = m.index;
        closeEnd = m.index + m[0].length;
        break;
      }
    }
    if (closeStart < 0) { from = afterOpen; continue; }
    const inner = out.slice(afterOpen, closeStart);
    if (inner.trim() === "") { from = closeEnd; continue; }
    out = out.slice(0, afterOpen) + out.slice(closeStart);
    cleared++;
    from = afterOpen + (closeEnd - closeStart);
  }
  return { html: out, cleared };
}

/**
 * Strip scripts, active content, remote asset URLs, CSRF/captcha tokens, prefilled
 * personal values, selected choice states (`<option selected>`, `checked`, `aria-checked`,
 * `aria-selected`, `aria-pressed`), and interactive dropdown/choice button text from raw ATS HTML.
 */
export function sanitizeHtml(rawHtml: string, options: SanitizeOptions = {}): SanitizeResult {
  const stats = {
    scriptsRemoved: 0,
    eventHandlersRemoved: 0,
    remoteUrlsStripped: 0,
    csrfTokensRemoved: 0,
    valuesCleared: 0,
    stateBlocksRemoved: 0,
    chromePruned: 0,
    widgetsAnnotated: 0,
  };

  let html = rawHtml;

  // 0. Optionally prune unrelated marketing chrome (<header>, <footer>, <nav>, <aside>)
  // that does not contain any form controls, keeping committed fixtures compact and fast to load.
  if (options.pruneChrome) {
    const pruned = pruneChromeBlocks(html);
    html = pruned.html;
    stats.chromePruned += pruned.removed;
  }

  // 1. Remove <script>, <noscript>, <object>, <embed>, <applet>, <base> blocks/tags,
  // plus vendor-specific embedded JSON state containers (<template data-state>, #__NEXT_DATA__, etc.).
  html = html.replace(/<script\b[^>]*>[\s\S]*?<\/script\s*>/gi, () => {
    stats.scriptsRemoved++;
    return "";
  });
  html = html.replace(/<script\b[^>]*\/?>/gi, () => {
    stats.scriptsRemoved++;
    return "";
  });
  html = html.replace(/<noscript\b[^>]*>[\s\S]*?<\/noscript\s*>/gi, () => {
    stats.scriptsRemoved++;
    return "";
  });
  html = html.replace(/<(?:object|embed|applet)\b[^>]*>[\s\S]*?<\/(?:object|embed|applet)\s*>/gi, () => {
    stats.scriptsRemoved++;
    return "";
  });
  html = html.replace(/<(?:base|embed)\b[^>]*\/?>/gi, () => {
    stats.remoteUrlsStripped++;
    return "";
  });
  // Remove vendor-specific embedded JSON state containers (linear scan to avoid regex backtracking).
  const stateContainerIdRe = /^(?:__NEXT_DATA__|__NUXT_DATA__|__INITIAL_STATE__|__APOLLO_STATE__|__PRELOADED_STATE__|initial-state|app-state|user-profile-state)$/i;
  const stateContainerDataAttrRe = /^data-(?:initial-state|apollo-state|preloaded-state|hydration|user-profile|session-state)$/i;
  html = html.replace(/<(template|pre|code|div|span)\b[^>]*>/gi, (openTag, tagName: string, offset: number, full: string) => {
    const attrs = parseTagAttrs(openTag);
    const idVal = attrs.find(a => a.name === "id")?.value ?? "";
    const isStateContainer =
      stateContainerIdRe.test(idVal) ||
      attrs.some(a => stateContainerDataAttrRe.test(a.name));
    if (!isStateContainer) return openTag;
    const closeRe = new RegExp(`</${tagName}\\s*>`, "gi");
    closeRe.lastIndex = offset + openTag.length;
    if (!closeRe.exec(full)) return openTag;
    return `<!--VANI_STATE_STRIP_START:${tagName.toLowerCase()}-->`;
  });
  html = html.replace(/<!--VANI_STATE_STRIP_START:(template|pre|code|div|span)-->[\s\S]*?<\/\1\s*>/gi, () => {
    stats.stateBlocksRemoved++;
    return "";
  });

  // 2. Remove external <link> tags (remote stylesheets, preloads, icons, etc.).
  html = html.replace(/<link\b[^>]*>/gi, tag => {
    const href = attrValue(tag, "href");
    if (href && /^(?:https?:|\/\/)/i.test(href.trim())) {
      stats.remoteUrlsStripped++;
      return "";
    }
    return tag;
  });

  // 3. Remove CSRF / meta refresh / session / auth / tracking / remote-URL meta tags.
  html = html.replace(/<meta\b[^>]*>/gi, tag => {
    const name = attrValue(tag, "name") ?? "";
    const prop = attrValue(tag, "property") ?? "";
    const httpEquiv = attrValue(tag, "http-equiv") ?? "";
    const content = attrValue(tag, "content") ?? "";
    if (
      /csrf|xsrf|token|nonce|session|auth|user|profile|candidate|applicant|cookie|api[-_]?key|sentry|datadog|segment|recaptcha|turnstile|hcaptcha/i.test(name) ||
      /csrf|xsrf|token|session|auth/i.test(prop) ||
      /^(?:refresh|set-cookie)$/i.test(httpEquiv) ||
      isRemoteAssetUrl(content, true)
    ) {
      stats.csrfTokensRemoved++;
      return "";
    }
    return tag;
  });

  // 4. Remove third-party captcha / tracking iframes and any iframe carrying srcdoc.
  html = html.replace(/<iframe\b[^>]*>[\s\S]*?<\/iframe\s*>/gi, tag => {
    const src = attrValue(tag, "src") ?? "";
    if (
      /\bsrcdoc\s*=/i.test(tag) ||
      /recaptcha|hcaptcha|turnstile|googletagmanager|doubleclick|analytics/i.test(src) ||
      isRemoteAssetUrl(src) ||
      isDangerousScriptUri(src)
    ) {
      stats.remoteUrlsStripped++;
      return "";
    }
    return tag;
  });
  html = html.replace(/<iframe\b[^>]*\bsrcdoc\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)[^>]*\/?>/gi, () => {
    stats.scriptsRemoved++;
    return "";
  });

  // 5. Remove hidden CSRF/captcha/session/state <input> elements, clear prefilled values on
  // non-choice <input>s, and strip `checked` state on radio/checkbox <input>s.
  html = html.replace(new RegExp(`<input\\b${TAG_BODY}>`, "gi"), tag => {
    const type = (attrValue(tag, "type") ?? "text").toLowerCase().trim();
    const name = attrValue(tag, "name") ?? "";
    const id = attrValue(tag, "id") ?? "";

    if (type === "hidden") {
      const val = (attrValue(tag, "value") ?? "").trim();
      const looksLikeSerializedState =
        (val.startsWith("{") && val.endsWith("}")) ||
        (val.startsWith("[") && val.endsWith("]")) ||
        isRemoteAssetUrl(val, true);
      if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id) || looksLikeSerializedState) {
        stats.csrfTokensRemoved++;
        return "";
      }
    }

    let outTag = tag;
    if (type === "radio" || type === "checkbox") {
      const stripped = removeTagAttr(outTag, "checked");
      if (stripped.removed) {
        stats.valuesCleared++;
        outTag = stripped.tag;
      }
    }

    if (!CHOICE_INPUT_TYPES.has(type) && type !== "hidden") {
      const val = attrValue(outTag, "value");
      if (val !== null && val.length > 0) {
        stats.valuesCleared++;
        const attr = findAttr(outTag, "value")!;
        outTag = `${outTag.slice(0, attr.start)}value=""${outTag.slice(attr.end)}`;
      }
    }
    return outTag;
  });

  // 6. Clear prefilled text inside <textarea> elements (including captcha response textareas).
  html = html.replace(new RegExp(`<textarea\\b(${TAG_BODY})>([\\s\\S]*?)</textarea\\s*>`, "gi"), (whole, attrs: string, inner: string) => {
    const name = attrValue(`<textarea ${attrs}>`, "name") ?? "";
    const id = attrValue(`<textarea ${attrs}>`, "id") ?? "";
    if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id)) {
      stats.csrfTokensRemoved++;
      return "";
    }
    if (inner.trim().length > 0) {
      stats.valuesCleared++;
      return `<textarea${attrs}></textarea>`;
    }
    return whole;
  });

  // 6b. A selected <option> is the user's choice, not page structure: drop the selection (the option list stays).
  html = html.replace(new RegExp(`<option\\b${TAG_BODY}>`, "gi"), tag => {
    const stripped = removeTagAttr(tag, "selected");
    if (stripped.removed) stats.valuesCleared++;
    return stripped.tag;
  });

  // 6c. Strip ARIA selection states (`aria-checked`, `aria-selected`, `aria-pressed`) on any element
  // so chosen self-ID, sponsorship, or toggle states never survive in the snapshot.
  html = html.replace(new RegExp(`<([a-z][a-z0-9-]*)\\b${TAG_BODY}>`, "gi"), tag => {
    let outTag = tag;
    for (const attr of ["aria-checked", "aria-selected", "aria-pressed"]) {
      const val = attrValue(outTag, attr);
      if (val !== null && /^(?:true|mixed)$/i.test(val.trim())) {
        const stripped = removeTagAttr(outTag, attr);
        if (stripped.removed) {
          stats.valuesCleared++;
          outTag = stripped.tag;
        }
      }
    }
    return outTag;
  });

  // 6d. Clear interactive dropdown/listbox/combobox button text that can echo selected Workday,
  // self-ID, or sponsorship values (e.g. `<button aria-haspopup="listbox">United States</button>`).
  html = html.replace(new RegExp(`(<button\\b${TAG_BODY}>)([\\s\\S]*?)(</button\\s*>)`, "gi"), (whole, openTag: string, inner: string, closeTag: string) => {
    if (!isChoiceEchoButton(openTag)) return whole;
    const text = plainInnerText(inner);
    if (text === "" || SAFE_SELECT_PLACEHOLDER_RE.test(text)) return whole;
    stats.valuesCleared++;
    return `${openTag}Select One${closeTag}`;
  });

  // 6e. Clear selected item chip lists (Workday `selectedItemList`), uploaded file previews
  // (`file-upload-item`, `file-preview`), and `contenteditable` user text using tag-depth scanning
  // so nested containers inside wrapper divs are always cleared.
  const cleared = clearTargetedContainers(html);
  html = cleared.html;
  stats.valuesCleared += cleared.cleared;

  // 7. Strip inline event handlers (onclick=..., onload=..., etc.), nonce/csrf/integrity attributes,
  // and vendor SPA JSON state/profile data-* attributes.
  html = html.replace(/\s+\bon[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, () => {
    stats.eventHandlersRemoved++;
    return "";
  });
  html = html.replace(/\s+\b(?:nonce|data-csrf|data-csrf-token|data-token|integrity)\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, () => {
    stats.csrfTokensRemoved++;
    return "";
  });
  html = html.replace(STATE_ATTR_NAMES_RE, () => {
    stats.stateBlocksRemoved++;
    return "";
  });

  // 8. Neutralize javascript:/vbscript:/data:text/html URIs, mailto:/tel:, and remote asset URLs in HTML attributes.
  html = html.replace(
    /\b(href|action|formaction)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi,
    (whole, attr: string, dq?: string, sq?: string, uq?: string) => {
      const val = (dq ?? sq ?? uq ?? "").trim();
      const norm = normalizeUriForSchemeCheck(val);
      if (isDangerousScriptUri(val) || isRemoteAssetUrl(val) || norm.startsWith("mailto:") || norm.startsWith("tel:")) {
        stats.remoteUrlsStripped++;
        return `${attr}="#"`;
      }
      return whole;
    },
  );
  html = html.replace(
    /\s+\b(src|srcset|poster|data-src|data-href|data-url|data-endpoint|background)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi,
    (whole, _attr: string, dq?: string, sq?: string, uq?: string) => {
      const val = (dq ?? sq ?? uq ?? "").trim();
      if (isDangerousScriptUri(val) || isRemoteAssetUrl(val, true)) {
        stats.remoteUrlsStripped++;
        return "";
      }
      return whole;
    },
  );

  // 8b. Strip inline session cookie assignments if present in raw markup.
  html = html.replace(
    /\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}/gi,
    () => {
      stats.csrfTokensRemoved++;
      return "";
    },
  );

  // 9. Strip remote CSS url(...) and @import rules inside <style> blocks or style attributes.
  html = html.replace(/@import\s+(?:url\()?\s*['"]?(?:https?:|\/\/)[^'")\s;]+['"]?\s*\)?\s*;?/gi, () => {
    stats.remoteUrlsStripped++;
    return "";
  });
  html = html.replace(/url\(\s*['"]?(?:https?:|\/\/)[^'")]+['"]?\s*\)/gi, () => {
    stats.remoteUrlsStripped++;
    return "none";
  });

  // 10. Strip pre-existing HTML comments (which may contain PII/tokens) before prepending provenance header.
  html = html.replace(/<!--[\s\S]*?-->/g, "");

  // 10b. Optionally attach declarative `data-eval-widget` descriptors to interactive widgets.
  if (options.annotateWidgets && options.annotateHtml) {
    const annotated = options.annotateHtml(html);
    html = annotated.html;
    stats.widgetsAnnotated = annotated.annotated;
  }

  // 11. Prepend provenance comment header when portal metadata is provided.
  if (options.portal) {
    const hostPart = options.host ? ` (${options.host})` : "";
    const datePart = options.capturedAt ?? new Date().toISOString().slice(0, 10);
    const header = `<!-- Sanitized ${options.portal} application form fixture${hostPart}, captured ${datePart} via extension/scripts/sanitize-fixture.ts. Scripts, remote URLs, CSRF tokens, and personal data removed. -->\n`;
    html = header + html.trimStart();
  }

  const violations = scanFixtureViolations(html, {
    allowedEmails: options.allowedEmails,
    identifyingWords: options.identifyingWords,
  });
  if ((options.rejectViolations ?? true) && violations.length > 0) {
    const summary = violations.map(v => `[${v.kind}] ${v.detail}`).join("; ");
    throw new Error(`Sanitized fixture failed validation (${violations.length} violation(s)): ${summary}`);
  }

  return { html, stats, violations };
}

/**
 * Scan an HTML fixture for forbidden <script> tags, inline event handlers, remote asset URLs,
 * CSRF tokens/secrets, selected choice states, choice-echoing listbox button text, and PII patterns.
 */
export function scanFixtureViolations(html: string, opts: ScanViolationOptions = {}): FixtureViolation[] {
  const violations: FixtureViolation[] = [];
  const allowedEmails = new Set((opts.allowedEmails ?? []).map(e => e.toLowerCase()));

  // Strip HTML comments only for active-markup checks; secrets & PII are scanned across the full HTML including comments.
  const withoutComments = html.replace(/<!--[\s\S]*?-->/g, "");

  // 1. Forbidden <script> tags, iframe srcdoc, inline event handlers, and dangerous script URIs (including entity-encoded).
  if (/<script\b/i.test(withoutComments)) {
    violations.push({ kind: "script", detail: "contains <script> tag" });
  }
  if (/<iframe\b[^>]*\bsrcdoc\s*=/i.test(withoutComments)) {
    violations.push({ kind: "script", detail: "contains iframe srcdoc attribute" });
  }
  const inlineHandler = withoutComments.match(/\s\bon(?:click|load|error|mouseover|mouseenter|focus|blur|change|input|submit|keydown|keyup|keypress)\s*=/i);
  if (inlineHandler) {
    violations.push({ kind: "script", detail: `contains inline event handler ${inlineHandler[0].trim()}` });
  }
  const uriAttrRe = /\b(href|src|action|formaction)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi;
  for (const m of withoutComments.matchAll(uriAttrRe)) {
    const val = (m[2] ?? m[3] ?? m[4] ?? "").trim();
    if (isDangerousScriptUri(val)) {
      violations.push({ kind: "script", detail: `contains dangerous script URI in ${m[1]}` });
    }
  }

  // 2. Remote asset URLs in HTML attributes (quoted or unquoted) or CSS.
  const remoteAttrRe = /\b(src|srcset|poster|data-src|background|action|formaction)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi;
  for (const m of withoutComments.matchAll(remoteAttrRe)) {
    const val = (m[2] ?? m[3] ?? m[4] ?? "").trim();
    if (isRemoteAssetUrl(val, true)) {
      violations.push({ kind: "remote_url", detail: `remote URL in ${m[1]}=${JSON.stringify(val.slice(0, 80))}` });
    }
  }
  const remoteLinkHrefRe = /<(?:link|base|a)\b[^>]*\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi;
  for (const m of withoutComments.matchAll(remoteLinkHrefRe)) {
    const val = (m[1] ?? m[2] ?? m[3] ?? "").trim();
    if (isRemoteAssetUrl(val)) {
      violations.push({ kind: "remote_url", detail: `remote href=${JSON.stringify(val.slice(0, 80))}` });
    }
  }
  const remoteCssRe = /url\(\s*['"]?(?:https?:|\/\/)[^'")]+['"]?\s*\)|@import\s+(?:url\()?\s*['"]?(?:https?:|\/\/)/gi;
  for (const m of withoutComments.matchAll(remoteCssRe)) {
    violations.push({ kind: "remote_url", detail: `remote CSS asset ${JSON.stringify(m[0].slice(0, 80))}` });
  }

  // 3. CSRF tokens, hidden security inputs, prefilled personal inputs, and selected choice states.
  for (const m of withoutComments.matchAll(new RegExp(`<input\\b${TAG_BODY}>`, "gi"))) {
    const tag = m[0];
    const type = (attrValue(tag, "type") ?? "text").toLowerCase().trim();
    const name = attrValue(tag, "name") ?? "";
    const id = attrValue(tag, "id") ?? "";
    if (type === "hidden" && (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id))) {
      violations.push({ kind: "csrf_token", detail: `hidden security input name=${JSON.stringify(name || id)}` });
    }
    if ((type === "radio" || type === "checkbox") && findAttr(tag, "checked")) {
      violations.push({ kind: "pii", detail: `checked ${type} input ${JSON.stringify(name || id)} retains user selection` });
    }
    if (!CHOICE_INPUT_TYPES.has(type) && type !== "hidden") {
      const val = (attrValue(tag, "value") ?? "").trim();
      if (val.length > 0 && (PERSONAL_INPUT_NAME_RE.test(name) || PERSONAL_INPUT_NAME_RE.test(id))) {
        violations.push({ kind: "pii", detail: `prefilled personal input ${JSON.stringify(name || id)} has value` });
      }
    }
  }
  for (const m of withoutComments.matchAll(new RegExp(`<option\\b${TAG_BODY}>`, "gi"))) {
    if (findAttr(m[0], "selected")) {
      violations.push({ kind: "pii", detail: "selected <option> retains user choice" });
    }
  }
  for (const m of withoutComments.matchAll(new RegExp(`<[a-z][a-z0-9-]*\\b${TAG_BODY}>`, "gi"))) {
    const tag = m[0];
    for (const attr of ["aria-checked", "aria-selected", "aria-pressed"]) {
      const val = attrValue(tag, attr);
      if (val !== null && /^(?:true|mixed)$/i.test(val.trim())) {
        violations.push({ kind: "pii", detail: `retains ${attr}=${JSON.stringify(val)}` });
      }
    }
  }
  for (const m of withoutComments.matchAll(new RegExp(`(<button\\b${TAG_BODY}>)([\\s\\S]*?)</button\\s*>`, "gi"))) {
    const openTag = m[1]!;
    if (!isChoiceEchoButton(openTag)) continue;
    const label = plainInnerText(m[2]!);
    if (label !== "" && !SAFE_SELECT_PLACEHOLDER_RE.test(label)) {
      violations.push({ kind: "pii", detail: `dropdown button retains selected text ${JSON.stringify(label.slice(0, 60))}` });
    }
  }
  for (const m of withoutComments.matchAll(/<meta\b[^>]*>/gi)) {
    const name = attrValue(m[0], "name") ?? "";
    if (/csrf|xsrf/i.test(name)) {
      violations.push({ kind: "csrf_token", detail: `meta token tag name=${JSON.stringify(name)}` });
    }
  }

  // 3b. Serialized SPA state or user profile payloads left in data-* attributes.
  const stateAttrMatch = withoutComments.match(SENSITIVE_STATE_ATTR_SCAN_RE);
  if (stateAttrMatch) {
    violations.push({ kind: "embedded_state", detail: `contains serialized state attribute ${stateAttrMatch[1]}` });
  }

  // Secrets and PII are read from the text a browser would show: `candidate&#64;example.com` renders as an address, so
  // the scan decodes character references first. Only these checks use the decoded text; the active-markup checks above
  // keep reading the raw HTML, where an escaped `&lt;script&gt;` is inert text.
  const text = decodeHtmlEntities(html);

  // 4. Secrets (JWT, AWS keys, GitHub tokens, API keys, Bearer tokens) — scanned across full HTML including comments.
  for (const { name, re } of SECRET_PATTERNS) {
    re.lastIndex = 0;
    if (re.test(text)) {
      violations.push({ kind: "secret", detail: `contains ${name} pattern` });
    }
  }

  // 5. PII patterns (SSN, credit card, phone number, email address) — scanned across full HTML including comments.
  SSN_RE.lastIndex = 0;
  if (SSN_RE.test(text)) {
    violations.push({ kind: "pii", detail: "contains SSN-like pattern" });
  }
  CREDIT_CARD_RE.lastIndex = 0;
  if (CREDIT_CARD_RE.test(text)) {
    violations.push({ kind: "pii", detail: "contains credit-card-like pattern" });
  }
  PHONE_RE.lastIndex = 0;
  for (const m of text.matchAll(PHONE_RE)) {
    if (!/555[-.\s]?01\d{2}/.test(m[0])) {
      violations.push({ kind: "pii", detail: `contains phone number pattern ${JSON.stringify(m[0])}` });
    }
  }
  EMAIL_RE.lastIndex = 0;
  for (const m of text.matchAll(EMAIL_RE)) {
    const email = m[0].toLowerCase();
    if (/@example\.(?:com|org|net)$/.test(email)) continue;
    if (!allowedEmails.has(email)) {
      violations.push({ kind: "pii", detail: `contains email address ${JSON.stringify(m[0])}` });
    }
  }

  // 6. Bank and Jarvis identifying words (fail-closed on IDENT_OVERFLOW).
  if (opts.identifyingWords && opts.identifyingWords.length > 0) {
    if (opts.identifyingWords.includes(IDENT_OVERFLOW)) {
      violations.push({ kind: "pii", detail: "identifying-word list overflowed (fail closed)" });
    } else if (holdsIdentifying(text, opts.identifyingWords)) {
      violations.push({ kind: "pii", detail: "contains bank or Jarvis identifying word" });
    }
  }

  return violations;
}

/** Pure-JS SHA-256 (UTF-8 input -> lowercase hex) so computeDomFingerprint works identically in browser and CLI. */
const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

export function sha256Hex(input: string): string {
  const bytes = new TextEncoder().encode(input);
  const bitLen = bytes.length * 8;
  const paddedLen = Math.ceil((bytes.length + 9) / 64) * 64;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);

  let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a;
  let h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19;
  const w = new Uint32Array(64);
  const rotr = (x: number, n: number) => (x >>> n) | (x << (32 - n));

  for (let off = 0; off < paddedLen; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = rotr(w[i - 15]!, 7) ^ rotr(w[i - 15]!, 18) ^ (w[i - 15]! >>> 3);
      const s1 = rotr(w[i - 2]!, 17) ^ rotr(w[i - 2]!, 19) ^ (w[i - 2]! >>> 10);
      w[i] = (w[i - 16]! + s0 + w[i - 7]! + s1) >>> 0;
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
      const ch = (e & f) ^ (~e & g);
      const t1 = (h + S1 + ch + SHA256_K[i]! + w[i]!) >>> 0;
      const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const t2 = (S0 + maj) >>> 0;
      h = g; g = f; f = e; e = (d + t1) >>> 0;
      d = c; c = b; b = a; a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
  }
  return [h0, h1, h2, h3, h4, h5, h6, h7].map(x => x.toString(16).padStart(8, "0")).join("");
}

/**
 * Compute a deterministic structural DOM fingerprint for a sanitized HTML fixture.
 * Captures form/control structure (tag, type, role, name, id, aria-label, data-automation-id,
 * data-qa, data-testid, required) while ignoring volatile whitespace, comments, and prose copy.
 */
export function computeDomFingerprint(html: string): string {
  const withoutComments = html.replace(/<!--[\s\S]*?-->/g, "");
  const controls: string[] = [];
  const tagRe = /<(form|input|select|textarea|fieldset|legend|button|div|span|ul)\b[^>]*>/gi;
  for (const m of withoutComments.matchAll(tagRe)) {
    const tag = m[0];
    const tagName = m[1]!.toLowerCase();
    const role = (attrValue(tag, "role") ?? "").toLowerCase().trim();
    const isInteractive =
      tagName === "form" ||
      tagName === "input" ||
      tagName === "select" ||
      tagName === "textarea" ||
      tagName === "fieldset" ||
      role === "combobox" ||
      role === "listbox" ||
      role === "radiogroup" ||
      role === "radio" ||
      role === "checkbox" ||
      role === "switch" ||
      attrValue(tag, "contenteditable") === "true";
    if (!isInteractive) continue;
    const type = (attrValue(tag, "type") ?? "").toLowerCase().trim();
    if (tagName === "input" && type === "hidden") continue;
    const name = (attrValue(tag, "name") ?? "").trim();
    const id = (attrValue(tag, "id") ?? "").trim();
    const ariaLabel = (attrValue(tag, "aria-label") ?? "").trim();
    const automationId = (
      attrValue(tag, "data-automation-id") ??
      attrValue(tag, "data-qa") ??
      attrValue(tag, "data-testid") ??
      attrValue(tag, "data-ui") ??
      ""
    ).trim();
    const required = findAttr(tag, "required") || attrValue(tag, "aria-required") === "true" ? "1" : "0";
    controls.push([tagName, type, role, name, id, ariaLabel, automationId, required].join("|"));
  }
  return sha256Hex(controls.join("\n")).slice(0, 16);
}
