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

type AttrPred = { name: string; op?: "=" | "*=" | "~="; value?: string; ci: boolean };
type SimpleSelector = { tag?: string; classes: string[]; attrs: AttrPred[] };

function parseSimpleSelector(group: string): SimpleSelector | null {
  let rest = group.trim();
  if (!rest) return null;
  let tag: string | undefined;
  if (rest.startsWith("*")) {
    tag = "*";
    rest = rest.slice(1);
  } else {
    const tm = /^([a-z][a-z0-9-]*)/i.exec(rest);
    if (tm) {
      tag = tm[1]!.toLowerCase();
      rest = rest.slice(tm[0].length);
    }
  }
  const classes: string[] = [];
  const attrs: AttrPred[] = [];
  while (rest.length > 0) {
    if (rest.startsWith(".")) {
      const cm = /^\.([a-z0-9_-]+)/i.exec(rest);
      if (!cm) return null;
      classes.push(cm[1]!);
      rest = rest.slice(cm[0].length);
      continue;
    }
    if (rest.startsWith("[")) {
      const am = /^\[([a-z0-9_-]+)(?:(\*=|~=|=)(?:"([^"]*)"|'([^']*)'|([^\s\]"'=]+))(?:\s+(i))?)?\]/i.exec(rest);
      if (!am) return null;
      const op = am[2] as "=" | "*=" | "~=" | undefined;
      const value = am[3] ?? am[4] ?? am[5];
      attrs.push({ name: am[1]!.toLowerCase(), op, value, ci: am[6]?.toLowerCase() === "i" });
      rest = rest.slice(am[0].length);
      continue;
    }
    return null;
  }
  if (tag === undefined && classes.length === 0 && attrs.length === 0) return null;
  return { tag, classes, attrs };
}

function parseSelectorList(sel: string): SimpleSelector[] | null {
  const groups = sel.split(",").map(parseSimpleSelector);
  return groups.some(g => g === null) ? null : (groups as SimpleSelector[]);
}

function matchSimple(el: FakeEl, s: SimpleSelector): boolean {
  if (s.tag && s.tag !== "*" && el.localName !== s.tag) return false;
  if (s.classes.length > 0) {
    const cls = el.classList;
    for (const c of s.classes) if (!cls.includes(c)) return false;
  }
  for (const a of s.attrs) {
    const raw = el.attrs[a.name];
    if (raw === undefined) return false;
    if (a.op === undefined || a.value === undefined) continue;
    const hay = a.ci ? raw.toLowerCase() : raw;
    const needle = a.ci ? a.value.toLowerCase() : a.value;
    if (a.op === "=" && hay !== needle) return false;
    if (a.op === "*=" && !hay.includes(needle)) return false;
    if (a.op === "~=" && !hay.trim().split(/\s+/).includes(needle)) return false;
  }
  return true;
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
  get classList(): string[] { return (this.attrs["class"] ?? "").trim().split(/\s+/).filter(Boolean); }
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
  contains(other: FakeEl | null): boolean {
    for (let n: FakeEl | null = other; n; n = n.parent) if (n === this) return true;
    return false;
  }
  matches(sel: string): boolean {
    const parsed = parseSelectorList(sel);
    return parsed !== null && parsed.some(p => matchSimple(this, p));
  }
  closest(sel: string): FakeEl | null {
    const parsed = parseSelectorList(sel);
    if (!parsed) return null;
    for (let n: FakeEl | null = this; n; n = n.parent) if (parsed.some(p => matchSimple(n!, p))) return n;
    return null;
  }
  querySelector(sel: string): FakeEl | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): FakeEl[] {
    if (this.boom) throw new Error("page script threw");
    const parsed = parseSelectorList(sel);
    if (!parsed) return [];
    const matches = (el: FakeEl): boolean => parsed.some(p => matchSimple(el, p));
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
