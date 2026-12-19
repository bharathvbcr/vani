import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, FieldInfo, Match } from "../src/types";
import type { FieldRef } from "../src/extract";
import { writeStatus } from "../src/extract";
import { KEPT_NOT, MAX_PEEKS, PEEK_BUDGET_MS, TYPE_TO_SEARCH, beginFill, fillAll, fillRef, peekLazyOptions, peekOptions, undoCount, watchUserEdits } from "../src/fill";
import { evaluateWrites } from "../src/readback";
import { runRounds } from "../src/rounds";
import { emptyBank } from "../src/types";
import { createSearchMemo } from "../src/searchmemo";

// bun test has no DOM. This fake is only enough for fillRef to drive a combobox, a select, and a
// checkbox/radio group, and to read back what the control kept. Overlapping labels are synthetic tokens.

type Handler = (e: FEvent) => void;

class FEvent {
  inputType?: string;
  constructor(public type: string, init?: { inputType?: string }) {
    this.inputType = init?.inputType;
  }
}

class FakeMO {
  static live = new Set<FakeMO>();
  constructor(private cb: () => void) {}
  observe(): void { FakeMO.live.add(this); }
  disconnect(): void { FakeMO.live.delete(this); }
  deliver(): void { if (FakeMO.live.has(this)) this.cb(); }
}

function mutate(): void {
  for (const o of [...FakeMO.live]) queueMicrotask(() => o.deliver());
}

class FakeDoc {
  nodeType = 9;
  body: FakeEl;
  hidden = false;
  activeElement: FakeEl | null = null;
  ids = new Map<string, FakeEl>();
  defaultView = {
    Event: FEvent, InputEvent: FEvent, PointerEvent: FEvent, MouseEvent: FEvent, KeyboardEvent: FEvent, MutationObserver: FakeMO,
    HTMLInputElement: class {}, HTMLTextAreaElement: class {},
  };
  constructor() { this.body = new FakeEl(this, "body"); }
  getElementById(id: string): FakeEl | null { return this.ids.get(id) ?? null; }
  querySelector(sel: string): FakeEl | null { return this.body.querySelector(sel); }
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

class FakeEl {
  nodeType = 1;
  parent: FakeEl | null = null;
  children: FakeEl[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  handlers = new Map<string, Handler[]>();
  isConnected = true;
  rendered = true;
  constructor(public ownerDocument: FakeDoc, public localName: string, public text = "") {}
  get parentElement(): FakeEl | null { return this.parent; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  get classList(): string[] { return (this.attrs["class"] ?? "").split(/\s+/).filter(Boolean); }
  append(c: FakeEl): FakeEl { c.parent = this; this.children.push(c); return c; }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  getRootNode(): FakeDoc { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [{}] : []; }
  focus(): void { this.ownerDocument.activeElement = this; }
  blur(): void { if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = null; }
  matches(): boolean { return false; }
  closest(): FakeEl | null { return null; }
  querySelector(sel: string): FakeEl | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): FakeEl[] {
    const out: FakeEl[] = [];
    const walk = (el: FakeEl): void => {
      for (const c of el.children) {
        if (matchesSel(c, sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  on(type: string, h: Handler): void { this.handlers.set(type, [...(this.handlers.get(type) ?? []), h]); }
  dispatchEvent(e: FEvent): boolean { for (const h of this.handlers.get(e.type) ?? []) h(e); return true; }
}

class FakeInput extends FakeEl {
  type = "tel";
  value = "";
  maxLength = -1;
  constructor(doc: FakeDoc) { super(doc, "input"); }
  setSelectionRange(): void {}
}

function matchesSel(el: FakeEl, sel: string): boolean {
  return sel.split(",").some(part => matchesOne(el, part.trim()));
}

function matchesOne(el: FakeEl, sel: string): boolean {
  if (sel === "*") return true;
  if (sel === "[role=option]") return el.attrs["role"] === "option";
  if (sel === "[role=option][aria-selected=true]") return el.attrs["role"] === "option" && el.attrs["aria-selected"] === "true";
  const contains = /^\[class\*=([^\s\]]+)/i.exec(sel);
  if (contains) return (el.attrs["class"] ?? "").toLowerCase().includes(contains[1]!.replace(/["']/g, "").toLowerCase());
  const word = /^\[class~=([^\s\]]+)/i.exec(sel);
  if (word) return (el.attrs["class"] ?? "").toLowerCase().split(/\s+/).includes(word[1]!.replace(/["']/g, "").toLowerCase());
  return false;
}

class FakeOption {
  selected = false;
  constructor(public text: string, public value: string) {}
}

class FakeSelect extends FakeEl {
  options: FakeOption[] = [];
  multiple = false;
  private current = "";
  /** Assignment leaves the previous value in place. */
  ignoreWrite = false;
  constructor(doc: FakeDoc) { super(doc, "select"); }
  get value(): string { return this.current; }
  set value(v: string) {
    if (this.ignoreWrite) return;
    this.current = v;
    if (this.multiple) return;
    let hit = false;
    for (const o of this.options) {
      const on = !hit && o.value === v;
      o.selected = on;
      if (on) hit = true;
    }
  }
  get selectedIndex(): number { return this.options.findIndex(o => o.selected); }
  get selectedOptions(): FakeOption[] { return this.options.filter(o => o.selected); }
}

class FakeCheck extends FakeEl {
  checked = false;
  stick = true;
  type: "checkbox" | "radio" = "checkbox";
  value = "";
  siblings: FakeCheck[] = [];
  constructor(doc: FakeDoc) { super(doc, "input"); }
  click(): void {
    if (this.stick) {
      if (this.type === "radio") {
        for (const s of this.siblings) if (s !== this) s.checked = false;
        this.checked = true;
      } else {
        this.checked = !this.checked;
      }
    }
    this.dispatchEvent(new FEvent("click"));
  }
}

const saved: Record<string, unknown> = {};
beforeAll(() => {
  saved["Node"] = (globalThis as Record<string, unknown>)["Node"];
  saved["NodeFilter"] = (globalThis as Record<string, unknown>)["NodeFilter"];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

const answer = (key: string, value: string[]): Answer =>
  ({ key, labels: [], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2025-01-01T00:00:00Z", review: false });
const match = (key: string, value: string[]): Match => ({ answer: answer(key, value), via: "label", score: 0.9, value, review: false });
const baseInfo = (label: string, kind: FieldInfo["kind"], options: string[] = []): FieldInfo =>
  ({ kind, label, name: "", autocomplete: "", automationId: "", options, required: false, value: [], multi: options.length > 1 });

function comboRef(el: FakeEl, label: string): FieldRef {
  return { info: baseInfo(label, "select"), els: [el as unknown as HTMLElement], widget: "combobox", manual: "" };
}
function selectRef(el: FakeSelect, label: string, options: string[]): FieldRef {
  return { info: baseInfo(label, el.multiple ? "checkbox" : "select", options), els: [el as unknown as HTMLElement], widget: "native", manual: "" };
}
function checkRef(els: FakeCheck[], label: string, kind: "checkbox" | "radio", options: string[]): FieldRef {
  return { info: baseInfo(label, kind, options), els: els as unknown as HTMLElement[], widget: "native", manual: "" };
}

interface Combo {
  trigger: FakeEl;
  opts: FakeEl[];
  shown: () => string[];
}

/** `show` names which option the click marks selected: itself, or the other one (a value the control did not keep). */
function combo(doc: FakeDoc, id: string, labels: string[], show: "self" | "other" | ((clicked: FakeEl) => string)): Combo {
  const trigger = doc.body.append(new FakeEl(doc, "button"));
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = id;
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set(id, list);
  const opts = labels.map(t => {
    const opt = list.append(new FakeEl(doc, "div", t));
    opt.attrs["role"] = "option";
    opt.rendered = false;
    return opt;
  });
  for (const opt of opts) {
    opt.on("click", () => {
      if (typeof show === "function") opt.text = show(opt);
      for (const x of opts) x.removeAttribute("aria-selected");
      const marked = show === "other" ? (opts.find(o => o !== opt) ?? opt) : opt;
      marked.setAttribute("aria-selected", "true");
      mutate();
    });
  }
  trigger.on("click", () => { for (const x of opts) x.rendered = true; mutate(); });
  return { trigger, opts, shown: () => opts.filter(o => o.attrs["aria-selected"] === "true").map(o => o.text) };
}

function flag(parent: FakeEl, cls: string): void {
  const icon = parent.append(new FakeEl(parent.ownerDocument, "span"));
  icon.attrs["class"] = cls;
}

function dialCombo(doc: FakeDoc, flagClass: string | null, shownFlag: string | null): { trigger: FakeEl; value: FakeEl } {
  return dialShown(doc, flagClass, "+9", shownFlag);
}

/** Like dialCombo, but the closed control shows `shownText` (synthetic "+9", never a real number). */
function dialShown(doc: FakeDoc, flagClass: string | null, shownText: string, shownFlag: string | null): { trigger: FakeEl; value: FakeEl } {
  const trigger = doc.body.append(new FakeEl(doc, "button"));
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = "dial";
  const value = trigger.append(new FakeEl(doc, "div"));
  value.attrs["class"] = "single-value";
  if (shownFlag) flag(value, shownFlag);
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set("dial", list);
  const opt = list.append(new FakeEl(doc, "div", "qa +9"));
  opt.attrs["role"] = "option";
  opt.rendered = false;
  if (flagClass) flag(opt, flagClass);
  opt.on("click", () => { value.text = shownText; mutate(); });
  trigger.on("click", () => { opt.rendered = true; mutate(); });
  return { trigger, value };
}

function addOption(sel: FakeSelect, text: string, value: string): FakeOption {
  const o = new FakeOption(text, value);
  sel.options.push(o);
  return o;
}

const picked = (sel: FakeSelect): string => sel.options.filter(o => o.selected).map(o => o.text).join(",");

describe("combobox success is the shown value, not an overlap", () => {
  test("a longer shown label that merely contains the token is not success", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-us", ["status", "us"], "other");
    const out = await fillRef(comboRef(c.trigger, "Token"), match("token", ["us"]));
    expect(c.shown()).toEqual(["status"]);
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
  });

  test("a shorter shown label that is only a piece of the token is not success", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-qa", ["qa", "qatest"], "other");
    const out = await fillRef(comboRef(c.trigger, "Token"), match("token", ["qatest"]));
    expect(c.shown()).toEqual(["qa"]);
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
  });

  test("an exact shown token is success, including a lookalike that normalizes to it", async () => {
    const doc = new FakeDoc();
    const exact = combo(doc, "lb-exact", ["us", "status"], "self");
    const kept = await fillRef(comboRef(exact.trigger, "Token"), match("token", ["us"]));
    expect(kept.filled).toBe(true);
    expect(kept.review).toBeFalsy();
    expect(exact.shown()).toEqual(["us"]);

    const look = combo(doc, "lb-look", ["\uFF55\uFF53"], clicked => (clicked.text = "us", "us"));
    const folded = await fillRef(comboRef(look.trigger, "Token"), match("token", ["us"]));
    expect(folded.filled).toBe(true);
    expect(look.shown()).toEqual(["us"]);
  });

  test("a dialling code is success only when the icons match, and only a review when there is no icon", async () => {
    const doc = new FakeDoc();
    const same = dialCombo(doc, "flag-qa", "flag-qa");
    const ok = await fillRef(comboRef(same.trigger, "Code"), match("code", ["qa +9"]));
    expect(same.value.text).toBe("+9");
    expect(ok.filled).toBe(true);
    expect(ok.review).toBeFalsy();

    const bare = dialCombo(new FakeDoc(), null, null);
    const review = await fillRef(comboRef(bare.trigger, "Code"), match("code", ["qa +9"]));
    expect(bare.value.text).toBe("+9");
    expect(review.filled).toBe(true);
    expect(review.review).toBe(true);
  });

  test("a dialling code with a different icon is not success", async () => {
    const doc = new FakeDoc();
    const diff = dialCombo(doc, "flag-qa", "flag-red");
    const out = await fillRef(comboRef(diff.trigger, "Code"), match("code", ["qa +9"]));
    expect(diff.value.text).toBe("+9");
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
  });

  test("an empty list, an empty wanted token, and a click that shows nothing are not success", async () => {
    const emptyList = combo(new FakeDoc(), "lb-empty", [], "self");
    const noOpts = await fillRef(comboRef(emptyList.trigger, "Token"), match("token", ["us"]));
    expect(noOpts.filled).toBe(false);
    expect(emptyList.shown()).toEqual([]);

    const blank = combo(new FakeDoc(), "lb-blank", ["us", "qa"], "self");
    const noWant = await fillRef(comboRef(blank.trigger, "Token"), match("token", [""]));
    expect(noWant.filled).toBe(false);
    expect(blank.shown()).toEqual([]);

    const dropped = combo(new FakeDoc(), "lb-drop", ["us"], () => "");
    const gone = await fillRef(comboRef(dropped.trigger, "Token"), match("token", ["us"]));
    expect(gone.filled).toBe(false);
    expect(dropped.shown()).toEqual([""]);
  });
});

describe("select and group success is what the control kept", () => {
  test("a single select that keeps the option is success, and a lookalike normalizes to the same token", async () => {
    const doc = new FakeDoc();
    const sel = new FakeSelect(doc);
    addOption(sel, "status", "s");
    addOption(sel, "us", "u");
    const out = await fillRef(selectRef(sel, "Token", ["status", "us"]), match("token", ["us"]));
    expect(out.filled).toBe(true);
    expect(picked(sel)).toBe("us");

    const look = new FakeSelect(doc);
    addOption(look, "\uFF52\uFF45\uFF44", "r");
    const folded = await fillRef(selectRef(look, "Colour", ["\uFF52\uFF45\uFF44"]), match("colour", ["red"]));
    expect(folded.filled).toBe(true);
    expect(picked(look)).toBe("\uFF52\uFF45\uFF44");
  });

  test("a select is not success when the write is reverted or lands on an overlapping label", async () => {
    const ignored = new FakeSelect(new FakeDoc());
    ignored.ignoreWrite = true;
    addOption(ignored, "us", "u");
    const stayed = await fillRef(selectRef(ignored, "Token", ["us"]), match("token", ["us"]));
    expect(stayed.filled).toBe(false);
    expect(picked(ignored)).toBe("");

    const reverted = new FakeSelect(new FakeDoc());
    addOption(reverted, "us", "u");
    addOption(reverted, "status", "s");
    reverted.on("change", () => { reverted.value = "s"; });
    const overlap = await fillRef(selectRef(reverted, "Token", ["us", "status"]), match("token", ["us"]));
    expect(overlap.filled).toBe(false);
    expect(picked(reverted)).toBe("status");

    const cleared = new FakeSelect(new FakeDoc());
    addOption(cleared, "red", "r");
    cleared.on("change", () => { cleared.value = ""; });
    const gone = await fillRef(selectRef(cleared, "Colour", ["red"]), match("colour", ["red"]));
    expect(gone.filled).toBe(false);
    expect(picked(cleared)).toBe("");
  });

  test("empty options and an empty wanted value are not success", async () => {
    const bare = new FakeSelect(new FakeDoc());
    const noOpts = await fillRef(selectRef(bare, "Token", []), match("token", ["us"]));
    expect(noOpts.filled).toBe(false);

    const blank = new FakeSelect(new FakeDoc());
    addOption(blank, "", "");
    addOption(blank, "red", "r");
    const noWant = await fillRef(selectRef(blank, "Colour", ["", "red"]), match("colour", [""]));
    expect(noWant.filled).toBe(false);
    expect(picked(blank)).toBe("");

    const none = new FakeSelect(new FakeDoc());
    none.multiple = true;
    addOption(none, "red", "r");
    const multiBlank = await fillRef(selectRef(none, "Colour", ["red"]), match("colour", []));
    expect(multiBlank.filled).toBe(false);
    expect(picked(none)).toBe("");
  });

  test("a substring option is not the selected value, and a multi-select must keep every chosen option", async () => {
    const one = new FakeSelect(new FakeDoc());
    addOption(one, "status", "s");
    const missed = await fillRef(selectRef(one, "Token", ["status"]), match("token", ["us"]));
    expect(missed.filled).toBe(false);
    expect(picked(one)).toBe("");

    const many = new FakeSelect(new FakeDoc());
    many.multiple = true;
    const red = addOption(many, "red", "r");
    const blue = addOption(many, "blue", "b");
    addOption(many, "qa", "q");
    const kept = await fillRef(selectRef(many, "Colour", ["red", "blue", "qa"]), match("colour", ["red", "blue"]));
    expect(kept.filled).toBe(true);
    expect(kept.review).toBeFalsy();
    expect(picked(many)).toBe("red,blue");

    const partial = new FakeSelect(new FakeDoc());
    partial.multiple = true;
    addOption(partial, "red", "r");
    addOption(partial, "qa", "q");
    const review = await fillRef(selectRef(partial, "Colour", ["red", "qa"]), match("colour", ["red", "blue"]));
    expect(review.filled).toBe(true);
    expect(review.review).toBe(true);
    expect(picked(partial)).toBe("red");

    const dropped = new FakeSelect(new FakeDoc());
    dropped.multiple = true;
    const dRed = addOption(dropped, "red", "r");
    const dBlue = addOption(dropped, "blue", "b");
    dropped.on("change", () => { dBlue.selected = false; });
    const lost = await fillRef(selectRef(dropped, "Colour", ["red", "blue"]), match("colour", ["red", "blue"]));
    expect(lost.filled).toBe(false);
    expect(dRed.selected).toBe(true);
    expect(dBlue.selected).toBe(false);
    expect(red.selected).toBe(true);
    expect(blue.selected).toBe(true);
  });

  test("a checkbox or radio is success only when the click stuck", async () => {
    const yes = new FakeCheck(new FakeDoc());
    yes.setAttribute("aria-label", "yes");
    const on = await fillRef(checkRef([yes], "Agree", "checkbox", []), match("agree", ["yes"]));
    expect(on.filled).toBe(true);
    expect(yes.checked).toBe(true);

    const stuck = new FakeCheck(new FakeDoc());
    stuck.stick = false;
    stuck.setAttribute("aria-label", "yes");
    const off = await fillRef(checkRef([stuck], "Agree", "checkbox", []), match("agree", ["yes"]));
    expect(off.filled).toBe(false);
    expect(stuck.checked).toBe(false);

    const already = new FakeCheck(new FakeDoc());
    already.setAttribute("aria-label", "no");
    const no = await fillRef(checkRef([already], "Agree", "checkbox", []), match("agree", ["no"]));
    expect(no.filled).toBe(true);
    expect(already.checked).toBe(false);

    const empty = new FakeCheck(new FakeDoc());
    const blank = await fillRef(checkRef([empty], "Agree", "checkbox", []), match("agree", []));
    expect(blank.filled).toBe(false);
    expect(empty.checked).toBe(false);

    const emptyText = new FakeCheck(new FakeDoc());
    const blankText = await fillRef(checkRef([emptyText], "Agree", "checkbox", []), match("agree", [""]));
    expect(blankText.filled).toBe(false);
  });

  test("a radio click that does not stick is not success, and the wanted radio is the one left on", async () => {
    const doc = new FakeDoc();
    const red = new FakeCheck(doc);
    const blue = new FakeCheck(doc);
    red.type = "radio";
    blue.type = "radio";
    red.siblings = [red, blue];
    blue.siblings = [red, blue];
    red.setAttribute("aria-label", "red");
    blue.setAttribute("aria-label", "blue");
    const kept = await fillRef(checkRef([red, blue], "Colour", "radio", ["red", "blue"]), match("colour", ["red"]));
    expect(kept.filled).toBe(true);
    expect(red.checked).toBe(true);
    expect(blue.checked).toBe(false);

    const bad = new FakeDoc();
    const r2 = new FakeCheck(bad);
    const b2 = new FakeCheck(bad);
    r2.type = "radio";
    b2.type = "radio";
    r2.stick = false;
    r2.siblings = [r2, b2];
    b2.siblings = [r2, b2];
    r2.setAttribute("aria-label", "red");
    b2.setAttribute("aria-label", "blue");
    const lost = await fillRef(checkRef([r2, b2], "Colour", "radio", ["red", "blue"]), match("colour", ["red"]));
    expect(lost.filled).toBe(false);
    expect(r2.checked).toBe(false);
    expect(b2.checked).toBe(false);
  });

  test("a multi checkbox must keep every wanted option on and the others off", async () => {
    const doc = new FakeDoc();
    const red = new FakeCheck(doc);
    const blue = new FakeCheck(doc);
    const qa = new FakeCheck(doc);
    for (const [el, name] of [[red, "red"], [blue, "blue"], [qa, "qa"]] as const) el.setAttribute("aria-label", name);
    const kept = await fillRef(checkRef([red, blue, qa], "Colour", "checkbox", ["red", "blue", "qa"]), match("colour", ["red", "blue"]));
    expect(kept.filled).toBe(true);
    expect(red.checked).toBe(true);
    expect(blue.checked).toBe(true);
    expect(qa.checked).toBe(false);

    const prior = new FakeDoc();
    const pRed = new FakeCheck(prior);
    const pQa = new FakeCheck(prior);
    pRed.setAttribute("aria-label", "red");
    pQa.setAttribute("aria-label", "qa");
    pQa.checked = true;
    const cleared = await fillRef(checkRef([pRed, pQa], "Colour", "checkbox", ["red", "qa"]), match("colour", ["red"]), { overwrite: true });
    expect(cleared.filled).toBe(true);
    expect(pRed.checked).toBe(true);
    expect(pQa.checked).toBe(false);

    const drop = new FakeCheck(new FakeDoc());
    const stay = new FakeCheck(drop.ownerDocument);
    drop.setAttribute("aria-label", "red");
    stay.setAttribute("aria-label", "blue");
    stay.stick = false;
    const lost = await fillRef(checkRef([drop, stay], "Colour", "checkbox", ["red", "blue"]), match("colour", ["red", "blue"]));
    expect(lost.filled).toBe(false);
    expect(drop.checked).toBe(true);
    expect(stay.checked).toBe(false);

    const leftover = new FakeCheck(new FakeDoc());
    leftover.checked = true;
    leftover.setAttribute("aria-label", "red");
    const noWant = await fillRef(checkRef([leftover], "Colour", "checkbox", ["red"]), match("colour", []), { overwrite: true });
    expect(noWant.filled).toBe(false);
    expect(leftover.checked).toBe(true);
  });
});

describe("adversary: readback is exact, including the edges the first pass skipped", () => {
  const HUGE = 100_000;

  test("combobox rejects both substring directions, wherever the token sits", async () => {
    const cases: Array<{ opt: string; shown: string }> = [
      { opt: "us", shown: "pre us post" },
      { opt: "us", shown: "us post" },
      { opt: "us", shown: "pre us" },
      { opt: "us", shown: "us and us" },
      { opt: "us", shown: "xxusyy" },
      { opt: "us", shown: "usxx" },
      { opt: "us", shown: "xxus" },
      { opt: "qatest", shown: "qa" },
      { opt: "qatest", shown: "test" },
      { opt: "qatest", shown: "ate" },
      { opt: "us", shown: "u\0s" },
    ];
    for (const c of cases) {
      const box = combo(new FakeDoc(), `lb-${c.shown.length}-${c.opt.length}`, [c.opt, "other"], () => c.shown);
      const out = await fillRef(comboRef(box.trigger, "Token"), match("token", [c.opt]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(box.shown()).toEqual([c.shown]);
    }
  }, 20_000);

  test("combobox accepts only normalized equality: case, spaces, newlines, and NFKC", async () => {
    const yes: Array<{ opt: string; shown: string }> = [
      { opt: "us", shown: "US" },
      { opt: "us", shown: "  us  " },
      { opt: "us", shown: "us\n" },
      { opt: "Us", shown: "\uFF55\uFF53" },
      { opt: "\uFF55\uFF53", shown: "us" },
      { opt: "qa\nred", shown: "qa red" },
      { opt: "qa\0red", shown: "qa red" },
      { opt: "us", shown: "us\0" },
    ];
    for (const c of yes) {
      const box = combo(new FakeDoc(), `ok-${c.opt.length}-${c.shown.length}`, [c.opt], () => c.shown);
      const out = await fillRef(comboRef(box.trigger, "Token"), match("token", [c.opt]));
      expect(out.filled).toBe(true);
      expect(out.review).toBeFalsy();
      expect(box.shown()).toEqual([c.shown]);
    }
  });

  test("a wanted token that normalizes to empty is not success, and neither is a whitespace-only label", async () => {
    for (const token of ["", "   ", "\n\t", "***", "†", "(required)", "*"]) {
      const box = combo(new FakeDoc(), `empty-${token.length}`, [token || "blank", "us"], "self");
      const out = await fillRef(comboRef(box.trigger, "Token"), match("token", [token]));
      expect(out.filled).toBe(false);
    }
    const blanks = combo(new FakeDoc(), "blanks", ["   ", "\n", "†"], "self");
    const missed = await fillRef(comboRef(blanks.trigger, "Token"), match("token", ["us"]));
    expect(missed.filled).toBe(false);
    expect(blanks.shown()).toEqual([]);
  }, 15_000);

  test("a dialling code stays on the icon path, and a non-code overlap does not", async () => {
    const same = dialShown(new FakeDoc(), "flag-qa", "+9", "flag-qa");
    const ok = await fillRef(comboRef(same.trigger, "Code"), match("code", ["qa +9"]));
    expect(same.value.text).toBe("+9");
    expect(ok.filled).toBe(true);
    expect(ok.review).toBeFalsy();

    const bare = dialShown(new FakeDoc(), null, "(+9)", null);
    const review = await fillRef(comboRef(bare.trigger, "Code"), match("code", ["qa +9"]));
    expect(review.filled).toBe(true);
    expect(review.review).toBe(true);

    const diff = dialShown(new FakeDoc(), "flag-qa", "+9", "flag-red");
    const no = await fillRef(comboRef(diff.trigger, "Code"), match("code", ["qa +9"]));
    expect(no.filled).toBe(false);

    const digits = dialShown(new FakeDoc(), "flag-qa", "9", "flag-qa");
    const bareDigits = await fillRef(comboRef(digits.trigger, "Code"), match("code", ["qa +9"]));
    expect(digits.value.text).toBe("9");
    expect(bareDigits.filled).toBe(false);

    const longer = dialShown(new FakeDoc(), "flag-qa", "qa +99", "flag-qa");
    const overlap = await fillRef(comboRef(longer.trigger, "Code"), match("code", ["qa +9"]));
    expect(overlap.filled).toBe(false);

    const other = combo(new FakeDoc(), "not-a-code", ["red"], () => "+9");
    const swapped = await fillRef(comboRef(other.trigger, "Token"), match("token", ["red"]));
    expect(other.shown()).toEqual(["+9"]);
    expect({ filled: swapped.filled, review: swapped.review ?? false }).toEqual({ filled: false, review: false });
  }, 15_000);

  test("a different dialling code is not the chosen option, even when the icon matches", async () => {
    const doc = new FakeDoc();
    const wrong = dialShown(doc, "flag-qa", "+99", "flag-qa");
    const out = await fillRef(comboRef(wrong.trigger, "Code"), match("code", ["qa +9"]));
    expect(wrong.value.text).toBe("+99");
    expect({ filled: out.filled, review: out.review ?? false }).toEqual({ filled: false, review: false });
  });

  test("100k labels, newlines, and U+0000 finish, and only an exact normalized readback succeeds", async () => {
    const huge = `qa\nred\0${"z".repeat(HUGE)}`;
    const t0 = performance.now();
    const kept = combo(new FakeDoc(), "huge-ok", [huge], "self");
    const ok = await fillRef(comboRef(kept.trigger, "Token"), match("token", [huge]));
    expect(ok.filled).toBe(true);
    expect(performance.now() - t0).toBeLessThan(5000);

    const t1 = performance.now();
    const shifted = `qz\nred\0${"z".repeat(HUGE)}`;
    const lost = combo(new FakeDoc(), "huge-no", [huge], () => shifted);
    const no = await fillRef(comboRef(lost.trigger, "Token"), match("token", [huge]));
    expect(no.filled).toBe(false);
    expect(lost.shown()).toEqual([shifted]);
    expect(performance.now() - t1).toBeLessThan(5000);

    const t2 = performance.now();
    const sel = new FakeSelect(new FakeDoc());
    addOption(sel, huge, "h");
    const pickedHuge = await fillRef(selectRef(sel, "Token", [huge]), match("token", [huge]));
    expect(pickedHuge.filled).toBe(true);
    expect(picked(sel)).toBe(huge);
    expect(performance.now() - t2).toBeLessThan(5000);
  }, 20_000);

  test("select readback: case, space, NFKC, and newline equality succeed; substrings and empty do not", async () => {
    const yes = async (label: string, option: string, wanted: string) => {
      const sel = new FakeSelect(new FakeDoc());
      addOption(sel, option, "v");
      const out = await fillRef(selectRef(sel, "Token", [option]), match("token", [wanted]));
      expect(out.filled).toBe(true);
      expect(picked(sel)).toBe(option);
    };
    await yes("case", "US", "us");
    await yes("spaces", "  us  ", "us");
    await yes("newline", "qa\nred", "qa red");
    await yes("nul", "qa\0red", "qa red");
    await yes("nfkc", "\uFF55\uFF53", "us");

    const no = async (option: string, wanted: string) => {
      const sel = new FakeSelect(new FakeDoc());
      addOption(sel, option, "v");
      addOption(sel, "other", "o");
      const out = await fillRef(selectRef(sel, "Token", [option, "other"]), match("token", [wanted]));
      expect(out.filled).toBe(false);
      expect(picked(sel)).toBe("");
      expect(sel.selectedIndex).toBe(-1);
    };
    await no("pre us post", "us");
    await no("us post", "us");
    await no("pre us", "us");
    await no("us and us", "us");
    await no("qa", "qatest");
    await no("qatest", "qa");
    await no("   ", "us");
    await no("†", "us");

    for (const token of ["", "   ", "\n\t", "***", "†", "(required)"]) {
      const sel = new FakeSelect(new FakeDoc());
      addOption(sel, token || "   ", "b");
      addOption(sel, "us", "u");
      const out = await fillRef(selectRef(sel, "Token", [token || "   ", "us"]), match("token", [token]));
      expect(out.filled).toBe(false);
      expect(sel.selectedIndex).toBe(-1);
      expect(picked(sel)).toBe("");
    }
  });

  test("a select whose value is written but whose selectedIndex stays -1 is not success", async () => {
    const sel = new FakeSelect(new FakeDoc());
    addOption(sel, "us", "u");
    addOption(sel, "status", "s");
    sel.on("change", () => { for (const o of sel.options) o.selected = false; });
    const out = await fillRef(selectRef(sel, "Token", ["us", "status"]), match("token", ["us"]));
    expect(sel.value).toBe("u");
    expect(sel.selectedIndex).toBe(-1);
    expect(out.filled).toBe(false);
    expect(picked(sel)).toBe("");
  });

  test("an ignored write and a handler that selects an overlapping label are not success", async () => {
    const ignored = new FakeSelect(new FakeDoc());
    ignored.ignoreWrite = true;
    addOption(ignored, "us", "u");
    const stayed = await fillRef(selectRef(ignored, "Token", ["us"]), match("token", ["us"]));
    expect(stayed.filled).toBe(false);
    expect(ignored.value).toBe("");
    expect(ignored.selectedIndex).toBe(-1);

    const overlap = new FakeSelect(new FakeDoc());
    addOption(overlap, "us", "u");
    addOption(overlap, "pre us post", "m");
    addOption(overlap, "us and us", "b");
    overlap.on("change", () => { overlap.value = "m"; });
    const mid = await fillRef(selectRef(overlap, "Token", ["us", "pre us post", "us and us"]), match("token", ["us"]));
    expect(mid.filled).toBe(false);
    expect(picked(overlap)).toBe("pre us post");

    const ends = new FakeSelect(new FakeDoc());
    addOption(ends, "us", "u");
    addOption(ends, "us and us", "b");
    ends.on("change", () => { ends.value = "b"; });
    const both = await fillRef(selectRef(ends, "Token", ["us", "us and us"]), match("token", ["us"]));
    expect(both.filled).toBe(false);
    expect(picked(ends)).toBe("us and us");
  });

  test("a change handler that rewrites the chosen option's text to an overlap is not success", async () => {
    const sel = new FakeSelect(new FakeDoc());
    const us = addOption(sel, "us", "u");
    addOption(sel, "other", "o");
    sel.on("change", () => { us.text = "pre us post"; });
    const out = await fillRef(selectRef(sel, "Token", ["us", "other"]), match("token", ["us"]));
    expect(us.text).toBe("pre us post");
    expect(sel.value).toBe("u");
    expect(sel.selectedIndex).toBe(0);
    expect(out.filled).toBe(false);
  });

  test("a throwing change handler is not success", async () => {
    const sel = new FakeSelect(new FakeDoc());
    addOption(sel, "us", "u");
    sel.on("change", () => { throw new Error("revert"); });
    const out = await fillRef(selectRef(sel, "Token", ["us"]), match("token", ["us"]));
    expect(out.filled).toBe(false);
  });

  test("multi-select keeps every chosen option, skips empty tokens, and tells duplicate labels apart by the chosen row", async () => {
    const all = new FakeSelect(new FakeDoc());
    all.multiple = true;
    addOption(all, "red", "r");
    addOption(all, "blue", "b");
    addOption(all, "qa", "q");
    const kept = await fillRef(selectRef(all, "Colour", ["red", "blue", "qa"]), match("colour", ["", "red", "   ", "blue"]));
    expect(kept.filled).toBe(true);
    expect(kept.review).toBeFalsy();
    expect(picked(all)).toBe("red,blue");

    const blank = new FakeSelect(new FakeDoc());
    blank.multiple = true;
    const emptyOpt = addOption(blank, "", "e");
    emptyOpt.selected = true;
    addOption(blank, "red", "r");
    const cleared = await fillRef(selectRef(blank, "Colour", ["", "red"]), match("colour", ["red", ""]), { overwrite: true });
    expect(cleared.filled).toBe(true);
    expect(emptyOpt.selected).toBe(false);
    expect(picked(blank)).toBe("red");

    const dups = new FakeSelect(new FakeDoc());
    dups.multiple = true;
    const first = addOption(dups, "red", "r1");
    const second = addOption(dups, "red", "r2");
    addOption(dups, "blue", "b");
    const one = await fillRef(selectRef(dups, "Colour", ["red", "red", "blue"]), match("colour", ["red"]));
    expect(one.filled).toBe(true);
    expect(first.selected).toBe(true);
    expect(second.selected).toBe(false);

    const swapped = new FakeSelect(new FakeDoc());
    swapped.multiple = true;
    const keep = addOption(swapped, "red", "r1");
    const twin = addOption(swapped, "red", "r2");
    swapped.on("change", () => { keep.selected = false; twin.selected = true; });
    const lost = await fillRef(selectRef(swapped, "Colour", ["red", "red"]), match("colour", ["red"]));
    expect(lost.filled).toBe(false);
    expect(keep.selected).toBe(false);
    expect(twin.selected).toBe(true);

    const drop = new FakeSelect(new FakeDoc());
    drop.multiple = true;
    const dRed = addOption(drop, "red", "r");
    const dBlue = addOption(drop, "blue", "b");
    drop.on("change", () => { dBlue.selected = false; });
    const partial = await fillRef(selectRef(drop, "Colour", ["red", "blue"]), match("colour", ["", "red", "blue"]));
    expect(partial.filled).toBe(false);
    expect(dRed.selected).toBe(true);
    expect(dBlue.selected).toBe(false);
  });

  test("checkbox and radio: stickiness, already-correct, empty, and a split group", async () => {
    const yes = new FakeCheck(new FakeDoc());
    yes.checked = true;
    yes.setAttribute("aria-label", "yes");
    let clicks = 0;
    const orig = yes.click.bind(yes);
    yes.click = () => { clicks++; orig(); };
    const already = await fillRef(checkRef([yes], "Agree", "checkbox", []), match("agree", ["yes"]), { overwrite: true });
    expect(already.filled).toBe(true);
    expect(yes.checked).toBe(true);
    expect(clicks).toBe(0);

    const revert = new FakeCheck(new FakeDoc());
    revert.setAttribute("aria-label", "yes");
    revert.on("click", () => { revert.checked = false; });
    const undone = await fillRef(checkRef([revert], "Agree", "checkbox", []), match("agree", ["yes"]));
    expect(undone.filled).toBe(false);
    expect(revert.checked).toBe(false);

    for (const token of ["", "   ", "\n", "***"]) {
      const box = new FakeCheck(new FakeDoc());
      const out = await fillRef(checkRef([box], "Agree", "checkbox", []), match("agree", [token]));
      expect(out.filled).toBe(false);
      expect(box.checked).toBe(false);
    }

    const doc = new FakeDoc();
    const red = new FakeCheck(doc);
    const blue = new FakeCheck(doc);
    const qa = new FakeCheck(doc);
    red.setAttribute("aria-label", "  Red\n");
    blue.setAttribute("aria-label", "\uFF42\uFF4C\uFF55\uFF45");
    qa.setAttribute("aria-label", "qa");
    const folded = await fillRef(checkRef([red, blue, qa], "Colour", "checkbox", ["red", "blue", "qa"]), match("colour", ["red", "blue", ""]));
    expect(folded.filled).toBe(true);
    expect(red.checked).toBe(true);
    expect(blue.checked).toBe(true);
    expect(qa.checked).toBe(false);

    const relabel = new FakeCheck(new FakeDoc());
    const stay = new FakeCheck(relabel.ownerDocument);
    relabel.setAttribute("aria-label", "red");
    stay.setAttribute("aria-label", "blue");
    relabel.on("click", () => { relabel.setAttribute("aria-label", "pre red post"); });
    const renamed = await fillRef(checkRef([relabel, stay], "Colour", "checkbox", ["red", "blue"]), match("colour", ["red"]));
    expect(renamed.filled).toBe(false);
    expect(relabel.checked).toBe(true);
    expect(stay.checked).toBe(false);

    const half = new FakeCheck(new FakeDoc());
    const other = new FakeCheck(half.ownerDocument);
    half.setAttribute("aria-label", "red");
    other.setAttribute("aria-label", "blue");
    other.stick = false;
    const split = await fillRef(checkRef([half, other], "Colour", "checkbox", ["red", "blue"]), match("colour", ["", "red", "blue"]));
    expect(split.filled).toBe(false);
    expect(half.checked).toBe(true);
    expect(other.checked).toBe(false);

    const radios = new FakeDoc();
    const on = new FakeCheck(radios);
    const off = new FakeCheck(radios);
    on.type = "radio";
    off.type = "radio";
    on.checked = true;
    on.siblings = [on, off];
    off.siblings = [on, off];
    on.setAttribute("aria-label", "RED");
    off.setAttribute("aria-label", "blue");
    let radioClicks = 0;
    const radioOrig = on.click.bind(on);
    on.click = () => { radioClicks++; radioOrig(); };
    const keptRadio = await fillRef(checkRef([on, off], "Colour", "radio", ["red", "blue"]), match("colour", ["red"]), { overwrite: true });
    expect(keptRadio.filled).toBe(true);
    expect(on.checked).toBe(true);
    expect(off.checked).toBe(false);
    expect(radioClicks).toBe(0);

    const bad = new FakeDoc();
    const want = new FakeCheck(bad);
    const prior = new FakeCheck(bad);
    want.type = "radio";
    prior.type = "radio";
    prior.checked = true;
    want.stick = false;
    want.siblings = [want, prior];
    prior.siblings = [want, prior];
    want.setAttribute("aria-label", "red");
    prior.setAttribute("aria-label", "blue");
    const stuck = await fillRef(checkRef([want, prior], "Colour", "radio", ["red", "blue"]), match("colour", ["red"]), { overwrite: true });
    expect(stuck.filled).toBe(false);
    expect(want.checked).toBe(false);
    expect(prior.checked).toBe(true);

    const flip = new FakeDoc();
    const a = new FakeCheck(flip);
    const b = new FakeCheck(flip);
    a.type = "radio";
    b.type = "radio";
    a.siblings = [a, b];
    b.siblings = [a, b];
    a.setAttribute("aria-label", "red");
    b.setAttribute("aria-label", "blue");
    a.on("click", () => { a.checked = false; b.checked = true; });
    const moved = await fillRef(checkRef([a, b], "Colour", "radio", ["red", "blue"]), match("colour", ["red"]));
    expect(moved.filled).toBe(false);
    expect(a.checked).toBe(false);
    expect(b.checked).toBe(true);

    const blankRadio = new FakeCheck(new FakeDoc());
    blankRadio.type = "radio";
    blankRadio.setAttribute("aria-label", "red");
    const emptyRadio = await fillRef(checkRef([blankRadio], "Colour", "radio", ["red"]), match("colour", ["   "]));
    expect(emptyRadio.filled).toBe(false);
    expect(blankRadio.checked).toBe(false);
  });
});

describe("combobox choice mapping uses the question and never crosses a negation", () => {
  const YND = ["Yes", "No", "Decline To Self Identify"];
  test("a saved self-ID category answers a yes/no question, and the fill is yellow", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-hisp", YND, "self");
    const out = await fillRef(comboRef(c.trigger, "Are you Hispanic/Latino?"), match("are you hispanic latino", ["Asian (Not Hispanic or Latino) (United States of America)"]));
    expect(c.shown()).toEqual(["No"]);
    expect(out.filled).toBe(true);
    expect(out.review).toBe(true);
  });

  test("the same value with no self-ID question is left alone", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-other", YND, "self");
    const out = await fillRef(comboRef(c.trigger, "Do you agree?"), match("x", ["Asian (Not Hispanic or Latino) (United States of America)"]));
    expect(c.shown()).toEqual([]);
    expect(out.filled).toBe(false);
  });

  test("a positive answer never selects the option that says not", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-vet", ["I am not a protected veteran", "I identify as one or more of the classifications of a protected veteran", "I don't wish to answer"], "self");
    const out = await fillRef(comboRef(c.trigger, "Veteran Status"), match("veteran status", ["I am a protected veteran"]));
    expect(c.shown()).not.toContain("I am not a protected veteran");
    expect(out.filled).toBe(false);
  });

  test("a run-together ATS value selects its option, yellow", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-vet2", ["I am not a protected veteran", "I identify as one or more of the classifications of a protected veteran", "I don't wish to answer"], "self");
    const out = await fillRef(comboRef(c.trigger, "Veteran Status"), match("veteran status", ["NotProtectedVeteran"]));
    expect(c.shown()).toEqual(["I am not a protected veteran"]);
    expect(out.filled).toBe(true);
    expect(out.review).toBe(true);
  });

  test("an exact option stays green", async () => {
    const doc = new FakeDoc();
    const auth = ["I am authorized to work in the United States for any employer", "I require sponsorship to work in the United States"];
    const c = combo(doc, "lb-auth", auth, "self");
    const out = await fillRef(comboRef(c.trigger, "Are you legally authorized to work in the United States?"), match("authorized to work", [auth[0]!]));
    expect(out.filled).toBe(true);
    expect(out.review).toBeFalsy();
  });
});

describe("a search box that lists nothing until typed into", () => {
  function searchBox(doc: FakeDoc, id: string): FakeEl {
    const trigger = doc.body.append(new FakeEl(doc, "input"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = id;
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set(id, list);
    return trigger;
  }
  test("with typing off, the reason says how to fill it", async () => {
    const doc = new FakeDoc();
    const out = await fillRef(comboRef(searchBox(doc, "lb-city"), "Location (City)"), match("location city", ["Springfield, Illinois, United States"]));
    expect(out).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH });
  });
  test("a list that has options but none that match gets no such hint", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-none", ["Yes", "No"], "self");
    const out = await fillRef(comboRef(c.trigger, "Something"), match("x", ["Purple"]));
    expect(out.filled).toBe(false);
    expect(out.detail).toBeUndefined();
  });
});

describe("typing the owner's city into a location search box", () => {
  /** A search box whose list stays empty until something is typed; typing shows the options that contain the typed text. */
  function typedBox(doc: FakeDoc, id: string, labels: string[]) {
    const trigger = doc.body.append(new FakeEl(doc, "input"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = id;
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set(id, list);
    const opts = labels.map(t => {
      const o = list.append(new FakeEl(doc, "div", t));
      o.attrs["role"] = "option";
      o.rendered = false;
      return o;
    });
    const seen = { typed: [] as string[], clicks: 0 };
    (trigger as unknown as { value: string }).value = "";
    trigger.on("click", () => { seen.clicks++; });
    trigger.on("input", () => {
      const v = (trigger as unknown as { value: string }).value;
      if (v !== "") seen.typed.push(v);
      for (const o of opts) o.rendered = v !== "" && o.text.toLowerCase().includes(v.toLowerCase());
      mutate();
    });
    for (const o of opts) {
      o.on("click", () => {
        for (const x of opts) x.removeAttribute("aria-selected");
        o.setAttribute("aria-selected", "true");
        (trigger as unknown as { value: string }).value = o.text; // a search box shows the chosen option, as a real one does
        mutate();
      });
    }
    return { trigger, opts, seen, shown: () => opts.filter(o => o.attrs["aria-selected"] === "true").map(o => o.text) };
  }
  const placeRef = (el: FakeEl, label: string, name: string): FieldRef =>
    ({ info: { ...baseInfo(label, "select"), name }, els: [el as unknown as HTMLElement], widget: "combobox", manual: "" });
  const places = ["Springfield, Illinois, United States", "Springfield, Oregon, United States"];

  test("a city field is typed with the saved city when the toggle is on, and the pick is yellow", async () => {
    const doc = new FakeDoc();
    const b = typedBox(doc, "lb-c1", places);
    const out = await fillRef(placeRef(b.trigger, "Location (City)", "candidate-location"), match("city", ["Springfield, Illinois"]), { typeCity: true, searchBoxes: createSearchMemo() });
    expect(b.seen.typed).toEqual(["Springfield, Illinois"]);
    expect(out).toMatchObject({ filled: true, review: true });
    expect(b.shown()).toEqual([places[0]!]);
  });

  test("with the toggle off, or unset, nothing is typed and the field stays manual", async () => {
    for (const opts of [{ typeCity: false }, {}]) {
      const doc = new FakeDoc();
      const b = typedBox(doc, "lb-c2", places);
      const out = await fillRef(placeRef(b.trigger, "Location (City)", "candidate-location"), match("city", ["Springfield, Illinois"]), { ...opts, searchBoxes: createSearchMemo() });
      expect(b.seen.typed).toEqual([]);
      expect(out).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH });
    }
  });

  test("a plain location search box (Ashby's Location, Current location, Where are you located?) is typed with the saved city", async () => {
    for (const label of ["Location", "Current location", "Where are you located?", "Location (City)", "Current city *"]) {
      const doc = new FakeDoc();
      const b = typedBox(doc, "lb-c6", places);
      const out = await fillRef(placeRef(b.trigger, label, "loc"), match("city", ["Springfield, Illinois"]), { typeCity: true, searchBoxes: createSearchMemo() });
      expect([label, b.seen.typed]).toEqual([label, ["Springfield, Illinois"]]);
      expect(out).toMatchObject({ filled: true, review: true });
    }
  }, 20_000); // five boxes in turn: each waits for its typed list to stand still (TYPED_STABLE_MS) before a resemblance is taken

  test("a location search box about somewhere else is not typed", async () => {
    for (const label of ["Preferred location", "Work location", "Office location", "Are you willing to relocate?", "Relocation location", "Willing to work from this location"]) {
      const doc = new FakeDoc();
      const b = typedBox(doc, "lb-c7", places);
      await fillRef(placeRef(b.trigger, label, "loc"), match("office", ["Springfield, Illinois"]), { typeCity: true, searchBoxes: createSearchMemo() });
      expect([label, b.seen.typed]).toEqual([label, []]);
    }
  });

  test("a search box that is not a city field is not typed, whatever the toggle", async () => {
    for (const label of ["Preferred office", "Which school did you attend?"]) {
      const doc = new FakeDoc();
      const b = typedBox(doc, "lb-c3", places);
      const out = await fillRef(placeRef(b.trigger, label, "q1"), match("office", ["Springfield, Illinois"]), { typeCity: true, searchBoxes: createSearchMemo() });
      expect(b.seen.typed).toEqual([]);
      expect(out).toMatchObject({ filled: false, reason: "manual" });
    }
  });

  test("a city that matches no option is cleared again and reported manual", async () => {
    const doc = new FakeDoc();
    const b = typedBox(doc, "lb-c4", places);
    const out = await fillRef(placeRef(b.trigger, "City", "city"), match("city", ["Nowhereville"]), { typeCity: true, searchBoxes: createSearchMemo() });
    expect(b.seen.typed).toEqual(["Nowhereville"]);
    expect((b.trigger as unknown as { value: string }).value).toBe("");
    expect(b.shown()).toEqual([]);
    expect(out).toMatchObject({ filled: false, reason: "manual" });
  });

  test("a city answered from Jarvis is typed the same way", async () => {
    const doc = new FakeDoc();
    const b = typedBox(doc, "lb-c5", places);
    const ref = placeRef(b.trigger, "Location (City)", "candidate-location");
    const jarvis = { get: async () => ({ status: "value" as const, text: "Springfield, Oregon" }), choose: async () => ({ status: "empty" as const }) };
    const [out] = await fillAll([ref], emptyBank(), "x.example", { typeCity: true, contacts: jarvis, searchBoxes: createSearchMemo() });
    expect(b.seen.typed).toEqual(["Springfield, Oregon"]);
    expect(out).toMatchObject({ filled: true, review: true });
    expect(b.shown()).toEqual([places[1]!]);
  });
});

describe("a search box found empty-until-typed is not probed again", () => {
  function searchBox(doc: FakeDoc, id: string) {
    const trigger = doc.body.append(new FakeEl(doc, "input"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = id;
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set(id, list);
    const seen = { clicks: 0 };
    trigger.on("click", () => { seen.clicks++; });
    return { trigger, seen };
  }
  const refOf = (el: FakeEl, label: string, name: string, automationId = ""): FieldRef =>
    ({ info: { ...baseInfo(label, "select"), name, automationId }, els: [el as unknown as HTMLElement], widget: "combobox", manual: "" });
  const m = match("office", ["Springfield"]);

  test("the second Fill on the host answers manual at once, without opening the box", async () => {
    const memo = createSearchMemo();
    const doc = new FakeDoc();
    const b = searchBox(doc, "lb-s1");
    const ref = refOf(b.trigger, "Preferred office", "office");
    const first = await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    expect(first[0]).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH });
    expect(b.seen.clicks).toBe(1);
    const t0 = performance.now();
    const second = await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    expect(second[0]).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH });
    expect(b.seen.clicks).toBe(1);
    expect(performance.now() - t0).toBeLessThan(300);
  });

  test("another host, or another field of the same host, is still probed", async () => {
    const memo = createSearchMemo();
    const doc = new FakeDoc();
    const b = searchBox(doc, "lb-s2");
    const ref = refOf(b.trigger, "Preferred office", "office");
    await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    await fillAll([ref], emptyBank(), "other.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    const doc2 = new FakeDoc();
    const b2 = searchBox(doc2, "lb-s3");
    const ref2 = refOf(b2.trigger, "Preferred office", "office2");
    await fillAll([ref2], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref2, m]]) });
    expect(b.seen.clicks).toBe(2);
    expect(b2.seen.clicks).toBe(1);
  });

  test("a field with no name or id is never remembered", async () => {
    const memo = createSearchMemo();
    const doc = new FakeDoc();
    const b = searchBox(doc, "lb-s4");
    const ref = refOf(b.trigger, "Preferred office", "");
    for (let i = 0; i < 2; i++) await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    expect(b.seen.clicks).toBe(2);
  });

  test("with typing turned on the remembered box is typed into, not skipped", async () => {
    const memo = createSearchMemo();
    const doc = new FakeDoc();
    const b = searchBox(doc, "lb-s5");
    const ref = refOf(b.trigger, "Preferred office", "office");
    await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, typeahead: true, matches: new Map([[ref, m]]) });
    expect(b.seen.clicks).toBe(2);
  });

  test("a store that throws still remembers within the page", async () => {
    const memo = createSearchMemo({ load: async () => { throw new Error("no"); }, save: async () => { throw new Error("no"); } });
    const doc = new FakeDoc();
    const b = searchBox(doc, "lb-s6");
    const ref = refOf(b.trigger, "Preferred office", "office");
    for (let i = 0; i < 2; i++) await fillAll([ref], emptyBank(), "boards.example", { searchBoxes: memo, matches: new Map([[ref, m]]) });
    expect(b.seen.clicks).toBe(1);
  });
});

describe("peekOptions reads a lazy dropdown's choices and chooses nothing", () => {
  test("the options are read, and no option is selected", async () => {
    const doc = new FakeDoc();
    const labels = ["Top Secret", "Secret", "Never held a clearance", "Do not wish to disclose"];
    const c = combo(doc, "lb-clear", labels, "self");
    expect(await peekOptions(c.trigger as unknown as HTMLElement)).toEqual(labels);
    expect(c.shown()).toEqual([]);
  });
  test("a search box that lists nothing reads as no options", async () => {
    const doc = new FakeDoc();
    const trigger = doc.body.append(new FakeEl(doc, "input"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = "lb-empty";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set("lb-empty", list);
    expect(await peekOptions(trigger as unknown as HTMLElement)).toEqual([]);
  });
  test("a virtualized list that shows a window of a longer set reads as unknown, not as the whole list", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-window", ["Option 1", "Option 2", "Option 3"], "self");
    for (const o of c.opts) o.attrs["aria-setsize"] = "250";
    expect(await peekOptions(c.trigger as unknown as HTMLElement)).toEqual([]);
    expect(c.shown()).toEqual([]);
  });
  test("a list that says its size is unknown (aria-setsize -1) reads as unknown", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-unknown", ["Option 1", "Option 2"], "self");
    for (const o of c.opts) o.attrs["aria-setsize"] = "-1";
    expect(await peekOptions(c.trigger as unknown as HTMLElement)).toEqual([]);
  });
  test("a list past the cap reads as unknown, and one that declares its own size whole is kept", async () => {
    const doc = new FakeDoc();
    const long = combo(doc, "lb-long", Array.from({ length: 201 }, (_, i) => `Option ${i + 1}`), "self");
    expect(await peekOptions(long.trigger as unknown as HTMLElement)).toEqual([]);
    const doc2 = new FakeDoc();
    const whole = combo(doc2, "lb-whole", ["A", "B"], "self");
    for (const o of whole.opts) o.attrs["aria-setsize"] = "2";
    expect(await peekOptions(whole.trigger as unknown as HTMLElement)).toEqual(["A", "B"]);
  });
});

describe("a contact Jarvis supplies for a picker is chosen as one of its options", () => {
  const places = ["Springfield, Illinois, United States", "Springfield, Oregon, United States"];
  const jarvis = (text: string) => ({ get: async () => ({ status: "value" as const, text }), choose: async () => ({ status: "empty" as const }) });
  test("a value that singles out one option selects it, for review when it was inferred", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-jcity", places, "self");
    const [out] = await fillAll([comboRef(c.trigger, "City")], emptyBank(), "jobs.example", { contacts: jarvis("Springfield, Oregon") });
    expect(c.shown()).toEqual(["Springfield, Oregon, United States"]);
    expect(out).toMatchObject({ filled: true, review: true });
  });
  test("a value no option takes is not reported filled, and nothing is selected", async () => {
    const doc = new FakeDoc();
    const c = combo(doc, "lb-jnone", places, "self");
    const [out] = await fillAll([comboRef(c.trigger, "City")], emptyBank(), "jobs.example", { contacts: jarvis("Springfield") });
    expect(c.shown()).toEqual([]);
    expect(out?.filled).toBe(false);
  });
});

describe("peekLazyOptions reads only lazy single dropdowns, within its bounds", () => {
  const lazy = (n: number, over: Partial<FieldRef> = {}): FieldRef => ({
    info: baseInfo(`Q${n}`, "select"), els: [{ isConnected: true, id: `e${n}` } as unknown as HTMLElement], widget: "combobox", manual: "", ...over,
  });
  test("at most MAX_PEEKS dropdowns are opened, however many there are", async () => {
    const refs = Array.from({ length: MAX_PEEKS + 25 }, (_, i) => lazy(i));
    let opened = 0;
    const out = await peekLazyOptions(refs, async () => { opened++; return ["A", "B"]; }, () => 0);
    expect(opened).toBe(MAX_PEEKS);
    expect(out.size).toBe(MAX_PEEKS);
  });
  test("no dropdown is opened once the time budget is spent", async () => {
    let t = 0;
    let opened = 0;
    const refs = Array.from({ length: 10 }, (_, i) => lazy(i));
    const out = await peekLazyOptions(refs, async () => { opened++; t += PEEK_BUDGET_MS / 2 + 1; return ["A"]; }, () => t);
    expect(opened).toBe(2);
    expect(out.size).toBe(2);
  });
  test("fields with options, groups, other widgets and detached ones are skipped; a failed read stays unknown", async () => {
    const withOpts = lazy(1, { info: baseInfo("Q1", "select", ["X"]) });
    const group = lazy(2, { els: [{ isConnected: true } as unknown as HTMLElement, { isConnected: true } as unknown as HTMLElement] });
    const native = lazy(3, { widget: "native" });
    const gone = lazy(4, { els: [{ isConnected: false } as unknown as HTMLElement] });
    const throws = lazy(5);
    const empty = lazy(6);
    const good = lazy(7);
    const seen: FieldRef[] = [];
    const all = [withOpts, group, native, gone, throws, empty, good];
    const out = await peekLazyOptions(all, async el => {
      const r = all.find(x => x.els[0] === el)!;
      seen.push(r);
      if (r === throws) throw new Error("page went away");
      return r === empty ? [] : ["Only"];
    }, () => 0);
    expect(seen).toEqual([throws, empty, good]);
    expect([...out.keys()]).toEqual([good]);
    expect(out.get(good)).toEqual(["Only"]);
  });
});

describe("split phone disambiguates shared codes and verifies text writes", () => {
  const nanp = ["American Samoa (+1 684)", "Canada (+1)", "United States (+1)", "United Kingdom (+44)"];

  function splitSelect(doc: FakeDoc, labels: string[]): { ref: FieldRef; sel: FakeSelect; num: FakeInput } {
    const sel = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    for (const t of labels) addOption(sel, t, t);
    const num = doc.body.append(new FakeInput(doc)) as FakeInput;
    const ref: FieldRef = {
      info: { ...baseInfo("Phone", "tel"), autocomplete: "tel" },
      els: [sel as unknown as HTMLElement, num as unknown as HTMLElement],
      widget: "split-phone",
      manual: "",
      parts: ["code", "number"],
    };
    return { ref, sel, num };
  }

  function splitCombo(doc: FakeDoc, id: string, labels: string[], show: "self" | ((clicked: FakeEl) => string) = "self"): { ref: FieldRef; c: Combo; num: FakeInput } {
    const c = combo(doc, id, labels, show);
    const num = doc.body.append(new FakeInput(doc)) as FakeInput;
    const ref: FieldRef = {
      info: { ...baseInfo("Phone", "tel"), autocomplete: "tel" },
      els: [c.trigger as unknown as HTMLElement, num as unknown as HTMLElement],
      widget: "split-phone",
      manual: "",
      parts: ["code", "number"],
    };
    return { ref, c, num };
  }

  function splitText(doc: FakeDoc): { ref: FieldRef; code: FakeInput; num: FakeInput } {
    const code = doc.body.append(new FakeInput(doc)) as FakeInput;
    const num = doc.body.append(new FakeInput(doc)) as FakeInput;
    const ref: FieldRef = {
      info: { ...baseInfo("Phone", "tel"), autocomplete: "tel" },
      els: [code as unknown as HTMLElement, num as unknown as HTMLElement],
      widget: "split-phone",
      manual: "",
      parts: ["code", "number"],
    };
    return { ref, code, num };
  }

  function bankWith(entries: Array<[string, string]>): ReturnType<typeof emptyBank> {
    const b = emptyBank();
    for (const [key, val] of entries) b.answers[key] = answer(key, [val]);
    return b;
  }

  test("select picks US or Canada from bank-saved country, ignoring +1 684, and leaves ambiguous +1 unfilled without country", async () => {
    const us = splitSelect(new FakeDoc(), nanp);
    const [usOut] = await fillAll([us.ref], bankWith([["phone", "+1 555 0100"], ["country", "United States"]]), "jobs.example");
    expect(usOut).toMatchObject({ filled: true });
    expect(picked(us.sel)).toBe("United States (+1)");
    expect(us.num.value).toBe("555 0100");

    const ca = splitSelect(new FakeDoc(), nanp);
    const [caOut] = await fillAll([ca.ref], bankWith([["phone", "+1 555 0100"], ["country", "Canada"]]), "jobs.example");
    expect(caOut).toMatchObject({ filled: true });
    expect(picked(ca.sel)).toBe("Canada (+1)");
    expect(ca.num.value).toBe("555 0100");

    const none = splitSelect(new FakeDoc(), nanp);
    const [noneOut] = await fillAll([none.ref], bankWith([["phone", "+1 555 0100"]]), "jobs.example");
    expect(noneOut).toMatchObject({ filled: false, reason: "no_option" });
    expect(picked(none.sel)).toBe("");
    expect(none.num.value).toBe("");

    // Single-match code (+44) fills without any saved country.
    const uk = splitSelect(new FakeDoc(), nanp);
    const [ukOut] = await fillAll([uk.ref], bankWith([["phone", "+44 20 7946 0958"]]), "jobs.example");
    expect(ukOut).toMatchObject({ filled: true });
    expect(picked(uk.sel)).toBe("United Kingdom (+44)");
    expect(uk.num.value).toBe("20 7946 0958");
  });

  test("combobox code control resolves country from Jarvis contacts and propagates driveCombo check verdict as review", async () => {
    const doc = new FakeDoc();
    const sc = splitCombo(doc, "lb-phone-ca", nanp);
    const contacts = {
      get: async (key: string) => key === "phone"
        ? { status: "value" as const, text: "+1 555 0100" }
        : key === "country"
          ? { status: "value" as const, text: "Canada" }
          : { status: "missing" as const },
      choose: async () => ({ status: "empty" as const }),
    };
    const [out] = await fillAll([sc.ref], emptyBank(), "jobs.example", { contacts });
    expect(out).toMatchObject({ filled: true });
    expect(out?.review).toBeFalsy();
    expect(sc.c.shown()).toEqual(["Canada (+1)"]);
    expect(sc.num.value).toBe("555 0100");

    // A combobox that closes to a bare dialing code with no flag returns "check" -> review: true.
    const checkDoc = new FakeDoc();
    const dial = dialShown(checkDoc, null, "+9", null);
    const num = checkDoc.body.append(new FakeInput(checkDoc)) as FakeInput;
    const ref: FieldRef = {
      info: { ...baseInfo("Phone", "tel"), autocomplete: "tel" },
      els: [dial.trigger as unknown as HTMLElement, num as unknown as HTMLElement],
      widget: "split-phone",
      manual: "",
      parts: ["code", "number"],
    };
    const checkOut = await fillRef(ref, match("phone", ["+9 5550100"]));
    expect(checkOut).toMatchObject({ filled: true, review: true });
    expect(dial.value.text).toBe("+9");
    expect(num.value).toBe("5550100");
  });

  test("text code and national number writes retry controlled reverts and report permanent reverts as manual KEPT_NOT", async () => {
    // First write reverts once on national number, retry via setTextAsTyped succeeds.
    const doc1 = new FakeDoc();
    const s1 = splitText(doc1);
    const numWrites: Array<string | undefined> = [];
    s1.num.on("input", e => {
      numWrites.push(e.inputType);
      if (numWrites.length === 1) setTimeout(() => { s1.num.value = ""; }, 5);
    });
    const ok = await fillRef(s1.ref, match("phone", ["+1 5550100"]));
    expect(ok).toMatchObject({ filled: true });
    expect(s1.code.value).toBe("+1");
    expect(s1.num.value).toBe("5550100");
    expect(numWrites).toEqual([undefined, "insertText"]);

    // Code write succeeds, but national number permanently reverts -> rolls back calling code, skips undo, manual KEPT_NOT.
    const doc2 = new FakeDoc();
    const s2 = splitText(doc2);
    s2.num.on("input", () => { setTimeout(() => { s2.num.value = ""; }, 5); });
    beginFill();
    const lostNum = await fillRef(s2.ref, match("phone", ["+1 5550100"]));
    expect(lostNum).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s2.code.value).toBe("");
    expect(s2.num.value).toBe("");
    expect(undoCount()).toBe(0);

    // Text code permanently reverts -> manual with KEPT_NOT, and national number is never written.
    const doc3 = new FakeDoc();
    const s3 = splitText(doc3);
    s3.code.on("input", () => { setTimeout(() => { s3.code.value = ""; }, 5); });
    const lostCode = await fillRef(s3.ref, match("phone", ["+1 5550100"]));
    expect(lostCode).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s3.code.value).toBe("");
    expect(s3.num.value).toBe("");

    // Bare national number without "+" still writes and verifies only the national input.
    const doc4 = new FakeDoc();
    const s4 = splitText(doc4);
    const bare = await fillRef(s4.ref, match("phone", ["555-0100"]));
    expect(bare).toMatchObject({ filled: true });
    expect(s4.code.value).toBe("");
    expect(s4.num.value).toBe("555-0100");
  });

  test("select calling-code revert, national-number failure rollback, and cross-part reset detection", async () => {
    // Select calling code succeeds, but national number permanently reverts -> rolls back select calling code and skips undo.
    const doc1 = new FakeDoc();
    const s1 = splitSelect(doc1, ["", ...nanp]);
    s1.sel.value = "";
    s1.num.on("input", () => { setTimeout(() => { s1.num.value = ""; }, 5); });
    beginFill();
    const lostNum = await fillRef(s1.ref, match("phone", ["+44 20 7946 0958"]));
    expect(lostNum).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s1.sel.value).toBe("");
    expect(s1.num.value).toBe("");
    expect(undoCount()).toBe(0);

    // Select calling code reverts after settle -> manual KEPT_NOT, and national number is never written.
    const doc2 = new FakeDoc();
    const s2 = splitSelect(doc2, ["", ...nanp]);
    s2.sel.value = "";
    s2.sel.on("change", () => { setTimeout(() => { s2.sel.value = ""; }, 5); });
    let numTouched = false;
    s2.num.on("input", () => { numTouched = true; });
    const lostCode = await fillRef(s2.ref, match("phone", ["+44 20 7946 0958"]));
    expect(lostCode).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s2.sel.value).toBe("");
    expect(s2.num.value).toBe("");
    expect(numTouched).toBe(false);

    // Cross-part reset: writing national number resets select calling code -> post-loop verification catches it and rolls back both parts.
    const doc3 = new FakeDoc();
    const s3 = splitSelect(doc3, ["", ...nanp]);
    s3.sel.value = "";
    s3.num.on("input", () => { s3.sel.value = ""; });
    beginFill();
    const crossSel = await fillRef(s3.ref, match("phone", ["+44 20 7946 0958"]));
    expect(crossSel).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s3.sel.value).toBe("");
    expect(s3.num.value).toBe("");
    expect(undoCount()).toBe(0);

    // Cross-part reset on text calling code: writing national number clears calling code -> rolls back national number too.
    const doc4 = new FakeDoc();
    const s4 = splitText(doc4);
    s4.num.on("input", () => { s4.code.value = ""; });
    beginFill();
    const crossText = await fillRef(s4.ref, match("phone", ["+1 5550100"]));
    expect(crossText).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s4.code.value).toBe("");
    expect(s4.num.value).toBe("");
    expect(undoCount()).toBe(0);
  });

  test("hidden-tab confirmLate catches delayed reverts on split phone and restores all parts", async () => {
    const doc1 = new FakeDoc();
    doc1.hidden = true;
    const s1 = splitText(doc1);
    s1.code.on("input", () => { setTimeout(() => { s1.code.value = ""; }, 20); });
    beginFill();
    const codeLate = await fillRef(s1.ref, match("phone", ["+1 5550100"]));
    expect(codeLate).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s1.code.value).toBe("");
    expect(s1.num.value).toBe("");
    expect(undoCount()).toBe(0);

    const doc2 = new FakeDoc();
    doc2.hidden = true;
    const s2 = splitText(doc2);
    s2.num.on("input", () => { setTimeout(() => { s2.num.value = ""; }, 20); });
    beginFill();
    const numLate = await fillRef(s2.ref, match("phone", ["+1 5550100"]));
    expect(numLate).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s2.code.value).toBe("");
    expect(s2.num.value).toBe("");
    expect(undoCount()).toBe(0);

    const doc3 = new FakeDoc();
    doc3.hidden = true;
    const s3 = splitSelect(doc3, ["", ...nanp]);
    s3.sel.value = "";
    s3.num.on("input", () => { setTimeout(() => { s3.num.value = ""; }, 20); });
    beginFill();
    const selLate = await fillRef(s3.ref, match("phone", ["+44 20 7946 0958"]));
    expect(selLate).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(s3.sel.value).toBe("");
    expect(s3.num.value).toBe("");
    expect(undoCount()).toBe(0);
  });
});

describe("visible-tab confirmLate, wipe-safe readback, and bounded retries", () => {
  function textRef(el: FakeInput, label: string): FieldRef {
    return { info: baseInfo(label, "text"), els: [el as unknown as HTMLElement], widget: "native", manual: "" };
  }

  test("visible-tab confirmLate catches a portal wipe before pass end, unmarks it, leaves no blank recordFill, and evaluateWrites reports held: false", async () => {
    const doc = new FakeDoc();
    doc.hidden = false;
    const email = doc.body.append(new FakeInput(doc)) as FakeInput;
    email.type = "text";
    const city = doc.body.append(new FakeInput(doc)) as FakeInput;
    city.type = "text";
    // Writing a later field in the same pass triggers a portal re-render that clears Email.
    city.on("input", () => { email.value = ""; });
    const emailRef = textRef(email, "Email");
    const cityRef = textRef(city, "City");
    const bank = emptyBank();
    bank.answers["email"] = answer("email", ["alex.sample@example.invalid"]);
    bank.answers["city"] = answer("city", ["Springfield"]);
    beginFill();
    const out = await fillAll([emailRef, cityRef], bank, "jobs.example");
    expect(out[0]).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT, wiped: true, mutated: true });
    expect(out[1]).toMatchObject({ filled: true });
    expect(email.value).toBe("");
    expect(email.getAttribute("data-vani-fill")).toBeNull();
    expect(email.style["outline"]).toBe("");
    expect(undoCount()).toBe(1);
    expect(writeStatus(email as unknown as Element, [])).toBe("none");
    expect(evaluateWrites([emailRef, cityRef])).toEqual([
      { label: "Email", held: false },
      { label: "City", held: true },
    ]);
  });

  test("a field cleared again after its bounded retry is unmarked and reported held: false by evaluateWrites", async () => {
    const doc = new FakeDoc();
    doc.hidden = false;
    const email = doc.body.append(new FakeInput(doc)) as FakeInput;
    email.type = "text";
    const city = doc.body.append(new FakeInput(doc)) as FakeInput;
    city.type = "text";
    // Portal wipes Email whenever a pass runs: first during pass 1 (when City writes), then again on Round 2's retry.
    city.on("input", () => { email.value = ""; });
    email.on("input", () => {
      if (city.value && email.value) {
        setTimeout(() => { email.value = ""; }, 5);
      }
    });
    const emailRef = textRef(email, "Email");
    const cityRef = textRef(city, "City");
    const bank = emptyBank();
    bank.answers["email"] = answer("email", ["alex.sample@example.invalid"]);
    bank.answers["city"] = answer("city", ["Springfield"]);
    let rounds = 0;
    let clock = 0;
    beginFill();
    const outcomes = await runRounds<FieldRef, Awaited<ReturnType<typeof fillAll>>[number]>({
      scan: () => [
        { ...emailRef, info: { ...emailRef.info, value: email.value ? [email.value] : [] } },
        { ...cityRef, info: { ...cityRef.info, value: city.value ? [city.value] : [] } },
      ],
      fill: async (refs) => {
        rounds++;
        return fillAll(refs, bank, "jobs.example");
      },
      settle: async () => {
        await new Promise(r => setTimeout(r, 25));
        clock += 50;
      },
      now: () => clock,
    });
    // Round 1 fills City + wipes Email; Round 2 retries Email once (never Round 3).
    expect(rounds).toBe(2);
    expect(outcomes.find(o => o.label === "Email" && o.wiped)).toBeDefined();
    expect(email.value).toBe("");
    expect(evaluateWrites([emailRef, cityRef])).toEqual([
      { label: "Email", held: false },
      { label: "City", held: true },
    ]);
  });

  test("a field cleared by a trusted user event is never retried and never falsely reports held: true", async () => {
    const doc = new FakeDoc();
    const docHandlers = new Map<string, Array<(ev: unknown) => void>>();
    (doc as unknown as {
      addEventListener: (t: string, h: (ev: unknown) => void) => void;
      removeEventListener: (t: string, h: (ev: unknown) => void) => void;
      dispatchTrusted: (t: string, target: FakeEl) => void;
    }).addEventListener = (t, h) => { docHandlers.set(t, [...(docHandlers.get(t) ?? []), h]); };
    (doc as unknown as { removeEventListener: (t: string, h: (ev: unknown) => void) => void }).removeEventListener = (t, h) => {
      docHandlers.set(t, (docHandlers.get(t) ?? []).filter(fn => fn !== h));
    };
    const dispatchTrusted = (t: string, target: FakeEl) => {
      for (const h of docHandlers.get(t) ?? []) h({ type: t, isTrusted: true, composedPath: () => [target] });
    };

    const inp = doc.body.append(new FakeInput(doc)) as FakeInput;
    inp.type = "text";
    const ref = textRef(inp, "First Name");
    const bank = emptyBank();
    bank.answers["first name"] = answer("first name", ["Alex"]);
    let rounds = 0;
    let clock = 0;
    beginFill();
    const userEdits = watchUserEdits([doc as unknown as Document]);
    try {
      await runRounds<FieldRef, Awaited<ReturnType<typeof fillAll>>[number]>({
        userEdited: userEdits.edited,
        scan: () => [{ ...ref, info: { ...ref.info, value: inp.value ? [inp.value] : [] } }],
        fill: async (refs) => {
          rounds++;
          return fillAll(refs, bank, "jobs.example");
        },
        settle: async () => {
          clock += 50;
          // User manually clears the field via a trusted input event between rounds.
          inp.value = "";
          dispatchTrusted("input", inp);
        },
        now: () => clock,
      });
    } finally {
      userEdits.stop();
    }
    expect(rounds).toBe(1);
    expect(inp.value).toBe("");
    // Fill recorded its original non-blank value ("Alex"), so cleared DOM reads as held: false, never held: true.
    expect(evaluateWrites([ref])).toEqual([{ label: "First Name", held: false }]);
  });
});
