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

import { mkdir, open, readFile, rename, unlink, writeFile } from "node:fs/promises";
import { basename, dirname, join, relative, resolve } from "node:path";

export const ALL_ATS_PORTALS = [
  "greenhouse",
  "workday",
  "lever",
  "ashby",
  "smartrecruiters",
  "taleo",
  "icims",
  "bamboohr",
  "rippling",
  "successfactors",
] as const;

export type AtsPortal = (typeof ALL_ATS_PORTALS)[number];

export const NON_WORKDAY_ATS_PORTALS = [
  "ashby",
  "bamboohr",
  "greenhouse",
  "icims",
  "lever",
  "rippling",
  "smartrecruiters",
  "successfactors",
  "taleo",
] as const satisfies readonly Exclude<AtsPortal, "workday">[];

export interface FixtureViolation {
  kind: "script" | "remote_url" | "csrf_token" | "secret" | "pii";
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
}

export interface SanitizeResult {
  html: string;
  stats: {
    scriptsRemoved: number;
    eventHandlersRemoved: number;
    remoteUrlsStripped: number;
    csrfTokensRemoved: number;
    valuesCleared: number;
  };
  violations: FixtureViolation[];
}

export interface ScanViolationOptions {
  /** Optional allowlist of exact strings (e.g. corporate legal contact in a pre-existing fixture). */
  allowedEmails?: string[];
}

export interface FixtureManifestEntry {
  portal: string;
  file: string;
  host: string;
  capturedAt: string;
  sanitizedBy: string;
  groundTruth?: string;
}

export interface FixtureManifest {
  version: number;
  fixtures: FixtureManifestEntry[];
}

const CHOICE_INPUT_TYPES = new Set(["radio", "checkbox", "submit", "button", "reset", "image"]);
const CSRF_NAME_RE = /(?:^|[_.\-[])(csrf|xsrf|authenticity_token|_token|__requestverificationtoken|g-recaptcha-response|h-captcha-response|cf-turnstile-response|captcha|turnstile|nonce|signature|session_?id|jwt|bearer)(?:$|[_.\-\]])/i;
const PERSONAL_INPUT_NAME_RE = /(?:first|last|full|given|family|email|mail|phone|tel|mobile|cell|address|street|city|zip|postal|ssn|social|linkedin|github|portfolio|website|name)/i;

const SECRET_PATTERNS: Array<{ name: string; re: RegExp }> = [
  { name: "JWT", re: /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b/g },
  { name: "AWS access key", re: /\bAKIA[0-9A-Z]{16}\b/g },
  { name: "GitHub token", re: /\bgh[pousr]_[A-Za-z0-9]{20,}\b/g },
  { name: "API key", re: /\bsk-[A-Za-z0-9_-]{20,}\b/g },
  { name: "Bearer token", re: /\bBearer\s+[A-Za-z0-9._~+/=-]{20,}\b/gi },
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
  };

  let html = rawHtml;

  // 1. Remove <script>, <noscript>, <object>, <embed>, <applet>, <base> blocks/tags.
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

  // 2. Remove external <link> tags (remote stylesheets, preloads, icons, etc.).
  html = html.replace(/<link\b[^>]*>/gi, tag => {
    const href = attrValue(tag, "href");
    if (href && /^(?:https?:|\/\/)/i.test(href.trim())) {
      stats.remoteUrlsStripped++;
      return "";
    }
    return tag;
  });

  // 3. Remove CSRF / meta refresh / tracking meta tags.
  html = html.replace(/<meta\b[^>]*>/gi, tag => {
    const name = attrValue(tag, "name") ?? "";
    const httpEquiv = attrValue(tag, "http-equiv") ?? "";
    if (/csrf|xsrf|token|nonce/i.test(name) || /^refresh$/i.test(httpEquiv)) {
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

  // 5. Remove hidden CSRF/captcha/session <input> elements and clear prefilled values on non-choice <input>s.
  html = html.replace(/<input\b[^>]*>/gi, tag => {
    const type = (attrValue(tag, "type") ?? "text").toLowerCase().trim();
    const name = attrValue(tag, "name") ?? "";
    const id = attrValue(tag, "id") ?? "";

    if (type === "hidden" && (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id))) {
      stats.csrfTokensRemoved++;
      return "";
    }

    if (!CHOICE_INPUT_TYPES.has(type) && type !== "hidden") {
      const val = attrValue(tag, "value");
      if (val !== null && val.length > 0) {
        stats.valuesCleared++;
        const attr = findAttr(tag, "value")!;
        return `${tag.slice(0, attr.start)}value=""${tag.slice(attr.end)}`;
      }
    }
    return tag;
  });

  // 6. Clear prefilled text inside <textarea> elements (including captcha response textareas).
  html = html.replace(/<textarea\b([^>]*)>([\s\S]*?)<\/textarea\s*>/gi, (whole, attrs: string, inner: string) => {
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

  // 7. Strip inline event handlers (onclick=..., onload=..., etc.) and nonce/csrf/integrity attributes.
  html = html.replace(/\s+\bon[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, () => {
    stats.eventHandlersRemoved++;
    return "";
  });
  html = html.replace(/\s+\b(?:nonce|data-csrf|data-csrf-token|data-token|integrity)\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, () => {
    stats.csrfTokensRemoved++;
    return "";
  });

  // 8. Neutralize javascript:/vbscript:/data:text/html URIs and remote asset URLs in HTML attributes (quoted or unquoted).
  html = html.replace(
    /\b(href|action|formaction)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi,
    (whole, attr: string, dq?: string, sq?: string, uq?: string) => {
      const val = (dq ?? sq ?? uq ?? "").trim();
      if (isDangerousScriptUri(val) || isRemoteAssetUrl(val)) {
        stats.remoteUrlsStripped++;
        return `${attr}="#"`;
      }
      return whole;
    },
  );
  html = html.replace(
    /\s+\b(src|srcset|poster|data-src|background)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"'=]+))/gi,
    (whole, _attr: string, dq?: string, sq?: string, uq?: string) => {
      const val = (dq ?? sq ?? uq ?? "").trim();
      if (isDangerousScriptUri(val) || isRemoteAssetUrl(val, true)) {
        stats.remoteUrlsStripped++;
        return "";
      }
      return whole;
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

  // 3. CSRF tokens and hidden security inputs.
  for (const m of withoutComments.matchAll(/<input\b[^>]*>/gi)) {
    const tag = m[0];
    const type = (attrValue(tag, "type") ?? "text").toLowerCase().trim();
    const name = attrValue(tag, "name") ?? "";
    const id = attrValue(tag, "id") ?? "";
    if (type === "hidden" && (CSRF_NAME_RE.test(name) || CSRF_NAME_RE.test(id))) {
      violations.push({ kind: "csrf_token", detail: `hidden security input name=${JSON.stringify(name || id)}` });
    }
    if (!CHOICE_INPUT_TYPES.has(type) && type !== "hidden") {
      const val = (attrValue(tag, "value") ?? "").trim();
      if (val.length > 0 && (PERSONAL_INPUT_NAME_RE.test(name) || PERSONAL_INPUT_NAME_RE.test(id))) {
        violations.push({ kind: "pii", detail: `prefilled personal input ${JSON.stringify(name || id)} has value` });
      }
    }
  }
  for (const m of withoutComments.matchAll(/<meta\b[^>]*>/gi)) {
    const name = attrValue(m[0], "name") ?? "";
    if (/csrf|xsrf/i.test(name)) {
      violations.push({ kind: "csrf_token", detail: `meta token tag name=${JSON.stringify(name)}` });
    }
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
    if (!allowedEmails.has(email)) {
      violations.push({ kind: "pii", detail: `contains email address ${JSON.stringify(m[0])}` });
    }
  }

  return violations;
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
export async function updateFixtureManifest(manifestPath: string, entry: FixtureManifestEntry): Promise<FixtureManifest> {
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
    if (idx >= 0) {
      manifest.fixtures[idx] = entry;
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
      "Usage: bun run extension/scripts/sanitize-fixture.ts --input <file.html> --portal <portal> --out <dest.html> [--host <hostname>] [--captured-at YYYY-MM-DD] [--manifest <manifest.json>] [--check]",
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
    throw new Error(`--portal is required (e.g. ${ALL_ATS_PORTALS.join(", ")})`);
  }
  const defaultFixturesDir = resolve(import.meta.dir, "../test/fixtures");
  const capturedAt = String(args["captured-at"] ?? new Date().toISOString().slice(0, 10));
  const outPath = resolve(
    args.out ? String(args.out) : join(defaultFixturesDir, `${portal}-${capturedAt.slice(0, 7)}.html`),
  );
  const host = String(args.host ?? "");
  const manifestPath = resolve(args.manifest ? String(args.manifest) : join(dirname(outPath), "manifest.json"));

  const result = sanitizeHtml(rawHtml, { portal, host, capturedAt, rejectViolations: true, allowedEmails });

  await mkdir(dirname(outPath), { recursive: true });
  await writeFile(outPath, result.html, "utf8");

  const relFile = relative(dirname(manifestPath), outPath).replaceAll("\\", "/");
  await updateFixtureManifest(manifestPath, {
    portal,
    file: relFile,
    host,
    capturedAt,
    sanitizedBy: "extension/scripts/sanitize-fixture.ts",
  });

  console.log(
    `sanitized ${basename(inputPath)} -> ${outPath} (scripts=${result.stats.scriptsRemoved}, handlers=${result.stats.eventHandlersRemoved}, urls=${result.stats.remoteUrlsStripped}, csrf=${result.stats.csrfTokensRemoved}, valuesCleared=${result.stats.valuesCleared})`,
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
