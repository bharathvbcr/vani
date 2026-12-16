import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  focusLanded, handoffFocus, hasFocusWithin, observeOverflowTabindex, patchAttr, patchText,
  reconcileKeyedChildren, setButtonHandler, stableElementKey, syncOverflowTabindex,
} from "../src/reconcile";

class TestEl {
  attrs = new Map<string, string>();
  children: TestEl[] = [];
  parent: TestEl | null = null;
  own = "";
  listeners = new Map<string, Array<(ev: unknown) => void>>();
  activeElement: TestEl | null = null;
  insertCalls = 0;
  removeCalls = 0;
  constructor(public tagName: string) {}
  get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.own = v; this.children = []; }
  getAttribute(k: string): string | null { return this.attrs.get(k) ?? null; }
  setAttribute(k: string, v: string): void { this.attrs.set(k, String(v)); }
  removeAttribute(k: string): void { this.attrs.delete(k); }
  hasAttribute(k: string): boolean { return this.attrs.has(k); }
  contains(n: TestEl | null): boolean { return n === this || this.children.some(c => c.contains(n)); }
  getRootNode(): TestEl {
    let n: TestEl = this;
    while (n.parent) n = n.parent;
    return n;
  }
  append(...nodes: TestEl[]): void {
    for (const n of nodes) {
      if (n.parent) n.remove();
      n.parent = this;
      this.children.push(n);
    }
  }
  insertBefore(node: TestEl, ref: TestEl | null): TestEl {
    this.insertCalls++;
    if (node.parent) {
      node.parent.children = node.parent.children.filter(c => c !== node);
    }
    node.parent = this;
    if (!ref) {
      this.children.push(node);
    } else {
      const idx = this.children.indexOf(ref);
      if (idx >= 0) this.children.splice(idx, 0, node);
      else this.children.push(node);
    }
    return node;
  }
  remove(): void {
    this.removeCalls++;
    if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this);
    this.parent = null;
  }
  addEventListener(type: string, fn: (ev: unknown) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }
  click(): void {
    for (const fn of this.listeners.get("click") ?? []) fn({});
  }
}

describe("reconcileKeyedChildren and helpers", () => {
  test("reuses existing keyed nodes in place without moving or detaching when order is unchanged", () => {
    const root = new TestEl("#shadow-root");
    const list = new TestEl("ul");
    root.append(list);

    const makeItem = (label: string) => {
      const li = new TestEl("li");
      const btn = new TestEl("button");
      btn.textContent = label;
      li.append(btn);
      return li;
    };

    const first = reconcileKeyedChildren(list as unknown as HTMLElement, [
      { id: "a", label: "First" },
      { id: "b", label: "Second" },
    ], {
      keyOf: x => x.id,
      create: x => makeItem(x.label) as unknown as HTMLElement,
      update: (el, x) => { patchText((el as unknown as TestEl).children[0] as unknown as Element, x.label); },
    });
    expect(first.lostFocus).toBe(false);
    const liA = list.children[0]!;
    const liB = list.children[1]!;
    const btnB = liB.children[0]!;
    root.activeElement = btnB;
    list.insertCalls = 0;

    const second = reconcileKeyedChildren(list as unknown as HTMLElement, [
      { id: "a", label: "First updated" },
      { id: "b", label: "Second updated" },
    ], {
      keyOf: x => x.id,
      create: x => makeItem(x.label) as unknown as HTMLElement,
      update: (el, x) => { patchText((el as unknown as TestEl).children[0] as unknown as Element, x.label); },
    });

    expect(second.lostFocus).toBe(false);
    expect(list.children[0]).toBe(liA);
    expect(list.children[1]).toBe(liB);
    expect(list.children[1]!.children[0]).toBe(btnB);
    expect(btnB.textContent).toBe("Second updated");
    expect(list.insertCalls).toBe(0);
    expect(hasFocusWithin(liB as unknown as Element)).toBe(true);
  });

  test("inserts a sibling before a focused node without moving the focused node, and reports lostFocus only when removed", () => {
    const root = new TestEl("#shadow-root");
    const list = new TestEl("ul");
    root.append(list);

    const render = (items: Array<{ id: string; text: string }>) =>
      reconcileKeyedChildren(list as unknown as HTMLElement, items, {
        keyOf: x => x.id,
        create: x => {
          const li = new TestEl("li");
          li.textContent = x.text;
          return li as unknown as HTMLElement;
        },
        update: (el, x) => patchText(el, x.text),
      });

    render([{ id: "keep", text: "Keep" }]);
    const kept = list.children[0]!;
    root.activeElement = kept;

    // Insert before kept: kept is not removed and remains focused.
    const r1 = render([{ id: "new", text: "New" }, { id: "keep", text: "Keep 2" }]);
    expect(r1.lostFocus).toBe(false);
    expect(list.children[1]).toBe(kept);
    expect(kept.removeCalls).toBe(0);

    // Remove kept: lostFocus is reported true.
    const r2 = render([{ id: "new", text: "New" }]);
    expect(r2.lostFocus).toBe(true);
    expect(kept.removeCalls).toBe(1);
  });

  test("deduplicates colliding keys cleanly across repeated renders and stableElementKey returns a persistent key per Element", () => {
    const a = new TestEl("input") as unknown as Element;
    const b = new TestEl("input") as unknown as Element;
    expect(stableElementKey(a, "x")).toBe(stableElementKey(a, "y"));
    expect(stableElementKey(a, "x")).not.toBe(stableElementKey(b, "x"));
    expect(stableElementKey(null, "fallback")).toBe("f:fallback");

    const list = new TestEl("ul");
    const render = (keys: string[]) => reconcileKeyedChildren(list as unknown as HTMLElement, keys, {
      keyOf: x => x,
      create: x => {
        const li = new TestEl("li");
        li.textContent = x;
        return li as unknown as HTMLElement;
      },
      update: (el, x) => patchText(el, x),
    });

    render(["x", "x", "x#2"]);
    expect(list.children.length).toBe(3);
    const firstNodes = [...list.children];
    expect(new Set(firstNodes.map(n => n.getAttribute("data-vani-key"))).size).toBe(3);

    // Second identical render must preserve all three distinct nodes without collision.
    render(["x", "x", "x#2"]);
    expect(list.children.length).toBe(3);
    expect(list.children[0]).toBe(firstNodes[0]);
    expect(list.children[1]).toBe(firstNodes[1]);
    expect(list.children[2]).toBe(firstNodes[2]);
  });

  test("reports lostFocus when an in-place update disables the focused button or a reorder blurs it", () => {
    const root = new TestEl("#shadow-root");
    const list = new TestEl("ul");
    root.append(list);

    const render = (items: Array<{ id: string; disabled: boolean }>) =>
      reconcileKeyedChildren(list as unknown as HTMLElement, items, {
        keyOf: x => x.id,
        create: x => {
          const b = new TestEl("button") as TestEl & { disabled?: boolean };
          b.disabled = x.disabled;
          return b as unknown as HTMLElement;
        },
        update: (el, x) => { (el as unknown as { disabled?: boolean }).disabled = x.disabled; },
      });

    render([{ id: "a", disabled: false }, { id: "b", disabled: false }]);
    const btnB = list.children[1]!;
    root.activeElement = btnB;

    // Disabling the focused button in place reports lostFocus: true.
    const rDisable = render([{ id: "a", disabled: false }, { id: "b", disabled: true }]);
    expect(rDisable.lostFocus).toBe(true);

    // Re-enable and focus btnB; simulate a browser blurring activeElement on insertBefore move without focus() restoring it.
    (btnB as TestEl & { disabled?: boolean }).disabled = false;
    root.activeElement = btnB;
    const origInsert = list.insertBefore.bind(list);
    list.insertBefore = (node: TestEl, ref: TestEl | null) => {
      if (root.activeElement && node.contains(root.activeElement)) root.activeElement = null;
      return origInsert(node, ref);
    };
    const rReorder = render([{ id: "b", disabled: false }, { id: "a", disabled: false }]);
    expect(rReorder.lostFocus).toBe(true);
  });

  test("setButtonHandler attaches one listener and swaps the active callback in place", () => {
    const b = new TestEl("button");
    const calls: string[] = [];
    setButtonHandler(b as unknown as HTMLButtonElement, () => calls.push("first"));
    setButtonHandler(b as unknown as HTMLButtonElement, () => calls.push("second"));
    expect(b.listeners.get("click")?.length).toBe(1);
    b.click();
    expect(calls).toEqual(["second"]);
  });

  test("patchAttr sets, updates, and removes attributes cleanly", () => {
    const el = new TestEl("div") as unknown as Element;
    patchAttr(el, "class", "a");
    expect(el.getAttribute("class")).toBe("a");
    patchAttr(el, "class", null);
    expect(el.hasAttribute("class")).toBe(false);
  });
});

describe("focusLanded", () => {
  // A minimal focus model: focus() moves the document's activeElement to the element only when it can take focus.
  class Doc { activeElement: unknown = null; }
  function el(doc: Doc, focusable: boolean) {
    const node = {
      calls: [] as unknown[],
      getRootNode: () => doc,
      focus(opts?: unknown) { node.calls.push(opts); if (focusable) doc.activeElement = node; },
    };
    return node;
  }

  test("true when focus moved to the element", () => {
    const doc = new Doc();
    const target = el(doc, true);
    expect(focusLanded(target as unknown as HTMLElement, { preventScroll: true })).toBe(true);
    expect(target.calls).toEqual([{ preventScroll: true }]);
  });

  test("false when focus() did nothing (a custom element host that cannot take focus), so a caller's fallback runs", () => {
    const doc = new Doc();
    const other = el(doc, true);
    other.focus();
    const host = el(doc, false);
    expect(focusLanded(host as unknown as HTMLElement, { preventScroll: true })).toBe(false);
    expect(doc.activeElement).toBe(other);
  });
});

describe("handoffFocus", () => {
  function makeFocusNode(doc: { activeElement: unknown }, opts: {
    focusable?: boolean;
    disabled?: boolean;
    hidden?: boolean;
    display?: string;
    isConnected?: boolean;
    children?: unknown[];
  } = {}) {
    const attrs = new Map<string, string>();
    if (opts.hidden) attrs.set("hidden", "");
    const node: Record<string, unknown> = {
      isConnected: opts.isConnected ?? true,
      disabled: opts.disabled ?? false,
      style: { display: opts.display ?? "" },
      children: opts.children ?? [],
      parent: null as Record<string, unknown> | null,
      calls: [] as unknown[],
      getRootNode: () => doc,
      hasAttribute: (k: string) => attrs.has(k),
      closest: (sel: string) => {
        if (sel !== "[hidden]") return null;
        let cur: Record<string, unknown> | null = node;
        while (cur) {
          if ((cur.hasAttribute as (k: string) => boolean)("hidden")) return cur;
          cur = cur.parent as Record<string, unknown> | null;
        }
        return null;
      },
      contains(target: unknown): boolean {
        if (target === node) return true;
        return (node.children as Array<{ contains: (t: unknown) => boolean }>).some(c => c.contains(target));
      },
      focus(fOpts?: unknown) {
        (node.calls as unknown[]).push(fOpts);
        if (opts.focusable !== false) doc.activeElement = node;
      },
    };
    return node;
  }

  test("does nothing when outgoing container does not hold focus", () => {
    const doc = { activeElement: null as unknown };
    const outgoing = makeFocusNode(doc);
    const outside = makeFocusNode(doc);
    const fallback = makeFocusNode(doc);
    doc.activeElement = outside;

    expect(handoffFocus(outgoing as unknown as Element, [fallback as unknown as HTMLElement])).toBeNull();
    expect(doc.activeElement).toBe(outside);
    expect(fallback.calls).toEqual([]);
  });

  test("skips disabled, hidden, disconnected, outgoing-contained, and non-focusable fallbacks and focuses first valid target", () => {
    const doc = { activeElement: null as unknown };
    const childBtn = makeFocusNode(doc);
    const outgoing = makeFocusNode(doc, { children: [childBtn] });
    childBtn.parent = outgoing;
    doc.activeElement = childBtn;

    const disabledBtn = makeFocusNode(doc, { disabled: true });
    const hiddenBtn = makeFocusNode(doc, { hidden: true });
    const hiddenParent = makeFocusNode(doc, { hidden: true });
    const childOfHidden = makeFocusNode(doc);
    childOfHidden.parent = hiddenParent;
    const displayNone = makeFocusNode(doc, { display: "none" });
    const detached = makeFocusNode(doc, { isConnected: false });
    const unfocusable = makeFocusNode(doc, { focusable: false });
    const valid = makeFocusNode(doc);

    const moved = handoffFocus(
      outgoing as unknown as Element,
      [
        null,
        undefined,
        childBtn as unknown as HTMLElement,
        disabledBtn as unknown as HTMLElement,
        hiddenBtn as unknown as HTMLElement,
        childOfHidden as unknown as HTMLElement,
        displayNone as unknown as HTMLElement,
        detached as unknown as HTMLElement,
        unfocusable as unknown as HTMLElement,
        valid as unknown as HTMLElement,
      ],
      { preventScroll: true },
    );
    expect(moved).toBe(valid as unknown as HTMLElement);
    expect(doc.activeElement).toBe(valid);
    expect(valid.calls).toEqual([{ preventScroll: true }]);
  });

  test("supports pre-captured hadFocus for transitions that hide outgoing before revealing fallbacks", () => {
    const doc = { activeElement: null as unknown };
    const outgoing = makeFocusNode(doc, { hidden: true });
    const revealed = makeFocusNode(doc);
    // Simulate browser having already blurred activeElement to null/body when outgoing was hidden.
    doc.activeElement = null;

    const moved = handoffFocus(outgoing as unknown as Element, [revealed as unknown as HTMLElement], { hadFocus: true });
    expect(moved).toBe(revealed as unknown as HTMLElement);
    expect(doc.activeElement).toBe(revealed);
  });
});

describe("syncOverflowTabindex and observeOverflowTabindex", () => {
  function makeScrollEl(scrollHeight: number, clientHeight: number) {
    const el = new TestEl("div") as TestEl & { scrollHeight: number; clientHeight: number };
    el.scrollHeight = scrollHeight;
    el.clientHeight = clientHeight;
    return el;
  }

  test("toggles tabindex=0, role=region, and aria-label only when scrollHeight > clientHeight", () => {
    const el = makeScrollEl(0, 0);
    // Hidden element (0 === 0): omits tabindex.
    expect(syncOverflowTabindex(el as unknown as HTMLElement, "Full job description")).toBe(false);
    expect(el.getAttribute("tabindex")).toBeNull();
    expect(el.getAttribute("role")).toBeNull();
    expect(el.getAttribute("aria-label")).toBeNull();

    // Revealed and overflowing: adds tabindex="0", role="region", aria-label.
    el.scrollHeight = 360;
    el.clientHeight = 180;
    expect(syncOverflowTabindex(el as unknown as HTMLElement, "Full job description")).toBe(true);
    expect(el.getAttribute("tabindex")).toBe("0");
    expect(el.getAttribute("role")).toBe("region");
    expect(el.getAttribute("aria-label")).toBe("Full job description");

    // Content shrinks to fit: drops all three attributes.
    el.scrollHeight = 120;
    el.clientHeight = 180;
    expect(syncOverflowTabindex(el as unknown as HTMLElement, "Full job description")).toBe(false);
    expect(el.getAttribute("tabindex")).toBeNull();
    expect(el.getAttribute("role")).toBeNull();
    expect(el.getAttribute("aria-label")).toBeNull();
  });

  test("observeOverflowTabindex reacts to ResizeObserver callbacks and disconnects cleanly", () => {
    const g = globalThis as Record<string, unknown>;
    const origRO = g.ResizeObserver;
    let cb: (() => void) | null = null;
    let observed: Element[] = [];
    let disconnected = false;
    g.ResizeObserver = class {
      constructor(fn: () => void) { cb = fn; }
      observe(target: Element) { observed.push(target); }
      disconnect() { disconnected = true; observed = []; }
    };
    try {
      const el = makeScrollEl(100, 200);
      const ctrl = observeOverflowTabindex(el as unknown as HTMLElement, "Job relevance details");
      expect(observed).toEqual([el as unknown as Element]);
      expect(el.getAttribute("tabindex")).toBeNull();

      el.scrollHeight = 320;
      cb?.();
      expect(el.getAttribute("tabindex")).toBe("0");
      expect(el.getAttribute("role")).toBe("region");
      expect(el.getAttribute("aria-label")).toBe("Job relevance details");

      ctrl.disconnect();
      expect(disconnected).toBe(true);
      expect(observed).toEqual([]);
    } finally {
      g.ResizeObserver = origRO;
    }
  });

  test("observeOverflowTabindex degrades safely when ResizeObserver is unavailable", () => {
    const g = globalThis as Record<string, unknown>;
    const origRO = g.ResizeObserver;
    g.ResizeObserver = undefined;
    try {
      const el = makeScrollEl(0, 0);
      const ctrl = observeOverflowTabindex(el as unknown as HTMLElement, "Job relevance details");
      expect(el.getAttribute("tabindex")).toBeNull();
      el.scrollHeight = 300;
      el.clientHeight = 240;
      expect(ctrl.sync()).toBe(true);
      expect(el.getAttribute("tabindex")).toBe("0");
      expect(() => ctrl.disconnect()).not.toThrow();
    } finally {
      g.ResizeObserver = origRO;
    }
  });

  test("reconcile.ts remains ASCII-only", () => {
    const src = readFileSync(join(import.meta.dir, "../src/reconcile.ts"), "utf8");
    expect(/[^\x00-\x7f]/.test(src)).toBe(false);
  });
});

describe("syncOverflowTabindex keeps native list semantics", () => {
  test("an overflowing ul or ol becomes a named Tab stop but keeps its list role", () => {
    for (const tag of ["ul", "OL"]) {
      const el = new TestEl(tag) as TestEl & { scrollHeight: number; clientHeight: number };
      el.scrollHeight = 400;
      el.clientHeight = 120;
      expect(syncOverflowTabindex(el as unknown as HTMLElement, "Job relevance details")).toBe(true);
      expect(el.getAttribute("tabindex")).toBe("0");
      expect(el.getAttribute("aria-label")).toBe("Job relevance details");
      expect(el.getAttribute("role")).toBeNull();
    }
  });

  test("an author-set role other than region survives the fit and overflow passes", () => {
    const el = new TestEl("div") as TestEl & { scrollHeight: number; clientHeight: number };
    el.setAttribute("role", "log");
    el.scrollHeight = 50;
    el.clientHeight = 120;
    syncOverflowTabindex(el as unknown as HTMLElement, "Log");
    expect(el.getAttribute("role")).toBe("log");
    el.scrollHeight = 400;
    syncOverflowTabindex(el as unknown as HTMLElement, "Log");
    expect(el.getAttribute("role")).toBe("log");
    expect(el.getAttribute("tabindex")).toBe("0");
  });
});
