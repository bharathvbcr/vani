import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { Answer, FieldInfo, Match } from "../src/types";
import type { FieldRef } from "../src/extract";
import {
  COLORS, DESC_OK_ID, DESC_OK_TEXT, DESC_REVIEW_ID, DESC_REVIEW_TEXT,
  clearMarks, fillRef, onMarksChanged,
} from "../src/fill";
import {
  MAX_FIELD_BADGES, PAGE_CSS, computeBadgePos, fieldBadge, mountUi, tooltip,
} from "../src/pageui";
import { FakeDoc, FakeEl, FakeInput } from "./fakedom";

class RichFakeNode {
  attrs = new Map<string, string>();
  children: RichFakeNode[] = [];
  listeners = new Map<string, Array<(e: unknown) => void>>();
  parent: RichFakeNode | null = null;
  shadow: RichFakeNode | null = null;
  own = "";
  rect = { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
  style: Record<string, string> = {};
  constructor(public tagName: string) {}
  getBoundingClientRect() { return this.rect; }
  get isConnected(): boolean { let n: RichFakeNode | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  hasAttribute(k: string): boolean { return this.attrs.has(k); }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  append(...nodes: RichFakeNode[]): void { for (const n of nodes) { n.parent = this; this.children.push(n); } }
  remove(): void { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
  attachShadow(): RichFakeNode { this.shadow = new RichFakeNode("#shadow-root"); this.shadow.parent = this; return this.shadow; }
  addEventListener(t: string, fn: (e: unknown) => void): void { this.listeners.set(t, [...(this.listeners.get(t) ?? []), fn]); }
  removeEventListener(): void {}
  fire(t: string, ev: object = {}): void { for (const f of this.listeners.get(t) ?? []) f(ev); }
  walk(): RichFakeNode[] { return [this, ...this.children.flatMap(c => c.walk())]; }
  html(): string {
    const a = [...this.attrs].map(([k, v]) => " " + k + '="' + v.replace(/&/g, "&amp;").replace(/"/g, "&quot;") + '"').join("");
    const esc = this.own.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
    return "<" + this.tagName + a + ">" + esc + this.children.map(c => c.html()).join("") + "</" + this.tagName + ">";
  }
}

function makeRichDoc(vw = 1280, vh = 800) {
  const root = new RichFakeNode("#document-root");
  const body = new RichFakeNode("body");
  root.append(body);
  const viewListeners = new Map<string, Array<() => void>>();
  const rafQueue: Array<() => void> = [];
  const docObj = {
    documentElement: Object.assign(root, { clientWidth: vw, clientHeight: vh }),
    body,
    hidden: false,
    defaultView: {
      innerWidth: vw,
      innerHeight: vh,
      addEventListener(t: string, fn: () => void) { viewListeners.set(t, [...(viewListeners.get(t) ?? []), fn]); },
      removeEventListener(t: string, fn: () => void) { viewListeners.set(t, (viewListeners.get(t) ?? []).filter(f => f !== fn)); },
      requestAnimationFrame(fn: () => void) { rafQueue.push(fn); return rafQueue.length; },
      cancelAnimationFrame() {},
      setTimeout,
      clearTimeout,
      setInterval: () => 1,
      clearInterval() {},
    },
    createElement: (t: string) => new RichFakeNode(t),
    createElementNS: (_ns: string, t: string) => new RichFakeNode(t),
    querySelectorAll(sel: string) {
      if (sel === "[data-vani-fill]") return body.walk().filter(n => n.hasAttribute("data-vani-fill"));
      return [];
    },
    addEventListener() {},
    removeEventListener() {},
  };
  return {
    doc: docObj as unknown as Document,
    body,
    flushRaf() { while (rafQueue.length) rafQueue.shift()!(); },
    fireView(t: string) { for (const fn of viewListeners.get(t) ?? []) fn(); },
  };
}

class HostDescDoc extends FakeDoc {
  createdSpans: FakeEl[] = [];
  createElement(tag: string): FakeEl {
    const el = new FakeEl(this, tag);
    Object.defineProperty(el, "textContent", {
      get() { return el.text; },
      set(v: string) { el.text = v; },
      configurable: true,
    });
    const origSet = el.setAttribute.bind(el);
    el.setAttribute = (k: string, v: string) => {
      origSet(k, v);
      if (k === "id") this.ids.set(v, el);
    };
    this.createdSpans.push(el);
    return el;
  }
}

const savedGlobals: Record<string, unknown> = {};
beforeAll(() => {
  savedGlobals["Node"] = (globalThis as Record<string, unknown>)["Node"];
  savedGlobals["NodeFilter"] = (globalThis as Record<string, unknown>)["NodeFilter"];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => {
  clearMarks({ querySelectorAll: () => [] } as unknown as ParentNode);
  Object.assign(globalThis, savedGlobals);
});

const mkInfo = (label: string): FieldInfo => ({
  kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], multi: false,
});
const mkAnswer = (key: string, value: string[], review = false): Answer => ({
  key, labels: [], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review,
});
const mkMatch = (key: string, value: string[], review = false): Match => ({
  answer: mkAnswer(key, value, review), via: review ? "fuzzy" : "label", score: review ? 0.65 : 0.95, value, review,
});
const mkRef = (el: FakeEl, label: string): FieldRef => ({
  info: mkInfo(label), els: [el as unknown as HTMLElement], widget: "native", manual: "",
});

describe("contrast tokens and patterned outlines (WCAG 1.4.1, 1.4.11)", () => {
  test("COLORS.review is #b45309 and COLORS.ok is #2e8b57", () => {
    expect(COLORS.review).toBe("#b45309");
    expect(COLORS.ok).toBe("#2e8b57");
  });

  test("mark() applies 2px solid #2e8b57 for ok and 2px dashed #b45309 for review", async () => {
    const doc = new HostDescDoc();
    const okInput = new FakeInput(doc, () => {}, "input");
    const revInput = new FakeInput(doc, () => {}, "input");
    doc.body.append(okInput);
    doc.body.append(revInput);

    await fillRef(mkRef(okInput, "First name"), mkMatch("first name", ["Ada"], false));
    await fillRef(mkRef(revInput, "Summary"), mkMatch("summary", ["Staff engineer"], true));

    expect(okInput.style["outline"]).toBe("2px solid #2e8b57");
    expect(okInput.attrs["data-vani-fill"]).toBe("ok");
    expect(revInput.style["outline"]).toBe("2px dashed #b45309");
    expect(revInput.attrs["data-vani-fill"]).toBe("review");

    clearMarks(doc as unknown as ParentNode);
    expect(okInput.style["outline"]).toBe("");
    expect(revInput.style["outline"]).toBe("");
  });
});

describe("host-DOM aria-describedby lifecycle and privacy guardrail (ARIA1)", () => {
  test("mark() injects generic hidden host nodes without data-vani-why or personal data", async () => {
    const doc = new HostDescDoc();
    const secret = "super-secret-answer-9941";
    const input = new FakeInput(doc, () => {}, "input");
    doc.body.append(input);

    await fillRef(mkRef(input, "Phone"), mkMatch("phone", [secret], true));

    const okNode = doc.getElementById(DESC_OK_ID);
    const revNode = doc.getElementById(DESC_REVIEW_ID);
    expect(okNode).not.toBeNull();
    expect(revNode).not.toBeNull();
    expect(okNode!.textContent).toBe(DESC_OK_TEXT);
    expect(revNode!.textContent).toBe(DESC_REVIEW_TEXT);
    expect(okNode!.textContent).not.toContain(secret);
    expect(revNode!.textContent).not.toContain(secret);
    expect(revNode!.textContent).not.toContain(input.attrs["data-vani-why"] ?? "never");
    expect(okNode!.style["position"]).toBe("absolute");
    expect(okNode!.style["width"]).toBe("1px");
    clearMarks(doc as unknown as ParentNode);
  });

  test("mark() appends Vani ID preserving existing host aria-describedby IDs and unmark() restores them", async () => {
    const doc = new HostDescDoc();
    const withExisting = new FakeInput(doc, () => {}, "input");
    withExisting.setAttribute("aria-describedby", "host-hint host-error");
    const withoutExisting = new FakeInput(doc, () => {}, "input");
    doc.body.append(withExisting);
    doc.body.append(withoutExisting);

    await fillRef(mkRef(withExisting, "Email"), mkMatch("email", ["a@example.com"], false));
    await fillRef(mkRef(withoutExisting, "City"), mkMatch("city", ["Seattle"], true));

    expect(withExisting.getAttribute("aria-describedby")).toBe(`host-hint host-error ${DESC_OK_ID}`);
    expect(withoutExisting.getAttribute("aria-describedby")).toBe(DESC_REVIEW_ID);

    // Re-marking from ok -> review replaces vani-desc-ok with vani-desc-review without duplicates.
    await fillRef(mkRef(withExisting, "Email"), mkMatch("email", ["b@example.com"], true), { overwrite: true });
    expect(withExisting.getAttribute("aria-describedby")).toBe(`host-hint host-error ${DESC_REVIEW_ID}`);

    // Host portal adds another error ID while marked: unmark must keep it.
    withExisting.setAttribute("aria-describedby", `host-hint host-error ${DESC_REVIEW_ID} host-live-err`);

    clearMarks(doc as unknown as ParentNode);
    expect(withExisting.getAttribute("aria-describedby")).toBe("host-hint host-error host-live-err");
    expect(withoutExisting.getAttribute("aria-describedby")).toBeNull();
  });

  test("onMarksChanged fires on mark and clearMarks", async () => {
    const doc = new HostDescDoc();
    const input = new FakeInput(doc, () => {}, "input");
    doc.body.append(input);
    let calls = 0;
    const stop = onMarksChanged(() => { calls++; });
    try {
      await fillRef(mkRef(input, "Name"), mkMatch("name", ["Ada"], false));
      expect(calls).toBeGreaterThanOrEqual(1);
      const afterMark = calls;
      clearMarks(doc as unknown as ParentNode);
      expect(calls).toBeGreaterThan(afterMark);
    } finally {
      stop();
    }
  });
});

describe("anchored badge geometry and cap (computeBadgePos)", () => {
  const vp = { width: 1024, height: 768 };
  const badge = { width: 72, height: 22 };

  test("places badge above top-right of input without overlapping it", () => {
    const rect = { left: 100, top: 200, right: 400, bottom: 236, width: 300, height: 36 };
    const pos = computeBadgePos(rect, badge, vp);
    expect(pos).toEqual({ left: 328, top: 174 });
    expect(pos!.top + badge.height).toBeLessThan(rect.top);
  });

  test("flips badge below input when near top edge, still without overlapping", () => {
    const rect = { left: 100, top: 10, right: 400, bottom: 46, width: 300, height: 36 };
    const pos = computeBadgePos(rect, badge, vp);
    expect(pos).toEqual({ left: 328, top: 50 });
    expect(pos!.top).toBeGreaterThan(rect.bottom);
  });

  test("clamps badge horizontally inside narrow viewports", () => {
    const rect = { left: 10, top: 120, right: 40, bottom: 150, width: 30, height: 30 };
    const pos = computeBadgePos(rect, badge, { width: 320, height: 640 });
    expect(pos).not.toBeNull();
    expect(pos!.left).toBeGreaterThanOrEqual(4);
    expect(pos!.left + badge.width).toBeLessThanOrEqual(316);
  });

  test("returns null for off-screen or zero-sized targets", () => {
    expect(computeBadgePos({ left: 10, top: -80, right: 200, bottom: -10, width: 190, height: 70 }, badge, vp)).toBeNull();
    expect(computeBadgePos({ left: 10, top: 800, right: 200, bottom: 840, width: 190, height: 40 }, badge, vp)).toBeNull();
    expect(computeBadgePos({ left: 10, top: 100, right: 10, bottom: 100, width: 0, height: 0 }, badge, vp)).toBeNull();
  });
});

describe("Shadow DOM field badges, live region, and hoverable popover (pageui.ts)", () => {
  test("fieldBadge builds accessible Match and Review buttons with distinct icons and no inline style", () => {
    const { doc } = makeRichDoc();
    const okBtn = fieldBadge(doc, "ok", 0) as unknown as RichFakeNode;
    const revBtn = fieldBadge(doc, "review", 1) as unknown as RichFakeNode;

    expect(okBtn.getAttribute("type")).toBe("button");
    expect(okBtn.getAttribute("class")).toContain("badge-ok");
    expect(okBtn.getAttribute("aria-label")).toContain("Match");
    expect(okBtn.textContent).toBe("Match");
    expect(okBtn.html()).not.toContain("style=");

    expect(revBtn.getAttribute("type")).toBe("button");
    expect(revBtn.getAttribute("class")).toContain("badge-rev");
    expect(revBtn.getAttribute("aria-label")).toContain("Review");
    expect(revBtn.textContent).toBe("Review");
    expect(revBtn.html()).not.toContain("style=");

    const okPath = okBtn.walk().find(n => n.tagName === "path")!.getAttribute("d");
    const revPath = revBtn.walk().find(n => n.tagName === "path")!.getAttribute("d");
    expect(okPath).not.toBe(revPath);
    for (const s of [...okBtn.walk(), ...revBtn.walk()].filter(n => n.tagName === "svg")) {
      expect(s.getAttribute("aria-hidden")).toBe("true");
    }
  });

  test("syncBadges renders badges in overlay, positions via shadow style rules, hides off-screen, and wires events", () => {
    const { doc, body } = makeRichDoc(1024, 768);
    const f1 = new RichFakeNode("input");
    f1.setAttribute("data-vani-fill", "ok");
    f1.setAttribute("data-vani-why", "Matched label");
    f1.rect = { left: 100, top: 200, right: 360, bottom: 236, width: 260, height: 36 };
    const f2 = new RichFakeNode("input");
    f2.setAttribute("data-vani-fill", "review");
    f2.setAttribute("data-vani-why", "Fuzzy match");
    f2.rect = { left: 100, top: -100, right: 360, bottom: -60, width: 260, height: 40 };
    body.append(f1, f2);

    const ui = mountUi(doc);
    const events: string[] = [];
    ui.syncBadges({
      onActivate: (t) => events.push("activate:" + t.getAttribute("data-vani-fill")),
      onFocus: (t) => events.push("focus:" + t.getAttribute("data-vani-fill")),
      onHover: (t) => events.push("hover:" + t.getAttribute("data-vani-fill")),
    });

    const overlay = ui.overlay as unknown as RichFakeNode;
    const badges = overlay.walk().filter(n => n.tagName === "button");
    expect(badges.length).toBe(2);
    expect(badges[0]!.hasAttribute("hidden")).toBe(false);
    expect(badges[1]!.hasAttribute("hidden")).toBe(true);

    const rulesText = (ui.root as unknown as RichFakeNode).children[1]!.textContent;
    expect(rulesText).toContain('.field-badge[data-b="0"] { left: 288px; top: 174px; }');
    expect(rulesText).not.toContain('data-b="1"');

    // Scroll f2 into view and resync.
    f2.rect = { left: 100, top: 300, right: 360, bottom: 340, width: 260, height: 40 };
    ui.syncBadges();
    expect(badges[1]!.hasAttribute("hidden")).toBe(false);
    const updatedRules = (ui.root as unknown as RichFakeNode).children[1]!.textContent;
    expect(updatedRules).toContain('.field-badge[data-b="1"] { left: 288px; top: 274px; }');

    badges[0]!.fire("focus");
    badges[0]!.fire("click");
    badges[1]!.fire("pointerenter");
    expect(events).toEqual(["focus:ok", "activate:ok", "hover:review"]);

    ui.destroy();
  });

  test("syncBadges caps tracked fields at MAX_FIELD_BADGES", () => {
    const { doc, body } = makeRichDoc(1024, 768);
    for (let i = 0; i < MAX_FIELD_BADGES + 25; i++) {
      const f = new RichFakeNode("input");
      f.setAttribute("data-vani-fill", "ok");
      f.rect = { left: 20, top: 40, right: 200, bottom: 70, width: 180, height: 30 };
      body.append(f);
    }
    const ui = mountUi(doc);
    ui.syncBadges();
    const badges = (ui.overlay as unknown as RichFakeNode).walk().filter(n => n.tagName === "button");
    expect(badges.length).toBe(MAX_FIELD_BADGES);
    ui.destroy();
  });

  test("closed Shadow DOM polite live region announces clipped reasons", () => {
    const { doc } = makeRichDoc();
    const ui = mountUi(doc);
    const live = (ui.root as unknown as RichFakeNode).walk().find(n => n.getAttribute("aria-live") === "polite");
    expect(live).toBeDefined();
    expect(live!.getAttribute("role")).toBe("status");
    expect(live!.getAttribute("aria-atomic")).toBe("true");
    ui.announce("Review:\x07Fuzzy match on Work authorization\nwith extra detail");
    expect(live!.textContent).toBe("Review: Fuzzy match on Work authorization with extra detail");
    ui.destroy();
  });

  test("tooltip supports rev tone and PAGE_CSS makes overlay tooltips hoverable", () => {
    const { doc } = makeRichDoc();
    const revTip = tooltip(doc, "Review", "Check this value", "rev") as unknown as RichFakeNode;
    expect(revTip.getAttribute("role")).toBe("tooltip");
    expect(revTip.html()).toContain("badge-rev");
    expect(PAGE_CSS).toContain(".overlay > .tip { pointer-events: auto; }");
  });
});

describe("content.ts keyboard/hover/Escape popover wiring and popup.html legend", () => {
  const contentSrc = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
  const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");

  test("content.ts wires focusin, focusout, pointerover, pointerout, pointerenter/leave on tipEl, and Escape dismissal", () => {
    const start = contentSrc.indexOf("function showFieldTooltip(");
    const end = contentSrc.indexOf("// --- build or choose a resume");
    const slice = contentSrc.slice(start, end);
    expect(slice).toContain('addEventListener("focusin"');
    expect(slice).toContain('addEventListener("focusout"');
    expect(slice).toContain('addEventListener("pointerover"');
    expect(slice).toContain('addEventListener("pointerout"');
    expect(slice).toContain('tipEl.addEventListener("pointerenter"');
    expect(slice).toContain('tipEl.addEventListener("pointerleave"');
    expect(slice).toContain('e.key === "Escape" && tipEl');
    expect(slice).toContain("u.announce(");
    expect(slice).toContain("onMarksChanged(");
    // Escape dismissal must not call .focus() to shift focus away from the active control.
    expect(slice).not.toContain(".focus(");
  });

  test("popup.html explains both patterned outlines and in-page status badges without color-only wording", () => {
    expect(popupHtml).toContain("Solid green outline and Match badge = match, dashed amber outline and Review badge = review.");
    expect(popupHtml).toContain("Dashed amber outlines and Review badges mean review the field before you submit.");
    expect(popupHtml).not.toContain("Green outline = match, yellow = review.");
    expect(popupHtml).not.toContain("Yellow means review it before you submit.");
  });
});
