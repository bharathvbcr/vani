// Centralized visible text extraction for both untrusted HTML strings (via inert DOMParser)
// and live DOM elements (via bounded node walking). All description capture paths across
// detail.ts, crawler.ts, scraper.ts, jobinfo.ts, and linkedin.ts route through this module
// so hidden elements (hidden, inert, aria-hidden="true", utility classes, inline CSS, and
// computed styles) are uniformly stripped without writing innerHTML.

import { clean } from "./guards";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export type HtmlParser = (html: string) => Document;
export type StyleCache = WeakMap<Element, CSSStyleDeclaration | null>;

export const DEFAULT_MAX_INPUT_CHARS = 800_000;
export const DEFAULT_MAX_NODES = 10_000;
export const DEFAULT_MAX_DEPTH = 48;
export const DEFAULT_MAX_CHARS = 200_000;

export interface ExtractVisibleHtmlOptions {
  /** Optional inert HTML parser (e.g. injected in tests or environments without DOMParser). */
  parseHtml?: HtmlParser;
  /** Optional Document whose defaultView may provide DOMParser. */
  doc?: Document | null;
  /** Maximum input HTML characters to parse (default: 800_000). */
  maxInputChars?: number;
  /** Maximum DOM nodes to visit during the inert walk (default: 10_000). */
  maxNodes?: number;
  /** Maximum DOM tree depth during the inert walk (default: 48). */
  maxDepth?: number;
  /** Maximum output characters (default: 200_000). */
  maxChars?: number;
  /** Optional additional element exclusion predicate. */
  shouldSkip?: (el: Element) => boolean;
  /** Called once when a node, depth, character or input bound cut text off, so a caller can report the result as shortened. */
  onTruncated?: () => void;
}

export interface ExtractVisibleElementOptions {
  /** Optional inert HTML parser for synthetic leaf elements that only carry an innerHTML string. */
  parseHtml?: HtmlParser;
  /** Maximum DOM nodes to visit (default: 10_000). */
  maxNodes?: number;
  /** Maximum DOM tree depth (default: 48). */
  maxDepth?: number;
  /** Maximum output characters (default: 200_000). */
  maxChars?: number;
  /** Optional additional element exclusion predicate. */
  shouldSkip?: (el: Element) => boolean;
  /** Whether to apply interactive form/navigation/account-chrome exclusions (default: true). */
  excludeChrome?: boolean;
  /** Optional shared per-walk `getComputedStyle` cache passed through to `isHiddenLive`. */
  styleCache?: StyleCache;
  /** When true, judge visibility via `isHiddenStatic` only (never calls `getComputedStyle`). */
  staticOnly?: boolean;
  /**
   * The ROOT is judged hidden from attributes and inline style only, never computed style (default: false); its
   * descendants are still judged live. For the root of a description a board renders itself (Greenhouse, Ashby):
   * behind a collapsed panel or mid-fade it is hidden live yet is the posting (#340), so a live check on the root
   * would read it as empty.
   */
  staticRoot?: boolean;
  /** Called once when a node, depth or character bound cut text off, so a caller can report the result as shortened. */
  onTruncated?: () => void;
}

export interface ExtractVisibleFieldOptions {
  /** Optional inert HTML parser for synthetic leaf elements that only carry an innerHTML string. */
  parseHtml?: HtmlParser;
  /** Maximum DOM nodes to visit (default: 10_000). */
  maxNodes?: number;
  /** Maximum DOM tree depth (default: 48). */
  maxDepth?: number;
  /** Maximum output characters (default: 200_000). */
  maxChars?: number;
  /** Optional additional element exclusion predicate. */
  shouldSkip?: (el: Element) => boolean;
  /** Optional shared per-scrape `getComputedStyle` cache passed through to `isHiddenLive`. */
  styleCache?: StyleCache;
  /** When true, judge visibility via `isHiddenStatic` only (never calls `getComputedStyle`). */
  staticOnly?: boolean;
  /**
   * Keep heading or card roots and descendants that sit inside `<header>` or `<nav>` containers
   * while still stripping hidden descendants and `NON_PROSE_TAGS` (default: true). Set to `false`
   * to apply full interactive/navigation/account-chrome exclusions.
   */
  allowChrome?: boolean;
  /** The ROOT is judged hidden from attributes and inline style only, never computed style (default: false). */
  staticRoot?: boolean;
  /** Called once when a node, depth or character bound cut text off, so a caller can report the result as shortened. */
  onTruncated?: () => void;
}

const ELEMENT_NODE = 1;
const TEXT_NODE = 3;
const DOCUMENT_FRAGMENT_NODE = 11;

const ENTITY: Record<string, string> = {
  amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " ", ensp: " ", emsp: " ", thinsp: " ", shy: "",
  rsquo: "’", lsquo: "‘", rdquo: "”", ldquo: "“", ndash: "–", mdash: "—", hellip: "…", bull: "•", middot: "·",
};

/** Character references decoded in one pass, so `&amp;lt;` stays the text `&lt;`. */
function decodeEntities(s: string): string {
  return s.replace(/&(#\d{1,7}|#x[0-9a-f]{1,6}|[a-z]{2,8});/gi, (m, ref: string) => {
    if (ref[0] !== "#") return ENTITY[ref.toLowerCase()] ?? m;
    const cp = ref[1] === "x" || ref[1] === "X" ? parseInt(ref.slice(2), 16) : parseInt(ref.slice(1), 10);
    return cp > 0 && cp <= 0x10ffff && !(cp >= 0xd800 && cp <= 0xdfff) ? String.fromCodePoint(cp) : "";
  });
}

const BLOCK_TAG_RE = /^(br|p|li|div|h[1-6]|ul|ol|tr|table|section|article|header|footer|blockquote|pre|dd|dt)$/;
const RAW_TAG_RE = /^(script|style|noscript|template|textarea|title|xmp|iframe|noembed|noframes)$/;

const NON_PROSE_TAGS: ReadonlySet<string> = new Set([
  "script", "style", "noscript", "template", "svg", "iframe",
  "textarea", "title", "xmp", "noembed", "noframes",
]);

const LIVE_EXCLUDED_TAGS: ReadonlySet<string> = new Set([
  "form", "input", "textarea", "select", "option", "optgroup", "fieldset", "button",
  "script", "style", "noscript", "template", "svg", "iframe",
  "nav", "header", "footer",
]);

const LIVE_EXCLUDED_ROLES: ReadonlySet<string> = new Set([
  "form", "textbox", "navigation", "banner", "contentinfo",
]);

const BLOCK_TAGS: ReadonlySet<string> = new Set([
  "br", "p", "li", "h1", "h2", "h3", "h4", "h5", "h6", "div", "tr", "td", "th",
  "section", "ul", "ol", "dd", "dt", "article", "blockquote", "pre", "table",
]);

const ACCOUNT_CHROME_ATTR = /(?:^|[\s_-])(?:account(?:[-_ ]?(?:menu|bar|header|nav|info|badge|banner|dropdown|panel|controls))?|user[-_ ]?(?:menu|nav|info|bar|badge|avatar|profile)|profile[-_ ]?(?:menu|dropdown|badge|nav|bar)|signed[-_ ]?in|logged[-_ ]?in|sign[-_ ]?(?:in|out)|log[-_ ]?(?:in|out)|candidate[-_ ]?menu|applicant[-_ ]?menu)(?:$|[\s_-])/i;

// Attribute substrings (compared lowercased) that mark account chrome even where ACCOUNT_CHROME_ATTR's
// token boundaries miss them ("accountSettingsButton", "mainUserProfileCard").
const ACCOUNT_CHROME_SUBSTRINGS: ReadonlyArray<readonly [string, readonly string[]]> = [
  ["id", ["account-menu", "accountmenu", "account-bar", "accountbar", "user-menu", "usermenu", "user-profile", "userprofile", "logged-in", "signed-in"]],
  ["class", [
    "account-menu", "accountmenu", "account-bar", "accountbar", "account-header", "account-nav", "account-info", "account-badge",
    "account-banner", "account-dropdown", "user-menu", "usermenu", "user-nav", "user-info", "user-profile", "userprofile",
    "profile-menu", "profile-dropdown", "profile-badge", "logged-in", "signed-in",
  ]],
  ["data-automation-id", ["account", "signin", "usermenu", "profile"]],
  ["data-testid", ["account", "user-menu", "usermenu", "profile-menu"]],
  ["aria-label", ["account", "user menu", "profile menu", "signed in"]],
];

export function normalizeVisibleText(s: string): string {
  return s
    .replace(/[\u200b-\u200d\u2060\ufeff\u00ad]/g, "")
    .replace(/[\u00a0\u2000-\u200a\u202f\u205f\u3000]/g, " ")
    .replace(/[ \t\f\v\r]+/g, " ")
    .replace(/ *\n\s*/g, "\n")
    .trim();
}

function elementTag(el: Element): string {
  const raw =
    (el as unknown as { localName?: string; tagName?: string; tag?: string }).localName ??
    (el as unknown as { tagName?: string; tag?: string }).tagName ??
    (el as unknown as { tag?: string }).tag ??
    "";
  return String(raw).toLowerCase();
}

function isAccountChrome(el: Element): boolean {
  if ((el.getAttribute?.("id") ?? "").toLowerCase() === "account") return true;
  for (const [attr, subs] of ACCOUNT_CHROME_SUBSTRINGS) {
    const val = el.getAttribute?.(attr);
    if (!val) continue;
    if (ACCOUNT_CHROME_ATTR.test(val)) return true;
    const lower = val.toLowerCase();
    if (subs.some(s => lower.includes(s))) return true;
  }
  return false;
}

export function isExcludedLiveElement(el: Element): boolean {
  if (LIVE_EXCLUDED_TAGS.has(elementTag(el))) return true;
  const role = el.getAttribute?.("role")?.trim().toLowerCase() ?? "";
  if (role && LIVE_EXCLUDED_ROLES.has(role)) return true;
  const ce = el.getAttribute?.("contenteditable");
  if (ce !== null && ce !== undefined && ce.toLowerCase() !== "false") return true;
  return isAccountChrome(el);
}

/**
 * Non-DOM fallback ONLY: flattens HTML to text without running or loading anything in one forward
 * pass (no backtracking on hostile input). Does not evaluate CSS or hidden attributes — callers in
 * capture modules must use `extractVisibleHtml` or `extractVisibleElement` instead.
 */
export function plainText(html: string): string {
  const lower = html.toLowerCase();
  const parts: string[] = [];
  let i = 0;
  let gtAt = -2; // the next ">" found so far, kept so "<a<a<a…" is scanned once, not once per "<"
  while (i < html.length) {
    const lt = html.indexOf("<", i);
    if (lt < 0) { parts.push(decodeEntities(html.slice(i))); break; }
    if (lt > i) parts.push(decodeEntities(html.slice(i, lt)));
    const c = html[lt + 1] ?? "";
    if (!/[A-Za-z/!?]/.test(c)) { parts.push("<"); i = lt + 1; continue; } // "a < b" is text
    if (html.startsWith("<!--", lt)) {
      const end = html.indexOf("-->", lt + 4);
      if (end < 0) break;
      i = end + 3;
      continue;
    }
    if (gtAt !== -1 && gtAt <= lt) gtAt = html.indexOf(">", lt + 1);
    const gt = gtAt;
    if (gt < 0) break; // an unclosed tag: the rest is markup, never text
    const inner = html.indexOf("<", lt + 1);
    if (inner >= 0 && inner < gt) { parts.push(" "); i = inner; continue; } // "<scr<script>": the inner "<" opens the tag
    const name = /^\/?\s*([a-z][a-z0-9-]*)/.exec(lower.slice(lt + 1, Math.min(gt, lt + 40)))?.[1] ?? "";
    const closing = html[lt + 1] === "/";
    if (!closing && RAW_TAG_RE.test(name)) {
      const close = lower.indexOf(`</${name}`, gt + 1);
      if (close < 0) break; // a raw element left open drops everything after it
      const end = html.indexOf(">", close);
      parts.push(" ");
      if (end < 0) break;
      i = end + 1;
      continue;
    }
    parts.push(BLOCK_TAG_RE.test(name) ? "\n" : " ");
    i = gt + 1;
  }
  return normalizeVisibleText(parts.join(""));
}

function resolveHtmlParser(opts?: ExtractVisibleHtmlOptions): HtmlParser | undefined {
  if (typeof opts?.parseHtml === "function") return opts.parseHtml;
  if (typeof DOMParser !== "undefined") {
    return (html: string) => new DOMParser().parseFromString(html, "text/html");
  }
  const view = opts?.doc?.defaultView as unknown as { DOMParser?: new () => { parseFromString(s: string, t: DOMParserSupportedType): Document } } | null | undefined;
  if (view && typeof view.DOMParser === "function") {
    const ViewDOMParser = view.DOMParser;
    return (html: string) => new ViewDOMParser().parseFromString(html, "text/html");
  }
  return undefined;
}

interface WalkOptions {
  maxNodes: number;
  maxDepth: number;
  maxChars: number;
  isHidden: (el: Element, depth: number) => boolean;
  onTruncated?: () => void;
  onLeafHtml?: (html: string, maxChars: number) => string;
}

function walkVisibleRoot(root: Element, opts: WalkOptions): string {
  if (opts.isHidden(root, 0)) return "";

  const rootChildNodes = (root as { childNodes?: ArrayLike<Node> }).childNodes;
  const rootChildren = (root as { children?: ArrayLike<Element> }).children;
  if ((!rootChildNodes || rootChildNodes.length === 0) && (!rootChildren || rootChildren.length === 0)) {
    const html = (root as { innerHTML?: unknown }).innerHTML;
    if (typeof html === "string" && html.includes("<") && opts.onLeafHtml) {
      return opts.onLeafHtml(html, opts.maxChars).slice(0, opts.maxChars);
    }
    return normalizeVisibleText((root.textContent ?? "").slice(0, opts.maxChars * 2)).slice(0, opts.maxChars);
  }

  const chunks: string[] = [];
  const budget = { nodes: opts.maxNodes, chars: opts.maxChars * 2 };
  let cut = false;

  const pushBreak = (): void => {
    if (budget.chars <= 0 || chunks.length === 0) return;
    const last = chunks[chunks.length - 1]!;
    if (!last.endsWith("\n")) {
      chunks.push("\n");
      budget.chars--;
    }
  };

  const walk = (node: Node, depth: number): void => {
    if (depth > opts.maxDepth || budget.nodes <= 0 || budget.chars <= 0) { cut = true; return; }
    budget.nodes--;

    const nt = node.nodeType;
    if (nt === TEXT_NODE) {
      const t = (node.textContent ?? "").slice(0, budget.chars);
      if (t) {
        chunks.push(t);
        budget.chars -= t.length;
      }
      return;
    }
    if (nt !== ELEMENT_NODE && nt !== DOCUMENT_FRAGMENT_NODE && nt !== undefined) return;

    const el = node as Element;
    if (depth > 0 && opts.isHidden(el, depth)) return;

    const tag = elementTag(el);
    if (tag === "br") {
      chunks.push("\n");
      budget.chars--;
      return;
    }
    // A block starts on its own line as well as ending one: "Intro<ul><li>Go</li>" is two lines, "<div>a<div>b</div></div>" too.
    if (depth > 0 && BLOCK_TAGS.has(tag)) pushBreak();

    const childNodes = (el as { childNodes?: ArrayLike<Node> }).childNodes;
    const children = (el as { children?: ArrayLike<Element> }).children;
    if (childNodes && childNodes.length > 0) {
      for (let i = 0; i < childNodes.length; i++) {
        if (budget.nodes <= 0 || budget.chars <= 0) { cut = true; break; }
        walk(childNodes[i]!, depth + 1);
      }
    } else if (children && children.length > 0) {
      for (let i = 0; i < children.length; i++) {
        if (budget.nodes <= 0 || budget.chars <= 0) { cut = true; break; }
        const before = chunks.length;
        walk(children[i]! as unknown as Node, depth + 1);
        if (chunks.length > before && budget.chars > 0) {
          const last = chunks[chunks.length - 1]!;
          if (!last.endsWith("\n") && !last.endsWith(" ")) {
            chunks.push(" ");
            budget.chars--;
          }
        }
      }
    } else {
      const html = (el as { innerHTML?: unknown }).innerHTML;
      if (typeof html === "string" && html.includes("<") && opts.onLeafHtml) {
        const t = opts.onLeafHtml(html, budget.chars).slice(0, budget.chars);
        if (t) {
          chunks.push(t);
          budget.chars -= t.length;
        }
      } else {
        const t = (el.textContent ?? "").slice(0, budget.chars);
        if (t) {
          chunks.push(t);
          budget.chars -= t.length;
        }
      }
    }

    if (BLOCK_TAGS.has(tag)) pushBreak();
  };

  walk(root as unknown as Node, 0);
  const text = normalizeVisibleText(chunks.join(""));
  if (cut || text.length > opts.maxChars) opts.onTruncated?.();
  return text.slice(0, opts.maxChars);
}

/**
 * Extracts visible prose from an untrusted HTML string without running scripts, loading subresources,
 * or writing innerHTML. Uses inert `DOMParser.parseFromString(html, "text/html")` (or an
 * injected `parseHtml` callback) and skips non-prose tags and `isHiddenStatic` elements. Falls back
 * deterministically to `plainText` only when no DOM parser is available in the runtime.
 */
export function extractVisibleHtml(html: string, opts?: ExtractVisibleHtmlOptions): string {
  if (typeof html !== "string" || !html) return "";
  const maxInputChars = opts?.maxInputChars ?? DEFAULT_MAX_INPUT_CHARS;
  const maxNodes = opts?.maxNodes ?? DEFAULT_MAX_NODES;
  const maxDepth = opts?.maxDepth ?? DEFAULT_MAX_DEPTH;
  const maxChars = opts?.maxChars ?? DEFAULT_MAX_CHARS;

  const bounded = maxInputChars > 0 && html.length > maxInputChars ? html.slice(0, maxInputChars) : html;
  if (bounded.length < html.length) opts?.onTruncated?.();
  const parse = resolveHtmlParser(opts);
  if (!parse) {
    return plainText(bounded).slice(0, maxChars);
  }

  let parsed: Document;
  try {
    parsed = parse(bounded);
  } catch {
    return plainText(bounded).slice(0, maxChars);
  }
  if (!parsed) return plainText(bounded).slice(0, maxChars);

  const root =
    parsed.body ??
    parsed.querySelector?.("body") ??
    parsed.documentElement ??
    (parsed as unknown as Element);
  if (!root) return "";

  return walkVisibleRoot(root, {
    maxNodes,
    maxDepth,
    maxChars,
    onTruncated: opts?.onTruncated,
    isHidden: (el) =>
      NON_PROSE_TAGS.has(elementTag(el)) ||
      isHiddenStatic(el) ||
      Boolean(opts?.shouldSkip?.(el)),
  });
}

/**
 * Extracts visible prose from a live DOM element with bounded node, depth, and character budgets,
 * skipping interactive form/navigation/account-chrome nodes, non-prose tags, and elements hidden
 * statically or via computed styles (`isHiddenLive`).
 */
export function extractVisibleElement(
  root: Element | null | undefined,
  doc?: Document | null,
  opts?: ExtractVisibleElementOptions,
): string {
  if (!root) return "";
  const ownerDoc = doc ?? (root as { ownerDocument?: Document | null }).ownerDocument ?? null;
  const view = ownerDoc?.defaultView ?? null;
  const maxNodes = opts?.maxNodes ?? DEFAULT_MAX_NODES;
  const maxDepth = opts?.maxDepth ?? DEFAULT_MAX_DEPTH;
  const maxChars = opts?.maxChars ?? DEFAULT_MAX_CHARS;
  const excludeChrome = opts?.excludeChrome ?? true;

  return walkVisibleRoot(root, {
    maxNodes,
    maxDepth,
    maxChars,
    onTruncated: opts?.onTruncated,
    isHidden: (el, depth) => {
      if (excludeChrome && isExcludedLiveElement(el)) return true;
      if (!excludeChrome && NON_PROSE_TAGS.has(elementTag(el))) return true;
      if (opts?.staticOnly || (depth === 0 && opts?.staticRoot)) {
        if (isHiddenStatic(el)) return true;
      } else if (isHiddenLive(el, view, opts?.styleCache)) {
        return true;
      }
      if (opts?.shouldSkip?.(el)) return true;
      return false;
    },
    onLeafHtml: (html, chars) =>
      extractVisibleHtml(html, {
        doc: ownerDoc,
        parseHtml: opts?.parseHtml,
        maxInputChars: chars * 4,
        maxNodes,
        maxDepth,
        maxChars: chars,
        shouldSkip: opts?.shouldSkip,
        onTruncated: opts?.onTruncated,
      }),
  });
}

/**
 * Extracts a single-line visible field (title, company, location, salary, snippet, heading) from a
 * DOM element, folding whitespace like `clean`, skipping `NON_PROSE_TAGS` and hidden nodes via
 * `isHiddenLive` (with an optional shared `WeakMap` style cache), and keeping heading or card roots
 * inside `<header>`/`<nav>` containers unless `allowChrome: false` is specified.
 */
export function extractVisibleField(
  root: Element | null | undefined,
  doc?: Document | null,
  opts?: ExtractVisibleFieldOptions,
): string {
  if (!root) return "";
  return clean(
    extractVisibleElement(root, doc, {
      parseHtml: opts?.parseHtml,
      maxNodes: opts?.maxNodes,
      maxDepth: opts?.maxDepth,
      maxChars: opts?.maxChars,
      shouldSkip: opts?.shouldSkip,
      excludeChrome: opts?.allowChrome === false,
      styleCache: opts?.styleCache,
      staticOnly: opts?.staticOnly,
      staticRoot: opts?.staticRoot,
      onTruncated: opts?.onTruncated,
    }),
  );
}
