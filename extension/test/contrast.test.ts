import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS, applyContrast, mountUi } from "../src/pageui";
import { HIGH_CONTRAST_KEY, parseHighContrast } from "../src/types";

const popup = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
const popupTs = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");

function parseTokens(block: string): Map<string, string> {
  const m = new Map<string, string>();
  for (const t of block.matchAll(/(--[a-z0-9-]+):\s*([^;]+);/g)) m.set(t[1]!, t[2]!.trim());
  return m;
}

function blockAfter(css: string, anchor: string, sel: string, from = 0): string {
  const at = anchor ? css.indexOf(anchor, from) : from;
  if (at < 0) throw new Error(`anchor not found: ${anchor}`);
  const selAt = css.indexOf(sel, at);
  if (selAt < 0) throw new Error(`selector not found: ${sel} after ${anchor}`);
  const open = css.indexOf("{", selAt);
  const close = css.indexOf("}", open);
  return css.slice(open + 1, close);
}

function parseColor(c: string): [number, number, number, number] {
  const s = c.trim();
  if (s.startsWith("#")) {
    const h = s.slice(1);
    const full = h.length === 3 ? h.split("").map(x => x + x).join("") : h;
    return [parseInt(full.slice(0, 2), 16), parseInt(full.slice(2, 4), 16), parseInt(full.slice(4, 6), 16), 1];
  }
  const m = /^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)(?:\s*,\s*([\d.]+))?\s*\)$/.exec(s);
  if (!m) throw new Error(`unrecognized color: ${c}`);
  return [+m[1]!, +m[2]!, +m[3]!, m[4] !== undefined ? +m[4]! : 1];
}

function composite(fg: string, bg: string): [number, number, number] {
  const [r1, g1, b1, a] = parseColor(fg);
  const [r2, g2, b2] = parseColor(bg);
  return [r1 * a + r2 * (1 - a), g1 * a + g2 * (1 - a), b1 * a + b2 * (1 - a)];
}

function luminance([r, g, b]: [number, number, number]): number {
  const f = (v: number): number => {
    const s = v / 255;
    return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}

function contrastRatio(fg: string | [number, number, number], bg: string | [number, number, number]): number {
  const c1: [number, number, number] = Array.isArray(fg) ? fg : parseColor(fg).slice(0, 3) as [number, number, number];
  const c2: [number, number, number] = Array.isArray(bg) ? bg : parseColor(bg).slice(0, 3) as [number, number, number];
  const l1 = luminance(c1);
  const l2 = luminance(c2);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

function merged(base: Map<string, string>, ...layers: Array<Map<string, string>>): Map<string, string> {
  const out = new Map(base);
  for (const layer of layers) for (const [k, v] of layer) out.set(k, v);
  return out;
}

const popLight = parseTokens(blockAfter(popup, "", ":root"));
const popDark = parseTokens(blockAfter(popup, "prefers-color-scheme: dark", ":root"));
const popHcLight = parseTokens(blockAfter(popup, "", ':root[data-contrast="high"]'));
const popHcMoreLight = parseTokens(blockAfter(popup, "prefers-contrast: more", ':root:not([data-contrast="normal"])'));
const popHcDark = parseTokens(blockAfter(popup, ':root[data-contrast="high"]', ':root[data-contrast="high"]', popup.indexOf("prefers-contrast: more")));
const popHcMoreDark = parseTokens(blockAfter(popup, "(prefers-color-scheme: dark) and (prefers-contrast: more)", ':root:not([data-contrast="normal"])'));

const pageLight = parseTokens(blockAfter(PAGE_CSS, "", ":host"));
const pageDark = parseTokens(blockAfter(PAGE_CSS, "prefers-color-scheme: dark", ":host"));
const pageHcLight = parseTokens(blockAfter(PAGE_CSS, "", ':host([data-contrast="high"])'));
const pageHcMoreLight = parseTokens(blockAfter(PAGE_CSS, "prefers-contrast: more", ':host(:not([data-contrast="normal"]))'));
const pageHcDark = parseTokens(blockAfter(PAGE_CSS, ':host([data-contrast="high"])', ':host([data-contrast="high"])', PAGE_CSS.indexOf("prefers-contrast: more")));
const pageHcMoreDark = parseTokens(blockAfter(PAGE_CSS, "(prefers-color-scheme: dark) and (prefers-contrast: more)", ':host(:not([data-contrast="normal"]))'));

describe("WCAG token parity between popup.html and pageui.ts", () => {
  test("default light and dark tokens match across both stylesheets", () => {
    expect([...popLight.entries()]).toEqual([...pageLight.entries()]);
    expect([...popDark.entries()]).toEqual([...pageDark.entries()]);
    expect(popLight.get("--accent")).toBe("#047857");
    expect(popLight.get("--muted")).toBe("#475569");
    expect(popLight.get("--rev-text")).toBe("#92400e");
    expect(popLight.get("--ai")).toBe("#6d28d9");
    expect(popLight.get("--ai-text")).toBe("#6d28d9");
    expect(popDark.get("--ai-text")).toBe("#c4b5fd");
    expect(popLight.get("--danger-fill")).toBe("#b91c1c");
    expect(popLight.get("--accent-hover")).toBe("#065f46");
    expect(popDark.get("--accent-hover")).toBe("#065f46");
    expect(popLight.get("--kbd-bg")).toBe("rgba(0, 0, 0, 0.28)");
  });

  test("high-contrast light and dark tokens match across data-contrast and prefers-contrast: more", () => {
    expect(popHcLight.size).toBeGreaterThan(20);
    expect([...popHcLight.entries()]).toEqual([...pageHcLight.entries()]);
    expect([...popHcLight.entries()]).toEqual([...popHcMoreLight.entries()]);
    expect([...pageHcLight.entries()]).toEqual([...pageHcMoreLight.entries()]);

    expect(popHcDark.size).toBeGreaterThan(20);
    expect([...popHcDark.entries()]).toEqual([...pageHcDark.entries()]);
    expect([...popHcDark.entries()]).toEqual([...popHcMoreDark.entries()]);
    expect([...pageHcDark.entries()]).toEqual([...pageHcMoreDark.entries()]);
  });
});

describe("WCAG 2.2 contrast ratios", () => {
  function checkPalette(name: string, p: Map<string, string>, minText: number, minBorder?: number): void {
    const get = (k: string): string => {
      const v = p.get(k);
      if (!v) throw new Error(`${name}: missing token ${k}`);
      return v;
    };
    const pairs: Array<[string, string | [number, number, number], string | [number, number, number], number]> = [
      ["text on bg", get("--text"), get("--bg"), minText],
      ["text on surface", get("--text"), get("--surface"), minText],
      ["text on surface-card", get("--text"), get("--surface-card"), minText],
      ["text on surface-active", get("--text"), get("--surface-active"), minText],
      ["muted on bg", get("--muted"), get("--bg"), minText],
      ["muted on surface", get("--muted"), get("--surface"), minText],
      ["muted on surface-card", get("--muted"), get("--surface-card"), minText],
      ["muted on surface-active", get("--muted"), get("--surface-active"), minText],
      ["white on accent (primary button)", "#ffffff", get("--accent"), minText],
      ["white on accent-hover", "#ffffff", get("--accent-hover"), minText],
      ["white on kbd inside primary button", "#ffffff", composite(get("--kbd-bg"), get("--accent")), minText],
      ["white on ai (accent button)", "#ffffff", get("--ai"), minText],
      ["white on danger-fill (danger hover)", "#ffffff", get("--danger-fill"), minText],
      ["accent-text on ok-bg/card", get("--accent-text"), composite(get("--ok-bg"), get("--surface-card")), minText],
      ["accent-text on ok-bg/surface", get("--accent-text"), composite(get("--ok-bg"), get("--surface")), minText],
      ["rev-text on rev-bg/card", get("--rev-text"), composite(get("--rev-bg"), get("--surface-card")), minText],
      ["ai-text on ai-bg/card", get("--ai-text"), composite(get("--ai-bg"), get("--surface-card")), minText],
      ["danger-text on danger-bg/card", get("--danger-text"), composite(get("--danger-bg"), get("--surface-card")), minText],
    ];
    if (minBorder !== undefined) {
      pairs.push(
        ["border on bg", get("--border"), get("--bg"), minBorder],
        ["border on surface-card", get("--border"), get("--surface-card"), minBorder],
        ["ok-border on ok-bg", get("--ok-border"), composite(get("--ok-bg"), get("--surface-card")), minBorder],
        ["rev-border on rev-bg", get("--rev-border"), composite(get("--rev-bg"), get("--surface-card")), minBorder],
        ["ai-border on ai-bg", get("--ai-border"), composite(get("--ai-bg"), get("--surface-card")), minBorder],
        ["danger-border on danger-bg", get("--danger-border"), composite(get("--danger-bg"), get("--surface-card")), minBorder],
      );
    }
    for (const [label, fg, bg, min] of pairs) {
      const ratio = contrastRatio(fg, bg);
      expect({ palette: name, label, ratio: Number(ratio.toFixed(2)) }).toEqual(
        expect.objectContaining({ ratio: expect.any(Number) })
      );
      if (ratio < min) {
        throw new Error(`${name} / ${label}: contrast ${ratio.toFixed(2)}:1 < ${min}:1`);
      }
    }
  }

  test("default light mode meets WCAG AA (>= 4.5:1)", () => {
    checkPalette("default-light", popLight, 4.5);
  });

  test("default dark mode meets WCAG AA (>= 4.5:1)", () => {
    checkPalette("default-dark", merged(popLight, popDark), 4.5);
  });

  test("high-contrast light mode meets WCAG G174 (>= 7:1 text, >= 3:1 borders)", () => {
    checkPalette("hc-light", merged(popLight, popHcLight), 7.0, 3.0);
  });

  test("high-contrast dark mode meets WCAG G174 (>= 7:1 text, >= 3:1 borders)", () => {
    checkPalette("hc-dark", merged(popLight, popDark, popHcDark), 7.0, 3.0);
  });
});

describe("forced-colors, component fixes, and Settings toggle markup", () => {
  test("fill tokens are no longer used as foreground text colors on audited selectors", () => {
    expect(popup).not.toContain('style="color:var(--rev-dark);"');
    expect(popup).toContain("#missed-card .section-card-title {\n    color: var(--rev-text);");
    expect(popup).toContain(".q-chip.on { background: var(--ai-bg); color: var(--ai-text); }");
    expect(popup).toContain("color: var(--accent-text) !important;");
    expect(popup).toContain("background: var(--danger-fill);");
    expect(popup).toContain("background: var(--kbd-bg);");
    expect(PAGE_CSS).toContain(".badge-ai { background: var(--ai-bg); color: var(--ai-text);");
    expect(PAGE_CSS).toContain(".chip.on { background: var(--ai-bg); color: var(--ai-text); }");
    expect(PAGE_CSS).toContain("button.danger:hover:not(:disabled) { background: var(--danger-fill);");
    expect(PAGE_CSS).toContain("background: var(--kbd-bg);");
  });

  test("both stylesheets define @media (forced-colors: active) with system borders and Highlight focus rings", () => {
    for (const css of [popup, PAGE_CSS]) {
      const idx = css.indexOf("@media (forced-colors: active)");
      expect(idx).toBeGreaterThan(-1);
      const block = css.slice(idx);
      expect(block).toContain("ButtonBorder");
      expect(block).toContain("CanvasText");
      expect(block).toContain("outline: 2px solid Highlight");
    }
  });

  test("Settings tab exposes a properly labeled high-contrast toggle wired in popup.ts", () => {
    const settings = popup.slice(popup.indexOf('id="tab-settings"'));
    expect(settings).toContain('<label class="setting-title" for="high-contrast">High contrast mode</label>');
    expect(settings).toContain('<input type="checkbox" id="high-contrast"');
    expect(popupTs).toContain("HIGH_CONTRAST_KEY");
    expect(popupTs).toContain('"#high-contrast"');
  });
});

describe("high-contrast storage helpers and pageui sync", () => {
  const origChrome = (globalThis as { chrome?: unknown }).chrome;
  afterEach(() => {
    if (origChrome === undefined) delete (globalThis as { chrome?: unknown }).chrome;
    else (globalThis as { chrome?: unknown }).chrome = origChrome;
  });

  test("parseHighContrast preserves boolean and treats other values as unset (undefined)", () => {
    expect(parseHighContrast(true)).toBe(true);
    expect(parseHighContrast(false)).toBe(false);
    expect(parseHighContrast(undefined)).toBeUndefined();
    expect(parseHighContrast(null)).toBeUndefined();
    expect(parseHighContrast("high")).toBeUndefined();
    expect(parseHighContrast(1)).toBeUndefined();
  });

  test("applyContrast sets high, normal, or removes data-contrast", () => {
    const attrs = new Map<string, string>();
    const el = {
      setAttribute: (k: string, v: string) => { attrs.set(k, v); },
      removeAttribute: (k: string) => { attrs.delete(k); },
    } as unknown as Element;

    applyContrast(el, true);
    expect(attrs.get("data-contrast")).toBe("high");
    applyContrast(el, false);
    expect(attrs.get("data-contrast")).toBe("normal");
    applyContrast(el, undefined);
    expect(attrs.has("data-contrast")).toBe(false);
  });

  test("mountUi reads HIGH_CONTRAST_KEY from chrome.storage.local and reacts to live changes until destroyed", async () => {
    let listener: ((changes: Record<string, { newValue?: unknown }>, areaName: string) => void) | null = null;
    let removed = false;
    (globalThis as { chrome?: unknown }).chrome = {
      storage: {
        local: {
          get: async () => ({ [HIGH_CONTRAST_KEY]: true }),
        },
        onChanged: {
          addListener: (cb: (changes: Record<string, { newValue?: unknown }>, areaName: string) => void) => { listener = cb; },
          removeListener: (cb: unknown) => { if (cb === listener) { listener = null; removed = true; } },
        },
      },
    };

    const attrs = new Map<string, string>();
    const makeFake = (tag: string): Record<string, unknown> => {
      const node: Record<string, unknown> = {
        tagName: tag,
        isConnected: true,
        children: [] as unknown[],
        setAttribute: (k: string, v: string) => { if (tag === "div" && attrs.has("data-vani-ui") || k === "data-vani-ui") attrs.set(k, v); },
        removeAttribute: (k: string) => { if (attrs.has(k)) attrs.delete(k); },
        hasAttribute: (k: string) => attrs.has(k),
        getAttribute: (k: string) => attrs.get(k) ?? null,
        append: () => {},
        remove: () => { node.isConnected = false; },
        addEventListener: () => {},
        attachShadow: () => makeFake("#shadow-root"),
      };
      return node;
    };
    const root = makeFake("#document-root");
    const doc = {
      documentElement: root,
      body: makeFake("body"),
      defaultView: null,
      createElement: (t: string) => makeFake(t),
    } as unknown as Document;

    const ui = mountUi(doc);
    await Promise.resolve();
    expect(ui.host.getAttribute("data-contrast")).toBe("high");
    expect(listener).not.toBeNull();

    // Non-local changes are ignored
    listener!({ [HIGH_CONTRAST_KEY]: { newValue: false } }, "sync");
    expect(ui.host.getAttribute("data-contrast")).toBe("high");

    // Local change updates host immediately
    listener!({ [HIGH_CONTRAST_KEY]: { newValue: false } }, "local");
    expect(ui.host.getAttribute("data-contrast")).toBe("normal");

    // Clearing restores OS preference (attribute removed)
    listener!({ [HIGH_CONTRAST_KEY]: { newValue: undefined } }, "local");
    expect(ui.host.getAttribute("data-contrast")).toBeNull();

    ui.destroy();
    expect(removed).toBe(true);
  });
});
