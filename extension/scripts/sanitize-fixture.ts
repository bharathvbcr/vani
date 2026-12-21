#!/usr/bin/env bun
// Local fixture capture & sanitization CLI (zero external dependencies; Bun/Node stdlib only).
//
// Usage:
//   bun run extension/scripts/sanitize-fixture.ts \
//     --input /path/to/saved-page.html \
//     --portal lever \
//     --out extension/test/fixtures/lever-acme-2026-12.html \
//     [--host jobs.lever.co] \
//     [--captured-at 2026-12-11] \
//     [--manifest extension/test/fixtures/manifest.json]
//
// Strips <script> tags, inline event handlers, remote asset URLs, CSRF/captcha tokens,
// and prefilled user input values; validates that no forbidden scripts, remote URLs,
// secrets, or PII remain; writes the clean HTML fixture and updates the fixture manifest.

import { createHash } from "node:crypto";
import { mkdir, open, readFile, rename, unlink, writeFile } from "node:fs/promises";
import { basename, dirname, join, relative, resolve } from "node:path";
import { type MultiStepCaptureInput, annotateEvalWidgets, upsertManifestSteps } from "../test/eval-capture";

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
  /** If true, strip unrelated marketing chrome (<header>, <footer>, <nav>, <aside>) that holds no form controls. */
  pruneChrome?: boolean;
  /** If true, attach declarative `data-eval-widget` descriptors to interactive widgets for offline hydration. */
  annotateWidgets?: boolean;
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
}

export interface FixtureStepEntry {
  step: number;
  name: string;
  file: string;
}

export interface FixtureManifestEntry {
  portal: string;
  file: string;
  host: string;
  capturedAt: string;
  sanitizedBy: string;
  sourceKind?: FixtureSourceKind;
  domFingerprint?: string;
  sourceUrl?: string;
  steps?: FixtureStepEntry[];
}

export type FixtureGateKind = "signin" | "mfa" | "captcha";

export interface FixtureGateEntry {
  id: string;
  kind: FixtureGateKind;
  file: string;
  host: string;
  capturedAt: string;
  sanitizedBy: string;
  sourceKind?: FixtureSourceKind;
  domFingerprint?: string;
}

export interface FixtureManifest {
  version: number;
  fixtures: FixtureManifestEntry[];
  gates?: FixtureGateEntry[];
}

const CHOICE_INPUT_TYPES = new Set(["radio", "checkbox", "submit", "button", "reset", "image"]);
const ALLOWED_HIDDEN_INPUT_NAMES = new Set(["jobOpeningId", "postingId", "requisitionId", "postingSlug"]);
const ARIA_SELECTION_ATTRS = ["aria-checked", "aria-selected", "aria-pressed"] as const;
const ARIA_SELECTION_ATTR_SET = new Set<string>(ARIA_SELECTION_ATTRS);
const CSRF_NAME_RE = /(?:^|[_.\-[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|__viewstate|__eventvalidation|viewstate|samlrequest|relaystate|g-recaptcha-response|h-captcha-response|cf-turnstile-response|captcha|turnstile|nonce|signature|session_?id|jsessionid|phpsessid|li_at|jwt|bearer|auth_?token|access_?token|id_?token)(?:$|[_.\-\]])/i;
const PERSONAL_INPUT_NAME_RE = /(?:first|last|full|given|family|email|mail|phone|tel|mobile|cell|address|street|city|zip|postal|ssn|social|linkedin|github|portfolio|website|name)/i;

// Attribute-name and state-container matchers used by the HTMLRewriter passes.
const EVENT_HANDLER_ATTR_RE = /^on[a-z]+$/i;
const CSRF_ATTR_NAME_RE = /^(?:nonce|data-csrf|data-csrf-token|data-token|integrity)$/i;
const STATE_ATTR_NAME_RE = /^data-(?:react-props|props|initial-state|state|hydration|apollo-state|page|user|current-user|session|profile|candidate|applicant|auth|config|bootstrap|preloaded-state|nuxt|next)$/i;
const SENSITIVE_STATE_ATTR_NAME_SCAN_RE = /^data-(?:user|current-user|session|profile|candidate|applicant|auth|initial-state|apollo-state|preloaded-state|hydration)$/i;
const STATE_CONTAINER_ID_RE = /^(?:__NEXT_DATA__|__NUXT_DATA__|__INITIAL_STATE__|__APOLLO_STATE__|__PRELOADED_STATE__|initial-state|app-state|user-profile-state)$/i;
const STATE_CONTAINER_DATA_ATTR_RE = /^data-(?:initial-state|apollo-state|preloaded-state|hydration|user-profile|session-state)$/i;
const URI_NEUTRALIZE_ATTRS = new Set(["href", "action", "formaction"]);
const REMOTE_ASSET_ATTRS = new Set(["src", "srcset", "poster", "data-src", "data-href", "data-url", "data-endpoint", "background"]);
const SCAN_URI_ATTRS = new Set(["href", "src", "action", "formaction"]);
const SCAN_REMOTE_ATTRS = new Set(["src", "srcset", "poster", "data-src", "background", "action", "formaction"]);
const SCAN_REMOTE_HREF_TAGS = new Set(["link", "base", "a"]);

const SECRET_PATTERNS: Array<{ name: string; re: RegExp }> = [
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

const SSN_RE = /\b\d{3}-\d{2}-\d{4}\b/g;
const CREDIT_CARD_RE = /\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b/g;
const EMAIL_RE = /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/g;
const PHONE_RE = /(?<!\d)(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}(?!\d)/g;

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
// one attribute's value (title="pick type=radio", data-x="value=1") is never read as another attribute. A regex
// that searched the raw tag for `type=` or `value=` matched inside such quoted text and gave a text input the
// choice-input exemption, leaving its personal value in the fixture.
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
    // The first character is taken unconditionally (an HTML parser keeps a leading "=" in the name), so the loop
    // always advances.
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

function decodeHtmlEntities(input: string): string {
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
  // Decode character references and strip ASCII control chars/whitespace that browsers ignore in schemes.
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

/** Page chrome --prune-chrome may drop: a block of these holding no application control. */
const CHROME_TAGS = "header|footer|nav|aside";
/** A start or end tag of a chrome element; quote-aware, so a > inside an attribute value does not end the tag. */
const CHROME_TAG_RE = new RegExp(`<(/?)(${CHROME_TAGS})\\b(?:[^>"']|"[^"]*"|'[^']*')*>`, "gi");
/**
 * What makes a chrome block part of the application: a native control or form, a button, an editable region, or an ARIA
 * widget the extension fills (the eval hydrator supports radiogroups, comboboxes, listboxes and their parts).
 */
const APPLICATION_CONTROL =
  /<(?:form|input|select|textarea|button)\b|\bcontenteditable\s*=\s*(?:"(?:true|plaintext-only|)"|'(?:true|plaintext-only|)'|true|plaintext-only)|\brole\s*=\s*["']?(?:radiogroup|radio|combobox|listbox|option|checkbox|switch|textbox|searchbox|spinbutton|slider|button|menuitemcheckbox|menuitemradio)\b/i;

/**
 * Removes chrome elements (header, footer, nav, aside) that hold no application control. Each element is read whole,
 * nesting included, so an inner <aside> does not end its outer one; an element kept for its controls may still lose a
 * nested chrome element holding none. An element with no closing tag is left as it is.
 */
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

function isAllowedStructuralHiddenInput(name: string, id: string): boolean {
  return ALLOWED_HIDDEN_INPUT_NAMES.has(name.trim()) || ALLOWED_HIDDEN_INPUT_NAMES.has(id.trim());
}

function isActiveContentEditable(el: HTMLRewriterTypes.Element): boolean {
  if (!el.hasAttribute("contenteditable")) return false;
  const val = (el.getAttribute("contenteditable") ?? "").trim().toLowerCase();
  return val === "" || val === "true" || val === "plaintext-only";
}

function removeAllAttributes(el: HTMLRewriterTypes.Element, name: string): number {
  let removed = 0;
  while (el.hasAttribute(name)) {
    el.removeAttribute(name);
    removed++;
  }
  return removed;
}

function replaceAttribute(el: HTMLRewriterTypes.Element, name: string, value: string): void {
  removeAllAttributes(el, name);
  el.setAttribute(name, value);
}

/**
 * Strip scripts, active content, remote asset URLs, CSRF/captcha tokens, and prefilled
 * personal values from raw saved ATS HTML.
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

  // 1-8 & 10. Single HTML5-tokenized pass via Bun's synchronous HTMLRewriter:
  // strips active/script/state blocks, comments, remote links/iframes, CSRF/security inputs,
  // prefilled values, checked/selected/ARIA selection states, contenteditable contents,
  // non-allowlisted hidden input values, inline event handlers, and dangerous/remote URI attrs.
  const textareaState = { active: false, cleared: false };
  const ceStack: Array<{ hadContent: boolean }> = [];

  html = new HTMLRewriter()
    // 10. Strip pre-existing HTML comments (which may contain PII/tokens) before prepending provenance header.
    .onDocument({
      comments(comment) {
        comment.remove();
      },
    })
    // 1. Remove <script>, <noscript>, <object>, <embed>, <applet>, <base> elements.
    .on("script, noscript, object, embed, applet", {
      element(el) {
        if (el.removed) return;
        el.remove();
        stats.scriptsRemoved++;
      },
    })
    .on("base", {
      element(el) {
        if (el.removed) return;
        el.remove();
        stats.remoteUrlsStripped++;
      },
    })
    // Remove vendor-specific embedded JSON state containers (<template data-state>, #__NEXT_DATA__, etc.).
    .on("template, pre, code, div, span", {
      element(el) {
        if (el.removed) return;
        const idVal = el.getAttribute("id") ?? "";
        let isStateContainer = STATE_CONTAINER_ID_RE.test(idVal);
        if (!isStateContainer) {
          for (const [attrName] of el.attributes) {
            if (STATE_CONTAINER_DATA_ATTR_RE.test(attrName)) {
              isStateContainer = true;
              break;
            }
          }
        }
        if (isStateContainer) {
          el.remove();
          stats.stateBlocksRemoved++;
        }
      },
    })
    // 2. Remove external <link> tags (remote stylesheets, preloads, icons, etc.).
    .on("link", {
      element(el) {
        if (el.removed) return;
        const href = el.getAttribute("href");
        if (href && isRemoteAssetUrl(href)) {
          el.remove();
          stats.remoteUrlsStripped++;
        }
      },
    })
    // 3. Remove CSRF / meta refresh / session / auth / tracking / remote-URL meta tags.
    .on("meta", {
      element(el) {
        if (el.removed) return;
        const name = el.getAttribute("name") ?? "";
        const prop = el.getAttribute("property") ?? "";
        const httpEquiv = el.getAttribute("http-equiv") ?? "";
        const content = el.getAttribute("content") ?? "";
        if (
          /csrf|xsrf|token|nonce|session|auth|user|profile|candidate|applicant|cookie|api[-_]?key|sentry|datadog|segment|recaptcha|turnstile|hcaptcha/i.test(name) ||
          /csrf|xsrf|token|session|auth/i.test(prop) ||
          /^(?:refresh|set-cookie)$/i.test(httpEquiv) ||
          isRemoteAssetUrl(content, true)
        ) {
          el.remove();
          stats.csrfTokensRemoved++;
        }
      },
    })
    // 4. Remove third-party captcha / tracking iframes and any iframe carrying srcdoc.
    .on("iframe", {
      element(el) {
        if (el.removed) return;
        const hasSrcdoc = el.hasAttribute("srcdoc");
        const src = el.getAttribute("src") ?? "";
        if (
          hasSrcdoc ||
          /recaptcha|hcaptcha|turnstile|googletagmanager|doubleclick|analytics/i.test(src) ||
          isRemoteAssetUrl(src) ||
          isDangerousScriptUri(src)
        ) {
          el.remove();
          if (hasSrcdoc && !isRemoteAssetUrl(src)) {
            stats.scriptsRemoved++;
          } else {
            stats.remoteUrlsStripped++;
          }
        }
      },
    })
    // 5. Handle <input>: remove CSRF/state hidden inputs, fail-closed clear non-allowlisted hidden values,
    // clear prefilled values on non-choice inputs, and strip `checked` from all inputs.
    .on("input", {
      element(el) {
        if (el.removed) return;
        const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
        const name = el.getAttribute("name") ?? "";
        const id = el.getAttribute("id") ?? "";
        const valueAttrs: string[] = [];
        for (const [k, v] of el.attributes) {
          if (k === "value") valueAttrs.push(v);
        }

        if (type === "hidden") {
          const hasSerializedState = valueAttrs.some(rawVal => {
            const val = rawVal.trim();
            return (
              (val.startsWith("{") && val.endsWith("}")) ||
              (val.startsWith("[") && val.endsWith("]")) ||
              isRemoteAssetUrl(val, true)
            );
          });
          if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id) || hasSerializedState) {
            el.remove();
            stats.csrfTokensRemoved++;
            return;
          }
          if (!isAllowedStructuralHiddenInput(name, id) && valueAttrs.some(v => v.length > 0)) {
            replaceAttribute(el, "value", "");
            stats.valuesCleared++;
          }
        } else if (!CHOICE_INPUT_TYPES.has(type)) {
          if (valueAttrs.some(v => v.length > 0)) {
            replaceAttribute(el, "value", "");
            stats.valuesCleared++;
          }
        }

        if (el.hasAttribute("checked")) {
          removeAllAttributes(el, "checked");
          stats.valuesCleared++;
        }
      },
    })
    // 6. Clear prefilled text inside <textarea> elements (including removing captcha response textareas).
    .on("textarea", {
      element(el) {
        if (el.removed) return;
        const name = el.getAttribute("name") ?? "";
        const id = el.getAttribute("id") ?? "";
        if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id)) {
          el.remove();
          stats.csrfTokensRemoved++;
          return;
        }
        textareaState.active = true;
        textareaState.cleared = false;
        el.setInnerContent("");
        el.onEndTag(() => {
          textareaState.active = false;
          textareaState.cleared = false;
        });
      },
      text(chunk) {
        if (textareaState.active && !textareaState.cleared && chunk.text.trim().length > 0) {
          textareaState.cleared = true;
          stats.valuesCleared++;
        }
      },
    })
    // 6b. A selected <option> is the user's choice, not page structure: drop the selection (the option list stays).
    .on("option", {
      element(el) {
        if (el.removed) return;
        if (el.hasAttribute("selected")) {
          removeAllAttributes(el, "selected");
          stats.valuesCleared++;
        }
      },
    })
    // 7 & 8. All-element pass: clear contenteditable regions, reset ARIA selection states,
    // strip inline event handlers / CSRF / SPA state attrs, and neutralize dangerous/remote URIs.
    .on("*", {
      element(el) {
        if (ceStack.length > 0) {
          ceStack[ceStack.length - 1]!.hadContent = true;
        }
        if (el.removed) return;

        if (isActiveContentEditable(el) && ceStack.length === 0) {
          const frame = { hadContent: false };
          ceStack.push(frame);
          el.setInnerContent("");
          el.onEndTag(() => {
            const done = ceStack.pop();
            if (done?.hadContent) stats.valuesCleared++;
          });
        }

        const rawAttrs: Array<[string, string]> = [];
        for (const [k, v] of el.attributes) {
          rawAttrs.push([k, v]);
        }

        const ariaToReset = new Set<string>();
        const eventAttrsToRemove = new Set<string>();
        const csrfAttrsToRemove = new Set<string>();
        const stateAttrsToRemove = new Set<string>();
        const uriAttrsToNeutralize = new Set<string>();
        const remoteAttrsToRemove = new Set<string>();

        for (const [attrName, attrVal] of rawAttrs) {
          if (ARIA_SELECTION_ATTR_SET.has(attrName)) {
            const norm = attrVal.trim().toLowerCase();
            if (norm === "true" || norm === "mixed") {
              ariaToReset.add(attrName);
            }
          } else if (EVENT_HANDLER_ATTR_RE.test(attrName)) {
            eventAttrsToRemove.add(attrName);
          } else if (CSRF_ATTR_NAME_RE.test(attrName)) {
            csrfAttrsToRemove.add(attrName);
          } else if (STATE_ATTR_NAME_RE.test(attrName)) {
            stateAttrsToRemove.add(attrName);
          } else if (URI_NEUTRALIZE_ATTRS.has(attrName)) {
            const val = attrVal.trim();
            const norm = normalizeUriForSchemeCheck(val);
            if (
              isDangerousScriptUri(val) ||
              isRemoteAssetUrl(val) ||
              norm.startsWith("mailto:") ||
              norm.startsWith("tel:")
            ) {
              uriAttrsToNeutralize.add(attrName);
            }
          } else if (REMOTE_ASSET_ATTRS.has(attrName)) {
            const val = attrVal.trim();
            if (isDangerousScriptUri(val) || isRemoteAssetUrl(val, true)) {
              remoteAttrsToRemove.add(attrName);
            }
          }
        }

        for (const attrName of ariaToReset) {
          replaceAttribute(el, attrName, "false");
          stats.valuesCleared++;
        }
        for (const attrName of eventAttrsToRemove) {
          removeAllAttributes(el, attrName);
          stats.eventHandlersRemoved++;
        }
        for (const attrName of csrfAttrsToRemove) {
          removeAllAttributes(el, attrName);
          stats.csrfTokensRemoved++;
        }
        for (const attrName of stateAttrsToRemove) {
          removeAllAttributes(el, attrName);
          stats.stateBlocksRemoved++;
        }
        for (const attrName of uriAttrsToNeutralize) {
          replaceAttribute(el, attrName, "#");
          stats.remoteUrlsStripped++;
        }
        for (const attrName of remoteAttrsToRemove) {
          removeAllAttributes(el, attrName);
          stats.remoteUrlsStripped++;
        }
      },
      text(chunk) {
        if (ceStack.length > 0 && chunk.text.trim().length > 0) {
          ceStack[ceStack.length - 1]!.hadContent = true;
        }
      },
    })
    .transform(html);

  // Flush any unclosed contenteditable frame so stats remain accurate even on malformed HTML.
  while (ceStack.length > 0) {
    const done = ceStack.pop();
    if (done?.hadContent) stats.valuesCleared++;
  }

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

  // 10b. Optionally attach declarative `data-eval-widget` descriptors to interactive widgets.
  if (options.annotateWidgets) {
    const annotated = annotateEvalWidgets(html);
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

  const violations = scanFixtureViolations(html, { allowedEmails: options.allowedEmails });
  if ((options.rejectViolations ?? true) && violations.length > 0) {
    const summary = violations.map(v => `[${v.kind}] ${v.detail}`).join("; ");
    throw new Error(`Sanitized fixture failed validation (${violations.length} violation(s)): ${summary}`);
  }

  return { html, stats, violations };
}

/**
 * Scan an HTML fixture for forbidden <script> tags, inline event handlers, remote asset URLs,
 * CSRF tokens/secrets, and PII patterns.
 */
export function scanFixtureViolations(html: string, opts: ScanViolationOptions = {}): FixtureViolation[] {
  const violations: FixtureViolation[] = [];
  const allowedEmails = new Set((opts.allowedEmails ?? []).map(e => e.toLowerCase()));

  // 1-3b. HTML5-tokenized element & attribute scan via Bun's synchronous HTMLRewriter
  // (HTML comments are automatically skipped by element handlers).
  let reportedScriptTag = false;
  let reportedIframeSrcdoc = false;
  const ceScanStack: Array<{ label: string; reported: boolean }> = [];

  new HTMLRewriter()
    .on("script", {
      element() {
        if (!reportedScriptTag) {
          reportedScriptTag = true;
          violations.push({ kind: "script", detail: "contains <script> tag" });
        }
      },
    })
    .on("iframe", {
      element(el) {
        if (!reportedIframeSrcdoc && el.hasAttribute("srcdoc")) {
          reportedIframeSrcdoc = true;
          violations.push({ kind: "script", detail: "contains iframe srcdoc attribute" });
        }
      },
    })
    .on("input", {
      element(el) {
        const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
        const name = el.getAttribute("name") ?? "";
        const id = el.getAttribute("id") ?? "";
        const nonEmptyValues: string[] = [];
        for (const [k, v] of el.attributes) {
          if (k === "value" && v.trim().length > 0) nonEmptyValues.push(v.trim());
        }

        if (type === "hidden") {
          if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id)) {
            violations.push({ kind: "csrf_token", detail: `hidden security input name=${JSON.stringify(name || id)}` });
          } else if (!isAllowedStructuralHiddenInput(name, id) && nonEmptyValues.length > 0) {
            violations.push({ kind: "pii", detail: `hidden input ${JSON.stringify(name || id || "unnamed")} has non-empty value` });
          }
        } else if (!CHOICE_INPUT_TYPES.has(type)) {
          if (nonEmptyValues.length > 0 && (PERSONAL_INPUT_NAME_RE.test(name) || PERSONAL_INPUT_NAME_RE.test(id))) {
            violations.push({ kind: "pii", detail: `prefilled personal input ${JSON.stringify(name || id)} has value` });
          }
        }

        if (el.hasAttribute("checked")) {
          violations.push({ kind: "pii", detail: `checked input ${JSON.stringify(name || id || type)}` });
        }
      },
    })
    .on("meta", {
      element(el) {
        const name = el.getAttribute("name") ?? "";
        if (/csrf|xsrf/i.test(name)) {
          violations.push({ kind: "csrf_token", detail: `meta token tag name=${JSON.stringify(name)}` });
        }
      },
    })
    .on("*", {
      element(el) {
        if (isActiveContentEditable(el)) {
          const label = el.getAttribute("id") || el.getAttribute("name") || el.getAttribute("aria-label") || el.tagName;
          ceScanStack.push({ label, reported: false });
          el.onEndTag(() => {
            ceScanStack.pop();
          });
        }

        const tagName = el.tagName.toLowerCase();
        for (const [attrName, rawVal] of el.attributes) {
          const val = rawVal.trim();
          if (EVENT_HANDLER_ATTR_RE.test(attrName)) {
            violations.push({ kind: "script", detail: `contains inline event handler ${attrName}=` });
          }
          if (SCAN_URI_ATTRS.has(attrName) && isDangerousScriptUri(val)) {
            violations.push({ kind: "script", detail: `contains dangerous script URI in ${attrName}` });
          }
          if (SCAN_REMOTE_ATTRS.has(attrName) && isRemoteAssetUrl(val, true)) {
            violations.push({ kind: "remote_url", detail: `remote URL in ${attrName}=${JSON.stringify(val.slice(0, 80))}` });
          }
          if (attrName === "href" && SCAN_REMOTE_HREF_TAGS.has(tagName) && isRemoteAssetUrl(val)) {
            violations.push({ kind: "remote_url", detail: `remote href=${JSON.stringify(val.slice(0, 80))}` });
          }
          if (SENSITIVE_STATE_ATTR_NAME_SCAN_RE.test(attrName)) {
            violations.push({ kind: "embedded_state", detail: `contains serialized state attribute ${attrName}` });
          }
          if (ARIA_SELECTION_ATTR_SET.has(attrName)) {
            const norm = val.toLowerCase();
            if (norm === "true" || norm === "mixed") {
              violations.push({ kind: "pii", detail: `active ARIA selection state ${attrName}=${JSON.stringify(val)} on <${tagName}>` });
            }
          }
        }
      },
      text(chunk) {
        if (ceScanStack.length > 0 && chunk.text.trim().length > 0) {
          const top = ceScanStack[ceScanStack.length - 1]!;
          if (!top.reported) {
            top.reported = true;
            violations.push({ kind: "pii", detail: `non-empty contenteditable element ${JSON.stringify(top.label)}` });
          }
        }
      },
    })
    .transform(html);

  // Strip HTML comments only for CSS asset scanning; secrets & PII are scanned across the full HTML including comments.
  const withoutComments = html.replace(/<!--[\s\S]*?-->/g, "");
  const remoteCssRe = /url\(\s*['"]?(?:https?:|\/\/)[^'")]+['"]?\s*\)|@import\s+(?:url\()?\s*['"]?(?:https?:|\/\/)/gi;
  for (const m of withoutComments.matchAll(remoteCssRe)) {
    violations.push({ kind: "remote_url", detail: `remote CSS asset ${JSON.stringify(m[0].slice(0, 80))}` });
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
    // Allow RFC-style synthetic 555-01xx numbers only if explicitly present; otherwise reject.
    if (!/555[-.\s]?01\d{2}/.test(m[0])) {
      violations.push({ kind: "pii", detail: `contains phone number pattern ${JSON.stringify(m[0])}` });
    }
  }
  EMAIL_RE.lastIndex = 0;
  for (const m of text.matchAll(EMAIL_RE)) {
    const email = m[0].toLowerCase();
    // Allow RFC 2606 reserved example domains (e.g. placeholder="hello@example.com") like 555-01xx above.
    if (/@example\.(?:com|org|net)$/.test(email)) continue;
    if (!allowedEmails.has(email)) {
      violations.push({ kind: "pii", detail: `contains email address ${JSON.stringify(m[0])}` });
    }
  }

  return violations;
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
  return createHash("sha256").update(controls.join("\n")).digest("hex").slice(0, 16);
}

async function acquireLock(lockPath: string, timeoutMs = 5000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (true) {
    try {
      const fh = await open(lockPath, "wx");
      await fh.close();
      return;
    } catch (err) {
      const code = (err as NodeJS.ErrnoException)?.code;
      if (code !== "EEXIST" || Date.now() >= deadline) throw err;
      await new Promise(r => setTimeout(r, 20));
    }
  }
}

/** Read, update, and atomically write the fixture manifest JSON file with file-lock serialization. */
export async function updateFixtureManifest(
  manifestPath: string,
  entry: FixtureManifestEntry,
  opts: { addStep?: MultiStepCaptureInput } = {},
): Promise<FixtureManifest> {
  await mkdir(dirname(manifestPath), { recursive: true });
  const lockPath = `${manifestPath}.lock`;
  await acquireLock(lockPath);
  try {
    let manifest: FixtureManifest = { version: 1, fixtures: [] };
    try {
      const existing = JSON.parse(await readFile(manifestPath, "utf8")) as Partial<FixtureManifest>;
      if (Array.isArray(existing.fixtures)) {
        manifest = {
          version: existing.version ?? 1,
          fixtures: existing.fixtures,
          ...(Array.isArray(existing.gates) ? { gates: existing.gates } : {}),
        };
      }
    } catch {
      // Manifest does not exist yet; start a fresh one.
    }

    const idx = manifest.fixtures.findIndex(f => f.file === entry.file);
    if (opts.addStep) {
      // A captured step joins the steps this fixture holds now, read under the lock, so two captures running together
      // both stay recorded. The fixture is the one whose file is entry.file, never another of the same portal.
      entry = { ...entry, steps: upsertManifestSteps(idx >= 0 ? manifest.fixtures[idx]!.steps : undefined, opts.addStep) };
    }
    if (idx >= 0) {
      // A recapture that names no steps (the CLI's) keeps the fixture's step definitions; steps given replace them.
      const prevSteps = manifest.fixtures[idx]!.steps;
      manifest.fixtures[idx] = entry.steps === undefined && prevSteps !== undefined ? { ...entry, steps: prevSteps } : entry;
    } else {
      manifest.fixtures.push(entry);
    }
    manifest.fixtures.sort((a, b) => a.portal.localeCompare(b.portal) || a.file.localeCompare(b.file));

    const tmpPath = `${manifestPath}.${process.pid}.${Date.now()}.${Math.random().toString(36).slice(2)}.tmp`;
    await writeFile(tmpPath, JSON.stringify(manifest, null, 2) + "\n", "utf8");
    await rename(tmpPath, manifestPath);
    return manifest;
  } finally {
    await unlink(lockPath).catch(() => {});
  }
}

function parseArgs(argv: string[]): Record<string, string | boolean> {
  const out: Record<string, string | boolean> = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--help" || arg === "-h") {
      out.help = true;
    } else if (arg === "--check") {
      out.check = true;
    } else if (arg === "--prune-chrome") {
      out["prune-chrome"] = true;
    } else if (arg === "--annotate-widgets") {
      out["annotate-widgets"] = true;
    } else if (arg.startsWith("--")) {
      const key = arg.slice(2);
      const val = argv[i + 1];
      if (!val || val.startsWith("--")) {
        throw new Error(`Missing value for --${key}`);
      }
      out[key] = val;
      i++;
    } else if (!out.input) {
      out.input = arg;
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }
  return out;
}

export async function runCli(argv: string[]): Promise<number> {
  const args = parseArgs(argv);
  if (args.help || !args.input) {
    console.log(
      "Usage: bun run extension/scripts/sanitize-fixture.ts --input <file.html> --portal <portal> --out <dest.html> [--host <hostname>] [--captured-at YYYY-MM-DD] [--manifest <manifest.json>] [--step <N> --step-name <Name> [--base-file <step1.html>]] [--prune-chrome] [--annotate-widgets] [--check]",
    );
    return args.help ? 0 : 2;
  }

  const inputPath = resolve(String(args.input));
  const rawHtml = await readFile(inputPath, "utf8");

  const allowedEmails = args["allow-email"]
    ? String(args["allow-email"])
        .split(",")
        .map(s => s.trim())
        .filter(Boolean)
    : undefined;

  if (args.check) {
    const violations = scanFixtureViolations(rawHtml, { allowedEmails });
    if (violations.length > 0) {
      for (const v of violations) console.error(`FAIL [${v.kind}] ${v.detail}`);
      return 1;
    }
    console.log(`ok ${basename(inputPath)}: 0 violations`);
    return 0;
  }

  const portal = String(args.portal ?? "").trim().toLowerCase();
  if (!portal) {
    throw new Error("--portal is required (e.g. greenhouse, lever, ashby, workday, icims, successfactors)");
  }
  const defaultFixturesDir = resolve(import.meta.dir, "../test/fixtures");
  const capturedAt = String(args["captured-at"] ?? new Date().toISOString().slice(0, 10));
  const outPath = resolve(
    args.out ? String(args.out) : join(defaultFixturesDir, `${portal}-${capturedAt.slice(0, 7)}.html`),
  );
  const host = String(args.host ?? "");
  const manifestPath = resolve(args.manifest ? String(args.manifest) : join(dirname(outPath), "manifest.json"));

  // --step is checked whole before anything is written: "2.5" or "2junk" is refused, not read as 2.
  let stepNum: number | undefined;
  if (args.step !== undefined) {
    const raw = String(args.step).trim();
    const n = Number(raw);
    if (!/^[1-9][0-9]*$/.test(raw) || !Number.isSafeInteger(n)) {
      throw new Error(`Invalid --step value: ${String(args.step)} (must be a whole number >= 1)`);
    }
    stepNum = n;
  }

  const result = sanitizeHtml(rawHtml, {
    portal,
    host,
    capturedAt,
    rejectViolations: true,
    allowedEmails,
    pruneChrome: args["prune-chrome"] === true,
    annotateWidgets: args["annotate-widgets"] === true,
  });

  await mkdir(dirname(outPath), { recursive: true });
  await writeFile(outPath, result.html, "utf8");

  const relFile = relative(dirname(manifestPath), outPath).replaceAll("\\", "/");
  const sourceKind = (args["source-kind"] === "synthetic" ? "synthetic" : "real_capture") as FixtureSourceKind;
  const domFingerprint = computeDomFingerprint(result.html);

  const stepName = args["step-name"] ? String(args["step-name"]).trim() : undefined;

  let entryFile = relFile;
  let addStep: MultiStepCaptureInput | undefined;
  if (stepNum !== undefined) {
    const baseFile = args["base-file"] ? String(args["base-file"]) : relFile;
    entryFile = stepNum === 1 ? relFile : baseFile;
    // The step is merged into the fixture's stored steps inside updateFixtureManifest's lock.
    addStep = { step: stepNum, name: stepName || (stepNum === 1 ? "Application" : `Step ${stepNum}`), file: relFile };
  }

  await updateFixtureManifest(manifestPath, {
    portal,
    file: entryFile,
    host,
    capturedAt,
    sanitizedBy: "extension/scripts/sanitize-fixture.ts",
    sourceKind,
    domFingerprint,
  }, { addStep });

  console.log(
    `sanitized ${basename(inputPath)} -> ${outPath} (scripts=${result.stats.scriptsRemoved}, handlers=${result.stats.eventHandlersRemoved}, urls=${result.stats.remoteUrlsStripped}, csrf=${result.stats.csrfTokensRemoved}, state=${result.stats.stateBlocksRemoved}, chrome=${result.stats.chromePruned}, widgets=${result.stats.widgetsAnnotated}, valuesCleared=${result.stats.valuesCleared}, fingerprint=${domFingerprint})`,
  );
  return 0;
}

if (import.meta.main) {
  runCli(process.argv.slice(2)).then(
    code => process.exit(code),
    err => {
      console.error(err instanceof Error ? err.message : String(err));
      process.exit(1);
    },
  );
}
