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
  /** Optional list of applicant names, filenames, or identifying terms to redact from text and attributes. */
  redactTerms?: string[];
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
  /** Optional list of applicant names, filenames, or identifying terms that must not appear in the fixture. */
  redactTerms?: string[];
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

export interface FixtureManifest {
  version: number;
  fixtures: FixtureManifestEntry[];
}

const CHOICE_INPUT_TYPES = new Set(["radio", "checkbox", "submit", "button", "reset", "image"]);
const CSRF_NAME_RE = /(?:^|[_.\-[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|__viewstate|__eventvalidation|viewstate|samlrequest|relaystate|g-recaptcha-response|h-captcha-response|cf-turnstile-response|captcha|turnstile|nonce|signature|session_?id|jsessionid|phpsessid|li_at|jwt|bearer|auth_?token|access_?token|id_?token)(?:$|[_.\-\]])/i;
const PERSONAL_INPUT_NAME_RE = /(?:first|last|full|given|family|email|mail|phone|tel|mobile|cell|address|street|city|zip|postal|ssn|social|linkedin|github|portfolio|website|name)/i;

// Data attributes that commonly carry serialized SPA hydration state, GraphQL/Apollo caches,
// or logged-in user/candidate profile payloads in modern ATS frontends.
const STATE_ATTR_NAME_RE = /^data-(?:react-props|props|initial-state|state|hydration|apollo-state|page|user|current-user|session|profile|candidate|applicant|auth|config|bootstrap|preloaded-state|nuxt|next)$/i;
const SENSITIVE_STATE_ATTR_NAME_RE = /^data-(?:user|current-user|session|profile|candidate|applicant|auth|initial-state|apollo-state|preloaded-state|hydration)$/i;
const SECURITY_ATTR_NAME_RE = /^(?:nonce|data-csrf|data-csrf-token|data-token|integrity)$/i;
const INLINE_EVENT_ATTR_RE = /^on[a-z]+$/i;
const SCAN_INLINE_EVENT_ATTR_RE = /^on(?:click|load|error|mouseover|mouseenter|mouseout|mouseleave|mousedown|mouseup|focus|blur|change|input|submit|keydown|keyup|keypress)$/i;
const NAV_URI_ATTRS = new Set(["href", "action", "formaction"]);
const ASSET_URI_ATTRS = new Set(["src", "srcset", "poster", "data-src", "data-href", "data-url", "data-endpoint", "background"]);
const SCAN_DANGEROUS_URI_ATTRS = new Set(["href", "src", "action", "formaction"]);
const SCAN_REMOTE_ATTRS = new Set(["src", "srcset", "poster", "data-src", "background", "action", "formaction"]);
const ARIA_STATE_ATTRS = ["aria-checked", "aria-selected", "aria-pressed"] as const;
const STATE_CONTAINER_TAGS = new Set(["template", "pre", "code", "div", "span"]);
const STATE_CONTAINER_ID_RE = /^(?:__NEXT_DATA__|__NUXT_DATA__|__INITIAL_STATE__|__APOLLO_STATE__|__PRELOADED_STATE__|initial-state|app-state|user-profile-state)$/i;
const STATE_CONTAINER_DATA_ATTR_RE = /^data-(?:initial-state|apollo-state|preloaded-state|hydration|user-profile|session-state)$/i;
const SESSION_COOKIE_RE = /\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}/gi;
const CSS_IMPORT_REMOTE_RE = /@import\s+(?:url\()?\s*['"]?(?:https?:|\/\/)[^'")\s;]+['"]?\s*\)?\s*;?/gi;
const CSS_URL_REMOTE_RE = /url\(\s*['"]?(?:https?:|\/\/)[^'")]+['"]?\s*\)/gi;
const REMOTE_CSS_SCAN_RE = /url\(\s*['"]?(?:https?:|\/\/)[^'")]+['"]?\s*\)|@import\s+(?:url\()?\s*['"]?(?:https?:|\/\/)/gi;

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
// Matches North American 10-digit formats as well as international E.164 (+CC...) and multi-country grouped phone
// formats while avoiding floats (+1.2345678), dates, and unformatted numeric IDs.
const PHONE_RE = /(?<!\d)(?:\+[1-9]\d{6,14}|\+[1-9]\d{0,2}(?:[-\s]|\.(?=\d{1,4}\.))\s?(?:\(\d{1,4}\)[-.\s]?)?(?:\d{1,5}[-.\s]){1,4}\d{2,8}|(?:\+?1[-.\s]?)?(?:\(\d{3}\)[-.\s]?|\d{3}[-.\s])\d{3}[-.\s]\d{4})(?!\d)/g;

function isEditableContentEditable(val: string | null): boolean {
  if (val === null) return false;
  const norm = val.trim().toLowerCase();
  return norm === "" || norm === "true" || norm === "plaintext-only";
}

function escapeRegExp(str: string): string {
  return str.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

interface RedactTermMatcher {
  term: string;
  re: RegExp;
}

function buildRedactTermMatchers(terms?: string[]): RedactTermMatcher[] {
  if (!terms || terms.length === 0) return [];
  const unique = [...new Set(terms.map(t => t.trim()).filter(Boolean))].sort((a, b) => b.length - a.length);
  return unique.map(term => {
    const escaped = escapeRegExp(term);
    // Only an adjacent ASCII letter suppresses a match so underscore/hyphen-delimited filenames (e.g. Jane_Doe_CV.pdf) still match.
    const prefix = /^[A-Za-z]/.test(term) ? "(?<![A-Za-z])" : "";
    const suffix = /[A-Za-z]$/.test(term) ? "(?![A-Za-z])" : "";
    return { term, re: new RegExp(`${prefix}${escaped}${suffix}`, "gi") };
  });
}

function redactTextWithTerms(input: string, matchers: RedactTermMatcher[]): { text: string; replacements: number } {
  if (matchers.length === 0 || input.length === 0) return { text: input, replacements: 0 };
  let out = input;
  let replacements = 0;
  for (const { re } of matchers) {
    re.lastIndex = 0;
    out = out.replace(re, () => {
      replacements++;
      return "[REDACTED]";
    });
  }
  return { text: out, replacements };
}

function stripRemoteCss(css: string): { css: string; count: number } {
  let count = 0;
  let out = css.replace(CSS_IMPORT_REMOTE_RE, () => {
    count++;
    return "";
  });
  out = out.replace(CSS_URL_REMOTE_RE, () => {
    count++;
    return "none";
  });
  return { css: out, count };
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

/**
 * Strip scripts, active content, remote asset URLs, CSRF/captcha tokens, choice states,
 * contenteditable prose, and prefilled personal values from raw saved ATS HTML using Bun HTMLRewriter.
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
  const redactMatchers = buildRedactTermMatchers(options.redactTerms);

  // 0. Optionally prune unrelated marketing chrome (<header>, <footer>, <nav>, <aside>)
  // that does not contain any form controls, keeping committed fixtures compact and fast to load.
  if (options.pruneChrome) {
    const pruned = pruneChromeBlocks(html);
    html = pruned.html;
    stats.chromePruned += pruned.removed;
  }

  // 1. Structural removal pass via HTMLRewriter: strips HTML comments, forbidden active elements,
  // embedded JSON state blocks, external <link>, security/tracking <meta>, unsafe <iframe>, and
  // CSRF/state hidden <input> and captcha <textarea> elements before attribute/text sanitization.
  html = new HTMLRewriter()
    .onDocument({
      comments(c) {
        c.remove();
      },
    })
    .on("*", {
      element(el) {
        const tag = el.tagName.toLowerCase();

        if (tag === "script" || tag === "noscript" || tag === "object" || tag === "embed" || tag === "applet") {
          stats.scriptsRemoved++;
          el.remove();
          return;
        }
        if (tag === "base") {
          stats.remoteUrlsStripped++;
          el.remove();
          return;
        }
        if (STATE_CONTAINER_TAGS.has(tag)) {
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
            stats.stateBlocksRemoved++;
            el.remove();
            return;
          }
        }
        if (tag === "link") {
          const href = el.getAttribute("href");
          if (href && /^(?:https?:|\/\/)/i.test(href.trim())) {
            stats.remoteUrlsStripped++;
            el.remove();
          }
          return;
        }
        if (tag === "meta") {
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
            stats.csrfTokensRemoved++;
            el.remove();
          }
          return;
        }
        if (tag === "iframe") {
          const src = el.getAttribute("src") ?? "";
          if (el.hasAttribute("srcdoc")) {
            stats.scriptsRemoved++;
            el.remove();
            return;
          }
          if (
            /recaptcha|hcaptcha|turnstile|googletagmanager|doubleclick|analytics/i.test(src) ||
            isRemoteAssetUrl(src) ||
            isDangerousScriptUri(src)
          ) {
            stats.remoteUrlsStripped++;
            el.remove();
          }
          return;
        }
        if (tag === "input") {
          const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
          const name = el.getAttribute("name") ?? "";
          const id = el.getAttribute("id") ?? "";
          if (type === "hidden") {
            const val = (el.getAttribute("value") ?? "").trim();
            const looksLikeSerializedState =
              (val.startsWith("{") && val.endsWith("}")) ||
              (val.startsWith("[") && val.endsWith("]")) ||
              isRemoteAssetUrl(val, true);
            if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id) || looksLikeSerializedState) {
              stats.csrfTokensRemoved++;
              el.remove();
            }
          }
          return;
        }
        if (tag === "textarea") {
          const name = el.getAttribute("name") ?? "";
          const id = el.getAttribute("id") ?? "";
          if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id)) {
            stats.csrfTokensRemoved++;
            el.remove();
          }
        }
      },
    })
    .transform(html);

  // 2. Attribute, control-state, editable-content, CSS, cookie, and redact-term sanitization pass via HTMLRewriter.
  let docTextBuf = "";
  let styleTextBuf = "";
  let inStyle = false;
  const clearedInnerStack: Array<{ hadContent: boolean }> = [];

  html = new HTMLRewriter()
    .on("*", {
      element(el) {
        const tag = el.tagName.toLowerCase();

        // Any child element inside an editable container counts as cleared content.
        if (clearedInnerStack.length > 0) {
          clearedInnerStack[clearedInnerStack.length - 1]!.hadContent = true;
        }

        if (tag === "style") {
          inStyle = true;
          styleTextBuf = "";
          el.onEndTag(() => {
            inStyle = false;
          });
        }

        // Clear prefilled values on inputs (including non-CSRF hidden inputs) and strip checked on radio/checkbox.
        if (tag === "input") {
          const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
          if (type === "radio" || type === "checkbox") {
            if (el.hasAttribute("checked")) {
              el.removeAttribute("checked");
              stats.valuesCleared++;
            }
          } else if (!CHOICE_INPUT_TYPES.has(type)) {
            const val = el.getAttribute("value");
            if (val !== null && val.length > 0) {
              el.setAttribute("value", "");
              stats.valuesCleared++;
            }
          }
        }

        // Clear prefilled <textarea> content.
        if (tag === "textarea") {
          const entry = { hadContent: false };
          clearedInnerStack.push(entry);
          el.setInnerContent("");
          el.onEndTag(() => {
            const popped = clearedInnerStack.pop();
            if (popped?.hadContent) stats.valuesCleared++;
          });
        }

        // Strip selected attribute from <option> elements.
        if (tag === "option" && el.hasAttribute("selected")) {
          el.removeAttribute("selected");
          stats.valuesCleared++;
        }

        // Clear all inner text and child markup inside contenteditable hosts while keeping the empty host element.
        if (isEditableContentEditable(el.getAttribute("contenteditable"))) {
          const entry = { hadContent: false };
          clearedInnerStack.push(entry);
          el.setInnerContent("");
          el.onEndTag(() => {
            const popped = clearedInnerStack.pop();
            if (popped?.hadContent) stats.valuesCleared++;
          });
        }

        // Reset active ARIA selection/toggle states to "false".
        for (const ariaAttr of ARIA_STATE_ATTRS) {
          const ariaVal = el.getAttribute(ariaAttr);
          if (ariaVal !== null && ariaVal.trim().toLowerCase() !== "false") {
            el.setAttribute(ariaAttr, "false");
            stats.valuesCleared++;
          }
        }

        // Sanitize attributes in a snapshot so mutations do not perturb iteration.
        const attrs = [...el.attributes];
        for (const [attrName, attrVal] of attrs) {
          const lower = attrName.toLowerCase();

          if (INLINE_EVENT_ATTR_RE.test(lower)) {
            el.removeAttribute(attrName);
            stats.eventHandlersRemoved++;
            continue;
          }
          if (SECURITY_ATTR_NAME_RE.test(lower)) {
            el.removeAttribute(attrName);
            stats.csrfTokensRemoved++;
            continue;
          }
          if (STATE_ATTR_NAME_RE.test(lower)) {
            el.removeAttribute(attrName);
            stats.stateBlocksRemoved++;
            continue;
          }
          if (NAV_URI_ATTRS.has(lower)) {
            const trimmed = attrVal.trim();
            const norm = normalizeUriForSchemeCheck(trimmed);
            if (isDangerousScriptUri(trimmed) || isRemoteAssetUrl(trimmed) || norm.startsWith("mailto:") || norm.startsWith("tel:")) {
              el.setAttribute(attrName, "#");
              stats.remoteUrlsStripped++;
              continue;
            }
          }
          if (ASSET_URI_ATTRS.has(lower)) {
            const trimmed = attrVal.trim();
            if (isDangerousScriptUri(trimmed) || isRemoteAssetUrl(trimmed, true)) {
              el.removeAttribute(attrName);
              stats.remoteUrlsStripped++;
              continue;
            }
          }
          if (lower === "style") {
            const cleanedCss = stripRemoteCss(attrVal);
            if (cleanedCss.count > 0) {
              el.setAttribute(attrName, cleanedCss.css);
              stats.remoteUrlsStripped += cleanedCss.count;
            }
          }
          if (redactMatchers.length > 0) {
            const currentVal = el.getAttribute(attrName);
            if (currentVal) {
              const redacted = redactTextWithTerms(currentVal, redactMatchers);
              if (redacted.replacements > 0) {
                el.setAttribute(attrName, redacted.text);
                stats.valuesCleared += redacted.replacements;
              } else {
                const decoded = decodeHtmlEntities(currentVal);
                if (decoded !== currentVal) {
                  const decodedRedacted = redactTextWithTerms(decoded, redactMatchers);
                  if (decodedRedacted.replacements > 0) {
                    el.setAttribute(attrName, decodedRedacted.text);
                    stats.valuesCleared += decodedRedacted.replacements;
                  }
                }
              }
            }
          }
        }
      },
    })
    .onDocument({
      text(chunk) {
        if (clearedInnerStack.length > 0) {
          if (chunk.text.trim().length > 0) {
            clearedInnerStack[clearedInnerStack.length - 1]!.hadContent = true;
          }
          return;
        }

        if (inStyle) {
          styleTextBuf += chunk.text;
          if (chunk.lastInTextNode) {
            const cleanedCss = stripRemoteCss(styleTextBuf);
            if (cleanedCss.count > 0) {
              stats.remoteUrlsStripped += cleanedCss.count;
              chunk.replace(cleanedCss.css, { html: true });
            } else {
              chunk.replace(styleTextBuf, { html: true });
            }
            styleTextBuf = "";
          } else {
            chunk.remove();
          }
          return;
        }

        docTextBuf += chunk.text;
        if (chunk.lastInTextNode) {
          let textOut = docTextBuf;
          let changed = false;

          SESSION_COOKIE_RE.lastIndex = 0;
          textOut = textOut.replace(SESSION_COOKIE_RE, () => {
            stats.csrfTokensRemoved++;
            changed = true;
            return "";
          });

          if (redactMatchers.length > 0) {
            const redacted = redactTextWithTerms(textOut, redactMatchers);
            if (redacted.replacements > 0) {
              textOut = redacted.text;
              stats.valuesCleared += redacted.replacements;
              changed = true;
            } else {
              // Also catch entity-encoded occurrences of redacted terms.
              const decoded = decodeHtmlEntities(textOut);
              if (decoded !== textOut) {
                const decodedRedacted = redactTextWithTerms(decoded, redactMatchers);
                if (decodedRedacted.replacements > 0) {
                  textOut = decodedRedacted.text;
                  stats.valuesCleared += decodedRedacted.replacements;
                  changed = true;
                }
              }
            }
          }

          if (changed) {
            chunk.replace(textOut, { html: true });
          } else {
            chunk.replace(docTextBuf, { html: true });
          }
          docTextBuf = "";
        } else {
          chunk.remove();
        }
      },
    })
    .transform(html);

  // 3. Optionally attach declarative `data-eval-widget` descriptors to interactive widgets.
  if (options.annotateWidgets) {
    const annotated = annotateEvalWidgets(html);
    html = annotated.html;
    stats.widgetsAnnotated = annotated.annotated;
  }

  // 4. Prepend provenance comment header when portal metadata is provided.
  if (options.portal) {
    const hostPart = options.host ? ` (${options.host})` : "";
    const datePart = options.capturedAt ?? new Date().toISOString().slice(0, 10);
    const header = `<!-- Sanitized ${options.portal} application form fixture${hostPart}, captured ${datePart} via extension/scripts/sanitize-fixture.ts. Scripts, remote URLs, CSRF tokens, and personal data removed. -->\n`;
    html = header + html.trimStart();
  }

  const violations = scanFixtureViolations(html, {
    allowedEmails: options.allowedEmails,
    redactTerms: options.redactTerms,
  });
  if ((options.rejectViolations ?? true) && violations.length > 0) {
    const summary = violations.map(v => `[${v.kind}] ${v.detail}`).join("; ");
    throw new Error(`Sanitized fixture failed validation (${violations.length} violation(s)): ${summary}`);
  }

  return { html, stats, violations };
}

/**
 * Scan an HTML fixture for forbidden <script> tags, inline event handlers, remote asset URLs,
 * CSRF tokens/secrets, choice/ARIA/contenteditable states, and PII patterns.
 */
export function scanFixtureViolations(html: string, opts: ScanViolationOptions = {}): FixtureViolation[] {
  const violations: FixtureViolation[] = [];
  const allowedEmails = new Set((opts.allowedEmails ?? []).map(e => e.toLowerCase()));
  const redactMatchers = buildRedactTermMatchers(opts.redactTerms);

  // 1-3. Quote-aware HTML5 element and attribute inspection via Bun HTMLRewriter (comments are ignored automatically).
  let reportedScriptTag = false;
  let reportedIframeSrcdoc = false;
  let reportedInlineHandler = false;
  let reportedStateAttr = false;
  let inStyle = false;
  let styleBuf = "";
  const editableStack: Array<{ label: string; hasContent: boolean }> = [];

  new HTMLRewriter()
    .on("*", {
      element(el) {
        const tag = el.tagName.toLowerCase();

        if (editableStack.length > 0) {
          editableStack[editableStack.length - 1]!.hasContent = true;
        }

        if (tag === "style") {
          inStyle = true;
          styleBuf = "";
          el.onEndTag(() => {
            REMOTE_CSS_SCAN_RE.lastIndex = 0;
            for (const m of styleBuf.matchAll(REMOTE_CSS_SCAN_RE)) {
              violations.push({ kind: "remote_url", detail: `remote CSS asset ${JSON.stringify(m[0].slice(0, 80))}` });
            }
            inStyle = false;
            styleBuf = "";
          });
        }

        if (tag === "script" && !reportedScriptTag) {
          reportedScriptTag = true;
          violations.push({ kind: "script", detail: "contains <script> tag" });
        }
        if (tag === "iframe" && el.hasAttribute("srcdoc") && !reportedIframeSrcdoc) {
          reportedIframeSrcdoc = true;
          violations.push({ kind: "script", detail: "contains iframe srcdoc attribute" });
        }

        for (const [attrName, attrVal] of el.attributes) {
          const lower = attrName.toLowerCase();
          const trimmed = attrVal.trim();

          if (!reportedInlineHandler && SCAN_INLINE_EVENT_ATTR_RE.test(lower)) {
            reportedInlineHandler = true;
            violations.push({ kind: "script", detail: `contains inline event handler ${lower}=` });
          }
          if (SCAN_DANGEROUS_URI_ATTRS.has(lower) && isDangerousScriptUri(trimmed)) {
            violations.push({ kind: "script", detail: `contains dangerous script URI in ${lower}` });
          }
          if (SCAN_REMOTE_ATTRS.has(lower) && isRemoteAssetUrl(trimmed, true)) {
            violations.push({ kind: "remote_url", detail: `remote URL in ${lower}=${JSON.stringify(trimmed.slice(0, 80))}` });
          }
          if (lower === "href" && (tag === "link" || tag === "base" || tag === "a") && isRemoteAssetUrl(trimmed)) {
            violations.push({ kind: "remote_url", detail: `remote href=${JSON.stringify(trimmed.slice(0, 80))}` });
          }
          if (lower === "style") {
            REMOTE_CSS_SCAN_RE.lastIndex = 0;
            for (const m of attrVal.matchAll(REMOTE_CSS_SCAN_RE)) {
              violations.push({ kind: "remote_url", detail: `remote CSS asset ${JSON.stringify(m[0].slice(0, 80))}` });
            }
          }
          if (!reportedStateAttr && SENSITIVE_STATE_ATTR_NAME_RE.test(lower)) {
            reportedStateAttr = true;
            violations.push({ kind: "embedded_state", detail: `contains serialized state attribute ${lower}` });
          }
        }

        if (tag === "input") {
          const type = (el.getAttribute("type") ?? "text").toLowerCase().trim();
          const name = el.getAttribute("name") ?? "";
          const id = el.getAttribute("id") ?? "";
          if (type === "hidden") {
            if (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id)) {
              violations.push({ kind: "csrf_token", detail: `hidden security input name=${JSON.stringify(name || id)}` });
            } else {
              const val = (el.getAttribute("value") ?? "").trim();
              if (val.length > 0 && (PERSONAL_INPUT_NAME_RE.test(name) || PERSONAL_INPUT_NAME_RE.test(id))) {
                violations.push({ kind: "pii", detail: `prefilled personal hidden input ${JSON.stringify(name || id)} has value` });
              }
            }
          } else if (type === "radio" || type === "checkbox") {
            if (el.hasAttribute("checked")) {
              violations.push({ kind: "pii", detail: `checked ${type} input ${JSON.stringify(name || id || type)}` });
            }
          } else if (!CHOICE_INPUT_TYPES.has(type)) {
            const val = (el.getAttribute("value") ?? "").trim();
            if (val.length > 0 && (PERSONAL_INPUT_NAME_RE.test(name) || PERSONAL_INPUT_NAME_RE.test(id))) {
              violations.push({ kind: "pii", detail: `prefilled personal input ${JSON.stringify(name || id)} has value` });
            }
          }
        }

        if (tag === "meta") {
          const name = el.getAttribute("name") ?? "";
          if (/csrf|xsrf/i.test(name)) {
            violations.push({ kind: "csrf_token", detail: `meta token tag name=${JSON.stringify(name)}` });
          }
        }

        for (const ariaAttr of ARIA_STATE_ATTRS) {
          const ariaVal = el.getAttribute(ariaAttr);
          if (ariaVal !== null && ariaVal.trim().length > 0 && ariaVal.trim().toLowerCase() !== "false") {
            violations.push({ kind: "pii", detail: `active ARIA state ${ariaAttr}=${JSON.stringify(ariaVal)}` });
          }
        }

        if (isEditableContentEditable(el.getAttribute("contenteditable"))) {
          const label = el.getAttribute("id") || el.getAttribute("aria-label") || tag;
          const entry = { label, hasContent: false };
          editableStack.push(entry);
          el.onEndTag(() => {
            const popped = editableStack.pop();
            if (popped?.hasContent) {
              violations.push({ kind: "pii", detail: `non-empty contenteditable element ${JSON.stringify(popped.label)}` });
            }
          });
        }
      },
    })
    .onDocument({
      text(chunk) {
        if (inStyle) {
          styleBuf += chunk.text;
        }
        if (editableStack.length > 0 && chunk.text.trim().length > 0) {
          editableStack[editableStack.length - 1]!.hasContent = true;
        }
      },
    })
    .transform(html);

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

  // 5. PII patterns (SSN, credit card, phone number, email address, redacted terms) — scanned across full HTML including comments.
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
    const digits = m[0].replace(/\D/g, "");
    if (digits.length < 7 || digits.length > 15) continue;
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
  for (const { term, re } of redactMatchers) {
    re.lastIndex = 0;
    if (re.test(text)) {
      violations.push({ kind: "pii", detail: `contains redacted term ${JSON.stringify(term)}` });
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
  const controls: string[] = [];
  new HTMLRewriter()
    .on("form, input, select, textarea, fieldset, legend, button, div, span, ul", {
      element(el) {
        const tagName = el.tagName.toLowerCase();
        const role = (el.getAttribute("role") ?? "").toLowerCase().trim();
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
          isEditableContentEditable(el.getAttribute("contenteditable"));
        if (!isInteractive) return;
        const type = (el.getAttribute("type") ?? "").toLowerCase().trim();
        if (tagName === "input" && type === "hidden") return;
        const name = (el.getAttribute("name") ?? "").trim();
        const id = (el.getAttribute("id") ?? "").trim();
        const ariaLabel = (el.getAttribute("aria-label") ?? "").trim();
        const automationId = (
          el.getAttribute("data-automation-id") ??
          el.getAttribute("data-qa") ??
          el.getAttribute("data-testid") ??
          el.getAttribute("data-ui") ??
          ""
        ).trim();
        const required = el.hasAttribute("required") || el.getAttribute("aria-required") === "true" ? "1" : "0";
        controls.push([tagName, type, role, name, id, ariaLabel, automationId, required].join("|"));
      },
    })
    .transform(html);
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
        manifest = { version: existing.version ?? 1, fixtures: existing.fixtures };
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

interface ParsedArgs {
  flags: Record<string, string | boolean>;
  redactTerms: string[];
}

function parseArgs(argv: string[]): ParsedArgs {
  const flags: Record<string, string | boolean> = {};
  const redactTerms: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--help" || arg === "-h") {
      flags.help = true;
    } else if (arg === "--check") {
      flags.check = true;
    } else if (arg === "--prune-chrome") {
      flags["prune-chrome"] = true;
    } else if (arg === "--annotate-widgets") {
      flags["annotate-widgets"] = true;
    } else if (arg === "--redact-term") {
      const val = argv[i + 1];
      if (!val || val.startsWith("--")) {
        throw new Error("Missing value for --redact-term");
      }
      redactTerms.push(val);
      i++;
    } else if (arg.startsWith("--")) {
      const key = arg.slice(2);
      const val = argv[i + 1];
      if (!val || val.startsWith("--")) {
        throw new Error(`Missing value for --${key}`);
      }
      flags[key] = val;
      i++;
    } else if (!flags.input) {
      flags.input = arg;
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }
  return { flags, redactTerms };
}

export async function runCli(argv: string[]): Promise<number> {
  const { flags: args, redactTerms: cliRedactTerms } = parseArgs(argv);
  if (args.help || !args.input) {
    console.log(
      "Usage: bun run extension/scripts/sanitize-fixture.ts --input <file.html> --portal <portal> --out <dest.html> [--host <hostname>] [--captured-at YYYY-MM-DD] [--manifest <manifest.json>] [--step <N> --step-name <Name> [--base-file <step1.html>]] [--redact-term <term>] [--prune-chrome] [--annotate-widgets] [--check]",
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
  const redactTerms = cliRedactTerms.length > 0 ? cliRedactTerms : undefined;

  if (args.check) {
    const violations = scanFixtureViolations(rawHtml, { allowedEmails, redactTerms });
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
    redactTerms,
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
