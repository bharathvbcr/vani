import { describe, expect, test } from "bun:test";
import { isHiddenElement, parseInlineStyle } from "../src/visibility";

function mockEl(attrs: Record<string, string>): Element {
  const lower: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) lower[k.toLowerCase()] = v;
  return {
    getAttribute(name: string): string | null {
      return name.toLowerCase() in lower ? lower[name.toLowerCase()]! : null;
    },
  } as unknown as Element;
}

describe("parseInlineStyle", () => {
  test("parses lowercased property-value pairs, strips CSS comments and !important", () => {
    const parsed = parseInlineStyle(
      "/* leading */ Display: NONE !important; /* mid */ FONT-SIZE: 0px !IMPORTANT ; color: /* comment */ Transparent !important; --Display: none",
    );
    expect(parsed.get("display")).toBe("none");
    expect(parsed.get("font-size")).toBe("0px");
    expect(parsed.get("color")).toBe("transparent");
    expect(parsed.get("--display")).toBe("none");
  });

  test("handles comments inside property names and unclosed trailing comments", () => {
    const parsed = parseInlineStyle("dis/*x*/play: none; opacity: 0 /* unclosed");
    expect(parsed.get("display")).toBe("none");
    expect(parsed.get("opacity")).toBe("0");
  });

  test("respects !important cascade precedence and later overrides", () => {
    const overridden = parseInlineStyle("display: none; display: block");
    expect(overridden.get("display")).toBe("block");

    const pinned = parseInlineStyle("display: none !important; display: block");
    expect(pinned.get("display")).toBe("none");

    const bothImportant = parseInlineStyle("display: none !important; display: block !important");
    expect(bothImportant.get("display")).toBe("block");
  });

  test("preserves semicolons inside quotes and parentheses", () => {
    const parsed = parseInlineStyle(
      `background-image: url("data:image/svg+xml;utf8,<svg/>"); color: rgba(0, 0, 0, 0); content: ";display:none;"`,
    );
    expect(parsed.get("color")).toBe("rgba(0, 0, 0, 0)");
    expect(parsed.get("display")).toBeUndefined();
  });

  test("handles empty, malformed, and prototype-named declarations safely", () => {
    expect(parseInlineStyle("").size).toBe(0);
    expect(parseInlineStyle(";;; :value; prop:;").size).toBe(0);
    const proto = parseInlineStyle("constructor: none; __proto__: hidden; toString: 0");
    expect(proto.get("constructor")).toBe("none");
    expect(proto.get("display")).toBeUndefined();
  });
});

describe("isHiddenElement", () => {
  test("returns true for hidden attributes and visually hidden utility classes", () => {
    expect(isHiddenElement(mockEl({ hidden: "" }))).toBe(true);
    expect(isHiddenElement(mockEl({ hidden: "hidden" }))).toBe(true);
    expect(isHiddenElement(mockEl({ inert: "" }))).toBe(true);
    expect(isHiddenElement(mockEl({ "aria-hidden": "true" }))).toBe(true);
    expect(isHiddenElement(mockEl({ "aria-hidden": " TRUE " }))).toBe(true);
    expect(isHiddenElement(mockEl({ class: "sr-only" }))).toBe(true);
    expect(isHiddenElement(mockEl({ class: "btn visually-hidden mt-2" }))).toBe(true);
    expect(isHiddenElement(mockEl({ class: "screen-reader-text" }))).toBe(true);
    expect(isHiddenElement(mockEl({ class: "a11y-hidden" }))).toBe(true);
  });

  test("returns true for inline CSS hiding rules", () => {
    expect(isHiddenElement(mockEl({ style: "display: none" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "display: none !important" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "visibility: hidden" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "visibility: collapse" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "opacity: 0" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "opacity: 0.0" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "opacity: 0%" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "font-size: 0" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "font-size: 0px" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "font-size: 0rem" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: transparent" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: rgba(0, 0, 0, 0)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: rgb(255 255 255 / 0%)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: #0000" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: #ffffff00" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: lab(50% 40 59 / 0)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: lch(50% 40 59 / 0%)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: oklab(0.5 0.1 0.1 / 0)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "color: oklch(0.5 0.1 120 / 0%)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "clip: rect(0, 0, 0, 0)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "clip: rect(1px, 1px, 1px, 1px)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "clip-path: inset(50%)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "clip-path: circle(0px)" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "width: 0; overflow: hidden" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "max-height: 0px; overflow-y: clip" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "display: none; display: banana" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "visibility: hidden; visibility: nope" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "opacity: 0; opacity: bogus" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "display: none; --x: {; display: block};" }))).toBe(true);
    expect(isHiddenElement(mockEl({ style: "display: none; --y: [; display: block];" }))).toBe(true);
  });

  test("returns false for hyphenated properties, custom properties, non-zero values, and gradient text", () => {
    expect(isHiddenElement(mockEl({ style: "backface-visibility: hidden" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "-webkit-backface-visibility: hidden" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "--display: none" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "--visibility: hidden" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "opacity: 0.5" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "font-size: 0.85rem" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "color: transparent; background-clip: text" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "color: transparent; -webkit-background-clip: text" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "color: rgba(0, 0, 0, 0.8)" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "color: lab(50% 40 59 / 0.5)" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "overflow: hidden; width: 100%" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "overflow: hidden; width: 0; min-width: 120px" }))).toBe(false);
    expect(isHiddenElement(mockEl({ style: "overflow-y: clip; height: 0; min-height: 2rem" }))).toBe(false);
    expect(isHiddenElement(mockEl({ "aria-hidden": "false" }))).toBe(false);
    expect(isHiddenElement(mockEl({ class: "job-description not-sr-only" }))).toBe(false);
    expect(isHiddenElement(mockEl({ class: "SR-ONLY Visually-Hidden" }))).toBe(false);
    expect(isHiddenElement(null)).toBe(false);
    expect(isHiddenElement(undefined)).toBe(false);
  });
});
