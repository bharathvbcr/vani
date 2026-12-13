// A minimal fake page for running the real content script under bun (which has no DOM): a document with a few text
// inputs and an optional JSON-LD posting, and a stand-in for every element the panel kit builds, recording each text it
// sets, its attributes and its listeners. Not a DOM: only what the panel and the scan read is real.
/* eslint-disable @typescript-eslint/no-explicit-any */
export type Any = any;

class Ev { constructor(public type: string, public init?: unknown) {} }

export interface FakePage {
  doc: Any;
  view: Any;
  /** Every string set as an element's textContent, in order. */
  texts: string[];
  /** Every element the panel kit created. */
  made: Any[];
  /** The hosts appended to the document: one per mounted panel kit. */
  mounted: Any[];
  /** The document's own listeners, by event type. */
  docListeners: Record<string, Array<(e: unknown) => void>>;
  /** The page's posting as JSON-LD, or null for a page that is not a posting. */
  posting: { current: Record<string, unknown> | null };
  /** The form's field labels; replace the array to change the form. */
  setLabels(labels: string[]): void;
  install(): void;
  restore(): void;
}

/** A stand-in element: the members the panel kit uses are real, anything else is a no-op. */
const fakeParents = new WeakMap<object, Any>();
function fake(page: { texts: string[]; made: Any[] }, tag: string): Any {
  const detach = (child: Any): void => {
    if (!child || typeof child !== "object") return;
    const prev = fakeParents.get(child);
    if (prev) {
      const i = prev.kids.indexOf(child);
      if (i >= 0) prev.kids.splice(i, 1);
      fakeParents.delete(child);
    }
  };
  const adopt = (child: Any, index: number): void => {
    if (child && typeof child === "object") {
      const prev = fakeParents.get(child);
      if (prev === t) {
        const oldIdx = t.kids.indexOf(child);
        if (oldIdx >= 0) {
          t.kids.splice(oldIdx, 1);
          if (oldIdx < index) index--;
        }
      } else {
        detach(child);
      }
      fakeParents.set(child, t);
      child.isConnected = true;
    }
    t.kids.splice(Math.max(0, Math.min(index, t.kids.length)), 0, child);
  };
  const t: Any = {
    nodeType: 1, localName: tag, isConnected: true, attrs: {} as Record<string, string>, listeners: {} as Record<string, Array<(e: unknown) => void>>,
    kids: [] as Any[], style: {}, dataset: {}, hidden: false, className: "", open: false, disabled: false, title: "",
    classList: { add() {}, remove() {}, toggle: () => false, contains: () => false },
    setAttribute(n: string, v: string) { t.attrs[n] = String(v); },
    getAttribute(n: string) { return t.attrs[n] ?? null; },
    hasAttribute(n: string) { return n in t.attrs; },
    removeAttribute(n: string) { delete t.attrs[n]; },
    addEventListener(type: string, fn: (e: unknown) => void) { (t.listeners[type] ??= []).push(fn); },
    removeEventListener() {},
    append(...k: Any[]) { for (const c of k) adopt(c, t.kids.length); },
    prepend(...k: Any[]) { for (let i = k.length - 1; i >= 0; i--) adopt(k[i], 0); },
    appendChild(k: Any) { adopt(k, t.kids.length); return k; },
    insertBefore(k: Any, ref: Any) {
      const idx = ref == null ? -1 : t.kids.indexOf(ref);
      adopt(k, idx >= 0 ? idx : t.kids.length);
      return k;
    },
    replaceChildren(...k: Any[]) {
      for (const old of [...t.kids]) detach(old);
      t.kids = [];
      for (const c of k) adopt(c, t.kids.length);
    },
    remove() { t.isConnected = false; detach(proxy); },
    attachShadow: () => fake(page, "shadow"),
    querySelector: () => null,
    querySelectorAll: () => [],
    getBoundingClientRect: () => ({ left: 0, top: 0, right: 100, bottom: 100, width: 100, height: 100 }),
    contains: () => false,
  };
  let text = "";
  let html = "";
  Object.defineProperty(t, "textContent", { get: () => text, set: (v: string) => { text = String(v); page.texts.push(text); for (const old of [...t.kids]) detach(old); t.kids = []; } });
  Object.defineProperty(t, "innerHTML", { get: () => html, set: (v: string) => { html = String(v); } });
  Object.defineProperty(t, "content", { get: () => ({ textContent: html }) });
  Object.defineProperty(t, "children", { get: () => t.kids.filter((c: Any) => c && typeof c === "object" && c.nodeType === 1) });
  Object.defineProperty(t, "childElementCount", { get: () => t.kids.length });
  Object.defineProperty(t, "firstElementChild", { get: () => t.kids[0] ?? null });
  Object.defineProperty(t, "lastElementChild", { get: () => t.kids.at(-1) ?? null });
  page.made.push(t);
  const proxy = new Proxy(t, { get: (o, p) => (p in o ? o[p as string] : typeof p === "string" ? () => undefined : undefined) });
  return proxy;
}

class InputEl {
  nodeType = 1; localName = "input"; isConnected = true; style: Record<string, string> = {};
  attrs: Record<string, string>;
  private v = "";
  constructor(public ownerDocument: unknown, label: string) { this.attrs = { type: "text", "aria-label": label }; }
  get type(): string { return "text"; }
  get maxLength(): number { return -1; }
  get value(): string { return this.v; }
  set value(x: string) { this.v = x; }
  get tabIndex(): number { return 0; }
  get parentElement(): null { return null; }
  get textContent(): string { return ""; }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  getRootNode(): unknown { return this.ownerDocument; }
  getClientRects(): unknown[] { return [{}]; }
  matches(sel: string): boolean { return sel.includes("input"); }
  closest(): null { return null; }
  focus(): void {}
  blur(): void {}
  dispatchEvent(): boolean { return true; }
  addEventListener(): void {}
}

export function createFakePage(href: string, labels: string[], posting: Record<string, unknown> | null): FakePage {
  const g = globalThis as Record<string, unknown>;
  const saved = { window: g.window, document: g.document, location: g.location, MutationObserver: g.MutationObserver, browser: g.browser };
  const page = {
    texts: [] as string[], made: [] as Any[], mounted: [] as Any[],
    docListeners: {} as Record<string, Array<(e: unknown) => void>>,
    posting: { current: posting },
  };
  let inputs: InputEl[] = [];
  const doc: Any = {
    nodeType: 9, hidden: false, visibilityState: "visible", title: "Role", activeElement: null, body: null,
    documentElement: { append: (h: Any) => { page.mounted.push(h); }, appendChild: (h: Any) => { page.mounted.push(h); }, clientWidth: 1200, clientHeight: 800 },
    addEventListener(type: string, fn: (e: unknown) => void) { (page.docListeners[type] ??= []).push(fn); },
    removeEventListener() {},
    createElement: (tag: string) => fake(page, tag),
    createElementNS: (_ns: string, tag: string) => fake(page, tag),
    createTextNode: (s: string) => { const e = fake(page, "#text"); e.textContent = s; return e; },
    querySelector: () => null,
    querySelectorAll(sel: string): unknown[] {
      if (sel === "*") return inputs;
      if (sel.includes("ld+json")) return page.posting.current ? [{ textContent: JSON.stringify(page.posting.current) }] : [];
      return [];
    },
  };
  const setLabels = (ls: string[]): void => { inputs = ls.map(l => new InputEl(doc, l)); };
  setLabels(labels);
  const view: Any = {
    Event: Ev, InputEvent: Ev, KeyboardEvent: Ev, MouseEvent: Ev, PointerEvent: Ev, HTMLInputElement: InputEl, HTMLTextAreaElement: InputEl,
    innerWidth: 1200, innerHeight: 800,
    location: { href, hostname: new URL(href).hostname, origin: new URL(href).origin },
    requestAnimationFrame(fn: () => void): number { fn(); return 1; },
    addEventListener() {}, removeEventListener() {},
    getComputedStyle: () => ({ visibility: "visible" }),
    MutationObserver: class { observe(): void {} disconnect(): void {} },
  };
  view.parent = view;
  view.top = view;
  doc.defaultView = view;
  return {
    ...page, doc, view, setLabels,
    install() {
      g.window = view; g.document = doc; g.location = view.location; g.MutationObserver = view.MutationObserver; g.browser = undefined;
    },
    restore() {
      g.window = saved.window; g.document = saved.document; g.location = saved.location; g.MutationObserver = saved.MutationObserver; g.browser = saved.browser;
    },
  };
}

/** The panel's Close button, found by its label. */
export function closeButton(page: FakePage): Any {
  return page.made.find(e => e.attrs["aria-label"] === "Close");
}

/** Press a recorded button as a person would (a trusted click). */
export function press(el: Any): void {
  for (const fn of el.listeners.click ?? []) fn({ type: "click", isTrusted: true, preventDefault() {}, stopPropagation() {} });
}
