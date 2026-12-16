import { describe, expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import {
  PAGE_CSS, PERSON_EVENT, PRIMARY_WEIGHT, CONTROL_WEIGHT, MAX_AVOID_CONTROLS, SCROLL_CHECK_MS, BUTTON_SELECTOR, FIELD_SELECTOR, PRIMARY_SELECTOR, WORDED_SELECTOR,
  badgeClass, boundControls, clampDockPos, computeTipPosition, createNoticeStack, decideDock, isPrimaryLabel, mountUi, notice, noticeCard, overlapOf, panel, reconcileDraggedPos, scanBars, scanControls, tooltip, boardCard,
  type AvoidControl, type AvoidInput, type Box, type PanelOptions
} from "../src/pageui";
import { DARK_TOKENS, LIGHT_TOKENS, TOKEN_END, TOKEN_START, injectHtmlTokens } from "../src/tokens";

// bun has no DOM, so this is the small slice of one that pageui.ts uses.
class FakeNode {
  attrs = new Map<string, string>();
  children: FakeNode[] = [];
  listeners = new Map<string, Array<(e: unknown) => void>>();
  parent: FakeNode | null = null;
  shadow: FakeNode | null = null;
  own = "";
  rect = { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
  activeElement: FakeNode | null = null;
  focused = 0;
  constructor(public tagName: string) {}
  getBoundingClientRect() { return this.rect; }
  focus(): void { this.focused++; }
  contains(n: FakeNode | null): boolean { return n === this || this.children.some(c => c.contains(n)); }
  /** ".cls" and "tag[attr]" parts, descendant-combined with a space. */
  querySelector(sel: string): FakeNode | null {
    const parts = sel.split(" ");
    const has = (n: FakeNode, part: string): boolean => {
      if (part.startsWith(".")) return (n.attrs.get("class") ?? "").split(" ").includes(part.slice(1));
      const m = /^([a-z]+)\[([\w-]+)\]$/.exec(part);
      return !!m && n.tagName === m[1] && n.attrs.has(m[2]!);
    };
    const find = (from: FakeNode, i: number): FakeNode | null => {
      for (const n of from.children.flatMap(c => c.walk())) if (has(n, parts[i]!)) { if (i === parts.length - 1) return n; const r = find(n, i + 1); if (r) return r; }
      return null;
    };
    return find(this, 0);
  }
  getRootNode(): FakeNode {
    let n: FakeNode = this;
    while (n.parent && n.tagName !== "#shadow-root") n = n.parent;
    return n;
  }
  querySelectorAll(sel: string): FakeNode[] {
    const tag = sel.trim().toLowerCase();
    return this.children.flatMap(c => c.walk()).filter(n => n.tagName.toLowerCase() === tag);
  }
  get isConnected(): boolean { let n: FakeNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  hasAttribute(k: string): boolean { return this.attrs.has(k); }
  closest(sel: string): FakeNode | null { let n: FakeNode | null = this; while (n) { if (sel.startsWith(".") && (n.attrs.get("class") ?? "").split(" ").includes(sel.slice(1))) return n; n = n.parent; } return null; }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  append(...nodes: FakeNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
  remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
  attachShadow(): FakeNode { this.shadow = new FakeNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
  addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
  removeEventListener(): void {}
  click(ev: object = {}): void { for (const f of this.listeners.get("click") ?? []) f(ev); }
  walk(): FakeNode[] { return [this, ...this.children.flatMap(c => c.walk())]; }
  html(): string {
    const a = [...this.attrs].map(([k, v]) => " " + k + '="' + v.replace(/&/g, "&amp;").replace(/"/g, "&quot;") + '"').join("");
    const esc = this.own.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
    return "<" + this.tagName + a + ">" + esc + this.children.map(c => c.html()).join("") + "</" + this.tagName + ">";
  }
}
function fakeDoc() {
  const root = new FakeNode("#document-root");
  const body = new FakeNode("body");
  root.append(body);
  const doc = {
    documentElement: root, body, defaultView: null,
    createElement: (t: string) => new FakeNode(t),
    createElementNS: (_ns: string, t: string) => new FakeNode(t),
    addEventListener() {}, removeEventListener() {}
  };
  return { doc: doc as unknown as Document, root };
}

const noop = (): void => {};
const opts = (over: Partial<PanelOptions> = {}): PanelOptions => ({
  name: "Vani", portal: { text: "Greenhouse", tone: "ok" }, shortcut: "Alt+F",
  onFill: noop, onSave: noop, onClear: noop, onSuggest: noop, onReview: noop, onUndo: noop, onClose: noop, ...over
});
const asNode = (e: unknown): FakeNode => e as FakeNode;

function tokens(block: string): Map<string, string> {
  const m = new Map<string, string>();
  for (const t of block.matchAll(/(--[a-z0-9-]+):\s*([^;]+);/g)) m.set(t[1]!, t[2]!.trim());
  return m;
}
function blockAfter(css: string, from: number, sel: string): string {
  const open = css.indexOf("{", css.indexOf(sel, from));
  return css.slice(open + 1, css.indexOf("}", open));
}

describe("design tokens match the popup", () => {
  const popup = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
  const dark = (css: string, sel: string): Map<string, string> => {
    const at = css.indexOf("prefers-color-scheme: dark");
    return tokens(blockAfter(css, at, sel));
  };

  test("every light token the page kit declares has the popup's value, and the kit declares them all", () => {
    const p = tokens(blockAfter(popup, 0, ":root"));
    const k = tokens(blockAfter(PAGE_CSS, 0, ":host"));
    expect(k.size).toBeGreaterThan(35);
    for (const [name, value] of k) expect({ name, value: p.get(name) }).toEqual({ name, value });
    for (const name of p.keys()) expect(k.has(name)).toBe(true);
  });

  test("every dark token has the popup's value, and the kit declares them all", () => {
    const p = dark(popup, ":root");
    const k = dark(PAGE_CSS, ":host");
    expect(k.size).toBeGreaterThan(15);
    for (const [name, value] of k) expect({ name, value: p.get(name) }).toEqual({ name, value });
    for (const name of p.keys()) expect(k.has(name)).toBe(true);
  });

  test("the rows' rules moved in from content.ts are part of PAGE_CSS and use only declared tokens", () => {
    for (const sel of [".extra {", ".u li {", ".chip.warn {", ".sjob {", ".ssave {", ".overlay > .tip {", ".rv-back {", ".rv-pdf {"]) expect(PAGE_CSS).toContain(sel);
    // The parity tests above read the :host blocks only; this one reads every var() in the whole sheet against them.
    const declared = new Set(tokens(blockAfter(PAGE_CSS, 0, ":host")).keys());
    const used = [...PAGE_CSS.matchAll(/var\((--[a-z0-9-]+)/g)].map(m => m[1]!);
    expect(used.length).toBeGreaterThan(50);
    expect(used.filter(n => !declared.has(n))).toEqual([]);
  });

  test("the kit follows the system colour scheme", () => {
    expect(PAGE_CSS).toContain("color-scheme: light dark");
  });

  test("in-page drawer interactive controls use the shared 24px --target-min token", () => {
    expect(PAGE_CSS).toContain("--target-min: 24px;");
    expect(PAGE_CSS).toMatch(/details\.card > summary\s*\{[^}]*min-height:\s*var\(--target-min\)/);
    expect(PAGE_CSS).toMatch(/a\.stitle\s*\{[^}]*min-height:\s*var\(--target-min\)/);
    expect(PAGE_CSS).toMatch(/\.ssave label\s*\{[^}]*min-height:\s*var\(--target-min\)/);
  });

  test("popup.html token block stays synced with extension/src/tokens.ts", () => {
    expect(injectHtmlTokens(popup, "popup.html")).toBe(popup);
  });

  test("every static HTML page in extension/static/ contains @vani-tokens markers and stays synced with tokens.ts", () => {
    const staticDir = join(import.meta.dir, "../static");
    const htmlFiles = readdirSync(staticDir).filter(f => f.endsWith(".html")).sort();
    expect(htmlFiles).toContain("popup.html");
    expect(htmlFiles).toContain("picker.html");
    for (const file of htmlFiles) {
      const html = readFileSync(join(staticDir, file), "utf8");
      expect(html).toContain(TOKEN_START);
      expect(html).toContain(TOKEN_END);
      expect(injectHtmlTokens(html, file)).toBe(html);
    }
  });

  test("injectHtmlTokens names the failing HTML file when markers are missing or reversed", () => {
    expect(() => injectHtmlTokens("<style></style>", "picker.html")).toThrow("picker.html is missing @vani-tokens markers");
    expect(() => injectHtmlTokens(`${TOKEN_END}\n${TOKEN_START}`, "custom.html")).toThrow("custom.html is missing @vani-tokens markers");
  });

  test("WCAG 2.2 contrast: all text pairings reach >= 4.5:1 and focus indicators reach >= 3:1 in light and dark modes", () => {
    type Rgba = [number, number, number, number];
    const parseColor = (raw: string): Rgba => {
      const c = raw.trim();
      if (c.startsWith("#")) {
        const h = c.length === 4 ? `${c[1]}${c[1]}${c[2]}${c[2]}${c[3]}${c[3]}` : c.slice(1);
        return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16), 1];
      }
      const m = /^rgba?\(\s*([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)(?:\s*,\s*([\d.]+))?\s*\)$/.exec(c);
      if (!m) throw new Error(`Unsupported color format: ${raw}`);
      return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] === undefined ? 1 : Number(m[4])];
    };
    const composite = (fg: Rgba, bg: Rgba): Rgba => {
      const a = fg[3];
      return [fg[0] * a + bg[0] * (1 - a), fg[1] * a + bg[1] * (1 - a), fg[2] * a + bg[2] * (1 - a), 1];
    };
    const luminance = (c: Rgba): number => {
      const lin = (ch: number) => {
        const s = ch / 255;
        return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
      };
      return 0.2126 * lin(c[0]) + 0.7152 * lin(c[1]) + 0.0722 * lin(c[2]);
    };
    const contrast = (fg: string, bg: string, under?: string): number => {
      const base = under ? composite(parseColor(bg), parseColor(under)) : parseColor(bg);
      const top = composite(parseColor(fg), base);
      const l1 = luminance(top);
      const l2 = luminance(base);
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    };

    const themes: Array<{ name: string; t: Record<string, string> }> = [
      { name: "light", t: { ...LIGHT_TOKENS } },
      { name: "dark", t: { ...LIGHT_TOKENS, ...DARK_TOKENS } },
    ];

    for (const { name, t } of themes) {
      const textPairings: Array<[string, string, string, string?]> = [
        ["text on bg", t["--text"]!, t["--bg"]!],
        ["text on surface", t["--text"]!, t["--surface"]!],
        ["text on surface-card", t["--text"]!, t["--surface-card"]!],
        ["muted on bg", t["--muted"]!, t["--bg"]!],
        ["muted on surface", t["--muted"]!, t["--surface"]!],
        ["muted on surface-card", t["--muted"]!, t["--surface-card"]!],
        ["muted on surface-hover", t["--muted"]!, t["--surface-hover"]!],
        ["muted on surface-active (badge-muted, th, chip)", t["--muted"]!, t["--surface-active"]!],
        ["accent-text on surface-card", t["--accent-text"]!, t["--surface-card"]!],
        ["accent-text on ok-bg over surface", t["--accent-text"]!, t["--ok-bg"]!, t["--surface"]!],
        ["accent-text on ok-bg over surface-card", t["--accent-text"]!, t["--ok-bg"]!, t["--surface-card"]!],
        ["rev-text on surface-card (#missed-card title)", t["--rev-text"]!, t["--surface-card"]!],
        ["rev-text on rev-bg over surface", t["--rev-text"]!, t["--rev-bg"]!, t["--surface"]!],
        ["rev-text on rev-bg over surface-card", t["--rev-text"]!, t["--rev-bg"]!, t["--surface-card"]!],
        ["ai-text on ai-bg over surface", t["--ai-text"]!, t["--ai-bg"]!, t["--surface"]!],
        ["ai-text on ai-bg over surface-card", t["--ai-text"]!, t["--ai-bg"]!, t["--surface-card"]!],
        ["danger-text on danger-bg over surface", t["--danger-text"]!, t["--danger-bg"]!, t["--surface"]!],
        ["danger-text on danger-bg over surface-card", t["--danger-text"]!, t["--danger-bg"]!, t["--surface-card"]!],
        ["white on accent (primary/hero-cta)", "#ffffff", t["--accent"]!],
        ["white on accent-hover (primary:hover)", "#ffffff", t["--accent-hover"]!],
        ["white on accent-active (primary:active/hero-cta:active)", "#ffffff", t["--accent-active"]!],
        ["white on ai (button.accent)", "#ffffff", t["--ai"]!],
        ["white on ai-hover (button.accent:hover)", "#ffffff", t["--ai-hover"]!],
        ["white on ai-active (button.accent:active)", "#ffffff", t["--ai-active"]!],
        ["white on danger-fill (button.danger:hover)", "#ffffff", t["--danger-fill"]!],
        ["white on danger-active (button.danger:active)", "#ffffff", t["--danger-active"]!],
        ["white on kbd-bg over accent", "#ffffff", t["--kbd-bg"]!, t["--accent"]!],
        ["white on kbd-bg over accent-hover", "#ffffff", t["--kbd-bg"]!, t["--accent-hover"]!],
        ["white on kbd-bg over accent-active", "#ffffff", t["--kbd-bg"]!, t["--accent-active"]!],
        ["toast-text on toast-bg", t["--toast-text"]!, t["--toast-bg"]!],
      ];

      for (const [label, fg, bg, under] of textPairings) {
        const ratio = contrast(fg, bg, under);
        expect({ theme: name, label, ok: ratio >= 4.5, ratio: Number(ratio.toFixed(2)) }).toEqual({
          theme: name,
          label,
          ok: true,
          ratio: Number(ratio.toFixed(2)),
        });
      }

      const focusPairings: Array<[string, string, string]> = [
        ["accent-text focus on bg", t["--accent-text"]!, t["--bg"]!],
        ["accent-text focus on surface", t["--accent-text"]!, t["--surface"]!],
        ["accent-text focus on surface-card", t["--accent-text"]!, t["--surface-card"]!],
        ["ai-text focus on bg", t["--ai-text"]!, t["--bg"]!],
        ["ai-text focus on surface", t["--ai-text"]!, t["--surface"]!],
        ["toast-bg on bg", t["--toast-bg"]!, t["--bg"]!],
        ["toast-bg on surface", t["--toast-bg"]!, t["--surface"]!],
        ["toast-bg on surface-card", t["--toast-bg"]!, t["--surface-card"]!],
        ["toast-border on bg", t["--toast-border"]!, t["--bg"]!],
        ["toast-border on surface", t["--toast-border"]!, t["--surface"]!],
        ["toast-border on surface-card", t["--toast-border"]!, t["--surface-card"]!],
      ];

      for (const [label, fg, bg] of focusPairings) {
        const ratio = contrast(fg, bg);
        expect({ theme: name, label, ok: ratio >= 3.0, ratio: Number(ratio.toFixed(2)) }).toEqual({
          theme: name,
          label,
          ok: true,
          ratio: Number(ratio.toFixed(2)),
        });
      }
    }
  });

  test("semantic text and fill tokens replace bright fill tokens across popup.html and PAGE_CSS", () => {
    expect(popup).not.toMatch(/(?<![a-z-])color:\s*var\(--(ok|danger|ai|rev-dark)\)/);
    expect(PAGE_CSS).not.toMatch(/(?<![a-z-])color:\s*var\(--(ok|danger|ai|rev-dark)\)/);
    expect(popup).toContain("background: var(--danger-fill);");
    expect(PAGE_CSS).toContain("background: var(--danger-fill);");
    expect(popup).toContain("background: var(--kbd-bg);");
    expect(PAGE_CSS).toContain("background: var(--kbd-bg);");
  });

  test("base button states use low-specificity :where() and button variants map hover/active to semantic tokens", () => {
    for (const sheet of [popup, PAGE_CSS]) {
      expect(sheet).toContain(":where(button)");
      expect(sheet).toContain(":where(button:hover:not(:disabled))");
      expect(sheet).toContain(":where(button:active:not(:disabled))");
      expect(sheet).toContain("button.primary:active:not(:disabled)");
      expect(sheet).toContain("background: var(--accent-active);");
      expect(sheet).toContain("button.accent:hover:not(:disabled)");
      expect(sheet).toContain("background: var(--ai-hover);");
      expect(sheet).toContain("button.accent:active:not(:disabled)");
      expect(sheet).toContain("background: var(--ai-active);");
      expect(sheet).toContain("button.danger:active:not(:disabled)");
      expect(sheet).toContain("background: var(--danger-active);");
    }
    expect(popup).toContain(".hero-cta:active:not(:disabled)");
  });

  test("toast and relevance bar fills use semantic tokens without hardcoded hex colors", () => {
    const toastRule = /\.toast\s*\{([^}]*)\}/.exec(popup);
    expect(toastRule).not.toBeNull();
    expect(toastRule![1]).toContain("background: var(--toast-bg);");
    expect(toastRule![1]).toContain("color: var(--toast-text);");
    expect(toastRule![1]).toContain("border: 1px solid var(--toast-border);");
    expect(toastRule![1]).not.toMatch(/#[0-9a-f]{3,6}/i);

    const fillOkRule = /\.rel-bar-fill\.fill-ok\s*\{([^}]*)\}/.exec(popup);
    expect(fillOkRule).not.toBeNull();
    expect(fillOkRule![1]).toContain("var(--ok)");
    expect(fillOkRule![1]).toContain("var(--ok-dark)");
    expect(fillOkRule![1]).not.toMatch(/#[0-9a-f]{3,6}/i);

    const fillRevRule = /\.rel-bar-fill\.fill-rev\s*\{([^}]*)\}/.exec(popup);
    expect(fillRevRule).not.toBeNull();
    expect(fillRevRule![1]).toContain("var(--rev)");
    expect(fillRevRule![1]).toContain("var(--rev-dark)");
    expect(fillRevRule![1]).not.toMatch(/#[0-9a-f]{3,6}/i);
  });
});

describe("source hygiene", () => {
  test("PAGE_CSS and the module source are ASCII only", () => {
    const src = readFileSync(join(import.meta.dir, "../src/pageui.ts"), "utf8");
    const tok = readFileSync(join(import.meta.dir, "../src/tokens.ts"), "utf8");
    expect(/[^\x00-\x7f]/.test(PAGE_CSS)).toBe(false);
    expect(/[^\x00-\x7f]/.test(src)).toBe(false);
    expect(/[^\x00-\x7f]/.test(tok)).toBe(false);
  });

  test("no web accessible resource is referenced", () => {
    expect(PAGE_CSS).not.toMatch(/url\(|@import|chrome-extension:|moz-extension:/);
  });
});

describe("mountUi", () => {
  test("one host, one closed shadow root, three layers; destroy removes it", () => {
    const { doc, root } = fakeDoc();
    const ui = mountUi(doc);
    expect(root.children.filter(c => c.attrs.has("data-vani-ui")).length).toBe(1);
    expect(asNode(ui.host).shadow).toBe(asNode(ui.root));
    expect(asNode(ui.dock).isConnected).toBe(true);
    expect(asNode(ui.notices).isConnected).toBe(true);
    expect(asNode(ui.overlay).isConnected).toBe(true);
    expect(mountUi(doc)).toBe(ui);
    expect(root.children.filter(c => c.attrs.has("data-vani-ui")).length).toBe(1);
    ui.destroy();
    expect(asNode(ui.host).isConnected).toBe(false);
    expect(root.children.filter(c => c.attrs.has("data-vani-ui")).length).toBe(0);
    const again = mountUi(doc);
    expect(again).not.toBe(ui);
    expect(root.children.filter(c => c.attrs.has("data-vani-ui")).length).toBe(1);
  });

  test("the notice layer works with no panel", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc);
    let clicked = 0;
    ui.notices.append(notice(doc, "Applied to Acme?", { label: "Yes", onClick: () => { clicked++; } }, { label: "No", onClick: noop }));
    expect(asNode(ui.dock).children.length).toBe(0);
    const n = asNode(ui.notices).children[0]!;
    expect(n.getAttribute("role")).toBeNull();
    expect(asNode(ui.live).getAttribute("role")).toBe("status");
    expect(asNode(ui.live).getAttribute("aria-live")).toBe("polite");
    n.walk().find(x => x.tagName === "button" && x.textContent === "Yes")!.click();
    expect(clicked).toBe(1);
  });

  test("the remembered position is applied, clamped and sanitised", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc, { getPos: () => ({ right: 40, bottom: Number.NaN }) });
    const rules = asNode(ui.root).children[1]!.textContent;
    expect(rules).toContain("right: 40px");
    expect(rules).toContain("bottom: 16px");
    ui.placeTip(-5, 1e9);
    expect(asNode(ui.root).children[1]!.textContent).toContain(".tip { left: 0px; top: 20000px; }");
  });
});

describe("builders", () => {
  const { doc } = fakeDoc();
  const all = (): FakeNode[] => [
    asNode(panel(doc, opts({ board: { onScrape: noop, onStop: noop } })).el),
    asNode(notice(doc, "hello", { label: "Go", onClick: noop }, { label: "Later", onClick: noop })),
    asNode(tooltip(doc, "Name", "Fills your name")),
    asNode(boardCard(doc, { onScrape: noop, onStop: noop }).el)
  ];

  test("no inline style attribute and no emoji anywhere", () => {
    for (const root of all()) {
      expect(root.html()).not.toContain("style=");
      expect(/[^\x00-\x7f]/.test(root.html())).toBe(false);
    }
  });

  test("every button has an accessible name; svg icons are hidden from assistive tech", () => {
    for (const root of all()) {
      for (const n of root.walk().filter(x => x.tagName === "button")) {
        const name = n.getAttribute("aria-label") ?? n.textContent;
        expect(name.trim().length).toBeGreaterThan(0);
        expect(n.getAttribute("type")).toBe("button");
      }
      for (const s of root.walk().filter(x => x.tagName === "svg")) expect(s.getAttribute("aria-hidden")).toBe("true");
    }
  });

  test("panel: status region is separate from the title, with Fill, Save, Clear, Suggest, Review, Undo", () => {
    const calls: string[] = [];
    const p = panel(doc, opts({
      onFill: () => calls.push("fill"), onSave: () => calls.push("save"), onClear: () => calls.push("clear"),
      onSuggest: () => calls.push("suggest"), onReview: () => calls.push("review"), onUndo: () => calls.push("undo"), onClose: () => calls.push("close"),
      isTrusted: () => true, // Fill and Undo run for a person's click only (the next test); this one is about the layout
    }));
    const root = asNode(p.el);
    const status = root.walk().find(n => n.getAttribute("role") === "status")!;
    expect(status).toBeDefined();
    const title = root.walk().find(n => n.getAttribute("class") === "card-title")!;
    p.setStatus("Filled 7 of 9", "2 need you");
    expect(title.textContent).toBe("Vani");
    expect(status.textContent).toContain("Filled 7 of 9");
    expect(status.textContent).toContain("2 need you");
    expect(root.getAttribute("role")).toBe("region");
    expect(root.getAttribute("aria-label")).toBe("Vani");
    expect(asNode(p.fill).getAttribute("aria-label")).toBeNull();
    expect(asNode(p.fill).getAttribute("aria-keyshortcuts")).toBe("Alt+Shift+F");
    expect(asNode(p.fill).getAttribute("title")).toBe("Fill this form (Alt+F)");
    const kbd = asNode(p.fill).walk().find(n => n.getAttribute("class") === "kbd")!;
    expect(kbd).toBeDefined();
    expect(kbd.getAttribute("aria-hidden")).toBe("true");
    expect(kbd.textContent).toBe("Alt+F");
    expect(asNode(p.move).getAttribute("aria-label")).toBe("Move panel");
    expect(asNode(p.suggest).getAttribute("class")).toContain("accent");
    expect(asNode(p.review).getAttribute("class")).not.toContain("accent");
    expect(asNode(p.minimize).getAttribute("aria-label")).toBe("Minimise");
    expect(asNode(p.close).getAttribute("aria-label")).toBe("Close");
    expect(asNode(p.undo).attrs.has("hidden")).toBe(true);
    p.setUndo(true);
    expect(asNode(p.undo).attrs.has("hidden")).toBe(false);
    for (const b of [p.fill, p.save, p.clear, p.suggest, p.review, p.undo, p.close]) asNode(b).click();
    expect(calls).toEqual(["fill", "save", "clear", "suggest", "review", "undo", "close"]);
  });

  test("panel: Fill and Undo run for a click the browser made for a person, and not for one a page scripted", () => {
    const calls: string[] = [];
    const p = panel(doc, opts({ onFill: () => calls.push("fill"), onUndo: () => calls.push("undo"), onSave: () => calls.push("save") }));
    // The browser's own isTrusted is the default check: a scripted click carries false, and an event with no such field is not trusted either.
    for (const b of [p.fill, p.undo, p.save]) { asNode(b).click({ isTrusted: false }); asNode(b).click(); asNode(b).click({ isTrusted: "true" }); }
    expect(calls).toEqual(["save", "save", "save"]);
    calls.length = 0;
    for (const b of [p.fill, p.undo]) asNode(b).click({ isTrusted: true });
    expect(calls).toEqual(["fill", "undo"]);
  });

  test("noticeCard: a button marked trusted (the resume offer's) runs for a person's click only; others for any click", () => {
    const calls: string[] = [];
    const card = asNode(noticeCard(doc, "Attach a resume?", [
      { label: "Attach", onClick: () => calls.push("attach"), trusted: true },
      { label: "Dismiss", onClick: () => calls.push("dismiss") },
    ]));
    const [attach, dismiss] = card.walk().filter(n => n.tagName === "button");
    for (const b of [attach!, dismiss!]) { b.click({ isTrusted: false }); b.click(); }
    expect(calls).toEqual(["dismiss", "dismiss"]);
    calls.length = 0;
    attach!.click({ isTrusted: true });
    expect(calls).toEqual(["attach"]);
  });

  test("panel: minimise toggles and reports; busy disables the actions", () => {
    const seen: boolean[] = [];
    const p = panel(doc, opts({ onMinimize: m => seen.push(m) }));
    asNode(p.minimize).click();
    expect(asNode(p.el).attrs.has("data-min")).toBe(true);
    expect(asNode(p.minimize).getAttribute("aria-label")).toBe("Expand");
    asNode(p.minimize).click();
    expect(asNode(p.el).attrs.has("data-min")).toBe(false);
    expect(seen).toEqual([true, false]);
    p.setBusy(true);
    expect(asNode(p.fill).attrs.has("disabled")).toBe(true);
    p.setBusy(false);
    expect(asNode(p.fill).attrs.has("disabled")).toBe(false);
  });

  test("panel without a board has none; the board card swaps Scrape and Stop", () => {
    expect(panel(doc, opts()).board).toBeNull();
    const b = panel(doc, opts({ board: { onScrape: noop, onStop: noop } })).board!;
    expect(asNode(b.stop).attrs.has("hidden")).toBe(true);
    b.setRunning(true);
    expect(asNode(b.scrape).attrs.has("hidden")).toBe(true);
    expect(asNode(b.stop).attrs.has("hidden")).toBe(false);
    b.setText("12 jobs");
    expect(asNode(b.el).textContent).toContain("12 jobs");
  });

  test("panel landmark uses clipped name or falls back to Vani; Fill without shortcut omits kbd and aria-keyshortcuts", () => {
    const named = asNode(panel(doc, opts({ name: "  Custom Assistant  ", shortcut: "" })).el);
    expect(named.getAttribute("role")).toBe("region");
    expect(named.getAttribute("aria-label")).toBe("Custom Assistant");
    const blank = asNode(panel(doc, opts({ name: "   " })).el);
    expect(blank.getAttribute("role")).toBe("region");
    expect(blank.getAttribute("aria-label")).toBe("Vani");
    const noShortcut = panel(doc, opts({ shortcut: "" }));
    expect(asNode(noShortcut.fill).getAttribute("aria-label")).toBeNull();
    expect(asNode(noShortcut.fill).getAttribute("aria-keyshortcuts")).toBeNull();
    expect(asNode(noShortcut.fill).getAttribute("title")).toBe("Fill this form");
    expect(asNode(noShortcut.fill).walk().find(n => n.getAttribute("class") === "kbd")).toBeUndefined();
  });
});

describe("page text is text", () => {
  const { doc } = fakeDoc();
  const evil = '<script>alert(1)</script><img src=x onerror="x()">';

  test("markup in page text is rendered as text, in every builder", () => {
    const els = [
      notice(doc, evil, { label: evil, onClick: noop }),
      tooltip(doc, evil, evil),
      panel(doc, opts({ name: evil, portal: { text: evil } })).el
    ];
    for (const el of els) {
      const n = asNode(el);
      expect(n.walk().some(x => x.tagName === "script" || x.tagName === "img")).toBe(false);
      expect(n.html()).not.toContain("<script");
      expect(n.html()).not.toContain("<img");
      expect(n.textContent).toContain("<script>");
    }
  });

  test("text is bounded and control characters are dropped", () => {
    const n = asNode(notice(doc, "a\u0000b\n" + "x".repeat(5000)));
    expect(n.textContent.length).toBeLessThanOrEqual(401);
    expect(n.textContent).not.toContain("\u0000");
  });

  test("an unknown badge tone falls back to muted", () => {
    const p = panel(doc, opts({ portal: { text: "X", tone: "bogus" as never } }));
    expect(asNode(p.el).html()).toContain("badge badge-muted");
  });
});

describe("keeping clear of the page's controls (decideDock)", () => {
  const box = (left: number, top: number, w: number, h: number): Box => ({ left, top, right: left + w, bottom: top + h });
  const ctl = (b: Box, weight = CONTROL_WEIGHT): AvoidControl => ({ box: b, weight });
  // A 1280x800 viewport, the dock 380 wide and 200 tall; its default corner covers x 884..1264, y 584..784.
  const base = (over: Partial<AvoidInput> = {}): AvoidInput => ({
    viewport: { width: 1280, height: 800 }, size: { width: 380, height: 200 }, stackWidth: 380,
    controls: [], bars: [], current: null, dragged: null, ...over
  });
  const placed = (d: ReturnType<typeof decideDock>) => { if (d.action !== "place") throw new Error("expected place, got " + d.action); return d.placement; };
  const nextButton = box(1100, 600, 120, 40);

  test("with nothing on the page the dock stays in the default corner", () => {
    expect(placed(decideDock(base()))).toEqual({ corner: "br", side: "right", right: 16, bottom: 16 });
  });

  test("a sticky footer with Next at the bottom right: the dock sits just above the footer, on the right", () => {
    const footer = box(0, 740, 1280, 60);
    const next = box(1100, 750, 120, 40);
    const p = placed(decideDock(base({ bars: [footer], controls: [ctl(next, PRIMARY_WEIGHT), ctl(box(900, 750, 100, 40))] })));
    expect(p).toMatchObject({ corner: "br", side: "right", right: 16, bottom: 16 + 60 });
  });

  test("a control in the default corner moves the dock to the corner that covers least, the default winning ties", () => {
    const p = placed(decideDock(base({ controls: [ctl(nextButton, PRIMARY_WEIGHT)] })));
    expect(p.corner).toBe("bl");
    expect(p).toMatchObject({ side: "left", right: 1280 - 380 - 16, bottom: 16 });
  });

  test("a primary action weighs more than a field: the dock covers the field", () => {
    const field = ctl(box(900, 600, 300, 40));
    // the default corner covers the field; every other corner covers a primary action or two fields
    const others = [ctl(box(30, 600, 120, 40), PRIMARY_WEIGHT), ctl(box(900, 40, 120, 40), PRIMARY_WEIGHT), ctl(box(30, 40, 120, 40), PRIMARY_WEIGHT)];
    expect(placed(decideDock(base({ controls: [field, ...others] }))).corner).toBe("br");
  });

  test("it stays in the current corner, whatever the fields and buttons in it: only a primary action moves it (no hopping while scrolling)", () => {
    // (Was: moved when another corner covered clearly less of fields and buttons. Review B11: fields alone never move the dock.)
    const each = [ctl(box(30, 700, 60, 30)), ctl(box(1100, 700, 60, 30)), ctl(box(1100, 40, 60, 30)), ctl(box(30, 40, 60, 30))];
    expect(placed(decideDock(base({ controls: each, current: "bl" }))).corner).toBe("bl");
    expect(placed(decideDock(base({ controls: each, current: null }))).corner).toBe("br");
    const crowded = [ctl(box(40, 600, 100, 30)), ctl(box(40, 650, 100, 30)), ctl(box(40, 700, 100, 30))];
    expect(placed(decideDock(base({ controls: [...each, ...crowded], current: "bl" }))).corner).toBe("bl");
    // a primary action under the current corner is what moves it, to the corner that covers least of the rest
    const moved = placed(decideDock(base({ controls: [...each, ...crowded, ctl(box(40, 650, 100, 30), PRIMARY_WEIGHT)], current: "bl" })));
    expect(moved.corner).toBe("br");
  });

  test("the top corners are offset past a bar on the top edge", () => {
    const header = box(0, 0, 1280, 64);
    const blocked = [ctl(box(900, 600, 300, 100), PRIMARY_WEIGHT), ctl(box(20, 600, 300, 100), PRIMARY_WEIGHT)];
    const p = placed(decideDock(base({ bars: [header], controls: blocked })));
    expect(p.corner).toBe("tr");
    expect(p.bottom).toBe(800 - 200 - 16 - 64);
  });

  test("controls everywhere, primary ones in every corner: the panel is folded", () => {
    const corners = [box(900, 600, 300, 100), box(20, 600, 300, 100), box(900, 40, 300, 100), box(20, 40, 300, 100)];
    expect(decideDock(base({ controls: corners.map(b => ctl(b, PRIMARY_WEIGHT)) })).action).toBe("yield");
  });

  test("controls everywhere that are not primary: the dock stays in its corner and does not fold", () => {
    const corners = [box(900, 600, 300, 100), box(20, 600, 300, 100), box(900, 40, 300, 100), box(20, 40, 300, 100)];
    expect(placed(decideDock(base({ controls: corners.map(b => ctl(b)) }))).corner).toBe("br");
  });

  test("a dragged position is never moved: it is kept, or the panel is folded when it covers a primary action", () => {
    const dragged = { right: 100, bottom: 100, side: "right" as const };   // covers x 800..1180, y 500..700
    expect(decideDock(base({ dragged })).action).toBe("clear");
    expect(decideDock(base({ dragged, controls: [ctl(box(900, 600, 120, 40), PRIMARY_WEIGHT)] })).action).toBe("yield");
    expect(decideDock(base({ dragged, controls: [ctl(box(900, 600, 120, 40))] })).action).toBe("clear");
    // the same primary action somewhere else does not matter
    expect(decideDock(base({ dragged, controls: [ctl(box(1100, 750, 120, 40), PRIMARY_WEIGHT)] })).action).toBe("clear");
    // a dragged dock on the left is measured from the left of the stack
    const left = { right: 1280 - 380 - 20, bottom: 100, side: "left" as const };
    expect(decideDock(base({ dragged: left, controls: [ctl(box(40, 600, 120, 40), PRIMARY_WEIGHT)] })).action).toBe("yield");
    expect(decideDock(base({ dragged: left, controls: [ctl(box(900, 600, 120, 40), PRIMARY_WEIGHT)] })).action).toBe("clear");
  });

  test("a backdrop is not a control: an element covering most of the viewport is ignored, whatever its label", () => {
    // (Was: a sliver of a huge primary was "not covering it" by share. Any overlap of a real primary now counts, B9b, so size decides.)
    const page = ctl(box(0, 0, 1280, 800), PRIMARY_WEIGHT);
    expect(decideDock(base({ controls: [page], dragged: { right: 16, bottom: 16, side: "right" } })).action).toBe("clear");
    expect(placed(decideDock(base({ controls: [page] }))).corner).toBe("br");
  });

  test("a folded panel is smaller, so it can clear a control the open one covered", () => {
    const c = [ctl(box(1100, 740, 120, 40), PRIMARY_WEIGHT)];
    expect(decideDock(base({ controls: c, size: { width: 380, height: 200 } })).action).toBe("place");
    // an open panel that cannot move anywhere clear still folds
    const all = [box(900, 600, 300, 100), box(20, 600, 300, 100), box(900, 40, 300, 100), box(20, 40, 300, 100)].map(b => ctl(b, PRIMARY_WEIGHT));
    expect(decideDock(base({ controls: all })).action).toBe("yield");
    expect(decideDock(base({ controls: all, size: { width: 120, height: 40 } })).action).toBe("place");
  });

  test("bars: a narrow fixed element, a tall one, or one off the edge is a control, not a bar", () => {
    const wide = placed(decideDock(base({ bars: [box(0, 740, 1280, 60)] })));
    expect(wide.bottom).toBe(76);
    expect(placed(decideDock(base({ bars: [box(900, 740, 300, 60)] }))).bottom).toBe(16);        // a chat bubble's strip
    expect(placed(decideDock(base({ bars: [box(0, 300, 1280, 500)] }))).bottom).toBe(16);        // a backdrop covering most of the page
    expect(placed(decideDock(base({ bars: [box(0, 500, 1280, 100)] }))).bottom).toBe(16);        // not on the edge
  });

  test("adversarial rectangles and weights are ignored, never thrown on", () => {
    const bad: AvoidControl[] = [
      { box: { left: Number.NaN, top: 0, right: 10, bottom: 10 }, weight: PRIMARY_WEIGHT },
      { box: { left: 10, top: 10, right: 10, bottom: 30 }, weight: PRIMARY_WEIGHT },          // zero width
      { box: { left: 30, top: 30, right: 10, bottom: 10 }, weight: PRIMARY_WEIGHT },          // negative
      { box: box(900, 600, 300, 100), weight: Number.NaN },
      { box: box(900, 600, 300, 100), weight: -5 },
      { box: { left: 0, top: 0, right: Infinity, bottom: 10 }, weight: PRIMARY_WEIGHT },
      undefined as unknown as AvoidControl,
      { box: undefined as unknown as Box, weight: 1 }
    ];
    expect(boundControls(bad)).toEqual([]);
    expect(placed(decideDock(base({ controls: bad, bars: [{ left: Number.NaN, top: 0, right: 1, bottom: 1 }] })))).toMatchObject({ corner: "br", bottom: 16 });
  });

  test("an unusable viewport or size decides nothing", () => {
    for (const v of [{ width: 0, height: 800 }, { width: 1280, height: -1 }, { width: Number.NaN, height: 800 }]) expect(decideDock(base({ viewport: v })).action).toBe("keep");
    for (const s of [{ width: 0, height: 10 }, { width: 10, height: Number.NaN }]) expect(decideDock(base({ size: s })).action).toBe("keep");
    expect(decideDock(base({ dragged: { right: Number.NaN, bottom: 1, side: "right" } })).action).toBe("keep");
    expect(decideDock(base({ controls: undefined as unknown as AvoidControl[] })).action).toBe("place");
  });

  test("a viewport smaller than the stack never puts it off-screen", () => {
    for (const current of [null, "br", "bl", "tr", "tl"] as const) {
      const d = decideDock(base({ viewport: { width: 300, height: 120 }, stackWidth: 380, size: { width: 380, height: 200 }, current, bars: [box(0, 60, 300, 60)] }));
      const p = placed(d);
      expect(p.right).toBeGreaterThanOrEqual(0);
      expect(p.bottom).toBeGreaterThanOrEqual(0);
      expect(p.right).toBeLessThanOrEqual(Math.max(0, 300 - 380));
      expect(p.bottom).toBeLessThanOrEqual(Math.max(0, 120 - 200));
    }
  });

  test("beyond the bound, the heaviest controls are the ones kept: a primary action last of 5000 is still weighed", () => {
    const many: AvoidControl[] = Array.from({ length: 5000 }, (_, i) => ctl(box(i % 800, 10, 20, 20)));   // all along the top
    many.push(ctl(box(1100, 600, 120, 40), PRIMARY_WEIGHT));
    expect(boundControls(many)).toHaveLength(MAX_AVOID_CONTROLS);
    expect(boundControls(many)[0]!.weight).toBe(PRIMARY_WEIGHT);
    expect(placed(decideDock(base({ controls: many }))).corner).not.toBe("br");
  });

  test("an absurd control count is cut before it is sorted", () => {
    const huge: AvoidControl[] = Array.from({ length: 200000 }, (_, i) => ctl(box(i % 1000, 5, 4, 4)));
    const t0 = Date.now();
    expect(boundControls(huge).length).toBe(MAX_AVOID_CONTROLS);
    expect(Date.now() - t0).toBeLessThan(1000);
  });

  test("the wording of a primary action", () => {
    for (const t of ["Next", "Save and Continue", "Save & Continue", "Continue", "Submit Application", "Review", "Apply now", "Finish"]) expect(isPrimaryLabel(t)).toBe(true);
    for (const t of ["Back", "Cancel", "Add another", "Upload", "Nextdoor", ""]) expect(isPrimaryLabel(t)).toBe(false);
    expect(isPrimaryLabel("Go", "submit")).toBe(true);
    expect(isPrimaryLabel("Go", "button", "bottom-navigation-next-button")).toBe(true);
    expect(isPrimaryLabel("Go", "button", "pageFooter")).toBe(true);
    expect(isPrimaryLabel("x".repeat(100000))).toBe(false);
  });
});

describe("the compact pill and the person's keys", () => {
  test("the stylesheet folds a minimised or yielded panel to its header, aligned to the dock's edge, and animates the corner moves", () => {
    expect(PAGE_CSS).toContain(".dock > .panel[data-min], .stack[data-yield] .dock > .panel { width: auto; max-width: 100%; }");
    expect(PAGE_CSS).toContain(".stack[data-yield] .extra, .stack[data-yield] .panel .body { display: none; }");
    expect(PAGE_CSS).toContain('.stack[data-side="left"] .dock { align-items: flex-start; }');
    expect(PAGE_CSS).toContain(".stack[data-drag] { transition: none; }");
    expect(PAGE_CSS).toMatch(/@media \(prefers-reduced-motion: reduce\) \{[^}]*\.stack \{ transition: none; \}/);
    expect(/[^\x00-\x7f]/.test(PAGE_CSS)).toBe(false);
  });

  test("Escape inside the panel minimises it, once, and only for a trusted keypress", () => {
    const { doc } = fakeDoc();
    const seen: boolean[] = [];
    const p = panel(doc, opts({ onMinimize: m => { seen.push(m); } }));
    const key = (ev: object): void => { for (const f of asNode(p.el).listeners.get("keydown") ?? []) f(ev); };
    key({ key: "Escape", isTrusted: false });
    key({ key: "a", isTrusted: true });
    expect(seen).toEqual([]);
    expect(asNode(p.el).attrs.has("data-min")).toBe(false);
    key({ key: "Escape", isTrusted: true, stopPropagation: noop });
    expect(seen).toEqual([true]);
    expect(asNode(p.el).attrs.has("data-min")).toBe(true);
    key({ key: "Escape", isTrusted: true, stopPropagation: noop });
    expect(seen).toEqual([true]);
  });

  test("Escape in the panel is the panel's: it does not reach the page, and focus goes to the expand button, not the page's body", () => {
    const { doc } = fakeDoc();
    const p = panel(doc, opts());
    const key = (ev: object): void => { for (const f of asNode(p.el).listeners.get("keydown") ?? []) f(ev); };
    let stopped = 0;
    key({ key: "Escape", isTrusted: true, stopPropagation: () => { stopped++; } });
    expect(stopped).toBe(1);
    expect(asNode(p.minimize).focused).toBe(1);
    // a keypress the panel does not act on (not Escape, not trusted, already minimised) is left to the page
    key({ key: "a", isTrusted: true, stopPropagation: () => { stopped++; } });
    key({ key: "Escape", isTrusted: false, stopPropagation: () => { stopped++; } });
    key({ key: "Escape", isTrusted: true, stopPropagation: () => { stopped++; } });
    expect(stopped).toBe(1);
    expect(asNode(p.minimize).focused).toBe(1);
  });

  test("the kit adds no Escape handler of its own: a key in a notice or the dock never closes a draft, a list or a notice", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc);
    const p = panel(doc, opts());
    ui.dock.append(p.el);
    const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
    expect(stack.listeners.get("keydown") ?? []).toEqual([]);
    expect((asNode(p.el).listeners.get("keydown") ?? []).length).toBe(1);
  });

  test("while the kit has folded the panel, its button expands it without touching the remembered minimised state", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc);
    const seen: boolean[] = [];
    const p = panel(doc, opts({ onMinimize: m => { seen.push(m); } }));
    ui.dock.append(p.el);
    const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
    stack.setAttribute("data-yield", "");
    let persons = 0;
    stack.addEventListener(PERSON_EVENT, () => { persons++; });
    // the fake has no event bubbling: deliver what the panel dispatches to the stack
    (asNode(p.el) as FakeNode & { dispatchEvent?: (e: { type: string }) => void }).dispatchEvent = (e: { type: string }) => { for (const f of stack.listeners.get(e.type) ?? []) f(e); };
    p.minimize.click();
    expect(persons).toBe(1);
    expect(seen).toEqual([]);
    expect(asNode(p.el).attrs.has("data-min")).toBe(false);
    // without the fold, the same click minimises as it always did
    stack.removeAttribute("data-yield");
    p.minimize.click();
    expect(seen).toEqual([true]);
    expect(asNode(p.el).attrs.has("data-min")).toBe(true);
  });
});


describe("the dock against the live Workday footer (geometry read on the owner's page, 1319x913)", () => {
  // Read live: viewport 1319x913; div[data-automation-id=pageFooter] position:sticky, rect top 616 bottom 697 left 148 right 1172;
  // Back at top 633 left 882, Save and Continue at top 633 left 994. The buttons' sizes below are this test's own (100x40, 166x40).
  const footer: Box = { left: 148, top: 616, right: 1172, bottom: 697 };
  const back: Box = { left: 882, top: 633, right: 982, bottom: 673 };
  const next: Box = { left: 994, top: 633, right: 1160, bottom: 673 };
  const input = (over: Partial<AvoidInput> = {}): AvoidInput => ({
    viewport: { width: 1319, height: 913 }, size: { width: 380, height: 260 }, stackWidth: 380,
    controls: [{ box: back, weight: PRIMARY_WEIGHT }, { box: next, weight: PRIMARY_WEIGHT }], bars: [footer], current: null, dragged: null, ...over
  });
  const covers = (d: ReturnType<typeof decideDock>, b: Box, size = { width: 380, height: 260 }): boolean => {
    if (d.action !== "place") throw new Error("expected place, got " + d.action);
    const p = d.placement;
    const left = p.side === "right" ? 1319 - p.right - size.width : 1319 - p.right - 380;
    const top = 913 - p.bottom - size.height;
    return Math.min(left + size.width, b.right) - Math.max(left, b.left) > 1 && Math.min(top + size.height, b.bottom) - Math.max(top, b.top) > 1;
  };

  test("the sticky footer in the middle of the viewport is no bar: the dock is not lifted past it, and covers neither button", () => {
    const d = decideDock(input());
    expect(covers(d, next)).toBe(false);
    expect(covers(d, back)).toBe(false);
    if (d.action === "place") expect(d.placement.bottom).toBeLessThan(216); // 913 - 697: a bar lift would put the dock above the footer's top
  });

  test("whichever corner the dock is in, it leaves for one that covers neither button", () => {
    for (const current of [null, "br", "bl", "tr", "tl"] as const) {
      const d = decideDock(input({ current }));
      expect(covers(d, next)).toBe(false);
      expect(covers(d, back)).toBe(false);
    }
  });

  test("dragged over Back or Next the answer is to fold; dragged clear of both it is left alone", () => {
    expect(decideDock(input({ dragged: { right: 16, bottom: 16, side: "right" } })).action).toBe("yield");
    expect(decideDock(input({ dragged: { right: 600, bottom: 16, side: "right" } })).action).toBe("clear");
  });
});

describe("a primary action is covered by any overlap, and decides the move by itself", () => {
  const box = (left: number, top: number, w: number, h: number): Box => ({ left, top, right: left + w, bottom: top + h });
  const ctl = (b: Box, weight = CONTROL_WEIGHT): AvoidControl => ({ box: b, weight });
  const base = (over: Partial<AvoidInput> = {}): AvoidInput => ({
    viewport: { width: 1280, height: 800 }, size: { width: 380, height: 200 }, stackWidth: 380, controls: [], bars: [], current: null, dragged: null, ...over
  });

  test("a few pixels of Next under the dock count (3 px of a 40 px button), 1 px of rounding does not", () => {
    // the dock's default corner covers y 584..784
    expect(overlapOf(box(884, 584, 380, 200), [ctl(box(1100, 781, 120, 40), PRIMARY_WEIGHT)]).primary).toBeGreaterThan(0);
    expect(overlapOf(box(884, 584, 380, 200), [ctl(box(1100, 783, 120, 40), PRIMARY_WEIGHT)]).primary).toBe(0);
    const d = decideDock(base({ controls: [ctl(box(1100, 781, 120, 40), PRIMARY_WEIGHT)] }));
    expect(d.action === "place" && d.placement.corner).not.toBe("br");
    const rounding = decideDock(base({ controls: [ctl(box(1100, 783, 120, 40), PRIMARY_WEIGHT)] }));
    expect(rounding.action === "place" && rounding.placement.corner).toBe("br");
    expect(decideDock(base({ controls: [ctl(box(1100, 781, 120, 40), PRIMARY_WEIGHT)], dragged: { right: 16, bottom: 16, side: "right" } })).action).toBe("yield");
  });

  test("primary overlap is decided first, everything else only breaks ties: the dock moves to a corner clear of primary actions even when it covers more fields there", () => {
    const fields = Array.from({ length: 10 }, (_, i) => ctl(box(20 + (i % 2) * 120, 590 + Math.floor(i / 2) * 36, 110, 30)));   // all in the bottom left
    const controls = [
      ctl(box(1100, 600, 120, 40), PRIMARY_WEIGHT),   // bottom right: full cover
      ctl(box(1100, 200, 120, 40), PRIMARY_WEIGHT),   // top right: 16 of 40 px covered
      ctl(box(30, 20, 120, 40), PRIMARY_WEIGHT),      // top left: full cover
      ...fields,
    ];
    const d = decideDock(base({ controls }));
    expect(d.action === "place" && d.placement.corner).toBe("bl");
  });

  test("when every corner covers a primary action the least covered one is the fold's place, and the pill (smaller) can be clear where the panel was not", () => {
    const controls = [ctl(box(1150, 750, 100, 30), PRIMARY_WEIGHT), ctl(box(30, 600, 120, 40), PRIMARY_WEIGHT), ctl(box(900, 40, 120, 40), PRIMARY_WEIGHT), ctl(box(30, 40, 120, 40), PRIMARY_WEIGHT)];
    expect(decideDock(base({ controls })).action).toBe("yield");
    const pill = decideDock(base({ controls, size: { width: 120, height: 40 }, current: "br" }));
    expect(pill.action === "place" && pill.placement.corner).toBe("bl");
  });
});

// A page the kit can run against under bun: the fake nodes of the top of this file, plus the slice of the window it uses and a
// clock that is advanced by hand. Rectangles and elements are the test's own; the real layout twin is test/dockavoid.html.
class PageEl {
  attrs: Record<string, string> = {};
  constructor(public tagName: string, public text: string, public rect: { left: number; top: number; right: number; bottom: number; width: number; height: number }, attrs: Record<string, string> = {}) { this.attrs = attrs; }
  get textContent(): string { return this.text; }
  getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
  getBoundingClientRect() { return this.rect; }
}
const rectAt = (left: number, top: number, w: number, h: number) => ({ left, top, right: left + w, bottom: top + h, width: w, height: h });
const btn = (text: string, left: number, top: number, w = 120, h = 40, tag = "BUTTON", attrs: Record<string, string> = {}): PageEl => new PageEl(tag, text, rectAt(left, top, w, h), attrs);

function livePage(vw = 1280, vh = 800) {
  const { doc, root } = fakeDoc();
  const d = doc as unknown as Record<string, unknown>;
  (root as unknown as Record<string, unknown>)["clientWidth"] = vw;
  (root as unknown as Record<string, unknown>)["clientHeight"] = vh;
  d["hidden"] = false;
  const lists = { primary: [] as PageEl[], worded: [] as PageEl[], buttons: [] as PageEl[], fields: [] as PageEl[] };
  const queries = { primary: 0 };
  d["querySelectorAll"] = (sel: string) => {
    if (sel === PRIMARY_SELECTOR) { queries.primary++; return lists.primary; }
    return sel === WORDED_SELECTOR ? lists.worded : sel === BUTTON_SELECTOR ? lists.buttons : sel === FIELD_SELECTOR ? lists.fields : [];
  };
  d["elementsFromPoint"] = () => [];
  let now = 10_000;
  let nextId = 1;
  const timeouts = new Map<number, { at: number; fn: () => void }>();
  const intervals = new Map<number, { every: number; at: number; fn: () => void }>();
  const frames = new Map<number, () => void>();
  const listeners = new Map<string, Set<() => void>>();
  const view = {
    innerWidth: vw, innerHeight: vh,
    requestAnimationFrame: (cb: () => void) => { const id = nextId++; frames.set(id, cb); return id; },
    cancelAnimationFrame: (id: number) => { frames.delete(id); },
    addEventListener: (t: string, f: () => void) => { (listeners.get(t) ?? listeners.set(t, new Set()).get(t)!).add(f); },
    removeEventListener: (t: string, f: () => void) => { listeners.get(t)?.delete(f); },
    setTimeout: (fn: () => void, ms: number) => { const id = nextId++; timeouts.set(id, { at: now + ms, fn }); return id; },
    clearTimeout: (id: number) => { timeouts.delete(id); },
    setInterval: (fn: () => void, every: number) => { const id = nextId++; intervals.set(id, { every, at: now + every, fn }); return id; },
    clearInterval: (id: number) => { intervals.delete(id); },
    getComputedStyle: () => ({ position: "static" }),
  };
  d["defaultView"] = view;
  const realNow = Date.now;
  const realMO = (globalThis as Record<string, unknown>)["MutationObserver"];
  const realRO = (globalThis as Record<string, unknown>)["ResizeObserver"];
  class Obs { constructor(_cb: () => void) {} observe(): void {} disconnect(): void {} }
  Date.now = () => now;
  (globalThis as Record<string, unknown>)["MutationObserver"] = Obs;
  (globalThis as Record<string, unknown>)["ResizeObserver"] = Obs;
  const advance = (ms: number): void => {
    for (let left = ms; left > 0;) {
      const step = Math.min(left, 16);
      left -= step;
      now += step;
      for (const [id, t] of [...timeouts]) if (t.at <= now) { timeouts.delete(id); t.fn(); }
      for (const i of intervals.values()) while (i.at <= now) { i.at += i.every; i.fn(); }
      for (const [id, f] of [...frames]) { frames.delete(id); f(); }
    }
  };
  return {
    doc, root, lists, queries, view, advance, listeners, timeouts, intervals,
    scroll: (): void => { for (const f of [...(listeners.get("scroll") ?? [])]) f(); },
    end: (): void => {
      Date.now = realNow;
      (globalThis as Record<string, unknown>)["MutationObserver"] = realMO;
      (globalThis as Record<string, unknown>)["ResizeObserver"] = realRO;
    },
  };
}

/** A mounted kit with a 380x200 panel, in a page of four primary actions, one in the way of each corner. */
function crowded(pg: ReturnType<typeof livePage>, extra: PageEl[] = []) {
  const ui = mountUi(pg.doc);
  const p = panel(pg.doc, opts());
  ui.dock.append(p.el);
  asNode(p.el).rect = rectAt(884, 584, 380, 200);
  const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
  stack.rect = rectAt(884, 584, 380, 200);
  pg.lists.primary.push(btn("Next", 1150, 750, 100, 30), btn("Submit", 30, 600), btn("Review", 900, 40), btn("Finish", 30, 40), ...extra);
  return { ui, p, stack };
}

describe("the kit, running", () => {
  test("a button's focus does not hold off the fold: it moves to the header button; a text box's focus does hold it", () => {
    for (const typing of [true, false]) {
      const pg = livePage();
      try {
        const { ui, p, stack } = crowded(pg);
        const node = new FakeNode(typing ? "TEXTAREA" : "BUTTON");
        asNode(p.el).append(node); // inside the panel
        asNode(ui.root).activeElement = node;
        pg.advance(2200);
        expect(stack.attrs.has("data-yield")).toBe(!typing);
        expect(asNode(p.minimize).focused).toBe(typing ? 0 : 1);
      } finally { pg.end(); }
    }
  });

  test("a button in a notice (outside the panel) keeps its focus when the panel folds", () => {
    const pg = livePage();
    try {
      const { ui, p, stack } = crowded(pg);
      const notice = new FakeNode("BUTTON");
      asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!.children[0]!.append(notice); // the notices layer
      asNode(ui.root).activeElement = notice;
      pg.advance(2200);
      expect(stack.attrs.has("data-yield")).toBe(true);
      expect(asNode(p.minimize).focused).toBe(0);
    } finally { pg.end(); }
  });

  test("with nothing focused the fold does not take focus", () => {
    const pg = livePage();
    try {
      const { p, stack } = crowded(pg);
      pg.advance(2200);
      expect(stack.attrs.has("data-yield")).toBe(true);
      expect(asNode(p.minimize).focused).toBe(0);
    } finally { pg.end(); }
  });

  test("a folded pill over a primary action moves to a corner it clears", () => {
    const pg = livePage();
    try {
      const { ui, p, stack } = crowded(pg);
      pg.advance(1000);
      expect(stack.attrs.has("data-yield")).toBe(true);
      asNode(p.el).rect = rectAt(1144, 744, 120, 40); // what the stylesheet makes of the fold
      pg.advance(2200);
      const rules = asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      expect(rules).toContain("right: 884px");
      expect(stack.attrs.has("data-yield")).toBe(true);
    } finally { pg.end(); }
  });

  test("a scroll is looked at at most once per interval, with one more when it stops", () => {
    const pg = livePage();
    try {
      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200); // a dock with something in it: a check with an empty dock reads nothing
      pg.advance(100);
      const before = pg.queries.primary;
      expect(before).toBeGreaterThan(0); // the first look happened
      for (let i = 0; i < 15; i++) { pg.scroll(); pg.advance(16); }
      expect(pg.queries.primary - before).toBeLessThanOrEqual(2);
      pg.advance(SCROLL_CHECK_MS + 100);
      expect(pg.queries.primary - before).toBeLessThanOrEqual(3);
    } finally { pg.end(); }
  });

  test("a host the page removes: its listeners and timer go away by themselves, and the next mount is a fresh one", () => {
    const pg = livePage();
    try {
      const ui = mountUi(pg.doc);
      pg.advance(100);
      expect(pg.listeners.get("scroll")?.size).toBe(1);
      expect(pg.intervals.size).toBe(1);
      ui.host.remove();
      pg.advance(1700);
      expect(pg.listeners.get("scroll")?.size ?? 0).toBe(0);
      expect(pg.listeners.get("resize")?.size ?? 0).toBe(0);
      expect(pg.intervals.size).toBe(0);
      const again = mountUi(pg.doc);
      expect(again).not.toBe(ui);
      expect(again.host.isConnected).toBe(true);
    } finally { pg.end(); }
  });

  test("move button cycles corners on click, maps arrow keys to corners, persists pos, and resists auto-relocation", () => {
    const pg = livePage(1280, 800);
    try {
      const saved: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;

      // Single-pointer clicks cycle br -> bl -> tr -> tl -> br and announce each corner
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 884px; bottom: 16px;");
      expect(stack.getAttribute("data-side")).toBe("left");
      expect(ui.live.textContent).toBe("Panel moved to bottom left");
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 16px; bottom: 584px;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(ui.live.textContent).toBe("Panel moved to top right");
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 884px; bottom: 584px;");
      expect(stack.getAttribute("data-side")).toBe("left");
      expect(ui.live.textContent).toBe("Panel moved to top left");
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 16px; bottom: 16px;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(ui.live.textContent).toBe("Panel moved to bottom right");
      expect(saved).toEqual([
        { right: 884, bottom: 16 },
        { right: 16, bottom: 584 },
        { right: 884, bottom: 584 },
        { right: 16, bottom: 16 }
      ]);

      // Arrow keys move to matching corners, announce the new corner, and prevent default page scrolling
      let prevented = 0;
      const key = (k: string): void => {
        for (const f of asNode(p.move).listeners.get("keydown") ?? []) f({ key: k, preventDefault: () => { prevented++; } });
      };
      key("Tab");
      expect(prevented).toBe(0);
      key("ArrowUp");
      expect(rulesText()).toContain("right: 16px; bottom: 584px;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(ui.live.textContent).toBe("Panel moved to top right");
      key("ArrowLeft");
      expect(rulesText()).toContain("right: 884px; bottom: 584px;");
      expect(stack.getAttribute("data-side")).toBe("left");
      expect(ui.live.textContent).toBe("Panel moved to top left");
      key("ArrowDown");
      expect(rulesText()).toContain("right: 884px; bottom: 16px;");
      expect(stack.getAttribute("data-side")).toBe("left");
      expect(ui.live.textContent).toBe("Panel moved to bottom left");
      key("ArrowRight");
      expect(rulesText()).toContain("right: 16px; bottom: 16px;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(ui.live.textContent).toBe("Panel moved to bottom right");
      expect(prevented).toBe(4);
      expect(saved.length).toBe(8);

      // Once moved by the user (dragged = true), decideDock does not move it back to another corner
      key("ArrowLeft");
      expect(rulesText()).toContain("right: 884px; bottom: 16px;");
      pg.advance(1000);
      expect(rulesText()).toContain("right: 884px; bottom: 16px;");
    } finally { pg.end(); }
  });

  test("an arrow toward the corner the dock already holds neither moves, persists nor pins it", () => {
    const pg = livePage(1280, 800);
    try {
      const saved: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      const before = rulesText();
      let prevented = 0;
      const key = (k: string): void => {
        for (const f of asNode(p.move).listeners.get("keydown") ?? []) f({ key: k, preventDefault: () => { prevented++; } });
      };
      // The dock starts bottom-right: Down and Right point at the corner it already holds.
      key("ArrowDown");
      key("ArrowRight");
      expect(prevented).toBe(2);
      expect(saved).toEqual([]);
      expect(rulesText()).toBe(before);
      // A real move still works afterwards.
      key("ArrowLeft");
      expect(saved).toEqual([{ right: 884, bottom: 16 }]);
    } finally { pg.end(); }
  });

  test("move button clamps when viewport is smaller than stack, respects bar lifts, and handles defaultView === null", () => {
    // 1. defaultView === null in fakeDoc does not throw
    const { doc } = fakeDoc();
    const savedNull: Array<{ right: number; bottom: number }> = [];
    const uiNull = mountUi(doc, { setPos: p => { savedNull.push(p); } });
    const pNull = panel(doc, opts());
    uiNull.dock.append(pNull.el);
    uiNull.drag(pNull.dragHandle, pNull.move);
    expect(() => asNode(pNull.move).click()).not.toThrow();
    expect(savedNull).toEqual([{ right: 0, bottom: 0 }]);

    // 2. viewport smaller than stack clamps to >= 0
    const small = livePage(300, 120);
    try {
      const savedSmall: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(small.doc, { setPos: p => { savedSmall.push(p); } });
      const p = panel(small.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(0, 0, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(0, 0, 380, 200);
      ui.drag(p.dragHandle, p.move);
      asNode(p.move).click();
      expect(savedSmall).toEqual([{ right: 0, bottom: 0 }]);
    } finally { small.end(); }

    // 3. sticky footer bar lifts bottom corners
    const withBar = livePage(1280, 800);
    try {
      const bar = new PageEl("DIV", "", rectAt(0, 740, 1280, 60));
      (withBar.doc as unknown as Record<string, unknown>)["elementsFromPoint"] = (_x: number, y: number) => y > 700 ? [bar] : [];
      (withBar.view as unknown as Record<string, unknown>)["getComputedStyle"] = (el: unknown) => ({ position: el === bar ? "fixed" : "static" });
      const savedBar: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(withBar.doc, { setPos: p => { savedBar.push(p); } });
      const p = panel(withBar.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      asNode(p.move).click();
      expect(savedBar).toEqual([{ right: 884, bottom: 76 }]);
    } finally { withBar.end(); }
  });
});

describe("scanControls", () => {
  const view = { innerWidth: 1280, innerHeight: 800 };
  const scan = (pg: ReturnType<typeof livePage>) => scanControls(pg.doc, view, new FakeNode("div") as unknown as Element);

  test("a plain button saying Next, late in a long page, is still weighed as a primary action", () => {
    const pg = livePage();
    try {
      const filler = Array.from({ length: 2000 }, (_, i) => btn("Item " + i, 10, 5000 + i, 80, 20));   // off screen
      const late = btn("Next", 1100, 700, 120, 40, "BUTTON", { type: "button" });
      pg.lists.worded.push(...filler, late);
      pg.lists.buttons.push(...filler, late);
      const found = scan(pg);
      expect(found).toEqual([{ box: { left: 1100, top: 700, right: 1220, bottom: 740 }, weight: PRIMARY_WEIGHT }]);
    } finally { pg.end(); }
  });

  test("elements off screen are not counted against the bound on elements weighed", () => {
    const pg = livePage();
    try {
      const filler = Array.from({ length: 250 }, (_, i) => btn("Item " + i, 10, 5000 + i, 80, 20));
      const visible = btn("Add a note", 600, 300, 100, 30);
      pg.lists.buttons.push(...filler, visible);
      expect(scan(pg)).toEqual([{ box: { left: 600, top: 300, right: 700, bottom: 330 }, weight: CONTROL_WEIGHT }]);
    } finally { pg.end(); }
  });

  test("a link is never a primary action by its wording; a button styled link and a role=button are", () => {
    const pg = livePage();
    try {
      const reading = btn("Continue reading", 100, 100, 150, 20, "A", { href: "/post" });
      const styled = btn("Continue", 100, 200, 100, 30, "A", { href: "/next", class: "btn btn-lg" });
      const roled = btn("Continue", 100, 300, 100, 30, "A", { href: "/next", role: "button" });
      pg.lists.buttons.push(reading, styled, roled);
      pg.lists.worded.push(roled);
      const weights = scan(pg).map(c => [c.box.top, c.weight]);
      expect(weights).toEqual([[300, PRIMARY_WEIGHT], [200, CONTROL_WEIGHT]]);
    } finally { pg.end(); }
  });

  test("Workday's footer ids and a submit button are primary whatever they say", () => {
    const pg = livePage();
    try {
      const back = btn("Back", 882, 633, 100, 40, "BUTTON", { "data-automation-id": "pageFooterBackButton" });
      const sub = btn("Go", 700, 633, 100, 40, "BUTTON", { type: "submit" });
      pg.lists.primary.push(back, sub);
      expect(scan(pg).map(c => c.weight)).toEqual([PRIMARY_WEIGHT, PRIMARY_WEIGHT]);
    } finally { pg.end(); }
  });

  test("skips BUTTON_SELECTOR and FIELD_SELECTOR queries when currentBox has zero primary overlap", () => {
    const pg = livePage();
    try {
      const queried: string[] = [];
      let secondaryRectReads = 0;
      const d = pg.doc as unknown as Record<string, unknown>;
      const origQsa = d["querySelectorAll"] as (s: string) => PageEl[];
      const secBtn = btn("Cancel", 100, 100, 80, 30);
      const origRect = secBtn.getBoundingClientRect.bind(secBtn);
      secBtn.getBoundingClientRect = () => { secondaryRectReads++; return origRect(); };
      pg.lists.primary.push(btn("Next", 30, 30, 120, 40, "BUTTON", { type: "submit" })); // top-left, clear of bottom-right dock
      pg.lists.buttons.push(secBtn);
      pg.lists.fields.push(btn("", 200, 200, 150, 30, "INPUT"));
      d["querySelectorAll"] = (sel: string) => { queried.push(sel); return origQsa(sel); };

      const host = new FakeNode("div") as unknown as Element;
      const brBox: Box = { left: 884, top: 584, right: 1264, bottom: 784 };
      const clear = scanControls(pg.doc, view, host, { currentBox: brBox });
      expect(clear.map(c => c.weight)).toEqual([PRIMARY_WEIGHT]);
      expect(queried).toEqual([PRIMARY_SELECTOR, WORDED_SELECTOR]);
      expect(secondaryRectReads).toBe(0);

      // When currentBox DOES overlap the primary action, secondary passes run for tie-breaking.
      queried.length = 0;
      const tlBox: Box = { left: 16, top: 16, right: 396, bottom: 216 };
      const overlapped = scanControls(pg.doc, view, host, { currentBox: tlBox });
      expect(queried).toEqual([PRIMARY_SELECTOR, WORDED_SELECTOR, BUTTON_SELECTOR, FIELD_SELECTOR]);
      expect(secondaryRectReads).toBe(1);
      expect(overlapped.length).toBe(3);
    } finally { pg.end(); }
  });

  test("returns a visible WORDED_SELECTOR Next button even when more than 400 PRIMARY_SELECTOR nodes precede it", () => {
    const pg = livePage();
    try {
      const submits = Array.from({ length: 450 }, (_, i) => btn("Submit " + i, 10, 5000 + i, 80, 20, "BUTTON", { type: "submit" }));
      const next = btn("Next", 1100, 700, 120, 40, "BUTTON", { type: "button" });
      pg.lists.primary.push(...submits);
      pg.lists.worded.push(next);
      const found = scan(pg);
      expect(found).toEqual([{ box: { left: 1100, top: 700, right: 1220, bottom: 740 }, weight: PRIMARY_WEIGHT }]);
    } finally { pg.end(); }
  });

  test("adds visible doc.activeElement outside host with PRIMARY_WEIGHT and ignores host, body, invisible, or oversized focus", () => {
    const pg = livePage();
    try {
      const d = pg.doc as unknown as Record<string, unknown>;
      const host = new FakeNode("div") as unknown as Element;
      const view = { innerWidth: 1280, innerHeight: 800 };

      // Focused standard input outside host gets PRIMARY_WEIGHT even with primaryOnly: true.
      const focusedInput = btn("", 900, 620, 220, 36, "INPUT");
      pg.lists.fields.push(focusedInput);
      d["activeElement"] = focusedInput;
      const found = scanControls(pg.doc, view, host, { primaryOnly: true });
      expect(found).toEqual([{ box: { left: 900, top: 620, right: 1120, bottom: 656 }, weight: PRIMARY_WEIGHT }]);

      // Same focused input is not duplicated when secondary passes run.
      const full = scanControls(pg.doc, view, host);
      expect(full).toEqual([{ box: { left: 900, top: 620, right: 1120, bottom: 656 }, weight: PRIMARY_WEIGHT }]);

      // Focus inside host is ignored.
      const insideHost = new FakeNode("button");
      insideHost.rect = rectAt(900, 620, 80, 32);
      (host as unknown as FakeNode).append(insideHost);
      d["activeElement"] = insideHost;
      expect(scanControls(pg.doc, view, host, { primaryOnly: true })).toEqual([]);

      // Focus on host itself or body is ignored.
      d["activeElement"] = host;
      expect(scanControls(pg.doc, view, host, { primaryOnly: true })).toEqual([]);
      d["activeElement"] = pg.doc.body;
      expect(scanControls(pg.doc, view, host, { primaryOnly: true })).toEqual([]);

      // Oversized activeElement (> 40% of viewport) is ignored.
      const huge = btn("", 0, 0, 1200, 700, "DIV");
      d["activeElement"] = huge;
      expect(scanControls(pg.doc, view, host, { primaryOnly: true })).toEqual([]);

      // Invisible activeElement (checkVisibility() === false) is ignored.
      const hidden = btn("", 900, 620, 200, 36, "INPUT");
      (hidden as unknown as { checkVisibility: () => boolean }).checkVisibility = () => false;
      d["activeElement"] = hidden;
      expect(scanControls(pg.doc, view, host, { primaryOnly: true })).toEqual([]);
    } finally { pg.end(); }
  });
});

describe("focus-aware dock relocation and dragged-dock yield", () => {
  const dockRules = (ui: ReturnType<typeof mountUi>): string =>
    asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;

  test("focusin on a host input underneath the dock moves it to a clear corner, ignores focus inside host, and destroy removes listeners", () => {
    const pg = livePage();
    const docListeners = new Map<string, Set<(ev: Event) => void>>();
    const d = pg.doc as unknown as Record<string, unknown>;
    d["addEventListener"] = (t: string, fn: (ev: Event) => void) => { (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn); };
    d["removeEventListener"] = (t: string, fn: (ev: Event) => void) => { docListeners.get(t)?.delete(fn); };
    try {
      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      pg.advance(32);
      // Starts at bottom-right (right: 16px; bottom: 16px;).
      expect(dockRules(ui)).toContain("right: 16px");
      expect(dockRules(ui)).toContain("bottom: 16px");

      // Focus inside host is ignored (no extra scan).
      const beforeHostFocus = pg.queries.primary;
      for (const fn of [...(docListeners.get("focusin") ?? [])]) fn({ target: ui.host } as unknown as Event);
      pg.advance(SCROLL_CHECK_MS + 100);
      expect(pg.queries.primary).toBe(beforeHostFocus);

      // Focus moves to a host input underneath the bottom-right dock.
      const hostInput = btn("", 950, 640, 240, 36, "INPUT");
      d["activeElement"] = hostInput;
      for (const fn of [...(docListeners.get("focusin") ?? [])]) fn({ target: hostInput } as unknown as Event);
      pg.advance(500);
      // Dock relocates off bottom-right to a clear corner (bottom-left: right: 884px; bottom: 16px).
      expect(dockRules(ui)).toContain("right: 884px");
      expect(dockRules(ui)).toContain("bottom: 16px");

      ui.destroy();
      expect(docListeners.get("focusin")?.size ?? 0).toBe(0);
      expect(docListeners.get("focusout")?.size ?? 0).toBe(0);
    } finally { pg.end(); }
  });

  test("focusin on a host input underneath a manually dragged dock yields to minimized pill without moving coordinates, and focusout unyields", () => {
    const pg = livePage();
    const docListeners = new Map<string, Set<(ev: Event) => void>>();
    const d = pg.doc as unknown as Record<string, unknown>;
    d["addEventListener"] = (t: string, fn: (ev: Event) => void) => { (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn); };
    d["removeEventListener"] = (t: string, fn: (ev: Event) => void) => { docListeners.get(t)?.delete(fn); };
    try {
      const ui = mountUi(pg.doc, { getPos: () => ({ right: 120, bottom: 120 }), setPos: () => {} });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(780, 480, 380, 200);
      pg.advance(32);
      const stack = asNode(ui.root.querySelector(".stack")!);
      expect(stack.attrs.has("data-yield")).toBe(false);
      expect(dockRules(ui)).toContain("right: 120px");
      expect(dockRules(ui)).toContain("bottom: 120px");

      // Focus an input overlapping the dragged dock (x: 780..1160, y: 480..680).
      const hostInput = btn("", 820, 520, 200, 36, "INPUT");
      d["activeElement"] = hostInput;
      for (const fn of [...(docListeners.get("focusin") ?? [])]) fn({ target: hostInput } as unknown as Event);
      pg.advance(500);
      expect(stack.attrs.has("data-yield")).toBe(true);
      // Dragged coordinates are preserved.
      expect(dockRules(ui)).toContain("right: 120px");
      expect(dockRules(ui)).toContain("bottom: 120px");

      // Focus leaves the input: dock unyields.
      d["activeElement"] = pg.doc.body;
      for (const fn of [...(docListeners.get("focusout") ?? [])]) fn({ target: hostInput } as unknown as Event);
      pg.advance(500);
      expect(stack.attrs.has("data-yield")).toBe(false);
      ui.destroy();
    } finally { pg.end(); }
  });
});

describe("primary passes cover every control the skipped secondary pass could rate primary", () => {
  test("image submit inputs are in a primary pass, so skipping BUTTON_SELECTOR never hides them", () => {
    const parts = (s: string) => s.split(",").map(p => p.trim());
    const primaryPasses = new Set([...parts(PRIMARY_SELECTOR), ...parts(WORDED_SELECTOR)]);
    // Reset inputs never submit, and links are only tie-breakers when styled as buttons.
    const secondaryOnly = parts(BUTTON_SELECTOR).filter(p => !primaryPasses.has(p));
    expect(secondaryOnly.sort()).toEqual(['a[href]', 'input[type="reset" i]']);
    expect(parts(WORDED_SELECTOR)).toContain('input[type="image" i]');
  });
});

describe("scanBars and visibility lifecycle", () => {
  test("scanBars calls getComputedStyle at most once per shared ancestor across all six hit-test points", () => {
    const { doc } = fakeDoc();
    const d = doc as unknown as Record<string, unknown>;
    const sharedParent = new FakeNode("div");
    const sharedGrandparent = new FakeNode("header");
    sharedGrandparent.rect = rectAt(0, 0, 1280, 64);
    sharedGrandparent.append(sharedParent);
    const leafA = new FakeNode("span");
    const leafB = new FakeNode("span");
    sharedParent.append(leafA, leafB);
    // Wire parentElement (FakeNode uses .parent)
    const wireParents = (n: FakeNode) => {
      for (const c of n.children) {
        (c as unknown as { parentElement: FakeNode | null }).parentElement = n;
        wireParents(c);
      }
    };
    (sharedGrandparent as unknown as { parentElement: FakeNode | null }).parentElement = null;
    wireParents(sharedGrandparent);

    d["elementsFromPoint"] = (x: number) => (x < 640 ? [leafA] : [leafB]);
    const styleCalls = new Map<unknown, number>();
    const view = {
      innerWidth: 1280,
      innerHeight: 800,
      getComputedStyle: (el: unknown) => {
        styleCalls.set(el, (styleCalls.get(el) ?? 0) + 1);
        return { position: el === sharedGrandparent ? "fixed" : "static" };
      },
    } as unknown as Window;

    const bars = scanBars(doc, view, new FakeNode("div") as unknown as Element);
    expect(bars).toEqual([{ left: 0, top: 0, right: 1280, bottom: 64 }]);
    expect(styleCalls.get(sharedParent)).toBe(1);
    expect(styleCalls.get(sharedGrandparent)).toBe(1);
    expect(styleCalls.get(leafA)).toBe(1);
    expect(styleCalls.get(leafB)).toBe(1);
  });

  test("pauses placement scans while doc.hidden is true or dock is empty, resumes on visibilitychange, and destroy removes all observers and listeners", () => {
    const pg = livePage();
    const docListeners = new Map<string, Set<() => void>>();
    const d = pg.doc as unknown as Record<string, unknown>;
    d["addEventListener"] = (t: string, fn: () => void) => { (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn); };
    d["removeEventListener"] = (t: string, fn: () => void) => { docListeners.get(t)?.delete(fn); };
    let moDisconnected = 0;
    let roDisconnected = 0;
    const realMO = (globalThis as Record<string, unknown>)["MutationObserver"];
    const realRO = (globalThis as Record<string, unknown>)["ResizeObserver"];
    class TrackMO { constructor(_cb: () => void) {} observe(): void {} disconnect(): void { moDisconnected++; } }
    class TrackRO { constructor(_cb: () => void) {} observe(): void {} disconnect(): void { roDisconnected++; } }
    (globalThis as Record<string, unknown>)["MutationObserver"] = TrackMO;
    (globalThis as Record<string, unknown>)["ResizeObserver"] = TrackRO;
    try {
      d["hidden"] = true;
      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      pg.advance(3200);
      expect(pg.queries.primary).toBe(0);

      // Becoming visible resumes checks via visibilitychange.
      d["hidden"] = false;
      for (const fn of [...(docListeners.get("visibilitychange") ?? [])]) fn();
      pg.advance(32);
      expect(pg.queries.primary).toBe(1);

      // Emptying the dock pauses safety-interval scans.
      asNode(p.el).remove();
      const beforeEmpty = pg.queries.primary;
      pg.advance(3200);
      expect(pg.queries.primary).toBe(beforeEmpty);

      // destroy() cleans up timers, both MutationObservers, ResizeObserver, scroll, resize, and visibilitychange.
      ui.destroy();
      expect(pg.intervals.size).toBe(0);
      expect(pg.listeners.get("scroll")?.size ?? 0).toBe(0);
      expect(pg.listeners.get("resize")?.size ?? 0).toBe(0);
      expect(docListeners.get("visibilitychange")?.size ?? 0).toBe(0);
      expect(moDisconnected).toBe(2);
      expect(roDisconnected).toBe(1);
    } finally {
      (globalThis as Record<string, unknown>)["MutationObserver"] = realMO;
      (globalThis as Record<string, unknown>)["ResizeObserver"] = realRO;
      pg.end();
    }
  });

  test("a layout shift with no DOM mutation (an image or frame loading, a transition or animation ending) wakes an idle dock", () => {
    for (const type of ["load", "transitionend", "animationend"]) {
      const pg = livePage();
      const docListeners = new Map<string, Set<() => void>>();
      const d = pg.doc as unknown as Record<string, unknown>;
      d["addEventListener"] = (t: string, fn: () => void) => { (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn); };
      d["removeEventListener"] = (t: string, fn: () => void) => { docListeners.get(t)?.delete(fn); };
      try {
        const ui = mountUi(pg.doc);
        const p = panel(pg.doc, opts());
        ui.dock.append(p.el);
        asNode(p.el).rect = rectAt(884, 584, 380, 200);
        pg.advance(32);
        pg.advance(6000);
        const idle = pg.queries.primary;
        // The image above a Next button finished loading and pushed it under the dock: nothing in the DOM changed.
        for (const f of [...(docListeners.get(type) ?? [])]) f();
        pg.advance(SCROLL_CHECK_MS + 100);
        expect({ type, scanned: pg.queries.primary > idle }).toEqual({ type, scanned: true });
        ui.destroy();
        expect({ type, left: docListeners.get(type)?.size ?? 0 }).toEqual({ type, left: 0 });
      } finally { pg.end(); }
    }
  });

  test("visible idle document runs zero scanBars or scanControls across SAFETY_MS ticks while detached host still destroys", () => {
    const pg = livePage();
    let barScans = 0;
    const d = pg.doc as unknown as Record<string, unknown>;
    d["elementsFromPoint"] = () => { barScans++; return []; };
    try {
      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      // Initial mount check runs once.
      pg.advance(32);
      expect(pg.queries.primary).toBe(1);
      expect(barScans).toBeGreaterThan(0);

      // Idle across multiple SAFETY_MS intervals: zero scanBars or scanControls calls.
      const queriesBefore = pg.queries.primary;
      const barsBefore = barScans;
      pg.advance(6000);
      expect(pg.queries.primary).toBe(queriesBefore);
      expect(barScans).toBe(barsBefore);

      // Removing the host still triggers ui.destroy() on the next SAFETY_MS tick.
      ui.host.remove();
      pg.advance(1600);
      expect(pg.intervals.size).toBe(0);
      expect(pg.listeners.get("scroll")?.size ?? 0).toBe(0);
    } finally {
      pg.end();
    }
  });
});

describe("accessible tooltips and closed shadow live region", () => {
  test(".overlay > .tip allows pointer events and .sr-only is defined in PAGE_CSS", () => {
    expect(PAGE_CSS).toContain(".overlay > .tip { pointer-events: auto; }");
    expect(PAGE_CSS).not.toContain(".overlay > .tip { pointer-events: none; }");
    expect(PAGE_CSS).toContain(".sr-only {");
  });

  test("tooltip renders badge tone matching ok or rev and falls back to muted for unknown tones", () => {
    const { doc } = fakeDoc();
    const defTip = asNode(tooltip(doc, "Confident", "Matched email"));
    expect(defTip.getAttribute("role")).toBe("tooltip");
    expect(defTip.html()).toContain("badge badge-ok");
    expect(defTip.html()).not.toContain("style=");

    const okTip = asNode(tooltip(doc, "Confident", "Matched email", "ok"));
    expect(okTip.html()).toContain("badge badge-ok");

    const revTip = asNode(tooltip(doc, "Review", "Fuzzy match on years", "rev"));
    expect(revTip.html()).toContain("badge badge-rev");
    expect(revTip.html()).not.toContain("badge badge-ok");

    const badTip = asNode(tooltip(doc, "Other", "Reason", "bogus" as never));
    expect(badTip.html()).toContain("badge badge-muted");
  });

  test("mountUi creates a visually hidden polite live region inside the closed shadow root and announce clips and clears text", () => {
    const { doc, root } = fakeDoc();
    const ui = mountUi(doc);
    // Zero extra host DOM nodes: only the single shadow host is in the document.
    expect(root.children.filter(c => c.attrs.has("data-vani-ui")).length).toBe(1);
    const live = asNode(ui.live);
    expect(asNode(ui.root).contains(live)).toBe(true);
    expect(live.getAttribute("class")).toBe("sr-only");
    expect(live.getAttribute("role")).toBe("status");
    expect(live.getAttribute("aria-live")).toBe("polite");
    expect(live.getAttribute("aria-atomic")).toBe("true");
    expect(live.html()).not.toContain("style=");

    ui.announce("Review: <script>alert(1)</script>\u0000 " + "x".repeat(500));
    expect(live.textContent).toContain("Review: <script>alert(1)</script>");
    expect(live.textContent).not.toContain("\u0000");
    expect(live.textContent.length).toBeLessThanOrEqual(401);
    expect(live.children.length).toBe(0);

    ui.announce("");
    expect(live.textContent).toBe("");
    ui.destroy();
  });

  test("notice and noticeCard never set role=status on interactive cards", () => {
    const { doc } = fakeDoc();
    const n1 = asNode(notice(doc, "Applied?", { label: "Yes", onClick: noop }, { label: "No", onClick: noop }));
    const n2 = asNode(noticeCard(doc, "Build resume?", [{ label: "Build", onClick: noop, primary: true }]));
    expect(n1.getAttribute("role")).toBeNull();
    expect(n2.getAttribute("role")).toBeNull();
    expect(n1.walk().some(el => el.getAttribute("role") === "status")).toBe(false);
    expect(n2.walk().some(el => el.getAttribute("role") === "status")).toBe(false);
  });

  test("createNoticeStack.put restores focus to matching button label or first enabled button when replacing a focused card", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc);
    const stack = createNoticeStack(() => ui.notices);

    // 1. Focus on "Not now" -> replaced by a card that also has "Not now" -> restores focus to "Not now"
    const card1 = noticeCard(doc, "Build a resume?", [
      { label: "Build and attach", onClick: noop },
      { label: "Not now", onClick: noop },
    ]);
    stack.put("resume", card1);
    const notNow1 = asNode(card1).walk().find(n => n.tagName === "button" && n.textContent === "Not now")!;
    asNode(ui.root).activeElement = notNow1;

    const card2 = noticeCard(doc, "Build or attach recent?", [
      { label: "Attach resume.pdf (chosen 2026-10-01)", onClick: noop, primary: true },
      { label: "Build and attach", onClick: noop },
      { label: "Not now", onClick: noop },
    ]);
    stack.put("resume", card2);
    const notNow2 = asNode(card2).walk().find(n => n.tagName === "button" && n.textContent === "Not now")!;
    const recent2 = asNode(card2).walk().find(n => n.tagName === "button" && n.textContent.startsWith("Attach"))!;
    expect(notNow2.focused).toBe(1);
    expect(recent2.focused).toBe(0);

    // 2. Focus on "Build and attach" -> replaced by card without that label -> falls back to first enabled button
    const build2 = asNode(card2).walk().find(n => n.tagName === "button" && n.textContent === "Build and attach")!;
    asNode(ui.root).activeElement = build2;
    const card3 = noticeCard(doc, "Attached resume.pdf", [
      { label: "View resume", onClick: noop, primary: true },
      { label: "Dismiss", onClick: noop },
    ]);
    stack.put("resume", card3);
    const view3 = asNode(card3).walk().find(n => n.tagName === "button" && n.textContent === "View resume")!;
    expect(view3.focused).toBe(1);

    // 3. Replacement with all disabled buttons does not focus any disabled button
    asNode(ui.root).activeElement = view3;
    const card4 = noticeCard(doc, "Opening...", [
      { label: "View resume", onClick: noop, disabled: true },
      { label: "Dismiss", onClick: noop, disabled: true },
    ]);
    stack.put("resume", card4);
    for (const b of asNode(card4).walk().filter(n => n.tagName === "button")) {
      expect(b.focused).toBe(0);
    }

    // 4. Replacing an unfocused card never steals focus
    asNode(ui.root).activeElement = null;
    const card5 = noticeCard(doc, "Ready", [{ label: "View resume", onClick: noop }]);
    stack.put("resume", card5);
    expect(asNode(card5).walk().find(n => n.tagName === "button")!.focused).toBe(0);

    ui.destroy();
  });

  test("PAGE_CSS includes WCAG 2.2 rules for button wrapping, disclosure chevron, focus-visible, 24px link-btn, rv-bar, and tokens", () => {
    expect(PAGE_CSS).toContain("max-width: 100%; overflow-wrap: anywhere;");
    expect(PAGE_CSS).toContain("details.card > summary::after {");
    expect(PAGE_CSS).toContain("details.card[open] > summary::after { transform: rotate(45deg); }");
    expect(PAGE_CSS).toContain("a.stitle:focus-visible");
    expect(PAGE_CSS).toContain('.ssave input[type="checkbox"]:focus-visible');
    expect(PAGE_CSS).toContain(".link-btn { min-width: 24px; min-height: 24px;");
    expect(PAGE_CSS).toContain(".rv-bar { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); }");
    expect(PAGE_CSS).toContain("button.sm { padding: 3px 8px; font-size: 11px; border-radius: var(--radius-sm); }");
    expect(PAGE_CSS).toContain(".kbd { font-size: 10px; padding: 1px 5px; border-radius: var(--radius-xs); background: var(--kbd-bg); border: 1px solid var(--kbd-border);");
    expect(PAGE_CSS).toContain("details.card > summary::after, .stack { transition: none; }");
  });
});

describe("computeTipPosition", () => {
  test("places the tooltip above the target with a 6px gap using measured height", () => {
    const pos = computeTipPosition(
      { left: 120, top: 200, bottom: 236 },
      { width: 280, height: 84 },
      { width: 1280, height: 800 },
    );
    expect(pos).toEqual({ left: 120, top: 110 });
    expect(pos.top + 84).toBe(194); // 6px clear of target top (200)
  });

  test("flips below the target when space above is smaller than the 10px viewport margin", () => {
    const pos = computeTipPosition(
      { left: 120, top: 70, bottom: 104 },
      { width: 280, height: 80 },
      { width: 1280, height: 800 },
    );
    // 70 - 80 - 6 = -16 < 10 -> flip to 104 + 6 = 110
    expect(pos).toEqual({ left: 120, top: 110 });
  });

  test("clamps top inside the bottom viewport margin when flipped or near the bottom edge", () => {
    const flippedOverflow = computeTipPosition(
      { left: 100, top: 40, bottom: 760 },
      { width: 280, height: 80 },
      { width: 1280, height: 800 },
    );
    // 40 - 80 - 6 = -46 < 10 -> flips to 766; 766 + 80 > 790 -> clamped to 800 - 80 - 10 = 710
    expect(flippedOverflow).toEqual({ left: 100, top: 710 });

    const tinyViewport = computeTipPosition(
      { left: 100, top: 20, bottom: 40 },
      { width: 280, height: 100 },
      { width: 1280, height: 60 },
    );
    // Viewport shorter than tooltip: bottom clamp would go negative, so top clamps to 10px margin
    expect(tinyViewport).toEqual({ left: 100, top: 10 });
  });

  test("clamps left inside right edge at 320px width and inside left margin", () => {
    const rightClamped = computeTipPosition(
      { left: 900, top: 200, bottom: 236 },
      { width: 320, height: 72 },
      { width: 1000, height: 800 },
    );
    // 900 + 320 = 1220 > 990 -> 1000 - 320 - 10 = 670
    expect(rightClamped).toEqual({ left: 670, top: 122 });

    const leftClamped = computeTipPosition(
      { left: -24, top: 200, bottom: 236 },
      { width: 320, height: 72 },
      { width: 1000, height: 800 },
    );
    expect(leftClamped).toEqual({ left: 10, top: 122 });
  });

  test("falls back to 260x64 defaults when measured tooltip dimensions are zero or non-finite", () => {
    const zeroSize = computeTipPosition(
      { left: 800, top: 200, bottom: 236 },
      { width: 0, height: 0 },
      { width: 1000, height: 800 },
    );
    // Fallback width=260 -> 1000 - 260 - 10 = 730; fallback height=64 -> 200 - 64 - 6 = 130
    expect(zeroSize).toEqual({ left: 730, top: 130 });

    const nanSize = computeTipPosition(
      { left: 100, top: 200, bottom: 236 },
      { width: Number.NaN, height: -5 },
      { width: 1000, height: 800 },
    );
    expect(nanSize).toEqual({ left: 100, top: 130 });
  });

  test("places tooltip to the right or left of a tall field when space above and below cannot fit without overlap", () => {
    // Tall textarea spanning y: 40..760 in 1280x800 viewport, with room on the right.
    const onRight = computeTipPosition(
      { left: 100, right: 600, top: 40, bottom: 760 },
      { width: 280, height: 80 },
      { width: 1280, height: 800 },
    );
    expect(onRight).toEqual({ left: 606, top: 40 });
    expect(onRight.overlaps).toBeUndefined();

    // Tall textarea near the right edge: right does not fit, left fits cleanly.
    const onLeft = computeTipPosition(
      { left: 500, right: 1200, top: 40, bottom: 760 },
      { width: 280, height: 80 },
      { width: 1280, height: 800 },
    );
    expect(onLeft).toEqual({ left: 214, top: 40 });
    expect(onLeft.overlaps).toBeUndefined();
  });

  test("signals overlaps: true when all four sides overlap a wide tall field", () => {
    const blocked = computeTipPosition(
      { left: 80, right: 1200, top: 40, bottom: 760 },
      { width: 280, height: 80 },
      { width: 1280, height: 800 },
    );
    expect(blocked.overlaps).toBe(true);
  });
});

describe("stack vertical scrolling and symmetric margins", () => {
  test(".stack uses symmetric 16px viewport margins, vertical scrolling, and non-shrinking children", () => {
    const stackBlock = blockAfter(PAGE_CSS, 0, ".stack {");
    expect(stackBlock).toContain("width: min(380px, calc(100vw - 32px));");
    expect(stackBlock).toContain("max-height: calc(100vh - 32px);");
    expect(stackBlock).toContain("overflow-y: auto;");
    expect(stackBlock).toContain("overscroll-behavior: contain;");
    expect(stackBlock).toContain("pointer-events: none;");
    expect(PAGE_CSS).toContain(".stack > * { pointer-events: auto; width: 100%; flex-shrink: 0; }");
  });

  test("narrow viewports keep symmetric 16px left and right margins in decideDock", () => {
    for (const vw of [320, 360, 404]) {
      const stackWidth = Math.min(380, vw - 32);
      for (const corner of ["br", "bl", "tr", "tl"] as const) {
        const d = decideDock({
          viewport: { width: vw, height: 600 },
          size: { width: stackWidth, height: 240 },
          stackWidth,
          controls: [],
          bars: [],
          current: corner,
          dragged: null
        });
        expect(d.action).toBe("place");
        if (d.action !== "place") continue;
        expect(d.placement.right).toBe(16);
        const left = vw - d.placement.right - stackWidth;
        expect(left).toBe(16);
      }
    }
  });

  test("footprint clamps overflowing cards to the visible stack rect for decideDock and moveToCorner", () => {
    const pg = livePage(1280, 500);
    try {
      const saved: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const n = notice(pg.doc, "Applied to Acme?", { label: "Yes", onClick: noop }, { label: "No", onClick: noop });
      const p = panel(pg.doc, opts());
      ui.notices.append(n);
      ui.dock.append(p.el);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      // Stack is capped at calc(100vh - 32px) = 468px tall; children overflow vertically to 900px total.
      stack.rect = rectAt(884, 16, 380, 468);
      asNode(n).rect = rectAt(884, 16, 380, 84);
      asNode(p.el).rect = rectAt(884, 108, 380, 808);
      ui.drag(p.dragHandle, p.move);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;

      // Auto-placement (decideDock) keeps the 16px bottom margin instead of clamping to 0 from unclipped overflow.
      pg.advance(100);
      expect(rulesText()).toContain("right: 16px; bottom: 16px;");

      // Moving to top-right (br -> bl -> tr) keeps 16px top/bottom inset (500 - 468 - 16 = 16).
      asNode(p.move).click(); // bl
      asNode(p.move).click(); // tr
      expect(saved).toEqual([
        { right: 884, bottom: 16 },
        { right: 16, bottom: 16 }
      ]);

      // Even when scrolled so children extend both above and below the stack box, footprint stays clamped to 468px.
      asNode(n).rect = rectAt(884, -184, 380, 84);
      asNode(p.el).rect = rectAt(884, -92, 380, 808);
      asNode(p.move).click(); // tl
      expect(saved[2]).toEqual({ right: 884, bottom: 16 });
    } finally { pg.end(); }
  });

  test("footprint skips clamping when stack.getBoundingClientRect() has zero dimensions", () => {
    const pg = livePage(1280, 800);
    try {
      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      pg.lists.primary.push(btn("Next", 1150, 750, 100, 30));
      pg.advance(100);
      const rules = asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      expect(rules).toContain("right: 884px; bottom: 16px;");
    } finally { pg.end(); }
  });

  test("mountUi attaches bubbling input and change listeners on the closed shadow root that stop propagation", () => {
    const { doc } = fakeDoc();
    const ui = mountUi(doc);
    const rootNode = asNode(ui.root);
    for (const evType of ["input", "change"] as const) {
      const listeners = rootNode.listeners.get(evType) ?? [];
      expect(listeners.length).toBeGreaterThanOrEqual(1);
      let stopped = false;
      for (const fn of listeners) {
        fn({ type: evType, stopPropagation() { stopped = true; } });
      }
      expect(stopped).toBe(true);
    }
    ui.destroy();
  });
});

describe("clampDockPos, reconcileDraggedPos, and pointer drag lifecycle", () => {
  test("clampDockPos clamps coordinates to viewport minus dock dimensions and handles edge cases", () => {
    // In-bounds position stays unchanged
    expect(clampDockPos({ right: 120, bottom: 80 }, { width: 1280, height: 800 }, { width: 380, height: 200 })).toEqual({ right: 120, bottom: 80 });
    // Out-of-bounds position clamps to viewport - dims
    expect(clampDockPos({ right: 1200, bottom: 750 }, { width: 1280, height: 800 }, { width: 380, height: 200 })).toEqual({ right: 900, bottom: 600 });
    // Negative or non-finite values sanitize cleanly
    expect(clampDockPos({ right: -40, bottom: Number.NaN }, { width: 1280, height: 800 }, { width: 380, height: 200 })).toEqual({ right: 0, bottom: 16 });
    // Viewport smaller than dock clamps to 0
    expect(clampDockPos({ right: 200, bottom: 200 }, { width: 300, height: 150 }, { width: 380, height: 200 })).toEqual({ right: 0, bottom: 0 });
    // Null viewport sanitizes without upper viewport clipping
    expect(clampDockPos({ right: 40, bottom: Number.NaN }, null, null)).toEqual({ right: 40, bottom: 16 });
  });

  test("reconcileDraggedPos clamps off-screen position, flags changed, and computes side", () => {
    const r1 = reconcileDraggedPos({ right: 1100, bottom: 700 }, { width: 1280, height: 800 }, { width: 380, height: 200 });
    expect(r1).toEqual({ pos: { right: 900, bottom: 600 }, side: "left", changed: true });

    const r2 = reconcileDraggedPos({ right: 16, bottom: 16 }, { width: 1280, height: 800 }, { width: 380, height: 200 });
    expect(r2).toEqual({ pos: { right: 16, bottom: 16 }, side: "right", changed: false });
  });

  test("mountUi clamps savedPos on reopen and check() reconciles on viewport shrink or card expand", () => {
    const pg = livePage(800, 600);
    try {
      // Saved position from a larger 1440x900 screen is clamped on mount and reconciled to real panel dims in check()
      const ui = mountUi(pg.doc, { getPos: () => ({ right: 1000, bottom: 700 }) });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(0, 0, 380, 220);
      asNode(p.el).rect = rectAt(0, 0, 380, 220);

      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      // Immediately clamped inside 800x600 on mount (<= 752, <= 552)
      expect(rulesText()).toContain("right: 752px; bottom: 552px;");

      // After check() measures actual 380x220 dock, clamps to 800-380=420 and 600-220=380
      pg.advance(100);
      expect(rulesText()).toContain("right: 420px; bottom: 380px;");
      expect(stack.getAttribute("data-side")).toBe("left");

      // Expanding a card grows dock height to 450px -> check() pulls bottom down to 600-450=150
      stack.rect = rectAt(0, 0, 380, 450);
      asNode(p.el).rect = rectAt(0, 0, 380, 450);
      for (const fn of [...(pg.listeners.get("resize") ?? [])]) fn();
      pg.advance(300);
      expect(rulesText()).toContain("right: 420px; bottom: 150px;");
    } finally { pg.end(); }
  });

  test("pointer drag clamps to measured dock size, uses pointer capture, and cleans up on lostpointercapture, pointercancel, and window blur", () => {
    const pg = livePage(1000, 700);
    const docListeners = new Map<string, Set<(e: unknown) => void>>();
    const d = pg.doc as unknown as Record<string, unknown>;
    d["addEventListener"] = (t: string, fn: (e: unknown) => void) => { (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn); };
    d["removeEventListener"] = (t: string, fn: (e: unknown) => void) => { docListeners.get(t)?.delete(fn); };
    const fireDoc = (t: string, ev: Record<string, unknown>) => {
      for (const fn of [...(docListeners.get(t) ?? [])]) fn(ev);
    };
    const fireWin = (t: string) => {
      for (const fn of [...(pg.listeners.get(t) ?? [])]) fn();
    };
    try {
      const saved: Array<{ right: number; bottom: number }> = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(604, 484, 380, 200);
      asNode(p.el).rect = rectAt(604, 484, 380, 200);

      const handleNode = asNode(p.dragHandle) as unknown as Record<string, unknown>;
      const captured: number[] = [];
      const released: number[] = [];
      handleNode["setPointerCapture"] = (id: number) => { captured.push(id); };
      handleNode["hasPointerCapture"] = (id: number) => captured.includes(id) && !released.includes(id);
      handleNode["releasePointerCapture"] = (id: number) => { released.push(id); };

      ui.drag(p.dragHandle, p.move);
      const fire = (target: FakeNode, type: string, ev: Record<string, unknown>) => {
        for (const fn of [...(target.listeners.get(type) ?? [])]) fn(ev);
      };

      // 1. Drag far past left/top edge -> clamped to 1000-380=620 and 700-200=500, ends on lostpointercapture
      fire(asNode(p.dragHandle), "pointerdown", { button: 0, pointerId: 7, clientX: 900, clientY: 600 });
      expect(captured).toEqual([7]);
      expect(stack.attrs.has("data-drag")).toBe(true);

      fireDoc("pointermove", { pointerId: 7, clientX: -500, clientY: -500 });
      fire(asNode(p.dragHandle), "lostpointercapture", { pointerId: 7 });

      expect(stack.attrs.has("data-drag")).toBe(false);
      expect(released).toEqual([7]);
      expect(saved[0]).toEqual({ right: 620, bottom: 500 });

      // 2. Drag interrupted by window blur (e.g. pointer released over cross-origin iframe) still cleans up
      fire(asNode(p.dragHandle), "pointerdown", { button: 0, pointerId: 8, clientX: 500, clientY: 500 });
      expect(stack.attrs.has("data-drag")).toBe(true);
      fireDoc("pointermove", { pointerId: 8, clientX: 600, clientY: 550 });
      fireWin("blur");

      expect(stack.attrs.has("data-drag")).toBe(false);
      expect(released).toEqual([7, 8]);
      expect(saved.length).toBe(2);

      // 3. Drag interrupted by pointercancel cleans up cleanly
      fire(asNode(p.dragHandle), "pointerdown", { button: 0, pointerId: 9, clientX: 500, clientY: 500 });
      expect(stack.attrs.has("data-drag")).toBe(true);
      fireDoc("pointercancel", { pointerId: 9 });
      expect(stack.attrs.has("data-drag")).toBe(false);
      expect(released).toEqual([7, 8, 9]);
    } finally { pg.end(); }
  });
});

describe("badge tone classes", () => {
  test("badgeClass names a .badge-<tone> rule for every tone, and an unknown tone falls back to muted", () => {
    for (const tone of ["ok", "rev", "ai", "muted", "danger"] as const) {
      expect(badgeClass(tone)).toBe("badge badge-" + tone);
      expect(PAGE_CSS).toContain(".badge-" + tone + " {");
    }
    expect(badgeClass("bogus" as unknown as "ok")).toBe("badge badge-muted");
  });
});

describe("IntersectionObserver dock avoidance, ResizeObserver bar tracking, and minimized+dragged pause", () => {
  test("zero synchronous getBoundingClientRect sweeps or scanBars calls during class/style mutations, async IO avoidance, ResizeObserver bar tracking, and full destroy cleanup", () => {
    const pg = livePage(1280, 800);
    const realMO = (globalThis as Record<string, unknown>)["MutationObserver"];
    const realRO = (globalThis as Record<string, unknown>)["ResizeObserver"];
    const realIO = (globalThis as Record<string, unknown>)["IntersectionObserver"];

    const moInstances: Array<{ cb: (recs: unknown[]) => void; target: unknown; opts: Record<string, unknown> | null; disconnected: number }> = [];
    const roInstances: Array<{ cb: (entries: unknown[]) => void; observed: Set<unknown>; disconnected: number }> = [];
    const ioInstances: Array<{ cb: (entries: unknown[]) => void; observed: Set<unknown>; disconnected: number }> = [];

    class MockMO {
      rec: { cb: (recs: unknown[]) => void; target: unknown; opts: Record<string, unknown> | null; disconnected: number };
      constructor(cb: (recs: unknown[]) => void) {
        this.rec = { cb, target: null, opts: null, disconnected: 0 };
        moInstances.push(this.rec);
      }
      observe(target: unknown, opts: Record<string, unknown>): void { this.rec.target = target; this.rec.opts = opts; }
      disconnect(): void { this.rec.disconnected++; }
    }
    class MockRO {
      rec: { cb: (entries: unknown[]) => void; observed: Set<unknown>; disconnected: number };
      constructor(cb: (entries: unknown[]) => void) {
        this.rec = { cb, observed: new Set(), disconnected: 0 };
        roInstances.push(this.rec);
      }
      observe(el: unknown): void { this.rec.observed.add(el); }
      unobserve(el: unknown): void { this.rec.observed.delete(el); }
      disconnect(): void { this.rec.observed.clear(); this.rec.disconnected++; }
    }
    class MockIO {
      rec: { cb: (entries: unknown[]) => void; observed: Set<unknown>; disconnected: number };
      constructor(cb: (entries: unknown[]) => void) {
        this.rec = { cb, observed: new Set(), disconnected: 0 };
        ioInstances.push(this.rec);
      }
      observe(el: unknown): void { this.rec.observed.add(el); }
      unobserve(el: unknown): void { this.rec.observed.delete(el); }
      disconnect(): void { this.rec.observed.clear(); this.rec.disconnected++; }
    }

    (globalThis as Record<string, unknown>)["MutationObserver"] = MockMO;
    (globalThis as Record<string, unknown>)["ResizeObserver"] = MockRO;
    (globalThis as Record<string, unknown>)["IntersectionObserver"] = MockIO;

    try {
      let rectReads = 0;
      const nextBtn = btn("Save and Continue", 1100, 720, 140, 40, "BUTTON", { type: "submit" });
      const origRect = nextBtn.getBoundingClientRect.bind(nextBtn);
      (nextBtn as unknown as Record<string, unknown>)["getBoundingClientRect"] = () => { rectReads++; return origRect(); };
      (nextBtn as unknown as Record<string, unknown>)["isConnected"] = true;
      (nextBtn as unknown as Record<string, unknown>)["nodeType"] = 1;
      (nextBtn as unknown as Record<string, unknown>)["matches"] = (sel: string) => sel.includes("submit") || sel.includes("button");
      pg.lists.primary.push(nextBtn);

      let barScans = 0;
      const bar = new PageEl("DIV", "", rectAt(0, 740, 1280, 60));
      (bar as unknown as Record<string, unknown>)["isConnected"] = true;
      (pg.doc as unknown as Record<string, unknown>)["elementsFromPoint"] = (_x: number, y: number) => {
        barScans++;
        return y > 700 ? [bar] : [];
      };
      (pg.view as unknown as Record<string, unknown>)["getComputedStyle"] = (el: unknown) => ({ position: el === bar ? "fixed" : "static" });

      const ui = mountUi(pg.doc);
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);

      // pageChanged observes structural childList only (no class/style attribute watching).
      const pageMO = moInstances.find(m => m.target === pg.doc.body)!;
      expect(pageMO).toBeDefined();
      expect(pageMO.opts).toEqual({ childList: true, subtree: true });

      // Primary button was registered into IntersectionObserver with ZERO synchronous getBoundingClientRect reads.
      expect(ioInstances.length).toBe(1);
      const io = ioInstances[0]!;
      expect(io.observed.has(nextBtn)).toBe(true);
      expect(rectReads).toBe(0);

      // Initial mount frame runs scanBars once and registers the discovered fixed bar in ResizeObserver.
      pg.advance(32);
      const barsAfterMount = barScans;
      expect(barsAfterMount).toBeGreaterThan(0);
      expect(roInstances[0]!.observed.has(bar)).toBe(true);
      expect(rectReads).toBe(0);

      // Continuous class/style attribute mutations do not trigger scanBars or synchronous getBoundingClientRect.
      for (let i = 0; i < 10; i++) {
        pageMO.cb([{ type: "attributes", attributeName: i % 2 === 0 ? "class" : "style", target: nextBtn, addedNodes: [], removedNodes: [] }]);
      }
      pg.advance(1000);
      expect(barScans).toBe(barsAfterMount);
      expect(rectReads).toBe(0);

      // Delivering async IntersectionObserverEntry moves the dock clear of nextBtn without synchronous rect reads.
      io.cb([{ target: nextBtn, isIntersecting: true, boundingClientRect: rectAt(1100, 720, 140, 40) }]);
      pg.advance(500);
      expect(rectReads).toBe(0);
      const rulesText = asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      expect(rulesText).not.toContain("right: 16px; bottom: 16px;");

      // Adding a new primary button via childList registers it in IO without calling scanBars (non-top-level target).
      const lateBtn = btn("Next", 40, 720, 100, 40, "BUTTON", { type: "button" });
      let lateRectReads = 0;
      const origLate = lateBtn.getBoundingClientRect.bind(lateBtn);
      (lateBtn as unknown as Record<string, unknown>)["getBoundingClientRect"] = () => { lateRectReads++; return origLate(); };
      (lateBtn as unknown as Record<string, unknown>)["isConnected"] = true;
      (lateBtn as unknown as Record<string, unknown>)["nodeType"] = 1;
      (lateBtn as unknown as Record<string, unknown>)["matches"] = (sel: string) => sel.includes("button");
      const innerContainer = new PageEl("DIV", "", rectAt(0, 0, 100, 100));
      pageMO.cb([{ type: "childList", target: innerContainer, addedNodes: [lateBtn], removedNodes: [] }]);
      pg.advance(500);
      expect(io.observed.has(lateBtn)).toBe(true);
      expect(lateRectReads).toBe(0);
      expect(barScans).toBe(barsAfterMount);

      // destroy() disconnects IO, RO, and both MOs.
      ui.destroy();
      expect(io.disconnected).toBe(1);
      expect(roInstances[0]!.disconnected).toBe(1);
      expect(moInstances.reduce((s, m) => s + m.disconnected, 0)).toBe(2);
    } finally {
      (globalThis as Record<string, unknown>)["MutationObserver"] = realMO;
      (globalThis as Record<string, unknown>)["ResizeObserver"] = realRO;
      (globalThis as Record<string, unknown>)["IntersectionObserver"] = realIO;
      pg.end();
    }
  });

  test("minimized and dragged panel with no notices pauses page observers and resumes on expand or notice mount", () => {
    const pg = livePage(1280, 800);
    const realMO = (globalThis as Record<string, unknown>)["MutationObserver"];
    const realRO = (globalThis as Record<string, unknown>)["ResizeObserver"];
    const realIO = (globalThis as Record<string, unknown>)["IntersectionObserver"];

    let pageMoObserved = 0;
    let pageMoDisconnected = 0;
    let ownCb: (() => void) | null = null;
    let ioDisconnected = 0;
    const ioObserved = new Set<unknown>();

    class MockMO {
      cb: () => void;
      isBody = false;
      constructor(cb: () => void) { this.cb = cb; }
      observe(target: unknown): void {
        if (target === pg.doc.body) { this.isBody = true; pageMoObserved++; }
        else { ownCb = this.cb; }
      }
      disconnect(): void { if (this.isBody) pageMoDisconnected++; }
    }
    class MockRO {
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    }
    class MockIO {
      observe(el: unknown): void { ioObserved.add(el); }
      unobserve(el: unknown): void { ioObserved.delete(el); }
      disconnect(): void { ioObserved.clear(); ioDisconnected++; }
    }

    (globalThis as Record<string, unknown>)["MutationObserver"] = MockMO;
    (globalThis as Record<string, unknown>)["ResizeObserver"] = MockRO;
    (globalThis as Record<string, unknown>)["IntersectionObserver"] = MockIO;

    try {
      const nextBtn = btn("Next", 1100, 720, 120, 40, "BUTTON", { type: "submit" });
      (nextBtn as unknown as Record<string, unknown>)["isConnected"] = true;
      pg.lists.primary.push(nextBtn);

      // Dragged position (savedPos provided -> dragged = true).
      const ui = mountUi(pg.doc, { getPos: () => ({ right: 20, bottom: 20 }), setPos: () => {} });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(880, 580, 380, 200);
      pg.advance(32);
      expect(pageMoObserved).toBe(1);
      expect(pageMoDisconnected).toBe(0);
      expect(ioObserved.has(nextBtn)).toBe(true);

      // Minimize panel with no notices -> pauses pageChanged and controlIO.
      p.setMinimized(true);
      ownCb?.();
      expect(pageMoDisconnected).toBe(1);
      expect(ioDisconnected).toBe(1);
      expect(ioObserved.size).toBe(0);

      // Expand panel -> resumes immediately.
      p.setMinimized(false);
      ownCb?.();
      expect(pageMoObserved).toBe(2);
      expect(ioObserved.has(nextBtn)).toBe(true);

      // Minimize again -> pauses.
      p.setMinimized(true);
      ownCb?.();
      expect(pageMoDisconnected).toBe(2);
      expect(ioDisconnected).toBe(2);

      // Mount a notice -> resumes immediately even while minimized.
      const card = notice(pg.doc, "Applied?", { label: "Yes", onClick: () => {} });
      ui.notices.append(card);
      ownCb?.();
      expect(pageMoObserved).toBe(3);
      expect(ioObserved.has(nextBtn)).toBe(true);

      ui.destroy();
    } finally {
      (globalThis as Record<string, unknown>)["MutationObserver"] = realMO;
      (globalThis as Record<string, unknown>)["ResizeObserver"] = realRO;
      (globalThis as Record<string, unknown>)["IntersectionObserver"] = realIO;
      pg.end();
    }
  });

  test("observeRoots registers primary controls inside open shadow roots into IntersectionObserver", () => {
    const pg = livePage(1280, 800);
    const realIO = (globalThis as Record<string, unknown>)["IntersectionObserver"];
    const ioObserved = new Set<unknown>();
    class MockIO {
      observe(el: unknown): void { ioObserved.add(el); }
      unobserve(el: unknown): void { ioObserved.delete(el); }
      disconnect(): void { ioObserved.clear(); }
    }
    (globalThis as Record<string, unknown>)["IntersectionObserver"] = MockIO;
    try {
      const ui = mountUi(pg.doc);
      const srBtn = btn("Submit Application", 1100, 720, 140, 40, "BUTTON", { type: "submit" });
      const fakeShadowRoot = {
        nodeType: 11,
        isConnected: true,
        host: { isConnected: true },
        querySelectorAll(sel: string) { return sel.includes("submit") ? [srBtn] : []; },
      } as unknown as ShadowRoot;
      ui.observeRoots?.([fakeShadowRoot]);
      expect(ioObserved.has(srBtn)).toBe(true);
      ui.destroy();
    } finally {
      (globalThis as Record<string, unknown>)["IntersectionObserver"] = realIO;
      pg.end();
    }
  });
});

