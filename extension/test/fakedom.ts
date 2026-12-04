// A small fake DOM for tests under bun, which has no DOM: elements with attributes, text and children, a document, a tree
// walker, events, and a MutationObserver whose batches the test triggers. Just big enough for fill.ts; real-browser behaviour
// is checked by dom-runner.ts (needs Chrome).

export type Handler = (e: FEvent) => void;
export class FEvent {
  type: string;
  /** Set on the `input` event the typed-in retry sends, as a browser's InputEvent carries it. */
  inputType?: string;
  constructor(type: string, init?: { inputType?: string }) { this.type = type; this.inputType = init?.inputType; }
}

export class FakeMO {
  static live = new Set<FakeMO>();
  static created = 0;
  target: unknown;
  constructor(private cb: () => void) { FakeMO.created++; }
  observe(target?: unknown): void { this.target = target; FakeMO.live.add(this); }
  disconnect(): void { FakeMO.live.delete(this); }
  deliver(): void { if (FakeMO.live.has(this)) this.cb(); }
}
/** One mutation batch, delivered as a microtask to every connected observer (of `root`'s only, when given), as the browser does. */
export function mutate(root?: unknown): void {
  for (const o of [...FakeMO.live]) if (root === undefined || o.target === root) queueMicrotask(() => o.deliver());
}

export class FakeDoc {
  nodeType = 9;
  body = new FakeEl(this, "body");
  defaultView = {
    Event: FEvent, InputEvent: FEvent, PointerEvent: FEvent, MouseEvent: FEvent, KeyboardEvent: FEvent, MutationObserver: FakeMO,
    HTMLInputElement: class {}, HTMLTextAreaElement: class {},
  };
  ids = new Map<string, FakeEl>();
  /** A hidden tab paints no frames: Fill's settle takes one event-loop turn there instead. */
  hidden = false;
  activeElement: FakeEl | null = null;
  getElementById(id: string): FakeEl | null { return this.ids.get(id) ?? null; }
  querySelectorAll(sel: string): FakeEl[] { return this.body.querySelectorAll(sel); }
  createTreeWalker(root: FakeEl, _show: number, filter: { acceptNode(n: unknown): number }) {
    const queue: Array<{ nodeType: number; data: string }> = [];
    const walk = (el: FakeEl): void => {
      if (el.text) queue.push({ nodeType: 3, data: el.text });
      for (const c of el.children) if (filter.acceptNode(c) !== 2) walk(c);
    };
    walk(root);
    let i = 0;
    return { nextNode: () => queue[i++] ?? null };
  }
}

export class FakeEl {
  nodeType = 1;
  parent: FakeEl | null = null;
  children: FakeEl[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  handlers = new Map<string, Handler[]>();
  isConnected = true;
  rendered = true;
  boom = false;
  constructor(public ownerDocument: FakeDoc, public localName: string, public text = "") {}
  get parentElement(): FakeEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  append(c: FakeEl): FakeEl { c.parent = this; this.children.push(c); return c; }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  getRootNode(): FakeDoc { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [{}] : []; }
  /** Every focus() and blur() call, with the options focus() was given: what the page could feel of them. */
  focusCalls: Array<{ options?: { preventScroll?: boolean } }> = [];
  blurCalls = 0;
  focus(options?: { preventScroll?: boolean }): void { this.focusCalls.push({ options }); this.ownerDocument.activeElement = this; }
  blur(): void { this.blurCalls++; if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = null; }
  matches(): boolean { return false; }
  closest(): FakeEl | null { return null; }
  querySelector(sel: string): FakeEl | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): FakeEl[] {
    if (this.boom) throw new Error("page script threw");
    // Only attribute selectors, alone or chained, in a comma list ("[role=option][aria-selected=true]", "[aria-controls],[aria-owns]"):
    // anything else matches nothing, as before.
    const groups = sel.split(",").map(g => g.trim());
    const ATTR = /\[([a-z-]+)(?:=("?)([^\]"]*)\2)?\]/g;
    const parsed = groups.map(g => (/^(\[[a-z-]+(=("[^"]*"|[^\]"]*))?\])+$/.test(g) ? [...g.matchAll(ATTR)].map(m => ({ name: m[1]!, value: m[3] })) : null));
    if (parsed.some(p => p === null)) return [];
    const matches = (el: FakeEl): boolean => parsed.some(p => p!.every(a => (a.value === undefined ? el.attrs[a.name] !== undefined : el.attrs[a.name] === a.value)));
    const out: FakeEl[] = [];
    const walk = (el: FakeEl): void => {
      for (const c of el.children) {
        if (matches(c)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  on(type: string, h: Handler): void { this.handlers.set(type, [...(this.handlers.get(type) ?? []), h]); }
  dispatchEvent(e: FEvent): boolean { for (const h of this.handlers.get(e.type) ?? []) h(e); return true; }
}

export class FakeInput extends FakeEl {
  private v = "";
  constructor(doc: FakeDoc, public onWrite: () => void, tag = "input") { super(doc, tag); if (tag === "input") this.attrs["type"] = "text"; }
  get value(): string { return this.v; }
  set value(x: string) { this.v = x; this.onWrite(); }
  get type(): string { return this.localName === "textarea" ? "textarea" : this.attrs["type"] ?? "text"; }
  /** The browser's reflection of the attribute: its leading digits, else -1 (absent or not a number). */
  get maxLength(): number { const m = /^\s*\+?(\d+)/.exec(this.attrs["maxlength"] ?? ""); return m ? Number(m[1]) : -1; }
}

export const later = (ms: number, fn: () => void): void => { if (ms <= 0) fn(); else setTimeout(fn, ms); };
