import { describe, expect, test } from "bun:test";
import { isHiddenLive, isHiddenStatic, parseInlineStyle } from "../src/visibility";

function mockEl(attrs: Record<string, string> = {}): Element {
  const lower: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) lower[k.toLowerCase()] = v;
  return {
    getAttribute(name: string) {
      return Object.prototype.hasOwnProperty.call(lower, name.toLowerCase())
        ? lower[name.toLowerCase()]!
        : null;
    },
  } as unknown as Element;
}

function mockView(styles: Map<Element, Partial<CSSStyleDeclaration>>): Window {
  return {
    getComputedStyle(el: Element) {
      return (styles.get(el) ?? {}) as CSSStyleDeclaration;
    },
  } as unknown as Window;
}

describe("parseInlineStyle", () => {
  test("parses exact property names and values, stripping comments and !important", () => {
    const m = parseInlineStyle("/* lead */ DISPLAY: None !important; /* mid */ Color: Transparent; opacity: 0.5 /* keep */");
    expect(m.get("display")).toBe("none");
    expect(m.get("color")).toBe("transparent");
    expect(m.get("opacity")).toBe("0.5");
  });

  test("honors !important precedence and does not split semicolons inside quotes or parens", () => {
    const m = parseInlineStyle('display: none !important; display: block; background: url("data:image/svg+xml;utf8,<svg/>"); content: "/*not comment*/"');
    expect(m.get("display")).toBe("none");
    expect(m.get("background")).toBe('url("data:image/svg+xml;utf8,<svg/>")');
    expect(m.get("content")).toBe('"/*not comment*/"');
  });

  test("handles unclosed comments and hyphenated/custom property names without aliasing", () => {
    const m = parseInlineStyle("backface-visibility: hidden; -webkit-backface-visibility: hidden; --display: none; --visibility: hidden; /* unclosed");
    expect(m.get("backface-visibility")).toBe("hidden");
    expect(m.get("-webkit-backface-visibility")).toBe("hidden");
    expect(m.get("--display")).toBe("none");
    expect(m.get("--visibility")).toBe("hidden");
    expect(m.has("display")).toBe(false);
    expect(m.has("visibility")).toBe(false);
  });
});

describe("isHiddenStatic", () => {
  test("detects hidden, aria-hidden='true', inert, and visually hidden utility classes", () => {
    expect(isHiddenStatic(mockEl({ hidden: "" }))).toBe(true);
    expect(isHiddenStatic(mockEl({ hidden: "until-found" }))).toBe(true);
    expect(isHiddenStatic(mockEl({ "aria-hidden": "true" }))).toBe(true);
    expect(isHiddenStatic(mockEl({ "aria-hidden": " TRUE " }))).toBe(true);
    expect(isHiddenStatic(mockEl({ "aria-hidden": "false" }))).toBe(false);
    expect(isHiddenStatic(mockEl({ inert: "" }))).toBe(true);
    for (const cls of ["sr-only", "visually-hidden", "screen-reader-text", "a11y-hidden", "foo SR-ONLY bar"]) {
      expect(isHiddenStatic(mockEl({ class: cls }))).toBe(true);
    }
    expect(isHiddenStatic(mockEl({ class: "not-sr-only job-description" }))).toBe(false);
  });

  test("detects inline CSS hiding rules", () => {
    const hiddenStyles = [
      "display: none",
      "display: none !important",
      "dis/*x*/play: /*c*/ none",
      "visibility: hidden",
      "visibility: collapse",
      "opacity: 0",
      "opacity: 0.0",
      "opacity: 0%",
      "font-size: 0",
      "font-size: 0px",
      "font-size: 0em",
      "font-size: 0rem",
      "font-size: 0%",
      "color: transparent",
      "color: rgba(0, 0, 0, 0)",
      "color: rgb(255 255 255 / 0%)",
      "color: hsla(120, 100%, 50%, 0.0)",
      "color: #0000",
      "color: #ffffff00",
      "clip-path: inset(50%)",
      "clip-path: inset(100%)",
      "clip-path: inset(50% 0px)",
      "clip-path: inset(60% 0 40% 0)",
      "clip-path: circle(0px at 50% 50%)",
      "clip-path: polygon(0 0, 0 0, 0 0)",
      "clip: rect(0, 0, 0, 0); overflow: hidden",
      "clip: rect(0px 0px 0px 0px); overflow: clip",
    ];
    for (const style of hiddenStyles) {
      expect([style, isHiddenStatic(mockEl({ style }))]).toEqual([style, true]);
    }
  });

  test("avoids false positives on hyphenated/custom properties, partial opacity/font-size, gradient text, and non-zero clips", () => {
    const visibleStyles = [
      "backface-visibility: hidden",
      "-webkit-backface-visibility: hidden",
      "--display: none",
      "--visibility: hidden",
      "opacity: 0.5",
      "opacity: 0.01",
      "opacity: 50%",
      "font-size: 0.9em",
      "font-size: 0.5rem",
      "font-size: 14px",
      "color: transparent; background-clip: text",
      "color: rgba(0, 0, 0, 0); -webkit-background-clip: text",
      "color: rgba(0, 0, 0, 0.5)",
      "color: #000f",
      "clip-path: inset(10%)",
      "clip-path: inset(25% 25% 25% 25%)",
      "clip-path: circle(50%)",
      "clip: rect(0, 0, 0, 0)", // without overflow: hidden
      "display: none; display: block",
    ];
    for (const style of visibleStyles) {
      expect([style, isHiddenStatic(mockEl({ style }))]).toEqual([style, false]);
    }
  });
});

describe("isHiddenLive", () => {
  test("detects stylesheet-driven hiding via view.getComputedStyle", () => {
    const cases: Array<[string, Partial<CSSStyleDeclaration>, boolean]> = [
      ["display none", { display: "none" }, true],
      ["visibility hidden", { visibility: "hidden" }, true],
      ["visibility collapse", { visibility: "collapse" }, true],
      ["opacity 0", { opacity: "0" }, true],
      ["opacity 0.5", { opacity: "0.5" }, false],
      ["fontSize 0px", { fontSize: "0px" }, true],
      ["fontSize 16px", { fontSize: "16px" }, false],
      ["transparent color", { color: "rgba(0, 0, 0, 0)", backgroundClip: "border-box" }, true],
      ["gradient text", { color: "rgba(0, 0, 0, 0)", backgroundClip: "text" }, false],
      ["zero-area clipPath", { clipPath: "inset(50%)" }, true],
      ["visible clipPath", { clipPath: "inset(10%)" }, false],
      ["clip rect with overflow hidden", { clip: "rect(0px, 0px, 0px, 0px)", overflow: "hidden" }, true],
      ["normal visible element", { display: "block", visibility: "visible", opacity: "1", fontSize: "16px", color: "rgb(17, 17, 17)", clipPath: "none" }, false],
    ];
    for (const [label, cs, expected] of cases) {
      const el = mockEl({});
      const view = mockView(new Map([[el, cs]]));
      expect([label, isHiddenLive(el, view)]).toEqual([label, expected]);
    }
  });

  test("falls back to isHiddenStatic when view is absent or getComputedStyle throws", () => {
    const hiddenEl = mockEl({ style: "opacity: 0" });
    const visibleEl = mockEl({ style: "backface-visibility: hidden" });
    expect(isHiddenLive(hiddenEl, null)).toBe(true);
    expect(isHiddenLive(visibleEl, undefined)).toBe(false);

    const throwingView = {
      getComputedStyle() {
        throw new Error("detached frame");
      },
    } as unknown as Window;
    expect(isHiddenLive(hiddenEl, throwingView)).toBe(true);
    expect(isHiddenLive(visibleEl, throwingView)).toBe(false);
  });
});
