import { describe, expect, test } from "bun:test";
import {
  focusLanded, hasFocusWithin, patchAttr, patchText, reconcileKeyedChildren, setButtonHandler, stableElementKey,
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
