import { describe, expect, test } from "bun:test";
import {
  MAX_STYLE_CHARS,
  collectHiddenSelectors,
  hasHidingDeclaration,
  isHiddenLive,
  isHiddenStatic,
  isTransparentColor,
  isZeroFontSize,
  isZeroOpacity,
  parseCssDeclarations,
  stripCssComments,
} from "../src/visibility";

function mockEl(attrs: Record<string, string> = {}): Element {
  const lower: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) lower[k.toLowerCase()] = v;
  return {
    getAttribute: (name: string) => (name.toLowerCase() in lower ? lower[name.toLowerCase()]! : null),
  } as unknown as Element;
}

function mockDocWithStyles(styles: string[]): Document {
  const styleEls = styles.map(css => ({ textContent: css }));
  return {
    querySelectorAll: (sel: string) => (sel === "style" ? styleEls : []),
  } as unknown as Document;
}

describe("parseCssDeclarations & CSS helpers", () => {
  test("parses exact property names and ignores backface-visibility and custom properties", () => {
    const safe = parseCssDeclarations("backface-visibility: hidden; --display: none; --opacity: 0; color: #111;");
    expect(safe.get("backface-visibility")).toBe("hidden");
    expect(safe.get("--display")).toBe("none");
    expect(safe.get("display")).toBeUndefined();
    expect(safe.get("visibility")).toBeUndefined();
    expect(hasHidingDeclaration(safe)).toBe(false);
  });

  test("handles comments, !important precedence, and later declaration overrides", () => {
    expect(stripCssComments("/* hidden */ display: none; /* unclosed")).toBe("  display: none; ");

    const overridden = parseCssDeclarations("display: none; display: block;");
    expect(overridden.get("display")).toBe("block");
    expect(hasHidingDeclaration(overridden)).toBe(false);

    const importantWins = parseCssDeclarations("display: none !important; display: block;");
    expect(importantWins.get("display")).toBe("none");
    expect(hasHidingDeclaration(importantWins)).toBe(true);

    const quotedSemi = parseCssDeclarations('content: ";display:none;"; color: black;');
    expect(quotedSemi.get("display")).toBeUndefined();
    expect(hasHidingDeclaration(quotedSemi)).toBe(false);
  });

  test("detects zero opacity, zero font-size, and transparent colors accurately", () => {
    expect(isZeroOpacity("0")).toBe(true);
    expect(isZeroOpacity("0.0")).toBe(true);
    expect(isZeroOpacity(".0")).toBe(true);
    expect(isZeroOpacity("0%")).toBe(true);
    expect(isZeroOpacity("0.5")).toBe(false);
    expect(isZeroOpacity("1")).toBe(false);

    expect(isZeroFontSize("0")).toBe(true);
    expect(isZeroFontSize("0px")).toBe(true);
    expect(isZeroFontSize("0.0rem")).toBe(true);
    expect(isZeroFontSize("0%")).toBe(true);
    expect(isZeroFontSize("12px")).toBe(false);
    expect(isZeroFontSize("0.5em")).toBe(false);

    expect(isTransparentColor("transparent")).toBe(true);
    expect(isTransparentColor("rgba(0, 0, 0, 0)")).toBe(true);
    expect(isTransparentColor("rgb(255 255 255 / 0%)")).toBe(true);
    expect(isTransparentColor("hsla(120, 100%, 50%, 0)")).toBe(true);
    expect(isTransparentColor("#fff0")).toBe(true);
    expect(isTransparentColor("#00000000")).toBe(true);
    expect(isTransparentColor("rgba(0, 0, 0, 0.8)")).toBe(false);
    expect(isTransparentColor("#000000ff")).toBe(false);
    expect(isTransparentColor("#333")).toBe(false);
  });
});

describe("collectHiddenSelectors", () => {
  test("indexes unconditional simple class and ID hiding rules and ignores comments and at-rules", () => {
    const doc = mockDocWithStyles([
      `
      /* .commented-out { display: none; } */
      @import url("https://example.com/app.css");
      @media (max-width: 600px) { .desktop-desc { display: none; } }
      @supports (display: grid) { .grid-item { visibility: hidden; } }
      @keyframes fade { 0% { opacity: 0; } 100% { opacity: 1; } }
      @layer utilities { .layered { display: none; } }
      @container (min-width: 400px) { .card { opacity: 0; } }
      .hp-note { opacity: 0; font-size: 0; }
      #trap, .also-hidden { display: none; }
      .ghost { color: rgba(0, 0, 0, 0); }
      .collapsed { visibility: collapse; }
      .safe-card { backface-visibility: hidden; --display: none; }
      `,
    ]);
    const idx = collectHiddenSelectors(doc);
    expect(idx.classes.has("hp-note")).toBe(true);
    expect(idx.classes.get("hp-note")?.has("opacity")).toBe(true);
    expect(idx.classes.get("hp-note")?.has("font-size")).toBe(true);
    expect(idx.ids.has("trap")).toBe(true);
    expect(idx.classes.has("also-hidden")).toBe(true);
    expect(idx.classes.has("ghost")).toBe(true);
    expect(idx.classes.has("collapsed")).toBe(true);

    // Ignored: comments, at-rules, and non-hiding properties.
    expect(idx.classes.has("commented-out")).toBe(false);
    expect(idx.classes.has("desktop-desc")).toBe(false);
    expect(idx.classes.has("grid-item")).toBe(false);
    expect(idx.classes.has("layered")).toBe(false);
    expect(idx.classes.has("card")).toBe(false);
    expect(idx.classes.has("safe-card")).toBe(false);
  });

  test("ignores complex combinators, compound selectors, and pseudo-classes", () => {
    const doc = mockDocWithStyles([
      `
      .menu:hover { display: none; }
      .field:focus { opacity: 0; }
      .card::after { display: none; }
      div .nested { display: none; }
      .parent > .child { display: none; }
      .a.b { display: none; }
      div.qualified { display: none; }
      .only-simple { display: none; }
      `,
    ]);
    const idx = collectHiddenSelectors(doc);
    expect(Array.from(idx.classes.keys())).toEqual(["only-simple"]);
    expect(idx.ids.size).toBe(0);
  });

  test("drops selector when overridden later in the stylesheet", () => {
    const doc = mockDocWithStyles([
      `
      .revived { display: none; }
      .revived { display: block; }
      .partial { opacity: 0; font-size: 0; }
      .partial { opacity: 1; }
      `,
    ]);
    const idx = collectHiddenSelectors(doc);
    expect(idx.classes.has("revived")).toBe(false);
    expect(idx.classes.has("partial")).toBe(true);
    expect(idx.classes.get("partial")?.has("opacity")).toBe(false);
    expect(idx.classes.get("partial")?.has("font-size")).toBe(true);
  });

  test("terminates safely on oversized and malformed stylesheets", () => {
    const filler = ".ok { color: #111; } ".repeat(6_000); // > 100,000 chars
    const afterCap = ".past-cap { display: none; }";
    const oversized = mockDocWithStyles([filler + afterCap]);
    expect(filler.length).toBeGreaterThan(MAX_STYLE_CHARS);
    const idx = collectHiddenSelectors(oversized);
    expect(idx.classes.has("past-cap")).toBe(false);

    const malformed = mockDocWithStyles([
      "/* unclosed comment .x { display: none; }",
      "@media (max-width: 600px) { .unclosed-media { display: none;",
      '}}}} .broken { content: "unclosed; display: none; .after { opacity: 0; }',
      ".valid-after { display: none; }",
    ]);
    const mIdx = collectHiddenSelectors(malformed);
    expect(mIdx.classes.has("x")).toBe(false);
    expect(mIdx.classes.has("unclosed-media")).toBe(false);
    expect(mIdx.classes.has("valid-after")).toBe(true);
  });
});

describe("isHiddenStatic & isHiddenLive", () => {
  test("respects inline visible overrides for stylesheet and utility display hiding", () => {
    const idx = collectHiddenSelectors(mockDocWithStyles([".trap { display: none; } #box { opacity: 0; }"]));
    expect(isHiddenStatic(mockEl({ class: "trap" }), idx)).toBe(true);
    expect(isHiddenStatic(mockEl({ class: "trap", style: "display: block" }), idx)).toBe(false);
    expect(isHiddenStatic(mockEl({ id: "box" }), idx)).toBe(true);
    expect(isHiddenStatic(mockEl({ id: "box", style: "opacity: 1" }), idx)).toBe(false);
    expect(isHiddenStatic(mockEl({ class: "d-none" }))).toBe(true);
    expect(isHiddenStatic(mockEl({ class: "d-none", style: "display: flex" }))).toBe(false);
    expect(isHiddenStatic(mockEl({ class: "sr-only" }))).toBe(true);
  });

  test("evaluates live getComputedStyle and falls back cleanly when unavailable", () => {
    const hiddenEl = mockEl({ class: "ext-hidden" });
    const visibleEl = mockEl({ class: "ext-visible" });
    const fakeView = {
      getComputedStyle: (el: Element) => {
        if (el === hiddenEl) {
          return { display: "block", visibility: "visible", opacity: "0", fontSize: "16px", color: "rgb(0, 0, 0)" };
        }
        return { display: "block", visibility: "visible", opacity: "1", fontSize: "16px", color: "rgb(0, 0, 0)" };
      },
    } as unknown as Window;

    expect(isHiddenLive(hiddenEl, fakeView)).toBe(true);
    expect(isHiddenLive(visibleEl, fakeView)).toBe(false);

    // Detached/empty computed style falls back to static inline check.
    const emptyView = { getComputedStyle: () => ({ display: "" }) } as unknown as Window;
    expect(isHiddenLive(mockEl({ style: "font-size: 0px" }), emptyView)).toBe(true);
    expect(isHiddenLive(mockEl({ style: "backface-visibility: hidden; --display: none" }), emptyView)).toBe(false);
  });
});
