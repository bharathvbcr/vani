import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS, mountUi, notice, noticeCard, panel, section, tooltip, boardCard, type PanelOptions } from "../src/pageui";

// bun has no DOM, so this is the small slice of one that pageui.ts uses.
class FakeNode {
  attrs = new Map<string, string>();
  children: FakeNode[] = [];
  listeners = new Map<string, Array<(e: unknown) => void>>();
  parent: FakeNode | null = null;
  shadow: FakeNode | null = null;
  own = "";
  constructor(public tagName: string) {}
  get isConnected(): boolean { let n: FakeNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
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
});

describe("source hygiene", () => {
  test("PAGE_CSS and the module source are ASCII only", () => {
    const src = readFileSync(join(import.meta.dir, "../src/pageui.ts"), "utf8");
    expect(/[^\x00-\x7f]/.test(PAGE_CSS)).toBe(false);
    expect(/[^\x00-\x7f]/.test(src)).toBe(false);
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
    expect(n.getAttribute("role")).toBe("status");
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
    expect(asNode(p.fill).getAttribute("aria-label")).toBe("Fill (Alt+F)");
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
