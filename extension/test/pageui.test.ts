import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  PAGE_CSS, PERSON_EVENT, PRIMARY_WEIGHT, CONTROL_WEIGHT, MAX_AVOID_CONTROLS, boundControls, decideDock, isPrimaryLabel, mountUi, notice, noticeCard, panel, section, tooltip, boardCard,
  type AvoidControl, type AvoidInput, type Box, type PanelOptions
} from "../src/pageui";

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

  test("it stays in the current corner unless another is clearly better (no hopping while scrolling)", () => {
    // one small field in each corner, all the same weight: a tie
    const each = [ctl(box(30, 700, 60, 30)), ctl(box(1100, 700, 60, 30)), ctl(box(1100, 40, 60, 30)), ctl(box(30, 40, 60, 30))];
    expect(placed(decideDock(base({ controls: each, current: "bl" }))).corner).toBe("bl");
    expect(placed(decideDock(base({ controls: each, current: null }))).corner).toBe("br");
    // now the current corner covers four fields and the others one each: moving is clearly better
    const crowded = [ctl(box(40, 600, 100, 30)), ctl(box(40, 650, 100, 30)), ctl(box(40, 700, 100, 30))];
    expect(placed(decideDock(base({ controls: [...each, ...crowded], current: "bl" }))).corner).toBe("br");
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

  test("controls everywhere that are not primary: the dock still goes to the least-covered corner, no fold", () => {
    const corners = [box(900, 600, 300, 100), box(20, 600, 300, 100), box(900, 40, 300, 100), box(20, 40, 300, 100)];
    expect(decideDock(base({ controls: corners.map(b => ctl(b)) })).action).toBe("place");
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

  test("a sliver of a huge control is not covering it", () => {
    const page = ctl(box(0, 0, 1280, 800), PRIMARY_WEIGHT);   // a full-page element mislabelled primary
    expect(decideDock(base({ controls: [page], dragged: { right: 16, bottom: 16, side: "right" } })).action).toBe("clear");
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
    key({ key: "Escape", isTrusted: true });
    expect(seen).toEqual([true]);
    expect(asNode(p.el).attrs.has("data-min")).toBe(true);
    key({ key: "Escape", isTrusted: true });
    expect(seen).toEqual([true]);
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
