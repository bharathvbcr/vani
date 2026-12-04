// Workday's search-and-pick prompts (How Did You Hear About Us?, Field of Study, Type to Add Skills): an input
// with data-uxi-widget-type=selectinput inside a multiselect container, whose answer is the chips beside it, never
// the text typed into the box. bun test has no DOM: FDoc/FEl below are a small one with attribute selectors,
// event bubbling and focus/blur, and workday() emulates the page's behaviour as observed on a live page (2026-12-03):
// Enter after typing renders the prompt for this container's id with search results; a click on a leaf option adds
// (single: replaces) a chip, and on a checked option of a multi-select removes it; a click outside closes the popup;
// blur clears the search text. The real-browser twin is test/workdayprompt.html. Every value here is synthetic.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, FieldInfo, Match } from "../src/types";
import { type FieldRef, readRefValue, readWidgetValue } from "../src/extract";
import { PROMPT_TIMING, beginFill, fillRef, peekLazyOptions, undoFill } from "../src/fill";

class Evt {
  bubbles: boolean;
  key: string;
  target: FEl | null = null;
  constructor(public type: string, init: { bubbles?: boolean; key?: string } = {}) { this.bubbles = init.bubbles === true; this.key = init.key ?? ""; }
}

class FakeMO {
  static live = new Set<FakeMO>();
  constructor(private cb: () => void) {}
  observe(): void { FakeMO.live.add(this); }
  disconnect(): void { FakeMO.live.delete(this); }
  deliver(): void { this.cb(); }
}
const tick = (ms = 0) => new Promise<void>(r => setTimeout(r, ms));
function mutate(): void { for (const o of [...FakeMO.live]) queueMicrotask(() => o.deliver()); }

type Handler = (e: Evt) => void;
type AttrTest = { name: string; op: string; val: string; ci: boolean };
type Compound = { tag: string; attrs: AttrTest[] };
type Step = { c: Compound; comb: " " | ">" };

function parseCompound(s: string): Compound {
  const tag = /^[a-zA-Z*][\w-]*/.exec(s)?.[0] ?? "*";
  const attrs: AttrTest[] = [];
  for (const m of s.matchAll(/\[\s*([\w-]+)\s*(?:([*~^$]?=)\s*(?:"([^"]*)"|'([^']*)'|([^\]\s"']+))\s*(i)?)?\s*\]/g)) {
    attrs.push({ name: m[1]!, op: m[2] ?? "", val: m[3] ?? m[4] ?? m[5] ?? "", ci: m[6] === "i" });
  }
  return { tag, attrs };
}

function parseComplex(sel: string): Step[] {
  const steps: Step[] = [];
  let cur = "";
  let depth = 0;
  let comb: " " | ">" = " ";
  const flush = (): void => { if (cur) { steps.push({ c: parseCompound(cur), comb }); cur = ""; comb = " "; } };
  for (const ch of sel.trim()) {
    if (ch === "[") depth++;
    if (ch === "]") depth--;
    if (depth === 0 && /\s/.test(ch)) { flush(); continue; }
    if (depth === 0 && ch === ">") { flush(); comb = ">"; continue; }
    cur += ch;
  }
  flush();
  return steps;
}

function matchCompound(el: FEl, c: Compound): boolean {
  if (c.tag !== "*" && el.localName !== c.tag) return false;
  return c.attrs.every(a => {
    const raw = el.attrs[a.name];
    if (raw === undefined) return false;
    if (a.op === "") return true;
    const have = a.ci ? raw.toLowerCase() : raw;
    const want = a.ci ? a.val.toLowerCase() : a.val;
    if (a.op === "=") return have === want;
    if (a.op === "*=") return have.includes(want);
    if (a.op === "~=") return have.split(/\s+/).includes(want);
    return false;
  });
}

function matchSteps(el: FEl, steps: Step[], i: number): boolean {
  if (!matchCompound(el, steps[i]!.c)) return false;
  if (i === 0) return true;
  const comb = steps[i]!.comb;
  if (comb === ">") return el.parent !== null && matchSteps(el.parent, steps, i - 1);
  for (let p = el.parent; p; p = p.parent) if (matchSteps(p, steps, i - 1)) return true;
  return false;
}

class FEl {
  nodeType = 1;
  parent: FEl | null = null;
  children: FEl[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  handlers = new Map<string, Handler[]>();
  value = "";
  constructor(public ownerDocument: FDoc, public localName: string, attrs: Record<string, string> = {}, public text = "") { this.attrs = { ...attrs }; }
  get id(): string { return this.attrs["id"] ?? ""; }
  get parentElement(): FEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  get isConnected(): boolean { let n: FEl = this; while (n.parent) n = n.parent; return n === this.ownerDocument.body; }
  append(c: FEl): FEl { c.parent = this; this.children.push(c); return c; }
  remove(): void { if (this.parent) { this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; } mutate(); }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  getRootNode(): FDoc { return this.ownerDocument; }
  getClientRects(): unknown[] { return [{}]; }
  focus(): void { this.ownerDocument.activeElement = this; }
  blur(): void { if (this.ownerDocument.activeElement === this) { this.ownerDocument.activeElement = null; this.dispatchEvent(new Evt("blur")); } }
  matches(sel: string): boolean { return sel.split(",").some(s => matchSteps(this, parseComplex(s), parseComplex(s).length - 1)); }
  closest(sel: string): FEl | null { for (let n: FEl | null = this; n; n = n.parent) if (n.matches(sel)) return n; return null; }
  contains(o: FEl | null): boolean { for (let n = o; n; n = n.parent) if (n === this) return true; return false; }
  querySelectorAll(sel: string): FEl[] {
    const out: FEl[] = [];
    const walk = (el: FEl): void => { for (const c of el.children) { if (c.matches(sel)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  querySelector(sel: string): FEl | null { return this.querySelectorAll(sel)[0] ?? null; }
  addEventListener(type: string, h: Handler): void { this.handlers.set(type, [...(this.handlers.get(type) ?? []), h]); }
  dispatchEvent(e: Evt): boolean {
    e.target ??= this;
    for (let n: FEl | null = this; n; n = e.bubbles ? n.parent : null) for (const h of n.handlers.get(e.type) ?? []) h(e);
    return true;
  }
}

class FDoc {
  nodeType = 9;
  hidden = false;
  activeElement: FEl | null = null;
  body: FEl;
  defaultView = { Event: Evt, InputEvent: Evt, MouseEvent: Evt, PointerEvent: Evt, KeyboardEvent: Evt, MutationObserver: FakeMO, HTMLInputElement: class {}, HTMLTextAreaElement: class {} };
  constructor() { this.body = new FEl(this, "body"); }
  getElementById(id: string): FEl | null { return this.body.querySelector("[id=\"" + id + "\"]"); }
  querySelector(sel: string): FEl | null { return this.body.querySelector(sel); }
  querySelectorAll(sel: string): FEl[] { return this.body.querySelectorAll(sel); }
}

interface Item { label: string; kind?: "leaf" | "category"; checked?: boolean }
interface Setup {
  mode?: "singleselect" | "multiselect";
  items?: Item[];
  chips?: string[];
  /** ms before the prompt renders / before a picked chip shows or is removed. */
  delay?: number;
  chipDelay?: number;
  noPrompt?: boolean;
  neverChip?: boolean;
}
interface Prompt {
  doc: FDoc;
  input: FEl;
  box: FEl;
  log: string[];
  chips(): string[];
  popup(): FEl | null;
  addChip(label: string): void;
}

let uid = 0;
function workday(doc: FDoc, s: Setup = {}, log: string[] = []): Prompt {
  const id = "box-" + ++uid;
  const mode = s.mode ?? "singleselect";
  const box = doc.body.append(new FEl(doc, "div", { "data-automation-id": "multiSelectContainer", id, "data-uxi-widget-type": "multiselect" }));
  const wrap = box.append(new FEl(doc, "div", { "data-automation-id": "multiselectInputContainer" }));
  const input = wrap.append(new FEl(doc, "input", { id: "field-" + uid, placeholder: "Search", autocomplete: "off", "data-uxi-widget-type": "selectinput", "data-uxi-multiselect-id": id }));
  const list = box.append(new FEl(doc, "ul", { role: "listbox", "data-automation-id": "selectedItemList", "data-uxi-widget-type": "selectinputlist" }));
  const tag = uid;
  const label = (l: string): string => l;
  const chips = (): string[] => list.querySelectorAll("[data-automation-id=selectedItem]").map(c => c.querySelector("[data-automation-id=promptOption]")!.attrs["data-automation-label"]!);
  const addChip = (l: string): void => {
    const li = list.append(new FEl(doc, "li", { "data-automation-id": "menuItem", role: "presentation" }));
    const chip = li.append(new FEl(doc, "div", { role: "option", "data-automation-id": "selectedItem", "aria-label": label(l) + ", press delete to clear" }));
    const charm = chip.append(new FEl(doc, "div", { "data-automation-id": "DELETE_charm" }));
    chip.append(new FEl(doc, "p", { "data-automation-id": "promptOption", "data-automation-label": l }, l));
    charm.addEventListener("click", () => { log.push("delete:" + l); const gone = () => { li.remove(); }; if (s.chipDelay) setTimeout(gone, s.chipDelay); else gone(); });
    mutate();
  };
  for (const c of s.chips ?? []) addChip(c);
  const popup = (): FEl | null => doc.body.querySelectorAll("[data-automation-id=responsiveMonikerPrompt]").find(p => p.attrs["data-associated-widget"] === id) ?? null;
  const closePopup = (): void => { popup()?.parent?.remove(); };
  const render = (): void => {
    closePopup();
    const top = doc.body.append(new FEl(doc, "div", { "data-behavior-click-outside-close": "topmost" }));
    const prompt = top.append(new FEl(doc, "div", { "data-automation-id": "responsiveMonikerPrompt", "data-associated-widget": id, "data-uxi-widget-type": "prompt", "data-uxi-prompt-type": mode }));
    const ml = prompt.append(new FEl(doc, "div", { "data-uxi-widget-type": "multiselectlist", "data-uxi-multiselectlist-issearch": "true" }));
    const lb = ml.append(new FEl(doc, "div", { "data-automation-id": "activeListContainer", role: "listbox" }));
    const q = input.value.toLowerCase();
    for (const it of s.items ?? []) {
      if (!it.label.toLowerCase().includes(q)) continue;
      const checked = it.checked === true || chips().includes(it.label);
      const mi = lb.append(new FEl(doc, "div", { role: "option", "data-automation-id": "menuItem", "aria-selected": String(checked), "aria-label": it.label + (checked ? " checked" : " not checked") }));
      if (it.kind === "category") {
        const cat = mi.append(new FEl(doc, "div", { "data-automation-id": "promptCategoryNode", "data-uxi-multiselectlistitem-hassidecharm": "true" }));
        cat.append(new FEl(doc, "div", { "data-automation-id": "promptOption", "data-automation-label": it.label }, it.label));
        cat.addEventListener("click", () => log.push("click-category:" + it.label));
        continue;
      }
      const leaf = mi.append(new FEl(doc, "div", {
        "data-automation-id": "promptLeafNode", "data-automation-checked": checked ? "Checked" : "Not Checked",
        "data-uxi-multiselectlistitem-isselected": String(checked), "data-uxi-multiselectlistitem-hassidecharm": "false",
      }));
      leaf.append(new FEl(doc, "div", { "data-automation-id": "promptOption", "data-automation-label": it.label }, it.label));
      for (const t of ["mousedown", "mouseup"]) leaf.addEventListener(t, () => log.push(t + ":" + it.label));
      leaf.addEventListener("click", () => {
        log.push("click:" + it.label);
        const apply = (): void => {
          if (s.neverChip) return;
          const have = chips().includes(it.label);
          if (mode === "singleselect") { for (const li of list.querySelectorAll("li")) li.remove(); addChip(it.label); closePopup(); }
          else if (have) { const li = list.querySelectorAll("li").find(l => l.textContent === it.label); li?.remove(); }
          else addChip(it.label);
        };
        if (s.chipDelay) setTimeout(apply, s.chipDelay); else apply();
      });
    }
    mutate();
  };
  input.addEventListener("input", () => log.push("input:" + input.value));
  input.addEventListener("keydown", e => {
    if (e.key !== "Enter") return;
    log.push("enter");
    if (s.noPrompt) return;
    setTimeout(render, s.delay ?? 5);
  });
  input.addEventListener("blur", () => { input.value = ""; });
  doc.body.addEventListener("click", e => {
    if (popup()?.parent?.contains(e.target) || box.contains(e.target)) return;
    if (!popup()) return;
    log.push("outside-click");
    closePopup();
  });
  void tag;
  return { doc, input, box, log, chips, popup, addChip };
}

const saved: Record<string, unknown> = {};
beforeAll(() => {
  saved["Node"] = (globalThis as Record<string, unknown>)["Node"];
  saved["NodeFilter"] = (globalThis as Record<string, unknown>)["NodeFilter"];
  Object.assign(globalThis, { Node: { ELEMENT_NODE: 1 }, NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 } });
  Object.assign(PROMPT_TIMING, { results: 300, chip: 300, close: 200 });
});
afterAll(() => { Object.assign(globalThis, saved); });

const answer = (key: string, value: string[]): Answer =>
  ({ key, labels: [], kind: "select", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
const match = (key: string, value: string[]): Match => ({ answer: answer(key, value), via: "label", score: 0.9, value, review: false });
const info = (label: string, multi: boolean): FieldInfo => ({ kind: "select", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], multi });
const ref = (p: Prompt, label: string, multi = false): FieldRef => ({ info: info(label, multi), els: [p.input as unknown as HTMLElement], widget: "combobox", manual: "" });
const uni = ["Example University", "Sample College", "Test Institute"].map(label => ({ label }));
const clicks = (p: Prompt): string[] => p.log.filter(l => l.startsWith("click"));

describe("a Workday prompt's value is its chips", () => {
  test("the chip labels, never the text typed into the search box", () => {
    const p = workday(new FDoc(), { chips: ["Skill One", "Skill Two"] });
    p.input.value = "half typed";
    expect(readWidgetValue(p.input as unknown as HTMLElement)).toEqual(["Skill One", "Skill Two"]);
    expect(readRefValue(ref(p, "Skills", true))).toEqual(["Skill One", "Skill Two"]);
  });

  test("text left in the box with no chip is no value", () => {
    const p = workday(new FDoc());
    p.input.value = "Example University";
    expect(readWidgetValue(p.input as unknown as HTMLElement)).toEqual([]);
  });

  test("a chip with a hostile label is read as plain bounded text", () => {
    const p = workday(new FDoc(), { chips: ["<img src=x onerror=alert(1)>", "x".repeat(5000)] });
    const v = readWidgetValue(p.input as unknown as HTMLElement);
    expect(v[0]).toBe("<img src=x onerror=alert(1)>");
    expect(v[1]!.length).toBeLessThanOrEqual(300);
  });
});

describe("fill: one pick in a single-select prompt", () => {
  test("types, searches with Enter, clicks the leaf, confirms by the chip, closes the popup, clears the text (green)", async () => {
    const p = workday(new FDoc(), { items: uni });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(out).toMatchObject({ filled: true, review: false });
    expect(p.chips()).toEqual(["Example University"]);
    // a single-select closes its own popup once a choice is made, so there is nothing to click outside of
    expect(p.log).toEqual(["input:Example University", "enter", "mousedown:Example University", "mouseup:Example University", "click:Example University", "input:"]);
    expect(p.popup()).toBeNull();
    expect(p.input.value).toBe("");
    expect(p.doc.activeElement).not.toBe(p.input);
  });

  test("typing is the way in even when the global typeahead setting is off", async () => {
    const p = workday(new FDoc(), { items: uni });
    const out = await fillRef(ref(p, "School"), match("school", ["Sample College"]), { typeahead: false });
    expect(out.filled).toBe(true);
    expect(p.log[0]).toBe("input:Sample College");
  });

  test("a near option is picked and filled yellow", async () => {
    const p = workday(new FDoc(), { items: [{ label: "Example University Online" }, { label: "Unrelated Place" }] });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(out).toMatchObject({ filled: true, review: true });
    expect(p.chips()).toEqual(["Example University Online"]);
  });

  test("a field that already holds a chip is has_value: nothing typed, nothing clicked", async () => {
    const p = workday(new FDoc(), { items: uni, chips: ["Sample College"] });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(out).toMatchObject({ filled: false, reason: "has_value" });
    expect(p.log).toEqual([]);
    expect(p.chips()).toEqual(["Sample College"]);
  });
});

describe("fill: never filled unless this field shows the chip", () => {
  test("an option that is already checked is never clicked, even when it is the answer", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", items: [{ label: "Skill One", checked: true }, { label: "Skill One Advanced" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One"]));
    expect(p.log).toContain("enter");
    expect(out.filled).toBe(false);
    expect(clicks(p)).toEqual([]);
    expect(p.chips()).toEqual([]);
    expect(p.input.value).toBe("");
  });

  test("categories only: no click, manual, text cleared", async () => {
    const p = workday(new FDoc(), { items: [{ label: "Example Referral", kind: "category" }, { label: "Example Referral Two", kind: "category" }] });
    const out = await fillRef(ref(p, "How Did You Hear About Us?"), match("source", ["Example Referral"]));
    expect(p.log).toContain("enter");
    expect(out).toMatchObject({ filled: false, reason: "manual" });
    expect(p.log.some(l => l.startsWith("mousedown") || l.startsWith("click"))).toBe(false);
    expect(p.input.value).toBe("");
    expect(p.popup()).toBeNull();
  });

  test("a category and a leaf of the same label: only the leaf is clicked", async () => {
    const p = workday(new FDoc(), { items: [{ label: "Example Referral", kind: "category" }, { label: "Example Referral" }] });
    const out = await fillRef(ref(p, "How Did You Hear About Us?"), match("source", ["Example Referral"]));
    expect(out.filled).toBe(true);
    expect(clicks(p)).toEqual(["click:Example Referral"]);
  });

  test("the prompt never appears: manual after a bounded wait, text cleared", async () => {
    const p = workday(new FDoc(), { items: uni, noPrompt: true });
    const t0 = Date.now();
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(p.log).toContain("enter");
    expect(out).toMatchObject({ filled: false, reason: "manual" });
    expect(Date.now() - t0).toBeLessThan(2000);
    expect(p.input.value).toBe("");
    expect(p.chips()).toEqual([]);
  });

  test("a prompt with no results is manual", async () => {
    const p = workday(new FDoc(), { items: [] });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(p.log).toContain("enter");
    expect(out).toMatchObject({ filled: false, reason: "manual" });
    expect(p.popup()).toBeNull();
  });

  test("no result reads like the answer: nothing clicked", async () => {
    const p = workday(new FDoc(), { items: [{ label: "Unrelated Place" }] });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(p.log).toContain("enter");
    expect(out.filled).toBe(false);
    expect(clicks(p)).toEqual([]);
  });

  test("the click is made but the chip never appears: manual, popup closed, text cleared", async () => {
    const p = workday(new FDoc(), { items: uni, neverChip: true });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(out).toMatchObject({ filled: false, reason: "manual" });
    expect(clicks(p)).toEqual(["click:Example University"]);
    expect(p.chips()).toEqual([]);
    expect(p.popup()).toBeNull();
    expect(p.input.value).toBe("");
  });

  test("a chip that shows late is still confirmed", async () => {
    const p = workday(new FDoc(), { items: uni, chipDelay: 80 });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(out.filled).toBe(true);
  });

  test("another field's chip is not this field's confirmation", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    const other = workday(doc, { items: uni, chips: ["Example University"] }, log);
    const p = workday(doc, { items: uni, neverChip: true }, log);
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(p.log).toContain("enter");
    expect(out.filled).toBe(false);
    expect(other.chips()).toEqual(["Example University"]);
  });

  test("an oversized or hostile saved value is never typed", async () => {
    const p = workday(new FDoc(), { items: uni });
    const out = await fillRef(ref(p, "School"), match("school", ["x".repeat(5000)]));
    expect(out.filled).toBe(false);
    expect(p.log).toEqual([]);
  });

  test("oversized option labels are not choices", async () => {
    const long = "Example University " + "y".repeat(5000);
    const p = workday(new FDoc(), { items: [{ label: long }] });
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]));
    expect(p.log).toContain("enter");
    expect(out.filled).toBe(false);
    expect(clicks(p)).toEqual([]);
  });
});

describe("fill: multi-select prompts", () => {
  test("two saved values are added one after the other", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", items: [{ label: "Skill One" }, { label: "Skill Two" }, { label: "Skill Three" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One", "Skill Two"]));
    expect(out).toMatchObject({ filled: true, review: false });
    expect(p.chips()).toEqual(["Skill One", "Skill Two"]);
    // the popup was closed between the two, so the second search could not show the first's results
    expect(p.log.indexOf("outside-click")).toBeLessThan(p.log.lastIndexOf("input:Skill Two"));
  });

  test("a value the list lacks is skipped and the fill is yellow", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", items: [{ label: "Skill One" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One", "Skill Nine"]));
    expect(out).toMatchObject({ filled: true, review: true });
    expect(p.chips()).toEqual(["Skill One"]);
  });

  test("a chip already there is not clicked again (that would remove it); the missing one is added", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", chips: ["Skill One"], items: [{ label: "Skill One" }, { label: "Skill Two" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One", "Skill Two"]));
    expect(out.filled).toBe(true);
    expect(p.chips()).toEqual(["Skill One", "Skill Two"]);
    expect(clicks(p)).toEqual(["click:Skill Two"]);
  });

  test("every wanted value already shown is has_value", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", chips: ["Skill One", "Skill Two"], items: [{ label: "Skill One" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One"]));
    expect(out).toMatchObject({ filled: false, reason: "has_value" });
    expect(p.log).toEqual([]);
  });

  test("a prompt that turns out to be a single-select takes the first value only", async () => {
    const p = workday(new FDoc(), { mode: "singleselect", items: [{ label: "Skill One" }, { label: "Skill Two" }] });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One", "Skill Two"]));
    expect(out.filled).toBe(true);
    expect(p.chips()).toEqual(["Skill One"]);
  });

  test("a page that never answers is asked once, not once per saved value", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", items: uni, noPrompt: true });
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Example University", "Sample College", "Test Institute"]));
    expect(out.filled).toBe(false);
    expect(p.log.filter(l => l === "enter")).toHaveLength(1);
  });

  test("one field has one wall-clock budget, however many values it is given", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", items: [{ label: "Skill One" }, { label: "Skill Two" }, { label: "Skill Three" }], delay: 60 });
    const was = PROMPT_TIMING.field;
    PROMPT_TIMING.field = 100;
    try {
      const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One", "Skill Two", "Skill Three"]));
      expect(out).toMatchObject({ filled: true, review: true });
      expect(p.chips().length).toBeLessThan(3);
    } finally {
      PROMPT_TIMING.field = was;
    }
  });

  test("two prompts filled at once are driven one at a time", async () => {
    const doc = new FDoc();
    const log: string[] = [];
    const a = workday(doc, { items: uni }, log);
    const b = workday(doc, { items: uni }, log);
    await Promise.all([
      fillRef(ref(a, "School"), match("school", ["Example University"])),
      fillRef(ref(b, "Other school"), match("school", ["Sample College"])),
    ]);
    expect(a.chips()).toEqual(["Example University"]);
    expect(b.chips()).toEqual(["Sample College"]);
    expect(log.indexOf("input:Sample College")).toBeGreaterThan(log.indexOf("click:Example University"));
  });
});

describe("undo and review", () => {
  test("undo removes the chip Fill added and keeps the one that was there", async () => {
    const p = workday(new FDoc(), { mode: "multiselect", chips: ["Skill Zero"], items: [{ label: "Skill Zero" }, { label: "Skill One" }], chipDelay: 120 });
    beginFill();
    const out = await fillRef(ref(p, "Skills", true), match("skills", ["Skill One"]));
    expect(out.filled).toBe(true);
    expect(p.chips()).toEqual(["Skill Zero", "Skill One"]);
    const report = await undoFill();
    expect(p.chips()).toEqual(["Skill Zero"]);
    expect(report).toMatchObject({ restored: 1, manual: 0 });
    expect(p.log.filter(l => l.startsWith("delete:"))).toEqual(["delete:Skill One"]);
  });

  test("undo leaves a chip the person added after Fill", async () => {
    const p = workday(new FDoc(), { items: uni });
    beginFill();
    await fillRef(ref(p, "Skills", true), match("skills", ["Example University"]));
    p.addChip("Typed By Hand");
    const report = await undoFill();
    expect(report.edited).toBe(1);
    expect(p.chips()).toEqual(["Example University", "Typed By Hand"]);
  });

  test("undo after an overwriting fill of a single-select does not empty the field: the replaced chip cannot come back, so it is manual", async () => {
    const p = workday(new FDoc(), { items: uni, chips: ["Sample College"] });
    beginFill();
    const out = await fillRef(ref(p, "School"), match("school", ["Example University"]), { overwrite: true });
    expect(out.filled).toBe(true);
    expect(p.chips()).toEqual(["Example University"]);
    const report = await undoFill();
    expect(p.chips()).toEqual(["Example University"]);
    expect(report).toMatchObject({ restored: 0, manual: 1 });
    expect(p.log.filter(l => l.startsWith("delete:"))).toEqual([]);
  });

  test("Review's peek never opens a prompt by clicking its box", async () => {
    const p = workday(new FDoc(), { items: uni });
    p.input.addEventListener("click", () => p.log.push("click:box"));
    const peeked = await peekLazyOptions([ref(p, "School")]);
    expect(peeked.size).toBe(0);
    expect(p.log).toEqual([]);
  });
});
