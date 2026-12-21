// A fake DOM big enough to run the real extract.scanForm (strict and lenient), tracker.createTracker and fill.fillRef under
// bun, which has no DOM. Used by the Workday date runners (wddates-run.ts). Not a browser: layout is a box each element is
// given (`box`), computed style is the `css` record it is given, and events go capture → target → bubble along the parent
// chain to the document and then the window. It does only what those modules ask, and a selector it cannot parse THROWS
// (the other fakes here match nothing silently, which would turn a miss into a pass). Synthetic content only.

export interface Box { x: number; y: number; w: number; h: number }
type Listener = { fn: (e: FEvent) => void; capture: boolean };

/** One event. `trusted` stands for isTrusted (the tracker's deps.isTrusted reads it): a person's input, not a script's. */
export class FEvent {
  type: string;
  bubbles: boolean;
  cancelable: boolean;
  key?: string;
  code?: string;
  keyCode?: number;
  inputType?: string;
  data?: string | null;
  trusted = false;
  /** The DOM's name for `trusted` (fill.ts reads it). */
  get isTrusted(): boolean { return this.trusted; }
  defaultPrevented = false;
  stopped = false;
  isComposing = false;
  target: FNode | null = null;
  path: Array<FNode | FWindow> = [];
  constructor(type: string, init: { bubbles?: boolean; cancelable?: boolean; key?: string; code?: string; keyCode?: number; inputType?: string; data?: string | null } = {}) {
    this.type = type;
    this.bubbles = init.bubbles === true;
    this.cancelable = init.cancelable === true;
    if (init.key !== undefined) this.key = init.key;
    if (init.code !== undefined) this.code = init.code;
    if (init.keyCode !== undefined) this.keyCode = init.keyCode;
    if (init.inputType !== undefined) this.inputType = init.inputType;
    if (init.data !== undefined) this.data = init.data;
  }
  composedPath(): Array<FNode | FWindow> { return this.path; }
  preventDefault(): void { if (this.cancelable) this.defaultPrevented = true; }
  stopPropagation(): void { this.stopped = true; }
  stopImmediatePropagation(): void { this.stopped = true; }
}

class Listeners {
  private map = new Map<string, Listener[]>();
  addEventListener(type: string, fn: (e: FEvent) => void, opt?: boolean | { capture?: boolean }): void {
    const capture = typeof opt === "boolean" ? opt : opt?.capture === true;
    this.map.set(type, [...(this.map.get(type) ?? []), { fn, capture }]);
  }
  removeEventListener(type: string, fn: (e: FEvent) => void, opt?: boolean | { capture?: boolean }): void {
    const capture = typeof opt === "boolean" ? opt : opt?.capture === true;
    this.map.set(type, (this.map.get(type) ?? []).filter(l => l.fn !== fn || l.capture !== capture));
  }
  run(e: FEvent, phase: "capture" | "target" | "bubble"): void {
    for (const l of [...(this.map.get(e.type) ?? [])]) {
      if (e.stopped) return;
      if (phase === "capture" && !l.capture) continue;
      if (phase === "bubble" && l.capture) continue;
      l.fn(e);
    }
  }
}

// --- selectors: compound = tag? (#id | .class | [attr op value i?] | :not(compound) | :scope)*; complex = compounds joined by ' ' or '>' ---

interface Attr { name: string; op: "" | "=" | "^=" | "$=" | "*=" | "~="; value: string; ci: boolean }
interface Compound { tag: string; id: string; classes: string[]; attrs: Attr[]; not: Compound[]; scope: boolean }
type Complex = Array<{ comb: " " | ">"; c: Compound }>;

const cache = new Map<string, Complex[]>();

function splitTop(s: string, sep: string): string[] {
  const out: string[] = [];
  let depth = 0, cur = "", quote = "";
  for (const ch of s) {
    if (quote) { cur += ch; if (ch === quote) quote = ""; continue; }
    if (ch === "\"" || ch === "'") { quote = ch; cur += ch; continue; }
    if (ch === "[" || ch === "(") depth++;
    if (ch === "]" || ch === ")") depth--;
    if (ch === sep && depth === 0) { out.push(cur); cur = ""; continue; }
    cur += ch;
  }
  out.push(cur);
  return out;
}

function parseCompound(src: string, whole: string): Compound {
  const c: Compound = { tag: "", id: "", classes: [], attrs: [], not: [], scope: false };
  let s = src;
  const tag = /^(\*|[a-zA-Z][\w-]*)/.exec(s);
  if (tag) { c.tag = tag[1] === "*" ? "" : tag[1]!.toLowerCase(); s = s.slice(tag[0].length); }
  while (s.length > 0) {
    let m: RegExpExecArray | null;
    if ((m = /^#([\w-]+)/.exec(s))) c.id = m[1]!;
    else if ((m = /^\.([\w-]+)/.exec(s))) c.classes.push(m[1]!);
    else if ((m = /^\[\s*([\w-]+)\s*(?:(\^=|\$=|\*=|~=|=)\s*(?:"([^"]*)"|'([^']*)'|([^\]\s]*))\s*(i)?\s*)?\]/.exec(s))) {
      c.attrs.push({ name: m[1]!, op: (m[2] ?? "") as Attr["op"], value: m[3] ?? m[4] ?? m[5] ?? "", ci: m[6] === "i" });
    } else if ((m = /^:not\(([^()]*)\)/.exec(s))) c.not.push(parseCompound(m[1]!.trim(), whole));
    else if ((m = /^:scope/.exec(s))) c.scope = true;
    else throw new Error(`wddom: unsupported selector ${JSON.stringify(whole)} at ${JSON.stringify(s)}`);
    s = s.slice(m[0].length);
  }
  return c;
}

function parse(sel: string): Complex[] {
  const hit = cache.get(sel);
  if (hit) return hit;
  const out = splitTop(sel, ",").map(part => {
    const toks = splitTop(part.trim().replace(/\s*>\s*/g, " > "), " ").filter(Boolean);
    if (toks.length === 0) throw new Error(`wddom: empty selector in ${JSON.stringify(sel)}`);
    const cx: Complex = [];
    let comb: " " | ">" = " ";
    for (const t of toks) {
      if (t === ">") { comb = ">"; continue; }
      cx.push({ comb, c: parseCompound(t, sel) });
      comb = " ";
    }
    return cx;
  });
  cache.set(sel, out);
  return out;
}

function matchCompound(el: FElement, c: Compound, scope: FElement | null): boolean {
  if (c.scope && el !== scope) return false;
  if (c.tag && el.localName !== c.tag) return false;
  if (c.id && el.getAttribute("id") !== c.id) return false;
  const cls = (el.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
  if (c.classes.some(k => !cls.includes(k))) return false;
  for (const a of c.attrs) {
    const raw = el.getAttribute(a.name);
    if (raw === null) return false;
    const have = a.ci ? raw.toLowerCase() : raw, want = a.ci ? a.value.toLowerCase() : a.value;
    const ok = a.op === "" ? true : a.op === "=" ? have === want : a.op === "^=" ? want !== "" && have.startsWith(want)
      : a.op === "$=" ? want !== "" && have.endsWith(want) : a.op === "*=" ? want !== "" && have.includes(want) : have.split(/\s+/).includes(want);
    if (!ok) return false;
  }
  return c.not.every(n => !matchCompound(el, n, scope));
}

function matchComplex(el: FElement, cx: Complex, scope: FElement | null): boolean {
  const at = (i: number, node: FElement | null): boolean => {
    if (!node) return false;
    const step = cx[i]!;
    if (!matchCompound(node, step.c, scope)) return false;
    if (i === 0) return true;
    if (step.comb === ">") return at(i - 1, node.parentElement);
    for (let p = node.parentElement; p; p = p.parentElement) if (at(i - 1, p)) return true;
    return false;
  };
  return at(cx.length - 1, el);
}

// --- nodes ---------------------------------------------------------------------------------------

export abstract class FNode extends Listeners {
  abstract nodeType: number;
  parentNode: FElement | FDocument | null = null;
  constructor(public ownerDocument: FDocument) { super(); }
  get parentElement(): FElement | null { return this.parentNode instanceof FElement ? this.parentNode : null; }
  get isConnected(): boolean { let n: FNode | FDocument | null = this; while (n && !(n instanceof FDocument)) n = n.parentNode; return n === this.ownerDocument; }
  getRootNode(): FDocument { return this.ownerDocument; }
  dispatchEvent(e: FEvent): boolean { return this.ownerDocument.dispatch(this, e); }
}

export class FText extends FNode {
  nodeType = 3;
  constructor(doc: FDocument, public data: string) { super(doc); }
  get textContent(): string { return this.data; }
}

export interface Css { position?: string; overflowX?: string; overflowY?: string; visibility?: string; display?: string; opacity?: string; clipPath?: string; transform?: string; translate?: string }

export class FElement extends FNode {
  nodeType = 1;
  childNodes: FNode[] = [];
  attrs = new Map<string, string>();
  box: Box = { x: 10, y: 10, w: 120, h: 24 };
  css: Css = {};
  style: Record<string, string> = {};
  shadowRoot = null;
  scrollLeft = 0;
  scrollTop = 0;
  constructor(doc: FDocument, public localName: string) { super(doc); }
  get tagName(): string { return this.localName.toUpperCase(); }
  get id(): string { return this.getAttribute("id") ?? ""; }
  get className(): string { return this.getAttribute("class") ?? ""; }
  get classList(): string[] { return this.className.split(/\s+/).filter(Boolean); }
  get children(): FElement[] { return this.childNodes.filter((n): n is FElement => n instanceof FElement); }
  get textContent(): string { return this.childNodes.map(n => (n instanceof FText ? n.data : (n as FElement).textContent)).join(""); }
  set textContent(t: string) { for (const c of this.childNodes) c.parentNode = null; this.childNodes = []; if (t) this.append(new FText(this.ownerDocument, t)); }
  get innerText(): string { return this.textContent; }
  get isContentEditable(): boolean { return false; }
  get tabIndex(): number { const t = this.getAttribute("tabindex"); return t !== null ? Number(t) : ["input", "select", "textarea", "button", "a"].includes(this.localName) ? 0 : -1; }
  getAttribute(n: string): string | null { return this.attrs.get(n) ?? null; }
  setAttribute(n: string, v: string): void { this.attrs.set(n, String(v)); }
  hasAttribute(n: string): boolean { return this.attrs.has(n); }
  removeAttribute(n: string): void { this.attrs.delete(n); }
  append(...kids: Array<FNode | string>): void {
    const added: FNode[] = [];
    for (const k of kids) { const n = typeof k === "string" ? new FText(this.ownerDocument, k) : k; n.parentNode = this; this.childNodes.push(n); added.push(n); }
    if (added.length > 0) recordWddomMutation(this.ownerDocument, { type: "childList", target: this, addedNodes: added, removedNodes: [] });
  }
  remove(): void {
    const p = this.parentNode;
    if (p instanceof FElement) {
      p.childNodes = p.childNodes.filter(c => c !== this);
      recordWddomMutation(this.ownerDocument, { type: "childList", target: p, addedNodes: [], removedNodes: [this] });
    }
    this.parentNode = null;
  }
  contains(o: FNode | null): boolean { for (let n: FNode | null = o; n; n = n.parentNode instanceof FDocument ? null : n.parentNode) if (n === this) return true; return false; }
  matches(sel: string): boolean { return parse(sel).some(cx => matchComplex(this, cx, null)); }
  closest(sel: string): FElement | null { const cxs = parse(sel); for (let n: FElement | null = this; n; n = n.parentElement) if (cxs.some(cx => matchComplex(n!, cx, null))) return n; return null; }
  querySelectorAll(sel: string): FElement[] {
    const cxs = parse(sel);
    const out: FElement[] = [];
    const walk = (e: FElement): void => { for (const c of e.children) { if (cxs.some(cx => matchComplex(c, cx, this))) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  querySelector(sel: string): FElement | null { return this.querySelectorAll(sel)[0] ?? null; }
  /** Hidden by display:none on itself or an ancestor. */
  private undisplayed(): boolean { for (let n: FElement | null = this; n; n = n.parentElement) if (n.css.display === "none") return true; return false; }
  getBoundingClientRect(): { x: number; y: number; left: number; top: number; right: number; bottom: number; width: number; height: number } {
    const b = this.undisplayed() ? { x: 0, y: 0, w: 0, h: 0 } : this.box;
    return { x: b.x, y: b.y, left: b.x, top: b.y, right: b.x + b.w, bottom: b.y + b.h, width: b.w, height: b.h };
  }
  getClientRects(): unknown[] { return this.undisplayed() ? [] : [this.getBoundingClientRect()]; }
  /** Chrome's checkVisibility({checkOpacity, checkVisibilityCSS}): display, opacity 0 and visibility:hidden, on the element or an ancestor. */
  checkVisibility(): boolean {
    if (this.undisplayed()) return false;
    for (let n: FElement | null = this; n; n = n.parentElement) if (n.css.opacity === "0") return false;
    return this.ownerDocument.defaultView.getComputedStyle(this).visibility !== "hidden";
  }
  /**
   * Moving focus fires focus events the browser makes itself, so they are trusted even when script called focus()/blur() (the case
   * that matters here: Fill's own write moving focus must not read as the person's touch). Assumed browser behaviour, not measured here.
   */
  focus(): void {
    const doc = this.ownerDocument;
    const prev = doc.activeElement;
    if (prev === this) return;
    if (prev) prev.blur();
    doc.activeElement = this;
    for (const [type, bubbles] of [["focus", false], ["focusin", true]] as const) { const e = new FEvent(type, { bubbles }); e.trusted = true; this.dispatchEvent(e); }
  }
  blur(): void {
    const doc = this.ownerDocument;
    if (doc.activeElement !== this) return;
    doc.activeElement = null;
    for (const [type, bubbles] of [["blur", false], ["focusout", true]] as const) { const e = new FEvent(type, { bubbles }); e.trusted = true; this.dispatchEvent(e); }
  }
  click(): void { this.dispatchEvent(new FEvent("click", { bubbles: true, cancelable: true })); }
  /** A label's control: its `for` target, else the first input inside it. */
  get control(): FElement | null {
    if (this.localName !== "label") return null;
    const f = this.getAttribute("for");
    return f ? this.ownerDocument.getElementById(f) : this.querySelector("input");
  }
}

/** An input or textarea: `value` is a real accessor on the prototype, so fill.ts's native-setter write goes through it. */
export class FInput extends FElement {
  private v = "";
  checked = false;
  readOnly = false;
  form = null;
  /** Every write through the value setter, in order: how a test sees what a fill wrote and how often. */
  writes: string[] = [];
  get value(): string { return this.v; }
  set value(x: string) { this.v = String(x); this.writes.push(this.v); }
  get type(): string { return this.localName === "textarea" ? "textarea" : (this.getAttribute("type") ?? "text").toLowerCase(); }
  get name(): string { return this.getAttribute("name") ?? ""; }
  get required(): boolean { return this.hasAttribute("required"); }
  get disabled(): boolean { return this.hasAttribute("disabled"); }
  get maxLength(): number { const m = /^\s*\+?(\d+)/.exec(this.getAttribute("maxlength") ?? ""); return m ? Number(m[1]) : -1; }
  get labels(): FElement[] {
    const out: FElement[] = [];
    const id = this.id;
    if (id) for (const l of this.ownerDocument.querySelectorAll("label")) if (l.getAttribute("for") === id) out.push(l);
    const up = this.parentElement?.closest("label");
    if (up && !out.includes(up)) out.push(up);
    return out;
  }
}

export class FWindow extends Listeners {
  scrollX = 0;
  scrollY = 0;
  location = { href: "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/apply", hostname: "acme.wd5.myworkdayjobs.com" };
  Event = FEvent;
  KeyboardEvent = FEvent;
  InputEvent = FEvent;
  MouseEvent = FEvent;
  PointerEvent = FEvent;
  FocusEvent = FEvent;
  HTMLInputElement = FInput;
  HTMLTextAreaElement = FInput;
  HTMLElement = FElement;
  constructor(public document: FDocument) { super(); }
  getComputedStyle(el: FElement): Required<Css> {
    const c = el.css;
    return {
      position: c.position ?? "static", overflowX: c.overflowX ?? "visible", overflowY: c.overflowY ?? "visible",
      visibility: c.visibility ?? (el.parentElement ? this.getComputedStyle(el.parentElement).visibility : "visible"),
      display: c.display ?? "block", opacity: c.opacity ?? "1", clipPath: c.clipPath ?? "none", transform: c.transform ?? "none", translate: c.translate ?? "none",
    };
  }
  requestAnimationFrame(fn: () => void): number { return setTimeout(fn, 0) as unknown as number; }
}

export class FDocument extends Listeners {
  nodeType = 9;
  hidden = false;
  visibilityState = "visible";
  activeElement: FElement | null = null;
  documentElement: FElement;
  body: FElement;
  defaultView: FWindow;
  constructor() {
    super();
    this.documentElement = new FElement(this, "html");
    this.documentElement.box = { x: 0, y: 0, w: 1280, h: 4000 };
    (this.documentElement as unknown as { clientWidth: number; clientHeight: number; scrollWidth: number; scrollHeight: number }).clientWidth = 1280;
    Object.assign(this.documentElement, { clientHeight: 800, scrollWidth: 1280, scrollHeight: 4000 });
    this.documentElement.parentNode = this;
    this.body = new FElement(this, "body");
    this.documentElement.append(this.body);
    this.defaultView = new FWindow(this);
  }
  get ownerDocument(): FDocument { return this; }
  get location(): FWindow["location"] { return this.defaultView.location; }
  getRootNode(): FDocument { return this; }
  getElementById(id: string): FElement | null { return this.body.querySelectorAll("[id]").find(e => e.getAttribute("id") === id) ?? null; }
  querySelectorAll(sel: string): FElement[] { return this.documentElement.matches(sel) ? [this.documentElement, ...this.documentElement.querySelectorAll(sel)] : this.documentElement.querySelectorAll(sel); }
  querySelector(sel: string): FElement | null { return this.querySelectorAll(sel)[0] ?? null; }
  /** A tree walker over `root`'s descendants (not root), honouring FILTER_REJECT (skip the subtree) as extract.ownText needs. */
  createTreeWalker(root: FElement, _show: number, filter: { acceptNode(n: FNode): number }): { nextNode(): FNode | null } {
    const out: FNode[] = [];
    const walk = (e: FElement): void => {
      for (const c of e.childNodes) {
        const v = filter.acceptNode(c);
        if (v === 2) continue;
        if (v === 1) out.push(c);
        if (c instanceof FElement) walk(c);
      }
    };
    walk(root);
    let i = 0;
    return { nextNode: () => out[i++] ?? null };
  }
  el(tag: string, attrs: Record<string, string> = {}, ...kids: Array<FNode | string>): FElement {
    const e = tag === "input" || tag === "textarea" ? new FInput(this, tag) : new FElement(this, tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    e.append(...kids);
    return e;
  }
  /** Capture from the window down to the target, the target, then bubble back up (when the event bubbles). */
  dispatch(target: FNode, e: FEvent): boolean {
    e.target = target;
    const chain: Array<FNode | FDocument> = [];
    for (let n: FNode | FDocument | null = target; n; n = n instanceof FDocument ? null : n.parentNode) chain.push(n);
    e.path = [...chain, this.defaultView] as Array<FNode | FWindow>;
    const down = [this.defaultView, ...chain.slice(1).reverse()];
    for (const n of down) { if (e.stopped) break; n.run(e, "capture"); }
    if (!e.stopped) { target.run(e, "capture"); if (!e.stopped) target.run(e, "bubble"); }
    if (e.bubbles) for (const n of [...chain.slice(1), this.defaultView]) { if (e.stopped) break; n.run(e, "bubble"); }
    return !e.defaultPrevented;
  }
}

const GLOBAL_KEYS = ["Node", "NodeFilter", "MutationObserver"] as const;
let savedGlobals: Record<string, unknown> | null = null;

const wddomObservers = new Set<{ target: unknown; pending: unknown[] }>();

function recordWddomMutation(doc: FDocument, rec: unknown): void {
  for (const obs of wddomObservers) {
    if (obs.target === doc || obs.target === doc.body || obs.target === doc.documentElement) obs.pending.push(rec);
  }
}

/**
 * The globals extract.ts reads (Node.ELEMENT_NODE, NodeFilter) and the tracker's MutationObserver. A test file that installs them
 * puts the previous ones back with restoreGlobals() in afterAll: bun runs every file in one process, and a plain-object Node left
 * behind breaks `instanceof Node` in the files that run after it.
 */
export function installGlobals(): void {
  if (savedGlobals === null) {
    savedGlobals = {};
    for (const k of GLOBAL_KEYS) savedGlobals[k] = (globalThis as Record<string, unknown>)[k];
  }
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2, FILTER_SKIP: 3 },
    MutationObserver: class {
      private entry: { target: unknown; pending: unknown[] } | null = null;
      observe(target: unknown): void {
        if (this.entry) wddomObservers.delete(this.entry);
        this.entry = { target, pending: [] };
        wddomObservers.add(this.entry);
      }
      disconnect(): void {
        if (this.entry) { wddomObservers.delete(this.entry); this.entry = null; }
      }
      takeRecords(): unknown[] {
        if (!this.entry || this.entry.pending.length === 0) return [];
        const out = this.entry.pending;
        this.entry.pending = [];
        return out;
      }
    },
  });
}

/** Puts back the globals installGlobals() replaced. A no-op when nothing is installed. */
export function restoreGlobals(): void {
  if (savedGlobals === null) return;
  Object.assign(globalThis, savedGlobals);
  savedGlobals = null;
}

/** A person's event: trusted, dispatched at `target`. Returns the event (whether the page prevented it). */
export function userEvent(target: FNode, type: string, init: ConstructorParameters<typeof FEvent>[1] = {}): FEvent {
  const e = new FEvent(type, { bubbles: true, cancelable: true, ...init });
  e.trusted = true;
  target.dispatchEvent(e);
  return e;
}
