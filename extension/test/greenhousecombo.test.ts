import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, FieldInfo, Match } from "../src/types";
import { emptyBank } from "../src/types";
import { type FieldRef, isMultiWidget, readWidgetValue, widgetValueIcon } from "../src/extract";
import { COMBO_FILL_CAP_MS, PROMPT_FILL_CAP_MS, fillAll, fillRef, newPromptBudget, peekOptions } from "../src/fill";
import { mapChoiceFor } from "../src/match";
import { cityPlaces } from "../src/contacts";
import { rowsFromFill } from "../src/fillreport";
import { FakeDoc, FakeEl, FakeInput, later, mutate } from "./fakedom";

// Greenhouse / react-select style comboboxes against the fake DOM (fakedom.ts). Values and options are synthetic.

const saved: Record<string, unknown> = {};
beforeAll(() => {
  for (const k of ["Node", "NodeFilter"]) saved[k] = (globalThis as Record<string, unknown>)[k];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

const info = (label: string, multi = false): FieldInfo =>
  ({ kind: "select", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], multi });
const answer = (key: string, value: string[]): Answer =>
  ({ key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false });
const match = (key: string, value: string[]): Match => ({ answer: answer(key, value), via: "label", score: 0.9, value, review: false });
const refOf = (el: FakeEl, label: string, multi = false): FieldRef => ({ info: info(label, multi), els: [el as unknown as HTMLElement], widget: "combobox", manual: "" });

interface SearchCfg {
  /** The options listed as soon as the box is opened (react-select: its first page). */
  initial?: string[];
  /** What typing `typed` makes the site list, and ms after the input event: one entry per render (a streaming list renders twice). */
  onType?: (typed: string) => Array<{ texts: string[]; after: number }>;
  /** aria-setsize on each option: the list is a window onto a longer one. */
  setsize?: number;
}

/** A react-select-like search input owning a listbox. Choosing an option puts its text in the box and closes the list. */
function searchBox(doc: FakeDoc, id: string, cfg: SearchCfg): { trigger: FakeInput; list: FakeEl; clicks: string[]; renders: number } {
  const trigger = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = id;
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set(id, list);
  const state = { trigger, list, clicks: [] as string[], renders: 0 };
  const render = (texts: string[]): void => {
    list.children = [];
    state.renders++;
    for (const t of texts) {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      if (cfg.setsize) opt.attrs["aria-setsize"] = String(cfg.setsize);
      opt.on("click", () => {
        state.clicks.push(t);
        trigger.value = t;
        list.children = [];
        mutate();
      });
    }
    mutate();
  };
  trigger.on("click", () => { if (!list.children.length && cfg.initial) render(cfg.initial); });
  trigger.on("input", () => {
    for (const step of cfg.onType?.(trigger.value) ?? []) later(step.after, () => render(step.texts));
  });
  return state;
}

const slow = (texts: string[], after: number) => () => [{ texts, after }];
const NEVER = () => [] as Array<{ texts: string[]; after: number }>;

describe("A: a typed search is waited for until its list settles", () => {
  test("a remote search that lists 1.3 s after typing is chosen from", async () => {
    const doc = new FakeDoc();
    const city = "Gamma City, Texas, United States";
    const s = searchBox(doc, "c1", { onType: slow([city, "Gamma City, Ohio, United States"], 1300) });
    const out = await fillRef(refOf(s.trigger, "Location (City)"), match("city", [city]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(s.clicks).toEqual([city]);
    expect(out.review).toBe(false);
  });

  test("a streaming list: a near option that shows first is not taken over the exact one that follows", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c2", {
      onType: () => [
        { texts: ["alpha beta gamma delta"], after: 100 },
        { texts: ["alpha beta gamma", "alpha beta gamma delta"], after: 300 },
      ],
    });
    const out = await fillRef(refOf(s.trigger, "Employer"), match("employer", ["alpha beta gamma"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(s.clicks).toEqual(["alpha beta gamma"]);
  });

  test("a near option on a list that then stands still is taken, yellow", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c3", { onType: slow(["alpha beta gamma delta"], 150) });
    const out = await fillRef(refOf(s.trigger, "Employer"), match("employer", ["alpha beta gamma"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(out.review).toBe(true);
    expect(s.clicks).toEqual(["alpha beta gamma delta"]);
  });

  test("a list that never comes ends within the settle time, with a code and nothing seen", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c4", { onType: NEVER });
    const t0 = Date.now();
    const out = await fillRef(refOf(s.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true });
    expect(Date.now() - t0).toBeLessThan(3600);
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "list_empty", options: 0 });
    expect(s.trigger.value).toBe("");
  });

  test("the fill's typed-wait budget: none left means no typing, and the wait spends from it", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c5", { onType: slow(["Gamma City"], 200) });
    const spent = { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS };
    const t0 = Date.now();
    const out = await fillRef(refOf(s.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true, promptBudget: spent });
    expect(Date.now() - t0).toBeLessThan(1500);
    expect(out.filled).toBe(false);
    expect(s.trigger.value).toBe("");
    const fresh = newPromptBudget();
    const s2 = searchBox(new FakeDoc(), "c5b", { onType: slow(["Gamma City"], 200) });
    expect((await fillRef(refOf(s2.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true, promptBudget: fresh })).filled).toBe(true);
    expect(fresh.comboSpent).toBeGreaterThan(100);
    expect(fresh.spent).toBe(0); // the Workday prompts' 12 s is not touched
  });

  test("the fill's deadline ends the wait early and says the fill was cut", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c6", { onType: NEVER });
    const budget = newPromptBudget(Date.now() + 400);
    const t0 = Date.now();
    const out = await fillRef(refOf(s.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true, promptBudget: budget });
    expect(Date.now() - t0).toBeLessThan(1500);
    expect(out.filled).toBe(false);
    expect(budget.cut).toBe(true);
  });

  test("a multi-select takes the same wait", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "c7", { onType: slow(["Gamma Skill"], 1200) });
    const out = await fillRef(refOf(s.trigger, "Skills", true), match("skills", ["Gamma Skill"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(s.clicks).toEqual(["Gamma Skill"]);
  });
});

describe("D: a typed filter must not hide the list from the meaning picker", () => {
  const FULL = ["Alpha Option", "Beta Option", "Gamma Option"];
  const filtering = (typed: string) => [{ texts: FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }];
  const picker = (calls: string[][]) => async (_value: string, options: readonly string[]): Promise<string | null> => { calls.push([...options]); return "Beta Option"; };

  test("the typed text found nothing: it is cleared and the picker reads the whole list", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "d1", { initial: FULL, onType: filtering });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["zzz unmatched"]), { typeahead: true, pickOption: picker(calls) });
    expect(calls).toEqual([FULL]);
    expect(out.filled).toBe(true);
    expect(s.clicks).toEqual(["Beta Option"]);
  });

  test("a list cut short (aria-setsize past what shows) is never cleared and re-listed", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "d2", { initial: FULL, onType: filtering, setsize: 500 });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["zzz unmatched"]), { typeahead: true, pickOption: picker(calls) });
    expect(calls).toEqual([]);
    expect(out.filled).toBe(false);
    expect(s.trigger.value).toBe("");
  });

  test("a city picker is never cleared and re-listed", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "d3", { initial: FULL, onType: filtering });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "City"), match("city", ["zzz unmatched"]), { typeahead: true, pickOption: picker(calls) });
    expect(calls).toEqual([]);
    expect(out.filled).toBe(false);
  });
});

describe("K: another widget's list is never taken for this one's", () => {
  test("a sibling's list that renders late, while this trigger says it is closed", async () => {
    const doc = new FakeDoc();
    const mk = (texts: string[], rendered: boolean, bucket: string[], into: FakeEl): FakeEl[] => texts.map(t => {
      const o = into.append(new FakeEl(doc, "div", t));
      o.attrs["role"] = "option";
      o.rendered = rendered;
      o.on("click", () => { bucket.push(t); trigger.text = t; mutate(); });
      return o;
    });
    const aClicks: string[] = [], bClicks: string[] = [];
    const trigger = doc.body.append(new FakeEl(doc, "button"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-expanded"] = "false";
    const sibling = doc.body.append(new FakeEl(doc, "div"));
    const a = mk(["Yes", "No"], false, aClicks, sibling);
    const own = doc.body.append(new FakeEl(doc, "div"));
    const b = mk(["Yes", "No"], false, bClicks, own);
    setTimeout(() => { for (const o of a) o.rendered = true; mutate(); }, 100);
    trigger.on("click", () => later(700, () => { trigger.attrs["aria-expanded"] = "true"; for (const o of b) o.rendered = true; mutate(); }));
    const out = await fillRef(refOf(trigger, "Do you agree?"), match("agree", ["Yes"]));
    expect(aClicks).toEqual([]);
    expect(bClicks).toEqual(["Yes"]);
    expect(out.filled).toBe(true);
  });

  test("a widget that ignores its first open is opened once more", async () => {
    const doc = new FakeDoc();
    const trigger = doc.body.append(new FakeEl(doc, "button"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-expanded"] = "false";
    const list = doc.body.append(new FakeEl(doc, "div"));
    const picked: string[] = [];
    const opt = list.append(new FakeEl(doc, "div", "Alpha"));
    opt.attrs["role"] = "option";
    opt.rendered = false;
    opt.on("click", () => { picked.push("Alpha"); trigger.text = "Alpha"; mutate(); });
    let clicks = 0;
    trigger.on("click", () => { if (++clicks >= 2) { trigger.attrs["aria-expanded"] = "true"; opt.rendered = true; mutate(); } });
    const out = await fillRef(refOf(trigger, "Choice"), match("choice", ["Alpha"]));
    expect(clicks).toBe(2);
    expect(out.filled).toBe(true);
  });
});

describe("E: every combobox failure says why", () => {
  const listBox = (doc: FakeDoc, id: string, texts: string[], o: { open?: boolean; vanish?: boolean } = {}) => {
    const trigger = doc.body.append(new FakeEl(doc, "button"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = id;
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set(id, list);
    const opts = texts.map(t => {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      opt.rendered = false;
      opt.on("click", () => {
        if (o.vanish) { for (const x of opts) x.rendered = false; mutate(); return; }
        opt.attrs["aria-selected"] = "true";
        mutate();
      });
      return opt;
    });
    trigger.on("click", () => { if (o.open !== false) { for (const x of opts) x.rendered = true; mutate(); } });
    return { trigger, list };
  };

  test("the list never showed an option", async () => {
    const b = listBox(new FakeDoc(), "e1", ["Alpha", "Beta"], { open: false });
    expect(await fillRef(refOf(b.trigger, "Choice"), match("choice", ["Alpha"]))).toMatchObject({ filled: false, reason: "manual", code: "list_empty", options: 0 });
  });
  test("options showed and none mapped: how many it saw", async () => {
    const b = listBox(new FakeDoc(), "e2", ["Alpha", "Beta", "Gamma"]);
    expect(await fillRef(refOf(b.trigger, "Choice"), match("choice", ["Zeta"]))).toMatchObject({ filled: false, reason: "manual", code: "no_option_matched", options: 3 });
  });
  test("the choice was clicked and the widget did not show it", async () => {
    const b = listBox(new FakeDoc(), "e3", ["Alpha", "Beta"], { vanish: true });
    expect(await fillRef(refOf(b.trigger, "Choice"), match("choice", ["Alpha"]))).toMatchObject({ filled: false, reason: "manual", code: "kept_not", options: 2 });
  });
  test("the page threw while the field was driven", async () => {
    const b = listBox(new FakeDoc(), "e4", ["Alpha"]);
    b.trigger.on("click", () => { b.list.boom = true; });
    expect(await fillRef(refOf(b.trigger, "Choice"), match("choice", ["Alpha"]))).toMatchObject({ filled: false, reason: "manual", code: "fill_error" });
  });
  test("a multi-select that chose nothing says why too", async () => {
    const b = listBox(new FakeDoc(), "e5", ["Alpha", "Beta"]);
    expect(await fillRef(refOf(b.trigger, "Skills", true), match("skills", ["Zeta"]))).toMatchObject({ filled: false, reason: "manual", code: "no_option_matched", options: 2 });
  });
  test("the report row carries the code and the options seen", async () => {
    const b = listBox(new FakeDoc(), "e6", ["Alpha", "Beta", "Gamma"]);
    const r = refOf(b.trigger, "Choice");
    const outcome = await fillRef(r, match("choice", ["Zeta"]));
    const [row] = rowsFromFill([{ ref: r, outcome, round: 1, ms: 5 }], []);
    expect(row).toMatchObject({ reason: "manual", detail: "no_option_matched", options: 3, widget: "combobox" });
  });
});

describe("B: a bare city is widened by the owner's state to pick among \"City, State, Country\"", () => {
  const OPTIONS = ["Gamma City, Minnesota, United States", "Gamma City, Texas, United States"];
  const bankWith = (...rows: Array<[string, string[]]>) => {
    const bank = emptyBank();
    for (const [k, v] of rows) bank.answers[k] = answer(k, v);
    return bank;
  };
  const open = (doc: FakeDoc, id: string) => searchBox(doc, id, { initial: OPTIONS });

  test("cityPlaces: from the saved state, from a saved location, and nothing without either", () => {
    expect(cityPlaces(bankWith(["city", ["Gamma City"]], ["state", ["TX"]]), "Gamma City")).toEqual(["Gamma City, TX"]);
    expect(cityPlaces(bankWith(["city", ["Gamma City"]], ["location", ["Gamma City, Texas, United States"]]), "Gamma City")).toEqual(["Gamma City, Texas"]);
    expect(cityPlaces(bankWith(["location", ["Other Town, Texas, United States"]]), "Gamma City")).toEqual([]);
    expect(cityPlaces(bankWith(["city", ["Gamma City"]]), "Gamma City")).toEqual([]);
    expect(cityPlaces(bankWith(["state", ["TX"]]), "Gamma City, Texas")).toEqual([]);
    expect(cityPlaces(bankWith(["state", ["TX"]]), "")).toEqual([]);
  });

  test("the state's postal code picks the one place, yellow; the typed text would stay the bare city", async () => {
    const s = open(new FakeDoc(), "b1");
    const out = await fillAll([refOf(s.trigger, "City")], bankWith(["city", ["Gamma City"]], ["state", ["TX"]]), "boards.example.test", { typeCity: true });
    expect(out[0]).toMatchObject({ filled: true, review: true });
    expect(s.clicks).toEqual(["Gamma City, Texas, United States"]);
  });

  test("a bare city with no state stays unpicked", async () => {
    const s = open(new FakeDoc(), "b2");
    const out = await fillAll([refOf(s.trigger, "City")], bankWith(["city", ["Gamma City"]]), "boards.example.test", { typeCity: true });
    expect(out[0]).toMatchObject({ filled: false });
    expect(s.clicks).toEqual([]);
  });
});

// --- review round 2 ------------------------------------------------------------------------------------

/** A button combobox that names no list: its options sit in a popup that shows when `open()` is called, and it says what aria-expanded it likes. */
function unnamed(doc: FakeDoc, texts: string[], onClick: (open: () => void, trigger: FakeEl, clicks: number) => void) {
  const trigger = doc.body.append(new FakeEl(doc, "button"));
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-expanded"] = "false";
  const popup = doc.body.append(new FakeEl(doc, "div"));
  const picked: string[] = [];
  const opts = texts.map(t => {
    const o = popup.append(new FakeEl(doc, "div", t));
    o.attrs["role"] = "option";
    o.rendered = false;
    o.on("click", () => { picked.push(t); trigger.text = t; mutate(); });
    return o;
  });
  const state = { trigger, picked, clicks: 0 };
  trigger.on("click", () => { state.clicks++; onClick(() => { for (const o of opts) o.rendered = true; mutate(); }, trigger, state.clicks); });
  return state;
}

describe("K: strangers are not sticky, and a widget that stays closed on paper still fills", () => {
  test("the list renders one mutation batch before aria-expanded flips: it is this widget's own", async () => {
    const w = unnamed(new FakeDoc(), ["Alpha", "Beta"], (open, trigger) => {
      later(50, () => { open(); setTimeout(() => { trigger.attrs["aria-expanded"] = "true"; mutate(); }, 5); });
    });
    const out = await fillRef(refOf(w.trigger, "Choice"), match("choice", ["Beta"]));
    expect(out.filled).toBe(true);
    expect(w.picked).toEqual(["Beta"]);
  });

  test("a widget whose aria-expanded stays false while its own list shows still fills, with one open click", async () => {
    const w = unnamed(new FakeDoc(), ["Alpha", "Beta"], open => later(50, open));
    const out = await fillRef(refOf(w.trigger, "Choice"), match("choice", ["Beta"]));
    expect(out.filled).toBe(true);
    expect(w.picked).toEqual(["Beta"]);
    expect(w.clicks).toBe(1);
  });

  test("a widget that never sets aria-expanded still fills", async () => {
    const w = unnamed(new FakeDoc(), ["Alpha", "Beta"], open => later(50, open));
    w.trigger.removeAttribute("aria-expanded");
    const out = await fillRef(refOf(w.trigger, "Choice"), match("choice", ["Alpha"]));
    expect(out.filled).toBe(true);
    expect(w.clicks).toBe(1);
  });
});

describe("the re-open and the clear after typing draw from the Fill's budget and deadline", () => {
  const ignoresFirst = (doc: FakeDoc) => unnamed(doc, ["Alpha"], (open, trigger, clicks) => {
    if (clicks >= 2) later(100, () => { trigger.attrs["aria-expanded"] = "true"; open(); });
  });

  test("a spent budget skips the re-open click", async () => {
    const w = ignoresFirst(new FakeDoc());
    const out = await fillRef(refOf(w.trigger, "Choice"), match("choice", ["Alpha"]), { promptBudget: { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS } });
    expect(w.clicks).toBe(1);
    expect(out).toMatchObject({ filled: false, code: "search_slow" });
  });

  test("the re-open spends from the budget; a deadline in the past skips it too", async () => {
    const budget = newPromptBudget();
    const w = ignoresFirst(new FakeDoc());
    expect((await fillRef(refOf(w.trigger, "Choice"), match("choice", ["Alpha"]), { promptBudget: budget })).filled).toBe(true);
    expect(budget.comboSpent).toBeGreaterThan(0);
    const w2 = ignoresFirst(new FakeDoc());
    await fillRef(refOf(w2.trigger, "Choice"), match("choice", ["Alpha"]), { promptBudget: newPromptBudget(Date.now() - 1) });
    expect(w2.clicks).toBe(1);
  });

  test("a budget the typed wait has used up skips the clear: the picker is not shown a list that was not restored", async () => {
    const FULL = ["Alpha Option", "Beta Option", "Gamma Option"];
    const s = searchBox(new FakeDoc(), "bud1", { initial: FULL, onType: typed => [{ texts: FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }] });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["zzz unmatched"]), {
      typeahead: true, promptBudget: { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS - 150 },
      pickOption: async (_v, options) => { calls.push([...options]); return "Beta Option"; },
    });
    expect(calls).toEqual([]);
    expect(out.filled).toBe(false);
  });
});

describe("D: the typed text is cleared whenever it left no option that maps, even if some options remain", () => {
  const FULL = ["Alpha Option", "Beta Option", "Gamma Option", "Delta Other"];
  const picker = (calls: string[][]) => async (_v: string, options: readonly string[]): Promise<string | null> => { calls.push([...options]); return "Beta Option"; };

  test("a substring that keeps some wrong options: the picker reads the whole list", async () => {
    const s = searchBox(new FakeDoc(), "dd1", { initial: FULL, onType: typed => [{ texts: FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }] });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["option"]), { typeahead: true, pickOption: picker(calls) });
    expect(calls).toEqual([FULL]);
    expect(out.filled).toBe(true);
  });

  test("a list that shows nothing once cleared gets the typed text back, and the picker reads that", async () => {
    const s = searchBox(new FakeDoc(), "dd2", { initial: FULL, onType: typed => [{ texts: typed === "" ? [] : FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }] });
    const calls: string[][] = [];
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["option"]), { typeahead: true, pickOption: picker(calls) });
    expect(calls).toEqual([["Alpha Option", "Beta Option", "Gamma Option"]]);
    expect(out.filled).toBe(true);
  });
});

describe("B: the typed bare city, a list that arrives late as City, State, Country", () => {
  const OPTIONS = ["Gamma City, Minnesota, United States", "Gamma City, Texas, United States"];
  for (const state of ["TX", "Texas"]) {
    test(`widened by the saved state "${state}", taken yellow`, async () => {
      const s = searchBox(new FakeDoc(), "bb" + state, { onType: typed => (typed === "Gamma City" ? [{ texts: OPTIONS, after: 1300 }] : []) });
      const bank = emptyBank();
      bank.answers["city"] = answer("city", ["Gamma City"]);
      bank.answers["state"] = answer("state", [state]);
      const out = await fillAll([refOf(s.trigger, "City")], bank, "boards.example.test", { typeCity: true });
      expect(out[0]).toMatchObject({ filled: true, review: true });
      expect(s.clicks).toEqual(["Gamma City, Texas, United States"]);
    });
  }
  test("a City, ST option takes the widened City, Texas (as many parts as the value)", () => {
    expect(mapChoiceFor("Gamma City, Texas", ["Gamma City, OH", "Gamma City, TX"])).toEqual({ option: "Gamma City, TX", inferred: true });
  });
});

// --- review round 3 ------------------------------------------------------------------------------------

describe("K: a foreign list is never adopted by the trust fallback", () => {
  const ours = (doc: FakeDoc) => {
    const trigger = doc.body.append(new FakeEl(doc, "button"));
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-expanded"] = "false";
    return trigger; // clicking it does nothing: its own list never arrives
  };
  const foreignOption = (doc: FakeDoc, into: FakeEl, owner: FakeEl, picked: string[]) => {
    const o = into.append(new FakeEl(doc, "div", "Yes"));
    o.attrs["role"] = "option";
    o.rendered = false;
    o.on("click", () => { picked.push("Yes"); owner.text = "Yes"; mutate(); });
    return o;
  };

  test("another combobox says it is open and its list renders late: not ours", async () => {
    const doc = new FakeDoc();
    const mine = ours(doc);
    const other = doc.body.append(new FakeEl(doc, "button"));
    other.attrs["role"] = "combobox";
    other.attrs["aria-expanded"] = "true";
    const popup = doc.body.append(new FakeEl(doc, "div"));
    const picked: string[] = [];
    const o = foreignOption(doc, popup, other, picked);
    setTimeout(() => { o.rendered = true; mutate(); }, 100);
    const out = await fillRef(refOf(mine, "Choice"), match("choice", ["Yes"]));
    expect(out.filled).toBe(false);
    expect(picked).toEqual([]);
    expect(other.text).toBe("");
  });

  test("another trigger names the list that renders late: not ours", async () => {
    const doc = new FakeDoc();
    const mine = ours(doc);
    const other = doc.body.append(new FakeEl(doc, "button"));
    other.attrs["role"] = "combobox";
    other.attrs["aria-controls"] = "foreign-list";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    list.attrs["id"] = "foreign-list";
    const picked: string[] = [];
    const o = foreignOption(doc, list, other, picked);
    setTimeout(() => { o.rendered = true; mutate(); }, 100);
    const out = await fillRef(refOf(mine, "Choice"), match("choice", ["Yes"]));
    expect(out.filled).toBe(false);
    expect(picked).toEqual([]);
    expect(other.text).toBe("");
  });
});

describe("peekOptions on an unnamed widget whose aria-expanded stays false", () => {
  test("returns its options, as before the closed-widget rule", async () => {
    const w = unnamed(new FakeDoc(), ["Alpha", "Beta"], open => later(50, open));
    expect(await peekOptions(w.trigger as unknown as HTMLElement)).toEqual(["Alpha", "Beta"]);
  });
});

describe("combobox waits have a budget of their own", () => {
  test("typed waits spend comboSpent, never the prompts' spent; spent prompts do not stop a combobox", async () => {
    const s = searchBox(new FakeDoc(), "own1", { onType: slow(["Gamma City"], 400) });
    const b = { ...newPromptBudget(), spent: PROMPT_FILL_CAP_MS };
    expect((await fillRef(refOf(s.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true, promptBudget: b })).filled).toBe(true);
    expect(b.spent).toBe(PROMPT_FILL_CAP_MS);
    expect(b.comboSpent).toBeGreaterThan(300);
  });

  test("a spent combobox budget is a cut, with its own detail, and the prompts keep their room", async () => {
    const s = searchBox(new FakeDoc(), "own2", { onType: slow(["Gamma City"], 100) });
    const b = { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS };
    const out = await fillRef(refOf(s.trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true, promptBudget: b });
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "search_slow" });
    expect(b.cut).toBe(true);
    expect(b.spent).toBe(0);
  });

  test("a skipped clear after typing is a search_slow too", async () => {
    const FULL = ["Alpha Option", "Beta Option", "Gamma Option"];
    const s = searchBox(new FakeDoc(), "own3", { initial: FULL, onType: typed => [{ texts: FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }] });
    const out = await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["zzz unmatched"]), {
      typeahead: true, promptBudget: { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS - 150 }, pickOption: async () => "Beta Option",
    });
    expect(out).toMatchObject({ filled: false, code: "search_slow" });
  });
});

describe("D: the clear waits for the option set to change, and needs a picker", () => {
  const FULL = ["Alpha Option", "Beta Option", "Gamma Option", "Delta Other"];
  test("a full list that comes back late is read whole, not the stale filtered one", async () => {
    const s = searchBox(new FakeDoc(), "dc1", {
      initial: FULL,
      onType: typed => (typed === "" ? [{ texts: FULL, after: 300 }] : [{ texts: FULL.filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }]),
    });
    const calls: string[][] = [];
    await fillRef(refOf(s.trigger, "Favourite"), match("fav", ["option"]), { typeahead: true, pickOption: async (_v, o) => { calls.push([...o]); return "Beta Option"; } });
    expect(calls).toEqual([FULL]);
  });

  for (const multi of [false, true]) {
    test(`no picker (${multi ? "multi-select" : "single"}): nothing is cleared and re-typed`, async () => {
      const inputs: string[] = [];
      const s = searchBox(new FakeDoc(), "dc2" + multi, { initial: FULL, onType: typed => { inputs.push(typed); return [{ texts: typed === "" ? [] : FULL.filter(o => o.toLowerCase().includes("zzz")), after: 0 }]; } });
      await fillRef(refOf(s.trigger, "Favourite", multi), match("fav", ["option"]), { typeahead: true });
      expect(inputs).toEqual(["option", ""]); // typed once, cleared once by the give-up
    });
  }
});

// --- valueScope and typeahead verification hardening ----------------------------------------------------

describe("typeahead verification rejects uncommitted typed text", () => {
  test("a typeahead combobox whose option click fails to commit returns kept_not and clears trigger.value", async () => {
    const doc = new FakeDoc();
    const trigger = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = "fail-click-list";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set("fail-click-list", list);
    let clicks = 0;
    trigger.on("input", () => {
      list.children = [];
      if (!trigger.value) { mutate(); return; }
      const opt = list.append(new FakeEl(doc, "div", "Gamma City"));
      opt.attrs["role"] = "option";
      // Option click handler fails to commit or close the listbox.
      opt.on("click", () => { clicks++; });
      mutate();
    });
    const out = await fillRef(refOf(trigger, "Location (City)"), match("city", ["Gamma City"]), { typeahead: true });
    expect(clicks).toBe(1);
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "kept_not" });
    expect(trigger.value).toBe("");
  });

  test("a typeahead combobox with a single-value display rejects raw typed text even if the listbox closes on a failed click", async () => {
    const doc = new FakeDoc();
    const wrap = doc.body.append(new FakeEl(doc, "div"));
    wrap.attrs["class"] = "select__control";
    const single = wrap.append(new FakeEl(doc, "div"));
    single.attrs["class"] = "select__single-value";
    const trigger = wrap.append(new FakeInput(doc, () => {})) as FakeInput;
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = "fail-sv-list";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set("fail-sv-list", list);
    trigger.on("input", () => {
      list.children = [];
      if (!trigger.value) { mutate(); return; }
      const opt = list.append(new FakeEl(doc, "div", "Stanford University"));
      opt.attrs["role"] = "option";
      // Simulates blur closing the menu without updating .select__single-value.
      opt.on("click", () => { list.children = []; mutate(); });
      mutate();
    });
    const out = await fillRef(refOf(trigger, "School"), match("school", ["Stanford University"]), { typeahead: true });
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "kept_not" });
    expect(trigger.value).toBe("");
  });
});

describe("fillMulti verifies committed chip persistence", () => {
  test("a multi-select combobox where clicks overwrite trigger.value instead of creating chips returns filled: false", async () => {
    const doc = new FakeDoc();
    const s = searchBox(doc, "ms-overwrite", {
      onType: typed => [{ texts: ["Go", "Rust"].filter(o => o.toLowerCase().includes(typed.toLowerCase())), after: 0 }],
    });
    const out = await fillRef(refOf(s.trigger, "Skills", true), match("skills", ["Go", "Rust"]), { typeahead: true });
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "kept_not" });
    expect(s.trigger.value).toBe("");
  });

  test("a multi-select wrapper where clicks fail to create chips returns filled: false", async () => {
    const doc = new FakeDoc();
    const control = doc.body.append(new FakeEl(doc, "div"));
    control.attrs["class"] = "select__control";
    const vc = control.append(new FakeEl(doc, "div"));
    vc.attrs["class"] = "select__value-container select__value-container--is-multi";
    const trigger = vc.append(new FakeInput(doc, () => {})) as FakeInput;
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = "ms-nochip";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    list.attrs["aria-multiselectable"] = "true";
    doc.ids.set("ms-nochip", list);
    trigger.on("input", () => {
      list.children = [];
      for (const t of ["Go", "Rust"].filter(o => o.toLowerCase().includes(trigger.value.toLowerCase()))) {
        const opt = list.append(new FakeEl(doc, "div", t));
        opt.attrs["role"] = "option";
        opt.on("click", () => { list.children = []; mutate(); });
      }
      mutate();
    });
    const out = await fillRef(refOf(trigger, "Skills", true), match("skills", ["Go", "Rust"]), { typeahead: true });
    expect(out).toMatchObject({ filled: false, reason: "manual", code: "kept_not" });
    expect(trigger.value).toBe("");
  });

  test("a multi-select combobox keeps every committed chip and flags partial selection for review", async () => {
    const mkChipSelect = (doc: FakeDoc, id: string, failFor?: string) => {
      const control = doc.body.append(new FakeEl(doc, "div"));
      control.attrs["class"] = "select__control";
      const vc = control.append(new FakeEl(doc, "div"));
      vc.attrs["class"] = "select__value-container select__value-container--is-multi";
      const trigger = vc.append(new FakeInput(doc, () => {})) as FakeInput;
      trigger.attrs["role"] = "combobox";
      trigger.attrs["aria-controls"] = id;
      const toggle = control.append(new FakeEl(doc, "button", "▾"));
      toggle.attrs["type"] = "button";
      toggle.attrs["aria-label"] = "Toggle flyout";
      const list = doc.body.append(new FakeEl(doc, "div"));
      list.attrs["role"] = "listbox";
      list.attrs["aria-multiselectable"] = "true";
      doc.ids.set(id, list);
      const render = (filter: string) => {
        list.children = [];
        for (const t of ["Go", "Rust"].filter(o => !filter || o.toLowerCase().includes(filter.toLowerCase()))) {
          const opt = list.append(new FakeEl(doc, "div", t));
          opt.attrs["role"] = "option";
          opt.on("click", () => {
            if (t !== failFor) {
              const chip = vc.append(new FakeEl(doc, "div"));
              chip.attrs["class"] = "select__multi-value";
              const lbl = chip.append(new FakeEl(doc, "div", t));
              lbl.attrs["class"] = "select__multi-value__label";
              const rm = chip.append(new FakeEl(doc, "button", "×"));
              rm.attrs["type"] = "button";
              rm.attrs["aria-label"] = `Remove ${t}`;
              trigger.value = "";
            }
            list.children = [];
            mutate();
          });
        }
        mutate();
      };
      trigger.on("click", () => render(trigger.value));
      trigger.on("input", () => render(trigger.value));
      return { trigger };
    };

    const full = mkChipSelect(new FakeDoc(), "ms-ok");
    const outFull = await fillRef(refOf(full.trigger, "Skills", true), match("skills", ["Go", "Rust"]), { typeahead: true });
    expect(outFull).toMatchObject({ filled: true, review: false });
    expect(readWidgetValue(full.trigger as unknown as HTMLElement)).toEqual(["Go", "Rust"]);

    const partial = mkChipSelect(new FakeDoc(), "ms-partial", "Rust");
    const outPartial = await fillRef(refOf(partial.trigger, "Skills", true), match("skills", ["Go", "Rust"]), { typeahead: true });
    expect(outPartial).toMatchObject({ filled: true, review: true });
    expect(readWidgetValue(partial.trigger as unknown as HTMLElement)).toEqual(["Go"]);
  });
});

describe("valueScope ignores sibling clear and toggle buttons while preserving isolation guardrails", () => {
  test("single-select with sibling clear/toggle buttons reads value, icon, skips overwrite, and passes driveCombo", async () => {
    const doc = new FakeDoc();
    const control = doc.body.append(new FakeEl(doc, "div"));
    control.attrs["class"] = "select__control";
    const single = control.append(new FakeEl(doc, "div", "United States"));
    single.attrs["class"] = "select__single-value";
    const flag = single.append(new FakeEl(doc, "i"));
    flag.attrs["class"] = "flag us";
    const trigger = control.append(new FakeInput(doc, () => {})) as FakeInput;
    trigger.attrs["role"] = "combobox";
    trigger.attrs["aria-controls"] = "btn-sv-list";
    const clearBtn = control.append(new FakeEl(doc, "button", "×"));
    clearBtn.attrs["type"] = "button";
    clearBtn.attrs["aria-label"] = "Clear";
    const toggleBtn = control.append(new FakeEl(doc, "button", "▾"));
    toggleBtn.attrs["type"] = "button";
    toggleBtn.attrs["aria-label"] = "Toggle flyout";

    // Reads committed display value even when typed query text is present in trigger.value.
    trigger.value = "Can";
    expect(readWidgetValue(trigger as unknown as HTMLElement)).toEqual(["United States"]);
    expect(widgetValueIcon(trigger as unknown as HTMLElement)).toBe("flag us");

    // Overwrite guard (hasValue) skips already-filled combobox when overwrite is false.
    const bank = emptyBank();
    bank.answers["country"] = answer("country", ["Canada"]);
    const skipped = await fillAll([refOf(trigger, "Country")], bank, "boards.example.test");
    expect(skipped[0]).toMatchObject({ filled: false, reason: "has_value" });

    // Real option click passes verification in driveCombo without kept_not.
    single.text = "";
    single.children = [];
    trigger.value = "";
    const list = doc.body.append(new FakeEl(doc, "div"));
    list.attrs["role"] = "listbox";
    doc.ids.set("btn-sv-list", list);
    trigger.on("click", () => {
      list.children = [];
      for (const t of ["Canada", "United States"]) {
        const opt = list.append(new FakeEl(doc, "div", t));
        opt.attrs["role"] = "option";
        opt.on("click", () => {
          single.text = t;
          trigger.value = "";
          list.children = [];
          mutate();
        });
      }
      mutate();
    });
    const filled = await fillRef(refOf(trigger, "Country"), match("country", ["Canada"]));
    expect(filled).toMatchObject({ filled: true, review: false });
    expect(readWidgetValue(trigger as unknown as HTMLElement)).toEqual(["Canada"]);
  });

  test("chip-only multi-select with sibling clear and toggle buttons reports values and isMultiWidget === true", () => {
    const doc = new FakeDoc();
    const control = doc.body.append(new FakeEl(doc, "div"));
    control.attrs["class"] = "select__control";
    const chip1 = control.append(new FakeEl(doc, "div"));
    chip1.attrs["class"] = "select__multi-value";
    const lbl1 = chip1.append(new FakeEl(doc, "div", "Go"));
    lbl1.attrs["class"] = "select__multi-value__label";
    const chip2 = control.append(new FakeEl(doc, "div"));
    chip2.attrs["class"] = "select__multi-value";
    const lbl2 = chip2.append(new FakeEl(doc, "div", "Rust"));
    lbl2.attrs["class"] = "select__multi-value__label";
    const trigger = control.append(new FakeInput(doc, () => {})) as FakeInput;
    trigger.attrs["role"] = "combobox";
    const clearBtn = control.append(new FakeEl(doc, "button", "×"));
    clearBtn.attrs["type"] = "button";
    clearBtn.attrs["aria-label"] = "Clear";
    const toggleBtn = control.append(new FakeEl(doc, "button", "▾"));
    toggleBtn.attrs["type"] = "button";
    toggleBtn.attrs["aria-label"] = "Open";

    expect(isMultiWidget(trigger as unknown as HTMLElement)).toBe(true);
    expect(readWidgetValue(trigger as unknown as HTMLElement)).toEqual(["Go", "Rust"]);
  });

  test("valueScope still stops climbing at sibling inputs, selects, textareas, comboboxes, or submit buttons", () => {
    for (const blocker of ["input", "select", "textarea", "combobox", "submit"] as const) {
      const doc = new FakeDoc();
      const form = doc.body.append(new FakeEl(doc, "form"));
      const otherVal = form.append(new FakeEl(doc, "div", "Leaked Value"));
      otherVal.attrs["class"] = "select__single-value";
      if (blocker === "submit") {
        const b = form.append(new FakeEl(doc, "button", "Submit"));
        b.attrs["type"] = "submit";
      } else if (blocker === "combobox") {
        const c = form.append(new FakeEl(doc, "div"));
        c.attrs["role"] = "combobox";
      } else {
        form.append(new FakeEl(doc, blocker));
      }
      const field = form.append(new FakeEl(doc, "div"));
      const trigger = field.append(new FakeInput(doc, () => {})) as FakeInput;
      trigger.attrs["role"] = "combobox";

      expect(readWidgetValue(trigger as unknown as HTMLElement)).toEqual([]);
    }
  });
});
