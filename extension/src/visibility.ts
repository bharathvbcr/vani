// Shared element visibility checks for both live DOM extraction (jobinfo.ts) and
// inert DOMParser detail extraction (detail.ts). All CSS parsing is linear-time
// and bounded so untrusted page markup or stylesheets cannot stall extraction.

export type HidingProperty = "display" | "visibility" | "opacity" | "font-size" | "color";

export interface HiddenSelectors {
  classes: Map<string, Set<HidingProperty>>;
  ids: Map<string, Set<HidingProperty>>;
}

export const MAX_STYLE_CHARS = 100_000;
export const MAX_STYLE_RULES = 2_000;

const HIDING_PROPERTIES: readonly HidingProperty[] = ["display", "visibility", "opacity", "font-size", "color"];

// Screen-reader / visually-hidden utility classes that hide text via clip/1px/offscreen
// even when computed display is block and opacity is 1.
const VISUALLY_HIDDEN_CLASSES: ReadonlySet<string> = new Set([
  "sr-only",
  "visually-hidden",
  "screen-reader-text",
  "screen-reader-only",
  "u-visually-hidden",
  "a11y-hidden",
  "assistive-text",
  "offscreen",
]);

// Framework utility classes that set display: none.
const DISPLAY_HIDDEN_CLASSES: ReadonlySet<string> = new Set([
  "d-none",
  "is-hidden",
  "u-hidden",
  "hidden",
]);

const SIMPLE_CLASS_RE = /^\.([A-Za-z_-][A-Za-z0-9_-]*)$/;
const SIMPLE_ID_RE = /^#([A-Za-z_-][A-Za-z0-9_-]*)$/;
const NUMBER_OR_PCT_RE = /^[+-]?(?:\d+\.?\d*|\.\d+)(%?)$/;
const FONT_SIZE_LEN_RE = /^[+-]?(?:\d+\.?\d*|\.\d+)(?:%|px|em|rem|pt|pc|in|cm|mm|ex|ch|vw|vh|vmin|vmax|q|lh|rlh|vi|vb|svw|svh|lvw|lvh|dvw|dvh)?$/i;
const IMPORTANT_SUFFIX_RE = /\s*!\s*important\s*$/i;

/** Strip CSS comments (`/* ... *\/`) in one linear pass; unclosed comments run to end. */
export function stripCssComments(css: string): string {
  if (!css.includes("/*")) return css;
  let out = "";
  let i = 0;
  let quote = "";
  while (i < css.length) {
    const ch = css[i]!;
    if (quote) {
      out += ch;
      if (ch === "\\" && i + 1 < css.length) {
        out += css[i + 1]!;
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
    if (ch === "/" && css[i + 1] === "*") {
      const end = css.indexOf("*/", i + 2);
      if (end < 0) break;
      out += " ";
      i = end + 2;
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

/**
 * Parse a CSS declaration block (inline `style` or rule body) into exact lowercased
 * property names mapped to their winning lowercased values (without `!important`).
 */
export function parseCssDeclarations(raw: string): Map<string, string> {
  const result = new Map<string, string>();
  if (!raw || !raw.includes(":")) return result;
  const css = stripCssComments(raw);
  const importantFlags = new Map<string, boolean>();

  let start = 0;
  let quote = "";
  let parenDepth = 0;

  const commit = (end: number): void => {
    const decl = css.slice(start, end);
    const colon = decl.indexOf(":");
    if (colon <= 0) return;
    const prop = decl.slice(0, colon).trim().toLowerCase();
    if (!prop) return;
    let val = decl.slice(colon + 1).trim();
    if (!val) return;
    const isImportant = IMPORTANT_SUFFIX_RE.test(val);
    if (isImportant) val = val.replace(IMPORTANT_SUFFIX_RE, "").trim();
    if (!val) return;
    const prevImportant = importantFlags.get(prop) ?? false;
    if (prevImportant && !isImportant) return;
    result.set(prop, val.toLowerCase());
    importantFlags.set(prop, isImportant);
  };

  for (let i = 0; i < css.length; i++) {
    const ch = css[i]!;
    if (quote) {
      if (ch === "\\" && i + 1 < css.length) {
        i++;
        continue;
      }
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === "(") {
      parenDepth++;
    } else if (ch === ")") {
      if (parenDepth > 0) parenDepth--;
    } else if (ch === ";" && parenDepth === 0) {
      commit(i);
      start = i + 1;
    }
  }
  if (start < css.length) commit(css.length);
  return result;
}

function isZeroAlpha(raw: string): boolean {
  const v = raw.trim();
  const m = NUMBER_OR_PCT_RE.exec(v);
  if (!m) return false;
  const n = parseFloat(v);
  return Number.isFinite(n) && n <= 0;
}

export function isZeroOpacity(raw: string | undefined | null): boolean {
  if (!raw) return false;
  return isZeroAlpha(raw);
}

export function isZeroFontSize(raw: string | undefined | null): boolean {
  if (!raw) return false;
  const v = raw.trim().toLowerCase();
  if (!FONT_SIZE_LEN_RE.test(v)) return false;
  const n = parseFloat(v);
  return Number.isFinite(n) && n === 0;
}

export function isTransparentColor(raw: string | undefined | null): boolean {
  if (!raw) return false;
  const v = raw.trim().toLowerCase();
  if (v === "transparent") return true;
  if (v.startsWith("#")) {
    const hex = v.slice(1);
    if (/^[0-9a-f]{4}$/.test(hex)) return hex[3] === "0";
    if (/^[0-9a-f]{8}$/.test(hex)) return hex.slice(6) === "00";
    return false;
  }
  const fn = /^(?:rgba?|hsla?)\(([^)]+)\)$/.exec(v);
  if (!fn) return false;
  const body = fn[1]!.trim();
  const slash = body.indexOf("/");
  if (slash >= 0) {
    return isZeroAlpha(body.slice(slash + 1));
  }
  const parts = body.split(",");
  if (parts.length === 4) {
    return isZeroAlpha(parts[3]!);
  }
  return false;
}

function isHidingValue(prop: HidingProperty, val: string): boolean {
  switch (prop) {
    case "display":
      return val === "none";
    case "visibility":
      return val === "hidden" || val === "collapse";
    case "opacity":
      return isZeroOpacity(val);
    case "font-size":
      return isZeroFontSize(val);
    case "color":
      return isTransparentColor(val);
  }
}

function isExplicitVisibleValue(prop: HidingProperty, val: string): boolean {
  if (!val) return false;
  switch (prop) {
    case "display":
      return val !== "none";
    case "visibility":
      return val === "visible";
    case "opacity": {
      if (!NUMBER_OR_PCT_RE.test(val)) return false;
      const n = parseFloat(val);
      return Number.isFinite(n) && n > 0;
    }
    case "font-size":
      return !isZeroFontSize(val);
    case "color":
      return !isTransparentColor(val);
  }
}

/** True when any exact parsed CSS declaration in `decls` hides content. */
export function hasHidingDeclaration(decls: ReadonlyMap<string, string>): boolean {
  for (const prop of HIDING_PROPERTIES) {
    const val = decls.get(prop);
    if (val !== undefined && isHidingValue(prop, val)) return true;
  }
  return false;
}

function emptyHiddenSelectors(): HiddenSelectors {
  return { classes: new Map(), ids: new Map() };
}

function applyRuleToMap(
  map: Map<string, Set<HidingProperty>>,
  name: string,
  decls: ReadonlyMap<string, string>,
): void {
  for (const prop of HIDING_PROPERTIES) {
    const val = decls.get(prop);
    if (val === undefined) continue;
    if (isHidingValue(prop, val)) {
      let set = map.get(name);
      if (!set) {
        set = new Set();
        map.set(name, set);
      }
      set.add(prop);
    } else if (isExplicitVisibleValue(prop, val)) {
      const set = map.get(name);
      if (set) {
        set.delete(prop);
        if (set.size === 0) map.delete(name);
      }
    }
  }
}

function splitSelectors(prelude: string): string[] {
  const out: string[] = [];
  let start = 0;
  let quote = "";
  let parenDepth = 0;
  let bracketDepth = 0;
  for (let i = 0; i < prelude.length; i++) {
    const ch = prelude[i]!;
    if (quote) {
      if (ch === "\\" && i + 1 < prelude.length) {
        i++;
        continue;
      }
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'") quote = ch;
    else if (ch === "(") parenDepth++;
    else if (ch === ")" && parenDepth > 0) parenDepth--;
    else if (ch === "[") bracketDepth++;
    else if (ch === "]" && bracketDepth > 0) bracketDepth--;
    else if (ch === "," && parenDepth === 0 && bracketDepth === 0) {
      out.push(prelude.slice(start, i).trim());
      start = i + 1;
    }
  }
  out.push(prelude.slice(start).trim());
  return out;
}

/**
 * Scan a single stylesheet string (already bounded) and update `out` with unconditional
 * top-level simple `.class` and `#id` hiding rules, skipping comments and all `@` at-rules.
 */
function indexStylesheet(css: string, out: HiddenSelectors, rulesLeft: { count: number }): void {
  const len = css.length;
  let i = 0;

  const skipWhitespaceAndComments = (): void => {
    while (i < len) {
      const ch = css[i]!;
      if (ch === " " || ch === "\t" || ch === "\n" || ch === "\r" || ch === "\f") {
        i++;
      } else if (ch === "/" && css[i + 1] === "*") {
        const end = css.indexOf("*/", i + 2);
        i = end < 0 ? len : end + 2;
      } else {
        break;
      }
    }
  };

  // Skip a balanced `{ ... }` block starting at the opening `{`.
  const skipBalancedBlock = (): void => {
    if (i >= len || css[i] !== "{") return;
    let depth = 0;
    let quote = "";
    while (i < len) {
      const ch = css[i]!;
      if (quote) {
        if (ch === "\\" && i + 1 < len) {
          i += 2;
          continue;
        }
        if (ch === quote) quote = "";
        i++;
        continue;
      }
      if (ch === '"' || ch === "'") {
        quote = ch;
        i++;
        continue;
      }
      if (ch === "/" && css[i + 1] === "*") {
        const end = css.indexOf("*/", i + 2);
        i = end < 0 ? len : end + 2;
        continue;
      }
      if (ch === "{") {
        depth++;
      } else if (ch === "}") {
        depth--;
        if (depth === 0) {
          i++;
          return;
        }
      }
      i++;
    }
  };

  while (i < len && rulesLeft.count > 0) {
    skipWhitespaceAndComments();
    if (i >= len) break;

    const ch = css[i]!;
    // Stray closing brace or semicolon at top level.
    if (ch === "}" || ch === ";") {
      i++;
      continue;
    }

    // Skip any at-rule (@media, @supports, @keyframes, @layer, @container, @import, ...).
    if (ch === "@") {
      let quote = "";
      while (i < len) {
        const c = css[i]!;
        if (quote) {
          if (c === "\\" && i + 1 < len) {
            i += 2;
            continue;
          }
          if (c === quote) quote = "";
          i++;
          continue;
        }
        if (c === '"' || c === "'") {
          quote = c;
          i++;
          continue;
        }
        if (c === "/" && css[i + 1] === "*") {
          const end = css.indexOf("*/", i + 2);
          i = end < 0 ? len : end + 2;
          continue;
        }
        if (c === ";") {
          i++;
          break;
        }
        if (c === "{") {
          skipBalancedBlock();
          break;
        }
        i++;
      }
      continue;
    }

    // Read selector prelude up to `{` (abort on `;` or `}`).
    let prelude = "";
    let quote = "";
    let foundOpen = false;
    while (i < len) {
      const c = css[i]!;
      if (quote) {
        prelude += c;
        if (c === "\\" && i + 1 < len) {
          prelude += css[i + 1]!;
          i += 2;
          continue;
        }
        if (c === quote) quote = "";
        i++;
        continue;
      }
      if (c === '"' || c === "'") {
        quote = c;
        prelude += c;
        i++;
        continue;
      }
      if (c === "/" && css[i + 1] === "*") {
        const end = css.indexOf("*/", i + 2);
        i = end < 0 ? len : end + 2;
        prelude += " ";
        continue;
      }
      if (c === "{") {
        foundOpen = true;
        i++;
        break;
      }
      if (c === ";" || c === "}") {
        i++;
        break;
      }
      prelude += c;
      i++;
    }
    if (!foundOpen) continue;

    // Read top-level declarations inside `{ ... }`, skipping nested `{ ... }` blocks (CSS nesting).
    let body = "";
    let nestedDepth = 0;
    quote = "";
    while (i < len) {
      const c = css[i]!;
      if (quote) {
        if (nestedDepth === 0) body += c;
        if (c === "\\" && i + 1 < len) {
          if (nestedDepth === 0) body += css[i + 1]!;
          i += 2;
          continue;
        }
        if (c === quote) quote = "";
        i++;
        continue;
      }
      if (c === '"' || c === "'") {
        quote = c;
        if (nestedDepth === 0) body += c;
        i++;
        continue;
      }
      if (c === "/" && css[i + 1] === "*") {
        const end = css.indexOf("*/", i + 2);
        i = end < 0 ? len : end + 2;
        if (nestedDepth === 0) body += " ";
        continue;
      }
      if (c === "{") {
        nestedDepth++;
        // Terminate any partial nested selector before the nested block so it doesn't corrupt declarations.
        if (nestedDepth === 1) body += ";";
        i++;
        continue;
      }
      if (c === "}") {
        if (nestedDepth === 0) {
          i++;
          break;
        }
        nestedDepth--;
        i++;
        continue;
      }
      if (nestedDepth === 0) body += c;
      i++;
    }

    rulesLeft.count--;
    const selectors = splitSelectors(prelude);
    let hasSimple = false;
    for (const s of selectors) {
      if (SIMPLE_CLASS_RE.test(s) || SIMPLE_ID_RE.test(s)) {
        hasSimple = true;
        break;
      }
    }
    if (!hasSimple) continue;

    const decls = parseCssDeclarations(body);
    if (decls.size === 0) continue;

    for (const s of selectors) {
      const clsMatch = SIMPLE_CLASS_RE.exec(s);
      if (clsMatch) {
        applyRuleToMap(out.classes, clsMatch[1]!, decls);
        continue;
      }
      const idMatch = SIMPLE_ID_RE.exec(s);
      if (idMatch) {
        applyRuleToMap(out.ids, idMatch[1]!, decls);
      }
    }
  }
}

/**
 * Scan `<style>` elements in `doc` up to fixed character and rule caps and index
 * unconditional top-level simple `.class` and `#id` hiding rules.
 */
export function collectHiddenSelectors(
  doc: Document | null | undefined,
  maxChars = MAX_STYLE_CHARS,
  maxRules = MAX_STYLE_RULES,
): HiddenSelectors {
  const out = emptyHiddenSelectors();
  if (!doc || typeof doc.querySelectorAll !== "function") return out;
  let styles: Element[];
  try {
    styles = Array.from(doc.querySelectorAll("style"));
  } catch {
    return out;
  }
  let charsLeft = maxChars;
  const rulesLeft = { count: maxRules };
  for (const styleEl of styles) {
    if (charsLeft <= 0 || rulesLeft.count <= 0) break;
    const raw = styleEl.textContent ?? "";
    if (!raw) continue;
    const slice = raw.length > charsLeft ? raw.slice(0, charsLeft) : raw;
    charsLeft -= slice.length;
    indexStylesheet(slice, out, rulesLeft);
  }
  return out;
}

function getAttr(el: Element, name: string): string | null {
  return typeof el.getAttribute === "function" ? el.getAttribute(name) : null;
}

function hasHiddenAttributes(hiddenAttr: string | null, ariaHidden: string | null): boolean {
  if (hiddenAttr !== null) return true;
  if (ariaHidden !== null && ariaHidden.trim().toLowerCase() === "true") return true;
  return false;
}

function classTokens(raw: string | null): string[] {
  if (!raw) return [];
  return raw.trim().split(/\s+/).filter(Boolean);
}

function hasVisuallyHiddenClass(tokens: readonly string[]): boolean {
  for (const tok of tokens) {
    if (VISUALLY_HIDDEN_CLASSES.has(tok.toLowerCase())) return true;
  }
  return false;
}

function hasDisplayHiddenClass(tokens: readonly string[]): boolean {
  for (const tok of tokens) {
    if (DISPLAY_HIDDEN_CLASSES.has(tok.toLowerCase())) return true;
  }
  return false;
}

function explicitVisibleProps(decls: ReadonlyMap<string, string>): Set<HidingProperty> {
  const visible = new Set<HidingProperty>();
  for (const prop of HIDING_PROPERTIES) {
    const val = decls.get(prop);
    if (val !== undefined && isExplicitVisibleValue(prop, val)) {
      visible.add(prop);
    }
  }
  return visible;
}

function isHiddenBySelectorProps(
  props: ReadonlySet<HidingProperty> | undefined,
  inlineVisible: ReadonlySet<HidingProperty>,
): boolean {
  if (!props || props.size === 0) return false;
  for (const p of props) {
    if (!inlineVisible.has(p)) return true;
  }
  return false;
}

/**
 * Static visibility check from raw lowercased attribute key/value map.
 * Used both by `isHiddenStatic` and by string-based HTML fallback when a mock DOM lacks `template.content`.
 */
export function isHiddenStaticAttrs(
  attrs: Readonly<Record<string, string | null | undefined>>,
  hiddenSelectors?: HiddenSelectors,
): boolean {
  const hiddenAttr = "hidden" in attrs && attrs.hidden !== null && attrs.hidden !== undefined ? attrs.hidden : null;
  const ariaHidden = attrs["aria-hidden"] ?? null;
  if (hasHiddenAttributes(hiddenAttr, ariaHidden)) return true;

  const tokens = classTokens(attrs.class ?? null);
  if (hasVisuallyHiddenClass(tokens)) return true;

  const styleRaw = attrs.style ?? "";
  const inlineDecls = styleRaw ? parseCssDeclarations(styleRaw) : new Map<string, string>();
  if (hasHidingDeclaration(inlineDecls)) return true;

  const inlineVisible = inlineDecls.size > 0 ? explicitVisibleProps(inlineDecls) : new Set<HidingProperty>();

  if (hasDisplayHiddenClass(tokens) && !inlineVisible.has("display")) return true;

  if (hiddenSelectors) {
    const id = (attrs.id ?? "").trim();
    if (id && isHiddenBySelectorProps(hiddenSelectors.ids.get(id), inlineVisible)) return true;
    for (const tok of tokens) {
      if (isHiddenBySelectorProps(hiddenSelectors.classes.get(tok), inlineVisible)) return true;
    }
  }

  return false;
}

/**
 * Static visibility check for inert DOM elements (DOMParser, template fragments, or mock DOMs).
 * Evaluates attributes, utility classes, exact inline CSS declarations, and optional indexed `<style>` selectors.
 */
export function isHiddenStatic(el: Element, hiddenSelectors?: HiddenSelectors): boolean {
  const hiddenAttr = getAttr(el, "hidden");
  const ariaHidden = getAttr(el, "aria-hidden");
  if (hasHiddenAttributes(hiddenAttr, ariaHidden)) return true;

  const tokens = classTokens(getAttr(el, "class"));
  if (hasVisuallyHiddenClass(tokens)) return true;

  const styleRaw = getAttr(el, "style") ?? "";
  const inlineDecls = styleRaw ? parseCssDeclarations(styleRaw) : new Map<string, string>();
  if (hasHidingDeclaration(inlineDecls)) return true;

  const inlineVisible = inlineDecls.size > 0 ? explicitVisibleProps(inlineDecls) : new Set<HidingProperty>();

  if (hasDisplayHiddenClass(tokens) && !inlineVisible.has("display")) return true;

  if (hiddenSelectors) {
    const id = (getAttr(el, "id") ?? "").trim();
    if (id && isHiddenBySelectorProps(hiddenSelectors.ids.get(id), inlineVisible)) return true;
    for (const tok of tokens) {
      if (isHiddenBySelectorProps(hiddenSelectors.classes.get(tok), inlineVisible)) return true;
    }
  }

  return false;
}

/**
 * Live visibility check for connected DOM elements.
 * Uses `view.getComputedStyle(el)` when available and falls back to `isHiddenStatic(el)`
 * when computed styles are unavailable (e.g. detached nodes or mock DOMs).
 */
export function isHiddenLive(el: Element, view?: Window | null): boolean {
  if (hasHiddenAttributes(getAttr(el, "hidden"), getAttr(el, "aria-hidden"))) return true;

  const tokens = classTokens(getAttr(el, "class"));
  if (hasVisuallyHiddenClass(tokens)) return true;

  const styleRaw = getAttr(el, "style") ?? "";
  if (styleRaw && hasHidingDeclaration(parseCssDeclarations(styleRaw))) return true;

  if (view && typeof view.getComputedStyle === "function") {
    try {
      const cs = view.getComputedStyle(el);
      if (cs) {
        const display = (cs.display ?? "").trim().toLowerCase();
        if (display === "none") return true;
        const visibility = (cs.visibility ?? "").trim().toLowerCase();
        if (visibility === "hidden" || visibility === "collapse") return true;
        if (isZeroOpacity(cs.opacity)) return true;
        if (isZeroFontSize(cs.fontSize)) return true;
        if (isTransparentColor(cs.color)) return true;
        // When computed styles are populated (non-empty display), trust the browser's cascade.
        if (display !== "") return false;
      }
    } catch {
      // Fall through to static check if a mock or foreign element throws.
    }
  }

  return isHiddenStatic(el);
}
