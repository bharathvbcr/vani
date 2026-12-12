// Shared static CSS declaration and attribute visibility filter.
// Purely static: never calls getComputedStyle or getBoundingClientRect so extraction behaves
// identically across live tabs, DOMParser documents, and mock DOM tests.

const HIDDEN_CLASS_TOKENS: ReadonlySet<string> = new Set([
  "sr-only",
  "visually-hidden",
  "screen-reader-text",
  "a11y-hidden",
]);

const ZERO_NUMBER_OR_PERCENT = /^[+-]?(?:0+(?:\.0*)?|\.0+)(?:e[+-]?\d+)?%?$/i;
const ZERO_LENGTH_OR_PERCENT = /^[+-]?(?:0+(?:\.0*)?|\.0+)(?:%|px|em|rem|pt|pc|in|cm|mm|q|ex|ch|lh|rlh|vw|vh|vi|vb|vmin|vmax|svw|svh|lvw|lvh|dvw|dvh|cqw|cqh|cqi|cqb|cqmin|cqmax)?$/i;
const PERCENT_VALUE = /^([+-]?(?:\d+(?:\.\d*)?|\.\d+))%$/;
const TRAILING_IMPORTANT = /\s*!\s*important\s*$/i;
const HEX_TRANSPARENT = /^#(?:[0-9a-f]{3}0|[0-9a-f]{6}00)$/i;
const FUNC_COLOR_COMMA = /^(?:rgba|hsla)\(([^)]+)\)$/;
const FUNC_COLOR_SLASH = /^(?:rgba?|hsla?|hwb|ok?lab|ok?lch)\(([^)]+)\)$/;

/**
 * Strip CSS comments (`/* ... *\/`, including unclosed comments) in one linear pass
 * while preserving quoted string literals.
 */
function stripCssComments(input: string): string {
  if (!input.includes("/*")) return input;
  let out = "";
  let i = 0;
  let quote = "";
  const len = input.length;
  while (i < len) {
    const ch = input[i]!;
    if (quote) {
      out += ch;
      if (ch === "\\" && i + 1 < len) {
        out += input[i + 1]!;
        i += 2;
        continue;
      }
      if (ch === quote) quote = "";
      i++;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      out += ch;
      i++;
      continue;
    }
    if (ch === "/" && input[i + 1] === "*") {
      const end = input.indexOf("*/", i + 2);
      if (end < 0) break;
      i = end + 2;
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

/**
 * Parse an inline CSS `style` attribute string into exact lowercased property-value pairs
 * after stripping CSS comments and trailing `!important` flags (respecting `!important`
 * cascade precedence when a property is declared more than once).
 */
export function parseInlineStyle(styleText: string): Map<string, string> {
  const result = new Map<string, string>();
  if (!styleText || !styleText.includes(":")) return result;

  const cleaned = stripCssComments(styleText);
  const importantProps = new Set<string>();
  const len = cleaned.length;
  let start = 0;
  let quote = "";
  let parenDepth = 0;

  const commit = (rawDecl: string): void => {
    const colon = rawDecl.indexOf(":");
    if (colon <= 0) return;
    const prop = rawDecl.slice(0, colon).trim().toLowerCase();
    if (!prop) return;
    let rawVal = rawDecl.slice(colon + 1).trim();
    if (!rawVal) return;
    const isImportant = TRAILING_IMPORTANT.test(rawVal);
    if (isImportant) rawVal = rawVal.replace(TRAILING_IMPORTANT, "").trim();
    if (!rawVal) return;
    if (importantProps.has(prop) && !isImportant) return;
    const val = rawVal.replace(/\s+/g, " ").toLowerCase();
    result.set(prop, val);
    if (isImportant) importantProps.add(prop);
  };

  for (let i = 0; i < len; i++) {
    const ch = cleaned[i]!;
    if (quote) {
      if (ch === "\\" && i + 1 < len) {
        i++;
        continue;
      }
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      continue;
    }
    if (ch === "(") {
      parenDepth++;
      continue;
    }
    if (ch === ")") {
      if (parenDepth > 0) parenDepth--;
      continue;
    }
    if (ch === ";" && parenDepth === 0) {
      commit(cleaned.slice(start, i));
      start = i + 1;
    }
  }
  if (start < len) commit(cleaned.slice(start));

  return result;
}

function isZeroNumberOrPercent(v: string): boolean {
  return ZERO_NUMBER_OR_PERCENT.test(v);
}

function isZeroLengthOrPercent(v: string): boolean {
  return ZERO_LENGTH_OR_PERCENT.test(v);
}

function isTransparentColor(color: string): boolean {
  if (color === "transparent") return true;
  if (HEX_TRANSPARENT.test(color)) return true;

  const comma = FUNC_COLOR_COMMA.exec(color);
  if (comma) {
    const parts = comma[1]!.split(",");
    if (parts.length === 4 && isZeroNumberOrPercent(parts[3]!.trim())) return true;
  }

  const slash = FUNC_COLOR_SLASH.exec(color);
  if (slash && slash[1]!.includes("/")) {
    const alpha = slash[1]!.slice(slash[1]!.lastIndexOf("/") + 1).trim();
    if (isZeroNumberOrPercent(alpha)) return true;
  }

  return false;
}

function parsePercent(v: string): number | null {
  const m = PERCENT_VALUE.exec(v);
  if (!m) return null;
  const n = Number(m[1]);
  return Number.isFinite(n) ? n : null;
}

function isZeroClip(clip: string): boolean {
  const m = /^rect\(\s*([^)]+)\s*\)$/.exec(clip);
  if (!m) return false;
  const args = m[1]!.trim().split(/\s*,\s*|\s+/);
  if (args.length !== 4) return false;
  const [top, right, bottom, left] = args as [string, string, string, string];
  const zeroTB = isZeroLengthOrPercent(top) && isZeroLengthOrPercent(bottom);
  const zeroLR = isZeroLengthOrPercent(left) && isZeroLengthOrPercent(right);
  if (zeroTB || zeroLR) return true;
  if (top !== "auto" && top === bottom) return true;
  if (left !== "auto" && left === right) return true;
  return false;
}

function isZeroClipPath(clipPath: string): boolean {
  const insetMatch = /^inset\(\s*([^)]+)\s*\)$/.exec(clipPath);
  if (insetMatch) {
    const beforeRound = insetMatch[1]!.split(/\bround\b/)[0]!.trim();
    const tokens = beforeRound.split(/\s+/).filter(Boolean);
    if (tokens.length >= 1 && tokens.length <= 4) {
      const p = tokens.map(parsePercent);
      const t = p[0] ?? null;
      const r = p[1] ?? t;
      const b = p[2] ?? t;
      const l = p[3] ?? r;
      if (t !== null && b !== null && t + b >= 100) return true;
      if (l !== null && r !== null && l + r >= 100) return true;
    }
    return false;
  }

  const circleMatch = /^circle\(\s*([^)]+)\s*\)$/.exec(clipPath);
  if (circleMatch) {
    const first = circleMatch[1]!.trim().split(/\s+/)[0] ?? "";
    return isZeroLengthOrPercent(first);
  }

  const ellipseMatch = /^ellipse\(\s*([^)]+)\s*\)$/.exec(clipPath);
  if (ellipseMatch) {
    const beforeAt = ellipseMatch[1]!.split(/\bat\b/)[0]!.trim();
    const radii = beforeAt.split(/\s+/).filter(Boolean);
    if (radii.length >= 1 && radii.some(isZeroLengthOrPercent)) return true;
  }

  return false;
}

function isZeroOverflowClipped(styles: Map<string, string>): boolean {
  const overflow = styles.get("overflow") ?? "";
  const overflowTokens = overflow ? overflow.split(/\s+/) : [];
  const ox = styles.get("overflow-x") ?? overflowTokens[0] ?? "";
  const oy = styles.get("overflow-y") ?? overflowTokens[1] ?? overflowTokens[0] ?? "";
  const clipsX = ox === "hidden" || ox === "clip";
  const clipsY = oy === "hidden" || oy === "clip";

  if (clipsX) {
    const w = styles.get("width") ?? "";
    const mw = styles.get("max-width") ?? "";
    if ((w && isZeroLengthOrPercent(w)) || (mw && isZeroLengthOrPercent(mw))) return true;
  }
  if (clipsY) {
    const h = styles.get("height") ?? "";
    const mh = styles.get("max-height") ?? "";
    if ((h && isZeroLengthOrPercent(h)) || (mh && isZeroLengthOrPercent(mh))) return true;
  }
  return false;
}

function isHiddenStyle(styleText: string): boolean {
  const styles = parseInlineStyle(styleText);
  if (styles.size === 0) return false;

  if (styles.get("display") === "none") return true;

  const vis = styles.get("visibility");
  if (vis === "hidden" || vis === "collapse") return true;

  const opacity = styles.get("opacity");
  if (opacity !== undefined && isZeroNumberOrPercent(opacity)) return true;

  const fontSize = styles.get("font-size");
  if (fontSize !== undefined && isZeroLengthOrPercent(fontSize)) return true;

  const color = styles.get("color");
  if (color !== undefined && isTransparentColor(color)) {
    const bgClipText =
      styles.get("background-clip") === "text" ||
      styles.get("-webkit-background-clip") === "text";
    if (!bgClipText) return true;
  }

  const clip = styles.get("clip");
  if (clip !== undefined && isZeroClip(clip)) return true;

  const clipPath = styles.get("clip-path") ?? styles.get("-webkit-clip-path");
  if (clipPath !== undefined && isZeroClipPath(clipPath)) return true;

  if (isZeroOverflowClipped(styles)) return true;

  return false;
}

export interface StaticVisibilityAttrs {
  hidden?: boolean;
  inert?: boolean;
  ariaHidden?: string | null;
  className?: string | null;
  style?: string | null;
}

/** Evaluates static visibility from extracted HTML attributes (shared by DOM and HTML-string fallbacks). */
export function isHiddenAttributes(attrs: StaticVisibilityAttrs): boolean {
  if (attrs.hidden || attrs.inert) return true;
  if (attrs.ariaHidden && attrs.ariaHidden.trim().toLowerCase() === "true") return true;
  if (attrs.className) {
    for (const token of attrs.className.toLowerCase().split(/\s+/)) {
      if (token && HIDDEN_CLASS_TOKENS.has(token)) return true;
    }
  }
  if (attrs.style && isHiddenStyle(attrs.style)) return true;
  return false;
}

/**
 * Returns true if `el` is statically hidden via HTML attributes (`[hidden]`, `[aria-hidden="true"]`,
 * `[inert]`), visually hidden utility classes (`.sr-only`, `.visually-hidden`, `.screen-reader-text`,
 * `.a11y-hidden`), or inline CSS declarations (`display: none`, `visibility: hidden|collapse`,
 * zero `opacity`, zero `font-size`, transparent `color` without `background-clip: text`, or
 * zero-size clipping rules). Ignores hyphenated and custom CSS properties (`backface-visibility`,
 * `--display`, `--visibility`).
 */
export function isHiddenElement(el: Element | null | undefined): boolean {
  if (!el || typeof el.getAttribute !== "function") return false;
  return isHiddenAttributes({
    hidden: el.getAttribute("hidden") !== null,
    inert: el.getAttribute("inert") !== null,
    ariaHidden: el.getAttribute("aria-hidden"),
    className: el.getAttribute("class"),
    style: el.getAttribute("style"),
  });
}
