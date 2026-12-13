import { describe, expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import {
  PAGE_CSS, PERSON_EVENT, PRIMARY_WEIGHT, CONTROL_WEIGHT, MAX_AVOID_CONTROLS, SCROLL_CHECK_MS, BUTTON_SELECTOR, FIELD_SELECTOR, PRIMARY_SELECTOR, WORDED_SELECTOR,
  boundControls, computeTipPosition, createNoticeStack, decideDock, isPrimaryLabel, mountUi, normalizePos, notice, noticeCard, overlapOf, panel, scanBars, scanControls, section, tooltip, boardCard,
  type AvoidControl, type AvoidInput, type Box, type PanelOptions, type Pos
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
    asNode(section(doc, "Missed", 3, ["a", "b"], 10)),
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

describe("section", () => {
  const { doc } = fakeDoc();
  const items = Array.from({ length: 25 }, (_, i) => "Field " + i);
  const rows = (el: HTMLElement): string[] => asNode(el).children[1]!.children.map(li => li.textContent);

  test("25 items with max 10 shows 10 and '+15 more'", () => {
    const r = rows(section(doc, "Missed", 25, items, 10));
    expect(r.length).toBe(11);
    expect(r.slice(0, 10)).toEqual(items.slice(0, 10));
    expect(r[10]).toBe("+15 more");
  });

  test("a count above the items given is still reported, never silently dropped", () => {
    const el = section(doc, "Missed", 40, items.slice(0, 5), 10);
    expect(rows(el).at(-1)).toBe("+35 more");
    expect(asNode(el).children[0]!.textContent).toContain("40");
  });

  test("nothing is hidden when the list fits; empty and hostile limits are bounded", () => {
    expect(rows(section(doc, "Missed", 2, ["a", "b"], 10))).toEqual(["a", "b"]);
    expect(rows(section(doc, "Missed", 0, [], 10))).toEqual([]);
    expect(rows(section(doc, "Missed", 25, items, Number.NaN)).length).toBe(11);
    expect(rows(section(doc, "Missed", 25, items, -3)).length).toBe(2);
    expect(rows(section(doc, "Missed", 200, Array.from({ length: 200 }, () => "x"), 1e9)).length).toBe(51);
  });

  test("it is a details card and a selectable row is a real button", () => {
    let hit = 0;
    const el = section(doc, "Missed", 1, [{ text: "Email", onSelect: () => { hit++; } }]);
    expect(asNode(el).tagName).toBe("details");
    expect(asNode(el).children[0]!.tagName).toBe("summary");
    asNode(el).walk().find(n => n.tagName === "button")!.click();
    expect(hit).toBe(1);
  });
});

describe("page text is text", () => {
  const { doc } = fakeDoc();
  const evil = '<script>alert(1)</script><img src=x onerror="x()">';

  test("markup in page text is rendered as text, in every builder", () => {
    const els = [
      section(doc, evil, 1, [evil]),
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
    expect(placed(decideDock(base()))).toEqual({ corner: "br", side: "right", vAnchor: "bottom", right: 16, offset: 16, bottom: 16, top: 584 });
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
      asNode(ui.notices).append(notice); // the notices layer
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
      const saved: Pos[] = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;

      // Single-pointer clicks cycle br -> bl -> tr -> tl -> br; top corners anchor from top edge
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 884px; bottom: 16px; top: auto;");
      expect(stack.getAttribute("data-side")).toBe("left");
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 16px; top: 16px; bottom: auto;");
      expect(stack.getAttribute("data-side")).toBeNull();
      // Switching from bottom to top anchor suppresses transition for one frame to prevent teleporting
      expect(stack.hasAttribute("data-no-anim")).toBe(true);
      pg.advance(32);
      expect(stack.hasAttribute("data-no-anim")).toBe(false);
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 884px; top: 16px; bottom: auto;");
      expect(stack.getAttribute("data-side")).toBe("left");
      asNode(p.move).click();
      expect(rulesText()).toContain("right: 16px; bottom: 16px; top: auto;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(saved).toEqual([
        { mode: "corner", corner: "bl", side: "left", vAnchor: "bottom", right: 884, offset: 16 },
        { mode: "corner", corner: "tr", side: "right", vAnchor: "top", right: 16, offset: 16 },
        { mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 884, offset: 16 },
        { mode: "corner", corner: "br", side: "right", vAnchor: "bottom", right: 16, offset: 16 }
      ]);

      // Arrow keys move to matching corners and prevent default page scrolling
      let prevented = 0;
      const key = (k: string): void => {
        for (const f of asNode(p.move).listeners.get("keydown") ?? []) f({ key: k, preventDefault: () => { prevented++; } });
      };
      key("Tab");
      expect(prevented).toBe(0);
      key("ArrowUp");
      expect(rulesText()).toContain("right: 16px; top: 16px; bottom: auto;");
      expect(stack.getAttribute("data-side")).toBeNull();
      key("ArrowLeft");
      expect(rulesText()).toContain("right: 884px; top: 16px; bottom: auto;");
      expect(stack.getAttribute("data-side")).toBe("left");
      key("ArrowDown");
      expect(rulesText()).toContain("right: 884px; bottom: 16px; top: auto;");
      expect(stack.getAttribute("data-side")).toBe("left");
      key("ArrowRight");
      expect(rulesText()).toContain("right: 16px; bottom: 16px; top: auto;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(prevented).toBe(4);
      expect(saved.length).toBe(8);

      // Once pinned by the user (mode = "corner"), decideDock does not move it back to another corner
      key("ArrowLeft");
      expect(rulesText()).toContain("right: 884px; bottom: 16px; top: auto;");
      pg.advance(1000);
      expect(rulesText()).toContain("right: 884px; bottom: 16px; top: auto;");
    } finally { pg.end(); }
  });

  test("an arrow toward the corner the dock already holds neither moves, persists nor pins it", () => {
    const pg = livePage(1280, 800);
    try {
      const saved: Pos[] = [];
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
      expect(saved).toEqual([{ mode: "corner", corner: "bl", side: "left", vAnchor: "bottom", right: 884, offset: 16 }]);
    } finally { pg.end(); }
  });

  test("move button clamps when viewport is smaller than stack, respects bar lifts, and handles defaultView === null", () => {
    // 1. defaultView === null in fakeDoc does not throw
    const { doc } = fakeDoc();
    const savedNull: Pos[] = [];
    const uiNull = mountUi(doc, { setPos: p => { savedNull.push(p); } });
    const pNull = panel(doc, opts());
    uiNull.dock.append(pNull.el);
    uiNull.drag(pNull.dragHandle, pNull.move);
    expect(() => asNode(pNull.move).click()).not.toThrow();
    expect(savedNull).toEqual([{ mode: "corner", corner: "bl", side: "left", vAnchor: "bottom", right: 0, offset: 0 }]);

    // 2. viewport smaller than stack clamps to >= 0
    const small = livePage(300, 120);
    try {
      const savedSmall: Pos[] = [];
      const ui = mountUi(small.doc, { setPos: p => { savedSmall.push(p); } });
      const p = panel(small.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(0, 0, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(0, 0, 380, 200);
      ui.drag(p.dragHandle, p.move);
      asNode(p.move).click();
      expect(savedSmall).toEqual([{ mode: "corner", corner: "br", side: "right", vAnchor: "bottom", right: 0, offset: 0 }]);
    } finally { small.end(); }

    // 3. sticky footer bar lifts bottom corners
    const withBar = livePage(1280, 800);
    try {
      const bar = new PageEl("DIV", "", rectAt(0, 740, 1280, 60));
      (withBar.doc as unknown as Record<string, unknown>)["elementsFromPoint"] = (_x: number, y: number) => y > 700 ? [bar] : [];
      (withBar.view as unknown as Record<string, unknown>)["getComputedStyle"] = (el: unknown) => ({ position: el === bar ? "fixed" : "static" });
      const savedBar: Pos[] = [];
      const ui = mountUi(withBar.doc, { setPos: p => { savedBar.push(p); } });
      const p = panel(withBar.doc, opts());
      ui.dock.append(p.el);
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      asNode(p.move).click();
      expect(savedBar).toEqual([{ mode: "corner", corner: "bl", side: "left", vAnchor: "bottom", right: 884, offset: 76 }]);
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
      const filler = Array.from({ length: 1700 }, (_, i) => btn("Item " + i, 10, 5000 + i, 80, 20));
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
});

describe("stack vertical scrolling and symmetric margins", () => {
  test(".stack uses overflow: visible and delegates vertical scrolling to .stack-scroll with shadow clearance", () => {
    const stackBlock = blockAfter(PAGE_CSS, 0, ".stack {");
    expect(stackBlock).toContain("width: min(380px, calc(100vw - 32px));");
    expect(stackBlock).toContain("max-height: calc(100vh - 32px);");
    expect(stackBlock).toContain("overflow: visible;");
    expect(stackBlock).not.toContain("overflow-y: auto;");
    expect(stackBlock).toContain("pointer-events: none;");

    const scrollBlock = blockAfter(PAGE_CSS, 0, ".stack-scroll {");
    expect(scrollBlock).toContain("overflow-y: auto;");
    expect(scrollBlock).toContain("overscroll-behavior: contain;");
    expect(scrollBlock).toContain("margin: -24px -20px -24px -20px;");
    expect(scrollBlock).toContain("padding: 24px 20px 24px 20px;");

    const dockBlock = blockAfter(PAGE_CSS, 0, ".dock {");
    expect(dockBlock).toContain("flex-shrink: 0;");
    expect(PAGE_CSS).toContain(".stack[data-no-anim] { transition: none; }");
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
      const saved: Pos[] = [];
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
      expect(rulesText()).toContain("right: 16px; bottom: 16px; top: auto;");

      // Moving to top-right (br -> bl -> tr) anchors from top edge with 16px offset.
      asNode(p.move).click(); // bl
      asNode(p.move).click(); // tr
      expect(saved).toEqual([
        { mode: "corner", corner: "bl", side: "left", vAnchor: "bottom", right: 884, offset: 16 },
        { mode: "corner", corner: "tr", side: "right", vAnchor: "top", right: 16, offset: 16 }
      ]);

      // Even when scrolled so children extend both above and below the stack box, footprint stays clamped to 468px.
      asNode(n).rect = rectAt(884, -184, 380, 84);
      asNode(p.el).rect = rectAt(884, -92, 380, 808);
      asNode(p.move).click(); // tl
      expect(saved[2]).toEqual({ mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 884, offset: 16 });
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
      expect(rules).toContain("right: 884px; bottom: 16px; top: auto;");
    } finally { pg.end(); }
  });
});

describe("anchor state machine, legacy migration, and drag clamping", () => {
  test("normalizePos migrates legacy right/bottom positions and sanitizes malformed inputs", () => {
    expect(normalizePos(null)).toBeNull();
    expect(normalizePos(undefined)).toBeNull();
    expect(normalizePos("bad")).toBeNull();
    expect(normalizePos({})).toBeNull();
    expect(normalizePos({ right: 42, bottom: 88 })).toEqual({
      mode: "free", side: "right", vAnchor: "bottom", right: 42, offset: 88
    });
    expect(normalizePos({ right: -5, bottom: Number.NaN })).toEqual({
      mode: "free", side: "right", vAnchor: "bottom", right: 0, offset: 16
    });
    expect(normalizePos({ mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 884, offset: 16 })).toEqual({
      mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 884, offset: 16
    });
    expect(normalizePos({ mode: "corner", corner: "bogus", side: "left", vAnchor: "top", right: 100, offset: 20 })).toEqual({
      mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 100, offset: 20
    });
    expect(normalizePos({ mode: "free", side: "left", vAnchor: "top", right: 320, offset: 24 })).toEqual({
      mode: "free", side: "left", vAnchor: "top", right: 320, offset: 24
    });
  });

  test("decideDock handles auto, corner, and free modes with live viewport clamping and edge anchoring", () => {
    // 1. corner mode: pinned to tl, stays at top-left and recomputes right/offset on resize without switching corners
    const cornerWide = decideDock({
      viewport: { width: 1280, height: 800 },
      size: { width: 380, height: 200 },
      stackWidth: 380,
      controls: [],
      bars: [{ left: 0, top: 0, right: 1280, bottom: 56 }],
      mode: "corner",
      current: "tl",
      dragged: null,
    });
    expect(cornerWide).toEqual({
      action: "clear",
      placement: { corner: "tl", side: "left", vAnchor: "top", right: 884, offset: 72, top: 72, bottom: 528 }
    });

    // Narrower viewport: corner mode keeps tl pinned at left=16px (right = 700 - 380 - 16 = 304) and top=16px
    const cornerNarrow = decideDock({
      viewport: { width: 700, height: 500 },
      size: { width: 380, height: 320 },
      stackWidth: 380,
      controls: [],
      bars: [],
      mode: "corner",
      current: "tl",
      dragged: null,
    });
    expect(cornerNarrow).toEqual({
      action: "clear",
      placement: { corner: "tl", side: "left", vAnchor: "top", right: 304, offset: 16, top: 16, bottom: 164 }
    });

    // Primary overlap in corner mode yields without changing corners
    const cornerYield = decideDock({
      viewport: { width: 1280, height: 800 },
      size: { width: 380, height: 200 },
      stackWidth: 380,
      controls: [{ box: { left: 40, top: 40, right: 160, bottom: 80 }, weight: PRIMARY_WEIGHT }],
      bars: [],
      mode: "corner",
      current: "tl",
      dragged: null,
    });
    expect(cornerYield.action).toBe("yield");
    if (cornerYield.action === "yield") expect(cornerYield.placement?.corner).toBe("tl");

    // 2. free mode: clamps off-screen offsets to live viewport bounds while preserving vAnchor
    const freeClamped = decideDock({
      viewport: { width: 800, height: 600 },
      size: { width: 380, height: 240 },
      stackWidth: 380,
      controls: [],
      bars: [],
      mode: "free",
      current: null,
      dragged: { right: 1500, offset: 900, vAnchor: "top", side: "left" },
    });
    expect(freeClamped).toEqual({
      action: "clear",
      placement: { corner: null, side: "left", vAnchor: "top", right: 420, offset: 360, top: 360, bottom: 0 }
    });
  });

  test("pointer drag clamps at all four viewport edges and selects the nearest vertical anchor on release", () => {
    const pg = livePage(1280, 800);
    const docListeners = new Map<string, Set<(ev: unknown) => void>>();
    const d = pg.doc as unknown as Record<string, unknown>;
    d["addEventListener"] = (t: string, fn: (ev: unknown) => void) => {
      (docListeners.get(t) ?? docListeners.set(t, new Set()).get(t)!).add(fn);
    };
    d["removeEventListener"] = (t: string, fn: (ev: unknown) => void) => {
      docListeners.get(t)?.delete(fn);
    };
    const emitDoc = (t: string, ev: unknown): void => {
      for (const fn of [...(docListeners.get(t) ?? [])]) fn(ev);
    };
    try {
      const saved: Pos[] = [];
      const ui = mountUi(pg.doc, { setPos: p => { saved.push(p); } });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      asNode(p.el).rect = rectAt(884, 584, 380, 200);
      stack.rect = rectAt(884, 584, 380, 200);
      ui.drag(p.dragHandle, p.move);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      const fireHandle = (ev: unknown): void => {
        for (const fn of asNode(p.dragHandle).listeners.get("pointerdown") ?? []) fn(ev);
      };

      // Drag far past top-left corner: clamps to maxRight = 1280 - 380 = 900, maxOffset = 800 - 200 = 600
      fireHandle({ button: 0, clientX: 900, clientY: 600 });
      emitDoc("pointermove", { clientX: -500, clientY: -500 });
      expect(rulesText()).toContain("right: 900px; bottom: 600px; top: auto;");
      // Drag far past bottom-right corner: clamps to right = 0, bottom = 0
      emitDoc("pointermove", { clientX: 2500, clientY: 2500 });
      expect(rulesText()).toContain("right: 0px; bottom: 0px; top: auto;");
      // Drag into top half (top = 40px -> bottom = 560px) and release -> selects vAnchor = "top", offset = 40
      emitDoc("pointermove", { clientX: 100, clientY: 56 });
      emitDoc("pointerup", {});
      expect(rulesText()).toContain("right: 816px; top: 40px; bottom: auto;");
      expect(stack.getAttribute("data-side")).toBe("left");
      expect(saved.at(-1)).toEqual({ mode: "free", side: "left", vAnchor: "top", right: 816, offset: 40 });

      // Drag from top-anchored position into bottom half (top = 500 -> bottom = 100) and release -> selects vAnchor = "bottom", offset = 100
      fireHandle({ button: 0, clientX: 100, clientY: 50 });
      emitDoc("pointermove", { clientX: 700, clientY: 510 });
      emitDoc("pointerup", {});
      expect(rulesText()).toContain("right: 216px; bottom: 100px; top: auto;");
      expect(stack.getAttribute("data-side")).toBeNull();
      expect(saved.at(-1)).toEqual({ mode: "free", side: "right", vAnchor: "bottom", right: 216, offset: 100 });
    } finally { pg.end(); }
  });

  test("mount restoration and window resize clamp legacy off-screen positions and keep top-anchored panels growing downward", () => {
    const pg = livePage(1280, 800);
    try {
      // Restore an off-screen legacy { right, bottom } position
      const ui = mountUi(pg.doc, { getPos: () => ({ right: 5000, bottom: 5000 }) });
      const p = panel(pg.doc, opts());
      ui.dock.append(p.el);
      const stack = asNode(ui.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      asNode(p.el).rect = rectAt(0, 0, 380, 200);
      stack.rect = rectAt(0, 0, 380, 200);
      const rulesText = (): string => asNode(ui.root).children.filter(c => c.tagName === "style")[1]!.textContent;

      pg.advance(100);
      expect(rulesText()).toContain("right: 900px; bottom: 600px; top: auto;");

      // Shrink viewport to 700x500 -> clamps again immediately on resize
      (pg.root as unknown as Record<string, unknown>)["clientWidth"] = 700;
      (pg.root as unknown as Record<string, unknown>)["clientHeight"] = 500;
      pg.view.innerWidth = 700;
      pg.view.innerHeight = 500;
      for (const fn of [...(pg.listeners.get("resize") ?? [])]) fn();
      pg.advance(SCROLL_CHECK_MS + 50);
      expect(rulesText()).toContain("right: 320px; bottom: 300px; top: auto;");
      ui.destroy();

      // Top-anchored corner-pinned panel keeps top: 16px fixed when panel expands from 200px to 360px
      const ui2 = mountUi(pg.doc, {
        getPos: () => ({ mode: "corner", corner: "tl", side: "left", vAnchor: "top", right: 304, offset: 16 })
      });
      const p2 = panel(pg.doc, opts());
      ui2.dock.append(p2.el);
      const stack2 = asNode(ui2.root).children.find(c => (c.attrs.get("class") ?? "") === "stack")!;
      asNode(p2.el).rect = rectAt(16, 16, 380, 200);
      stack2.rect = rectAt(16, 16, 380, 200);
      const rules2 = (): string => asNode(ui2.root).children.filter(c => c.tagName === "style")[1]!.textContent;
      pg.advance(100);
      expect(rules2()).toContain("right: 304px; top: 16px; bottom: auto;");

      // Simulate expanding a Missed card (height grows to 360px)
      asNode(p2.el).rect = rectAt(16, 16, 380, 360);
      stack2.rect = rectAt(16, 16, 380, 360);
      for (const fn of [...(pg.listeners.get("resize") ?? [])]) fn();
      pg.advance(SCROLL_CHECK_MS + 50);
      expect(rules2()).toContain("right: 304px; top: 16px; bottom: auto;");
      ui2.destroy();
    } finally { pg.end(); }
  });
});


