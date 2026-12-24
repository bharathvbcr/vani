import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS } from "../src/pageui";
import {
  DARK_TOKENS,
  FORCED_COLORS_TOKENS,
  LIGHT_TOKENS,
  REDUCED_MOTION_RULES,
  TOKEN_END,
  TOKEN_START,
  injectHtmlTokens,
  renderReducedMotionCss,
  renderTokenCss,
} from "../src/tokens";

type Rgba = [number, number, number, number];

function parseColor(raw: string): Rgba {
  const c = raw.trim();
  if (c.startsWith("#")) {
    const h = c.length === 4 ? `${c[1]}${c[1]}${c[2]}${c[2]}${c[3]}${c[3]}` : c.slice(1);
    return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16), 1];
  }
  const m = /^rgba?\(\s*([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)(?:\s*,\s*([\d.]+))?\s*\)$/.exec(c);
  if (!m) throw new Error(`Unsupported color format: ${raw}`);
  return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] === undefined ? 1 : Number(m[4])];
}

function composite(fg: Rgba, bg: Rgba): Rgba {
  const a = fg[3];
  return [fg[0] * a + bg[0] * (1 - a), fg[1] * a + bg[1] * (1 - a), fg[2] * a + bg[2] * (1 - a), 1];
}

function luminance(c: Rgba): number {
  const lin = (ch: number) => {
    const s = ch / 255;
    return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * lin(c[0]) + 0.7152 * lin(c[1]) + 0.0722 * lin(c[2]);
}

function contrastRatio(fg: string, bg: string, under?: string): number {
  const base = under ? composite(parseColor(bg), parseColor(under)) : parseColor(bg);
  const top = composite(parseColor(fg), base);
  const l1 = luminance(top);
  const l2 = luminance(base);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

const RAW_COLOR_RE = /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\([^)]*\)|\bhsla?\s*\([^)]*\)/g;

function extractStyleOutsideTokens(html: string): string {
  const styleStart = html.indexOf("<style>");
  const styleEnd = html.indexOf("</style>");
  if (styleStart === -1 || styleEnd === -1) throw new Error("Missing <style> block");
  const style = html.slice(styleStart + "<style>".length, styleEnd);
  const tokenStart = style.indexOf(TOKEN_START);
  const tokenEnd = style.indexOf(TOKEN_END);
  if (tokenStart === -1 || tokenEnd === -1) throw new Error("Missing @vani-tokens markers");
  return style.slice(0, tokenStart) + "\n" + style.slice(tokenEnd + TOKEN_END.length);
}

function findRawColorLiterals(css: string): string[] {
  const findings: string[] = [];
  for (const [idx, line] of css.split("\n").entries()) {
    // Ignore CSS comments and custom property declarations (--token: ...;)
    const stripped = line.replace(/\/\*[\s\S]*?\*\//g, "");
    if (/^\s*--[a-z0-9-]+\s*:/.test(stripped)) continue;
    const matches = stripped.match(RAW_COLOR_RE);
    if (matches) {
      findings.push(`L${idx + 1}: ${matches.join(", ")} (${stripped.trim()})`);
    }
  }
  return findings;
}

const root = join(import.meta.dir, "..");

describe("WCAG 2.2 semantic contrast tokens", () => {
  const light = { ...LIGHT_TOKENS };
  const dark = { ...LIGHT_TOKENS, ...DARK_TOKENS };

  test("control border tokens reach WCAG 2.2 SC 1.4.11 (>= 3.0:1) in light and dark modes", () => {
    // Light mode specific acceptance thresholds
    expect(Number(contrastRatio(light["--border-control"]!, light["--bg"]!).toFixed(2))).toBeGreaterThanOrEqual(4.55);
    expect(Number(contrastRatio(light["--border-control"]!, light["--surface"]!).toFixed(2))).toBeGreaterThanOrEqual(4.55);
    expect(Number(contrastRatio(light["--border-control"]!, light["--surface-card"]!).toFixed(2))).toBeGreaterThanOrEqual(4.55);
    expect(contrastRatio(light["--border-control"]!, light["--surface-hover"]!)).toBeGreaterThanOrEqual(3.0);

    // Dark mode specific acceptance thresholds
    expect(Number(contrastRatio(dark["--border-control"]!, dark["--surface-card"]!).toFixed(2))).toBeGreaterThanOrEqual(3.49);
    expect(Number(contrastRatio(dark["--border-control"]!, dark["--surface"]!).toFixed(2))).toBeGreaterThanOrEqual(3.49);
    expect(Number(contrastRatio(dark["--border-control"]!, dark["--bg"]!).toFixed(2))).toBeGreaterThanOrEqual(3.49);
    expect(contrastRatio(dark["--border-control"]!, dark["--surface-hover"]!)).toBeGreaterThanOrEqual(3.0);

    // Hover control borders in both themes
    for (const [themeName, t] of [["light", light], ["dark", dark]] as const) {
      for (const bgKey of ["--bg", "--surface", "--surface-card", "--surface-hover"] as const) {
        const ratio = contrastRatio(t["--border-control-hover"]!, t[bgKey]!);
        expect({ theme: themeName, bgKey, ok: ratio >= 3.0, ratio: Number(ratio.toFixed(2)) }).toEqual({
          theme: themeName,
          bgKey,
          ok: true,
          ratio: Number(ratio.toFixed(2)),
        });
      }
    }
  });

  test("interactive text, hover states, checkboxes, and formaudit highlight meet WCAG 2.2 AA", () => {
    // --on-accent on accent/ai/danger fills (includes button.support-bug-btn:hover)
    for (const [themeName, t] of [["light", light], ["dark", dark]] as const) {
      for (const fillKey of [
        "--accent",
        "--accent-hover",
        "--accent-active",
        "--ai",
        "--ai-hover",
        "--ai-active",
        "--danger-fill",
        "--danger-active",
      ] as const) {
        const ratio = contrastRatio(t["--on-accent"]!, t[fillKey]!);
        expect({ theme: themeName, fillKey, ok: ratio >= 4.5, ratio: Number(ratio.toFixed(2)) }).toEqual({
          theme: themeName,
          fillKey,
          ok: true,
          ratio: Number(ratio.toFixed(2)),
        });
      }
    }

    // Checkbox accent-color: --accent in light mode (>= 5.24:1), --accent-text in dark mode (>= 3.0:1)
    expect(Number(contrastRatio(light["--accent"]!, light["--bg"]!).toFixed(2))).toBeGreaterThanOrEqual(5.48);
    expect(Number(contrastRatio(light["--accent"]!, light["--surface"]!).toFixed(2))).toBeGreaterThanOrEqual(5.24);
    expect(contrastRatio(dark["--accent-text"]!, dark["--surface-card"]!)).toBeGreaterThanOrEqual(8.0);
    expect(contrastRatio(dark["--accent-text"]!, dark["--bg"]!)).toBeGreaterThanOrEqual(8.0);

    // formaudit.ts jumpToField highlight outline (--rev-dark >= 3.19:1 on light, >= 3.0:1 on dark)
    expect(Number(contrastRatio(light["--rev-dark"]!, light["--bg"]!).toFixed(2))).toBeGreaterThanOrEqual(3.19);
    expect(contrastRatio(light["--rev-dark"]!, dark["--surface-card"]!)).toBeGreaterThanOrEqual(3.0);
  });

  test("semantic borders and readiness indicators meet WCAG 2.2 SC 1.4.11 (>= 3.92:1 light, >= 4.43:1 dark)", () => {
    const semanticTokens = [
      "--ok-border",
      "--rev-border",
      "--ai-border",
      "--danger-border",
      "--rev",
      "--unk",
      "--accent-text",
    ] as const;

    for (const token of semanticTokens) {
      for (const bgKey of ["--bg", "--surface", "--surface-card", "--surface-active"] as const) {
        const lightRatio = contrastRatio(light[token]!, light[bgKey]!);
        expect({ theme: "light", token, bgKey, ok: lightRatio >= 3.92, ratio: Number(lightRatio.toFixed(2)) }).toEqual({
          theme: "light",
          token,
          bgKey,
          ok: true,
          ratio: Number(lightRatio.toFixed(2)),
        });
        const darkRatio = contrastRatio(dark[token]!, dark[bgKey]!);
        expect({ theme: "dark", token, bgKey, ok: darkRatio >= 4.43, ratio: Number(darkRatio.toFixed(2)) }).toEqual({
          theme: "dark",
          token,
          bgKey,
          ok: true,
          ratio: Number(darkRatio.toFixed(2)),
        });
      }
    }

    // Semantic borders against their own tinted badge/banner/button backgrounds
    const tintedPairs = [
      ["--ok-border", "--ok-bg"],
      ["--rev-border", "--rev-bg"],
      ["--ai-border", "--ai-bg"],
      ["--danger-border", "--danger-bg"],
    ] as const;
    for (const [borderKey, tintKey] of tintedPairs) {
      for (const underKey of ["--bg", "--surface", "--surface-card"] as const) {
        const lightRatio = contrastRatio(light[borderKey]!, light[tintKey]!, light[underKey]!);
        expect(lightRatio).toBeGreaterThanOrEqual(3.92);
        const darkRatio = contrastRatio(dark[borderKey]!, dark[tintKey]!, dark[underKey]!);
        expect(darkRatio).toBeGreaterThanOrEqual(4.43);
      }
    }
  });

  test("decorative --border tokens remain unchanged", () => {
    expect(LIGHT_TOKENS["--border"]).toBe("#e2e8f0");
    expect(DARK_TOKENS["--border"]).toBe("#212e47");
  });
});

describe("zero raw color literals outside token declarations", () => {
  test("popup.html has zero raw color literals outside @vani-tokens", () => {
    const html = readFileSync(join(root, "static/popup.html"), "utf8");
    const css = extractStyleOutsideTokens(html);
    expect(findRawColorLiterals(css)).toEqual([]);
  });

  test("picker.html has zero raw color literals outside @vani-tokens", () => {
    const html = readFileSync(join(root, "static/picker.html"), "utf8");
    const css = extractStyleOutsideTokens(html);
    expect(findRawColorLiterals(css)).toEqual([]);
  });

  test("pageui.ts PAGE_CSS has zero raw color literals outside rendered token declarations", () => {
    const tokenBlock = renderTokenCss(":host", { extraRootDecls: ["all: initial;"] });
    expect(PAGE_CSS.startsWith(tokenBlock)).toBe(true);
    const rulesOnly = PAGE_CSS.slice(tokenBlock.length);
    expect(findRawColorLiterals(rulesOnly)).toEqual([]);
  });

  test("popup.html updates checkbox accent-color, readiness indicators, and support-bug-btn:hover", () => {
    const html = readFileSync(join(root, "static/popup.html"), "utf8");
    expect(html).toMatch(/input\[type=checkbox\]\s*\{[^}]*accent-color:\s*var\(--accent\)/);
    expect(html).toMatch(/@media\s*\(prefers-color-scheme:\s*dark\)\s*\{\s*input\[type=checkbox\]\s*\{[^}]*accent-color:\s*var\(--accent-text\)/);
    expect(html).toMatch(/button\.support-bug-btn:hover:not\(:disabled\)\s*\{[^}]*background:\s*var\(--accent\)[^}]*color:\s*var\(--on-accent\)/);
    expect(html).toMatch(/\.meter-bar-track\s+\.bar-ok\s*\{\s*background:\s*var\(--accent-text\);/);
    expect(html).toMatch(/\.meter-bar-track\s+\.bar-unk\s*\{\s*background:\s*var\(--unk\);/);
    expect(html).toMatch(/\.dot-ok\s*\{\s*background:\s*var\(--accent-text\);/);
    expect(html).toMatch(/\.dot-unk\s*\{\s*background:\s*var\(--unk\);/);
  });
});

describe("forced-colors coverage and ASCII guardrails", () => {
  test("hover and active states of the buttons that opt out of forced colors use only tokens mapped to system colors", () => {
    // FORCED_COLORS_RULES sets forced-color-adjust: none on these, so the browser no longer replaces their colors: any
    // token their :hover or :active rules read must be one FORCED_COLORS_TOKENS maps to a system color.
    const optedOut = ["button.primary", "button.accent", "button.danger-solid", ".hero-cta"];
    const sheets: Array<[string, string]> = [
      ["PAGE_CSS", PAGE_CSS],
      ["popup.html", readFileSync(join(root, "static/popup.html"), "utf8")],
      ["picker.html", readFileSync(join(root, "static/picker.html"), "utf8")],
    ];
    const unmapped: string[] = [];
    let checked = 0;
    for (const [name, css] of sheets) {
      for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
        const selectors = m[1]!.split(",").map(s => s.trim());
        const hit = selectors.some(s => /:(hover|active)\b/.test(s) && optedOut.some(o => s.startsWith(o)));
        if (!hit) continue;
        checked++;
        for (const v of m[2]!.matchAll(/var\((--[a-z0-9-]+)\)/g)) {
          if (!Object.hasOwn(FORCED_COLORS_TOKENS, v[1]!)) unmapped.push(`${name}: ${m[1]!.trim()} uses ${v[1]}`);
        }
      }
    }
    expect(checked).toBeGreaterThan(0);
    expect(unmapped).toEqual([]);
  });

  test("renderTokenCss emits @media (forced-colors: active) with system color keywords", () => {
    for (const sel of [":root", ":host"] as const) {
      const css = renderTokenCss(sel);
      expect(css).toContain("@media (forced-colors: active)");
      for (const keyword of ["Canvas", "CanvasText", "ButtonBorder", "Highlight", "HighlightText"]) {
        expect(css).toContain(keyword);
      }
      expect(css).toContain(".dot");
      expect(css).toContain(".badge");
      expect(css).toContain(".chip");
    }
    expect(Object.keys(FORCED_COLORS_TOKENS).length).toBeGreaterThan(15);
    for (const key of ["--ok-border", "--rev-border", "--ai-border", "--danger-border", "--unk"] as const) {
      expect(Object.hasOwn(FORCED_COLORS_TOKENS, key)).toBe(true);
    }
  });

  test("popup.html, picker.html, and PAGE_CSS all include forced-colors and shared reduced-motion rules and stay synced", () => {
    const popup = readFileSync(join(root, "static/popup.html"), "utf8");
    const picker = readFileSync(join(root, "static/picker.html"), "utf8");
    expect(injectHtmlTokens(popup, "popup.html")).toBe(popup);
    expect(injectHtmlTokens(picker, "picker.html")).toBe(picker);
    expect(popup).toContain("@media (forced-colors: active)");
    expect(picker).toContain("@media (forced-colors: active)");
    expect(PAGE_CSS).toContain("@media (forced-colors: active)");

    const sharedReducedMotion = renderReducedMotionCss();
    expect(REDUCED_MOTION_RULES.length).toBeGreaterThanOrEqual(2);
    expect(sharedReducedMotion).toContain("@media (prefers-reduced-motion: reduce)");
    expect(sharedReducedMotion).toContain("animation: none !important");
    expect(sharedReducedMotion).toContain("transition: none !important");
    expect(sharedReducedMotion).toContain("transform: none !important");

    for (const [name, sheet] of [["popup.html", popup], ["picker.html", picker], ["PAGE_CSS", PAGE_CSS]] as const) {
      expect({ name, hasReducedMotion: sheet.includes("@media (prefers-reduced-motion: reduce)") }).toEqual({
        name,
        hasReducedMotion: true,
      });
      expect(sheet).toContain("animation: none !important");
      expect(sheet).toContain("transition: none !important");
      expect(sheet).toContain("button:active, button:active:not(:disabled) { transform: none !important; }");
    }

    // No duplicated local prefers-reduced-motion blocks outside the shared @vani-tokens block
    expect(extractStyleOutsideTokens(popup)).not.toContain("prefers-reduced-motion");
    expect(extractStyleOutsideTokens(picker)).not.toContain("prefers-reduced-motion");
    const pageTokenBlock = renderTokenCss(":host", { extraRootDecls: ["all: initial;"] });
    expect(PAGE_CSS.slice(pageTokenBlock.length)).not.toContain("prefers-reduced-motion");
  });

  test("container-query reflow is configured without placing containment on ancestors of fixed overlays", () => {
    const popup = readFileSync(join(root, "static/popup.html"), "utf8");
    const picker = readFileSync(join(root, "static/picker.html"), "utf8");

    // popup.html uses a fixed width, container-type on main/.card, and @container (max-width: 420px).
    // The browser sizes a popup from its content, so a viewport-relative body width is circular: in Safari
    // the popup keeps whatever small width it opened with and shows a sliver.
    const popupBodyMatch = /body\s*\{([^}]*)\}/.exec(popup);
    expect(popupBodyMatch).not.toBeNull();
    expect(popupBodyMatch![1]).toMatch(/(?:^|[;\s])width:\s*494px;/);
    expect(popupBodyMatch![1]).not.toMatch(/width:[^;]*(?:\d(?:[sld]?v(?:w|i|min|max))\b|%)/);
    expect(popupBodyMatch![1]).not.toContain("overflow-x: hidden");
    expect(popupBodyMatch![1]).not.toContain("container-type");
    expect(popup).toMatch(/main\s*\{[^}]*container-type:\s*inline-size/);
    expect(popup).toMatch(/\.card\s*\{[^}]*container-type:\s*inline-size/);
    expect(popup).toContain("@container (max-width: 420px)");

    // picker.html uses container-type on .header, main, .card and @container (max-width: 420px)
    const pickerBodyMatch = /body\s*\{([^}]*)\}/.exec(picker);
    expect(pickerBodyMatch).not.toBeNull();
    expect(pickerBodyMatch![1]).not.toContain("container-type");
    expect(picker).toMatch(/\.header\s*\{[^}]*container-type:\s*inline-size/);
    expect(picker).toMatch(/main\s*\{[^}]*container-type:\s*inline-size/);
    expect(picker).toMatch(/\.card\s*\{[^}]*container-type:\s*inline-size/);
    expect(picker).toContain("@container (max-width: 420px)");

    // pageui.ts puts container-type: inline-size on .stack (sibling of .overlay/.tip) and has @container rules
    expect(PAGE_CSS).toMatch(/\.stack\s*\{[^}]*container-type:\s*inline-size/);
    expect(PAGE_CSS).not.toMatch(/\.overlay\s*\{[^}]*container-type/);
    expect(PAGE_CSS).toContain("@container (max-width: 340px)");
  });

  test("a11y-css.ts, tokens.ts, and pageui.ts remain pure ASCII", () => {
    for (const rel of ["src/a11y-css.ts", "src/tokens.ts", "src/pageui.ts"]) {
      const bytes = readFileSync(join(root, rel));
      const nonAscii = bytes.findIndex(b => b > 0x7f);
      expect({ rel, nonAscii }).toEqual({ rel, nonAscii: -1 });
    }
  });
});
