// Shared visibility filter for both inert DOMParser documents (detail.ts, htmlToText)
// and live browser documents (jobinfo.ts). Uses exact CSS declaration parsing (no
// word-boundary regexes) so hyphenated properties (backface-visibility) and custom
// properties (--display) never false-match.

const MAX_STYLE_CHARS = 16_384;

const HIDDEN_CLASSES: ReadonlySet<string> = new Set([
  "sr-only",
  "visually-hidden",
  "screen-reader-text",
  "a11y-hidden",
]);

const ZERO_NUMBER_RE = /^[+-]?(?:0+(?:\.0+)?|\.0+)%?$/;
const ZERO_LENGTH_RE = /^[+-]?(?:0+(?:\.0+)?|\.0+)(?:px|em|rem|%|pt|pc|in|cm|mm|ex|ch|vw|vh|vmin|vmax)?$/;
const PCT_RE = /^([+-]?(?:\d+(?:\.\d+)?|\.\d+))%$/;
const HEX4_TRANSPARENT_RE = /^#[0-9a-f]{3}0$/;
const HEX8_TRANSPARENT_RE = /^#[0-9a-f]{6}00$/;
const FUNC_COLOR_RE = /^(?:rgba?|hsla?)\(([^)]+)\)$/;
const CIRCLE_ZERO_RE = /^circle\(\s*[+-]?(?:0+(?:\.0+)?|\.0+)(?:px|%|em|rem|pt|pc|in|cm|mm|ex|ch|vw|vh|vmin|vmax)?(?:\s+at\b.*)?\)$/;

/**
 * Strips CSS comments outside quoted strings and splits an inline style attribute
 * into exact lowercase property -> normalized lowercase value pairs.
 * Honors `!important` precedence and never matches partial/hyphenated/custom names.
 */
export function parseInlineStyle(raw: string): Map<string, string> {
  const out = new Map<string, string>();
  if (!raw) return out;

  const s = raw.length > MAX_STYLE_CHARS ? raw.slice(0, MAX_STYLE_CHARS) : raw;
  const important = new Set<string>();

  let quote = "";
  let parenDepth = 0;
  let current = "";

  const commit = (decl: string): void => {
    // Find the first top-level colon outside quotes/parens.
    let q = "";
    let depth = 0;
    let colon = -1;
    for (let j = 0; j < decl.length; j++) {
      const ch = decl[j]!;
      if (q) {
        if (ch === "\\" && j + 1 < decl.length) { j++; continue; }
        if (ch === q) q = "";
      } else if (ch === '"' || ch === "'") {
        q = ch;
      } else if (ch === "(") {
        depth++;
      } else if (ch === ")") {
        if (depth > 0) depth--;
      } else if (ch === ":" && depth === 0) {
        colon = j;
        break;
      }
    }
    if (colon <= 0) return;
    const prop = decl.slice(0, colon).trim().toLowerCase();
    if (!prop) return;
    let val = decl.slice(colon + 1).trim().toLowerCase();
    if (!val) return;

    let isImp = false;
    const impMatch = /\s*!\s*important\s*$/.exec(val);
    if (impMatch) {
      isImp = true;
      val = val.slice(0, impMatch.index).trim();
    }
    if (!val) return;
    val = val.replace(/\s+/g, " ");

    if (important.has(prop) && !isImp) return;
    if (isImp) important.add(prop);
    out.set(prop, val);
  };

  for (let i = 0; i < s.length; i++) {
    const ch = s[i]!;
    if (quote) {
      current += ch;
      if (ch === "\\" && i + 1 < s.length) {
        current += s[++i]!;
      } else if (ch === quote) {
        quote = "";
      }
      continue;
    }

    // CSS comment: /* ... */ (unclosed comment runs to end of string)
    if (ch === "/" && s[i + 1] === "*") {
      const end = s.indexOf("*/", i + 2);
      if (end < 0) break;
      i = end + 1;
      continue;
    }

    if (ch === '"' || ch === "'") {
      quote = ch;
      current += ch;
      continue;
    }

    if (ch === "(") {
      parenDepth++;
      current += ch;
      continue;
    }

    if (ch === ")") {
      if (parenDepth > 0) parenDepth--;
      current += ch;
      continue;
    }

    if (ch === ";" && parenDepth === 0) {
      commit(current);
      current = "";
      continue;
    }

    current += ch;
  }

  if (current) commit(current);
  return out;
}

function isZeroNumber(val: string): boolean {
  return val !== "" && ZERO_NUMBER_RE.test(val);
}

function isZeroLength(val: string): boolean {
  return val !== "" && ZERO_LENGTH_RE.test(val);
}

function isTransparentColor(val: string): boolean {
  if (!val) return false;
  if (val === "transparent") return true;
  if (HEX4_TRANSPARENT_RE.test(val) || HEX8_TRANSPARENT_RE.test(val)) return true;

  const m = FUNC_COLOR_RE.exec(val);
  if (!m) return false;
  const inner = m[1]!.trim();

  // CSS Color 4 slash syntax: rgb(0 0 0 / 0) or hsl(0 0% 0% / 0%)
  const slash = inner.indexOf("/");
  if (slash >= 0) {
    const alpha = inner.slice(slash + 1).trim();
    return isZeroNumber(alpha);
  }

  // Legacy comma syntax: rgba(0, 0, 0, 0) or hsla(0, 0%, 0%, 0)
  const parts = inner.split(",").map(p => p.trim());
  if (parts.length === 4) {
    return isZeroNumber(parts[3]!);
  }
  return false;
}

function pctOf(tok: string): number | null {
  const m = PCT_RE.exec(tok);
  return m ? Number(m[1]) : null;
}

function isZeroClipPath(val: string): boolean {
  if (!val || val === "none") return false;

  if (val.startsWith("inset(") && val.endsWith(")")) {
    let inner = val.slice(6, -1).trim();
    const roundIdx = inner.search(/\bround\b/);
    if (roundIdx >= 0) inner = inner.slice(0, roundIdx).trim();
    const parts = inner.split(/\s+/).filter(Boolean);
    if (parts.length === 1) {
      const a = pctOf(parts[0]!);
      return a !== null && a >= 50;
    }
    if (parts.length === 2) {
      const tb = pctOf(parts[0]!);
      const lr = pctOf(parts[1]!);
      return (tb !== null && tb >= 50) || (lr !== null && lr >= 50);
    }
    if (parts.length === 3) {
      const t = pctOf(parts[0]!);
      const lr = pctOf(parts[1]!);
      const b = pctOf(parts[2]!);
      return (lr !== null && lr >= 50) || (t !== null && b !== null && t + b >= 100);
    }
    if (parts.length === 4) {
      const t = pctOf(parts[0]!);
      const r = pctOf(parts[1]!);
      const b = pctOf(parts[2]!);
      const l = pctOf(parts[3]!);
      return (t !== null && b !== null && t + b >= 100) || (l !== null && r !== null && l + r >= 100);
    }
    return false;
  }

  if (CIRCLE_ZERO_RE.test(val)) return true;

  if (val.startsWith("polygon(") && val.endsWith(")")) {
    const inner = val.slice(8, -1).trim();
    if (!inner) return false;
    const coords = inner.split(/[,\s]+/).filter(Boolean);
    // Strip optional fill-rule keyword (nonzero | evenodd)
    const start = coords[0] === "nonzero" || coords[0] === "evenodd" ? 1 : 0;
    if (coords.length - start < 2) return false;
    for (let i = start; i < coords.length; i++) {
      if (!isZeroLength(coords[i]!)) return false;
    }
    return true;
  }

  return false;
}

function isZeroClipRect(val: string): boolean {
  if (!val || !val.startsWith("rect(") || !val.endsWith(")")) return false;
  const inner = val.slice(5, -1).trim();
  const parts = inner.split(/[\s,]+/).filter(Boolean);
  return parts.length === 4 && parts.every(isZeroLength);
}

function isOverflowHidden(overflow: string, overflowX = "", overflowY = ""): boolean {
  if (overflow === "hidden" || overflow === "clip") return true;
  const xHidden = overflowX === "hidden" || overflowX === "clip";
  const yHidden = overflowY === "hidden" || overflowY === "clip";
  return xHidden && yHidden;
}

function isHiddenDeclarations(decls: Map<string, string>): boolean {
  if (decls.get("display") === "none") return true;
  const vis = decls.get("visibility");
  if (vis === "hidden" || vis === "collapse") return true;
  const opacity = decls.get("opacity");
  if (opacity !== undefined && isZeroNumber(opacity)) return true;
  const fontSize = decls.get("font-size");
  if (fontSize !== undefined && isZeroLength(fontSize)) return true;

  const color = decls.get("color");
  if (color !== undefined && isTransparentColor(color)) {
    const bgClip = decls.get("background-clip") ?? decls.get("-webkit-background-clip") ?? "";
    if (bgClip !== "text") return true;
  }

  const clipPath = decls.get("clip-path");
  if (clipPath !== undefined && isZeroClipPath(clipPath)) return true;

  const clip = decls.get("clip");
  if (
    clip !== undefined &&
    isZeroClipRect(clip) &&
    isOverflowHidden(
      decls.get("overflow") ?? "",
      decls.get("overflow-x") ?? "",
      decls.get("overflow-y") ?? "",
    )
  ) {
    return true;
  }

  return false;
}

/**
 * Static hidden-element check safe for inert DOMParser documents and `<template>` fragments.
 * Inspects attributes (`hidden`, `aria-hidden="true"`, `inert`), visually hidden utility
 * classes, and exact inline CSS declarations without layout or script execution.
 */
export function isHiddenStatic(el: Element | null | undefined): boolean {
  if (!el || typeof el.getAttribute !== "function") return false;
  if (el.getAttribute("hidden") !== null) return true;
  if ((el.getAttribute("aria-hidden") ?? "").trim().toLowerCase() === "true") return true;
  if (el.getAttribute("inert") !== null) return true;

  const cls = el.getAttribute("class");
  if (cls) {
    for (const token of cls.split(/\s+/)) {
      if (token && HIDDEN_CLASSES.has(token.toLowerCase())) return true;
    }
  }

  const style = el.getAttribute("style");
  if (style) {
    const decls = parseInlineStyle(style);
    if (isHiddenDeclarations(decls)) return true;
  }

  return false;
}

function normComputed(val: string | undefined | null): string {
  return typeof val === "string" ? val.trim().toLowerCase().replace(/\s+/g, " ") : "";
}

const NONZERO_PX = /^[1-9]\d*(?:\.\d+)?px$/;

function getStyle(
  el: Element,
  view: Window,
  styleCache?: WeakMap<Element, CSSStyleDeclaration | null>,
): CSSStyleDeclaration | null {
  if (styleCache?.has(el)) return styleCache.get(el) ?? null;
  let cs: CSSStyleDeclaration | null = null;
  try {
    cs = view.getComputedStyle(el);
  } catch {
    cs = null;
  }
  styleCache?.set(el, cs);
  return cs;
}

/**
 * Live hidden-element check that combines `isHiddenStatic(el)` with `view.getComputedStyle(el)`
 * checks for stylesheet-driven hiding rules. Falls back to `isHiddenStatic(el)` when `view` is absent.
 * Pass `styleCache` during a DOM walk to reuse `getComputedStyle` results per element.
 */
export function isHiddenLive(
  el: Element | null | undefined,
  view?: Window | null,
  styleCache?: WeakMap<Element, CSSStyleDeclaration | null>,
): boolean {
  if (!el) return false;
  if (isHiddenStatic(el)) return true;
  if (!view || typeof view.getComputedStyle !== "function") return false;

  const cs = getStyle(el, view, styleCache);
  if (!cs) return false;

  const rawDisplay = cs.display;
  if (rawDisplay === "none") return true;
  if (
    rawDisplay &&
    rawDisplay !== "block" &&
    rawDisplay !== "inline" &&
    rawDisplay !== "flex" &&
    rawDisplay !== "grid" &&
    rawDisplay !== "inline-block" &&
    rawDisplay !== "list-item" &&
    normComputed(rawDisplay) === "none"
  ) {
    return true;
  }

  const rawVis = cs.visibility;
  if (rawVis === "hidden" || rawVis === "collapse") return true;
  if (rawVis && rawVis !== "visible") {
    const visibility = normComputed(rawVis);
    if (visibility === "hidden" || visibility === "collapse") return true;
  }

  const rawOpacity = cs.opacity;
  if (rawOpacity === "0") return true;
  if (rawOpacity && rawOpacity !== "1") {
    const opacity = normComputed(rawOpacity);
    if (opacity && isZeroNumber(opacity)) return true;
  }

  const rawFontSize = cs.fontSize;
  if (rawFontSize === "0px" || rawFontSize === "0") return true;
  if (rawFontSize && !NONZERO_PX.test(rawFontSize)) {
    const fontSize = normComputed(rawFontSize);
    if (fontSize && isZeroLength(fontSize)) return true;
  }

  const rawColor = cs.color;
  if (rawColor && !(rawColor.startsWith("rgb(") && !rawColor.includes("/"))) {
    const color = normComputed(rawColor);
    if (color && isTransparentColor(color)) {
      const rawBgClip = cs.backgroundClip;
      const bgClip =
        (rawBgClip === "text" ? "text" : normComputed(rawBgClip)) ||
        normComputed((cs as unknown as { webkitBackgroundClip?: string }).webkitBackgroundClip);
      if (bgClip !== "text") return true;
    }
  }

  const rawClipPath = cs.clipPath;
  if (rawClipPath && rawClipPath !== "none") {
    const clipPath = normComputed(rawClipPath);
    if (clipPath && isZeroClipPath(clipPath)) return true;
  }

  const rawClip = cs.clip;
  if (rawClip && rawClip !== "auto" && rawClip !== "none") {
    const clip = normComputed(rawClip);
    if (
      clip &&
      isZeroClipRect(clip) &&
      isOverflowHidden(normComputed(cs.overflow), normComputed(cs.overflowX), normComputed(cs.overflowY))
    ) {
      return true;
    }
  }

  return false;
}
