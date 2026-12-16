// Multi-round retryable outcomes and deferred search-box caching across native <select>,
// single-select combobox, multi-select combobox, and Workday prompt widgets.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { type Answer, type Bank, type FieldInfo, type Match, emptyBank } from "../src/types";
import { type FieldRef, scanForm } from "../src/extract";
import {
  COMBO_FILL_CAP_MS,
  PROMPT_TIMING,
  TYPE_TO_SEARCH,
  type FillOutcome,
  createEmptyListCollector,
  fillAll,
  fillRef,
  newPromptBudget,
} from "../src/fill";
import { runRounds } from "../src/rounds";
import { createSearchMemo } from "../src/searchmemo";
import { FakeDoc, FakeEl, FakeInput, mutate } from "./fakedom";
import { FDocument, FInput, installGlobals, restoreGlobals } from "./wddom";

class FakeOption {
  selected = false;
  constructor(public text: string, public value: string) {}
}

class FakeSelect extends FakeEl {
  options: FakeOption[] = [];
  multiple = false;
  private current = "";
  constructor(doc: FakeDoc) { super(doc, "select"); }
  get value(): string { return this.current; }
  set value(v: string) {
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

const saved: Record<string, unknown> = {};
beforeAll(() => {
  for (const k of ["Node", "NodeFilter"]) saved[k] = (globalThis as Record<string, unknown>)[k];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

const makeAnswer = (key: string, value: string[], labels: string[] = [key]): Answer => ({
  key,
  labels,
  kind: "select",
  value,
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 0,
  updatedAt: "2026-12-01T00:00:00Z",
  review: false,
});

const makeBank = (answers: Answer[]): Bank => {
  const b = emptyBank();
  for (const a of answers) b.answers[a.key] = a;
  return b;
};

const makeMatch = (key: string, value: string[]): Match => ({
  answer: makeAnswer(key, value),
  via: "label",
  score: 0.9,
  value,
  review: false,
});

const baseInfo = (label: string, kind: FieldInfo["kind"], options: string[] = [], extra: Partial<FieldInfo> = {}): FieldInfo => ({
  kind,
  label,
  name: "",
  autocomplete: "",
  automationId: "",
  options,
  required: false,
  value: [],
  ...extra,
});

function addOpt(sel: FakeSelect, text: string, value: string): void {
  sel.options.push(new FakeOption(text, value));
}

function scanSelect(sel: FakeSelect, label: string): FieldRef {
  const options = sel.options.map(o => o.text);
  const selected = sel.options.find(o => o.selected);
  const value = selected && selected.value !== "" ? [selected.text] : [];
  return {
    info: baseInfo(label, "select", options, { value }),
    els: [sel as unknown as HTMLElement],
    widget: "native",
    manual: "",
  };
}

/** A dynamic combobox whose option list can be populated between rounds. */
function dynamicCombo(doc: FakeDoc, id: string, opts: { multi?: boolean } = {}) {
  const trigger = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = id;
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set(id, list);
  let available: string[] = [];
  let chosen: string[] = [];
  const state = {
    trigger,
    list,
    clicks: 0,
    setOptions: (texts: string[]) => { available = texts; },
    values: () => chosen.slice(),
  };
  const render = (): void => {
    list.children = [];
    for (const t of available) {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      opt.on("click", () => {
        if (opts.multi) {
          if (!chosen.includes(t)) chosen.push(t);
          opt.setAttribute("aria-selected", "true");
        } else {
          chosen = [t];
          trigger.value = t;
          list.children = [];
        }
        mutate();
      });
    }
    mutate();
  };
  trigger.on("click", () => { state.clicks++; if (available.length > 0) render(); });
  return state;
}

function scanCombo(box: ReturnType<typeof dynamicCombo>, label: string, name: string, multi = false): FieldRef {
  return {
    info: baseInfo(label, "select", [], { name, multi, value: box.values() }),
    els: [box.trigger as unknown as HTMLElement],
    widget: "combobox",
    manual: "",
  };
}

describe("cascading native <select> with placeholder options", () => {
  test("placeholder-initialized State <select> retries in Round 2 and fills after Country populates options", async () => {
    const doc = new FakeDoc();
    const country = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(country, "Select country...", "");
    addOpt(country, "United States", "US");
    const state = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(state, "Select state...", "");

    // Populating Country asynchronously loads State options after Round 1 settles.
    let countrySelected = false;
    country.on("change", () => {
      if (country.value === "US") countrySelected = true;
    });

    const bank = makeBank([
      makeAnswer("country", ["United States"], ["Country"]),
      makeAnswer("state", ["California"], ["State"]),
    ]);

    const rounds: string[][] = [];
    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan: () => [scanSelect(country, "Country"), scanSelect(state, "State")],
      fill: async (refs, _round) => {
        rounds.push(refs.map(r => r.info.label));
        return fillAll(refs, bank, "jobs.example", { overwrite: false });
      },
      settle: async () => {
        if (countrySelected && state.options.length === 1) {
          addOpt(state, "California", "CA");
          addOpt(state, "New York", "NY");
        }
      },
      now: () => 0,
    });

    expect(rounds).toEqual([["Country", "State"], ["State"]]);
    // Round 1 State outcome keeps reason "no_match" with retryable: true
    const r1State = outcomes.find(o => o.label === "State" && !o.filled);
    expect(r1State).toMatchObject({ label: "State", filled: false, reason: "no_match", retryable: true });
    // Round 2 State outcome fills California
    const r2State = outcomes.find(o => o.label === "State" && o.filled);
    expect(r2State).toMatchObject({ label: "State", filled: true });
    expect(state.value).toBe("CA");
  });

  test("native <select> with no saved answer is not retryable and is not retried in Round 2", async () => {
    const doc = new FakeDoc();
    const country = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(country, "Select country...", "");
    addOpt(country, "United States", "US");
    const unknown = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(unknown, "Select referral...", "");

    const bank = makeBank([makeAnswer("country", ["United States"], ["Country"])]);
    const rounds: string[][] = [];
    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan: () => [scanSelect(country, "Country"), scanSelect(unknown, "Referral")],
      fill: async refs => {
        rounds.push(refs.map(r => r.info.label));
        return fillAll(refs, bank, "jobs.example");
      },
      settle: async () => {},
      now: () => 0,
    });

    expect(rounds).toEqual([["Country", "Referral"]]);
    const refOutcome = outcomes.find(o => o.label === "Referral");
    expect(refOutcome).toMatchObject({ filled: false, reason: "no_match" });
    expect(refOutcome?.retryable).toBeUndefined();
  });
});

describe("deferred search-box caching and cascading comboboxes", () => {
  test("single-select combobox empty in Round 1 retries in Round 2, fills, and is not written to searchBoxes", async () => {
    const doc = new FakeDoc();
    const country = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(country, "Select country...", "");
    addOpt(country, "United States", "US");
    const stateBox = dynamicCombo(doc, "lb-state");

    const bank = makeBank([
      makeAnswer("country", ["United States"], ["Country"]),
      makeAnswer("state", ["California"], ["State"]),
    ]);
    const memo = createSearchMemo();
    const emptyLists = createEmptyListCollector();
    const rounds: string[][] = [];

    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan: () => [scanSelect(country, "Country"), scanCombo(stateBox, "State", "state_id")],
      fill: async refs => {
        rounds.push(refs.map(r => r.info.label));
        return fillAll(refs, bank, "jobs.example", { searchBoxes: memo, emptyLists, typeahead: false });
      },
      settle: async () => {
        if (country.value === "US") stateBox.setOptions(["California", "Texas"]);
      },
      now: () => 0,
    });
    await emptyLists.flush(memo);

    expect(rounds).toEqual([["Country", "State"], ["State"]]);
    expect(outcomes.find(o => o.label === "State" && !o.filled)).toMatchObject({
      filled: false,
      reason: "manual",
      code: "list_empty",
      detail: TYPE_TO_SEARCH,
      retryable: true,
    });
    expect(outcomes.find(o => o.label === "State" && o.filled)).toMatchObject({ filled: true });
    expect(stateBox.trigger.value).toBe("California");
    expect(await memo.has("jobs.example", { name: "state_id", automationId: "" })).toBe(false);
  });

  test("standalone search-as-you-type combobox remaining empty on final round is persisted to searchBoxes after flush", async () => {
    const doc = new FakeDoc();
    const cityBox = dynamicCombo(doc, "lb-city");
    const bank = makeBank([makeAnswer("city", ["Austin"], ["City"])]);
    const memo = createSearchMemo();
    const emptyLists = createEmptyListCollector();

    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan: () => [scanCombo(cityBox, "City", "city_search")],
      fill: async refs => fillAll(refs, bank, "jobs.example", { searchBoxes: memo, emptyLists, typeahead: false }),
      settle: async () => {},
      now: () => 0,
    });
    // Not written until flush
    expect(await memo.has("jobs.example", { name: "city_search", automationId: "" })).toBe(false);
    await emptyLists.flush(memo);
    expect(await memo.has("jobs.example", { name: "city_search", automationId: "" })).toBe(true);
    expect(outcomes[0]).toMatchObject({ filled: false, reason: "manual", code: "list_empty", detail: TYPE_TO_SEARCH, retryable: true });

    // On a subsequent fill with typeahead off, it short-circuits without probing
    const clicksBefore = cityBox.clicks;
    const second = await fillAll([scanCombo(cityBox, "City", "city_search")], bank, "jobs.example", { searchBoxes: memo, typeahead: false });
    expect(second[0]).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH });
    expect(second[0]?.retryable).toBeUndefined();
    expect(cityBox.clicks).toBe(clicksBefore);
  });

  test("combobox that later fills successfully evicts any stale searchBoxes entry", async () => {
    const doc = new FakeDoc();
    const stateBox = dynamicCombo(doc, "lb-evict");
    stateBox.setOptions(["California", "Oregon"]);
    const memo = createSearchMemo();
    await memo.add("jobs.example", { name: "state_id", automationId: "" });
    expect(await memo.has("jobs.example", { name: "state_id", automationId: "" })).toBe(true);

    const out = await fillRef(scanCombo(stateBox, "State", "state_id"), makeMatch("state", ["California"]), {
      searchBoxes: memo,
      host: "jobs.example",
      typeahead: true,
    });
    expect(out.filled).toBe(true);
    expect(await memo.has("jobs.example", { name: "state_id", automationId: "" })).toBe(false);
  });

  test("multi-select combobox with zero matching options in Round 1 retries and fills in Round 2", async () => {
    const doc = new FakeDoc();
    const country = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(country, "Select country...", "");
    addOpt(country, "United States", "US");
    const multiBox = dynamicCombo(doc, "lb-multi", { multi: true });

    const bank = makeBank([
      makeAnswer("country", ["United States"], ["Country"]),
      makeAnswer("regions", ["California", "Texas"], ["Preferred Regions"]),
    ]);
    const rounds: string[][] = [];

    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan: () => [scanSelect(country, "Country"), scanCombo(multiBox, "Preferred Regions", "regions", true)],
      fill: async refs => {
        rounds.push(refs.map(r => r.info.label));
        return fillAll(refs, bank, "jobs.example", { typeahead: false });
      },
      settle: async () => {
        if (country.value === "US") multiBox.setOptions(["California", "Texas", "New York"]);
      },
      now: () => 0,
    });

    expect(rounds).toEqual([["Country", "Preferred Regions"], ["Preferred Regions"]]);
    expect(outcomes.find(o => o.label === "Preferred Regions" && !o.filled)).toMatchObject({
      filled: false,
      reason: "manual",
      retryable: true,
    });
    expect(outcomes.find(o => o.label === "Preferred Regions" && o.filled)).toMatchObject({ filled: true });
    expect(multiBox.values()).toEqual(["California", "Texas"]);
  });
});

describe("terminal failures are never marked retryable", () => {
  test("has_value, too_long, search_slow, and fill_error are not retryable", async () => {
    const doc = new FakeDoc();
    const filledInput = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
    filledInput.value = "Existing";
    const shortInput = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
    shortInput.attrs["maxlength"] = "3";

    const slowCombo = dynamicCombo(doc, "lb-slow");
    const spentBudget = { ...newPromptBudget(), comboSpent: COMBO_FILL_CAP_MS };

    const brokenRef: FieldRef = {
      info: baseInfo("Broken", "text"),
      els: [{
        isConnected: true,
        localName: "input",
        get value() { throw new Error("boom"); },
      } as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };

    const hasValOut = await fillRef(
      { info: baseInfo("First Name", "text", [], { value: ["Existing"] }), els: [filledInput as unknown as HTMLElement], widget: "native", manual: "" },
      makeMatch("first_name", ["Alice"]),
    );
    expect(hasValOut).toMatchObject({ filled: false, reason: "has_value" });
    expect(hasValOut.retryable).toBeUndefined();

    const tooLongOut = await fillRef(
      { info: baseInfo("Code", "text"), els: [shortInput as unknown as HTMLElement], widget: "native", manual: "" },
      makeMatch("code", ["ABCDEF"]),
    );
    expect(tooLongOut).toMatchObject({ filled: false, reason: "too_long" });
    expect(tooLongOut.retryable).toBeUndefined();

    const searchSlowOut = await fillRef(
      scanCombo(slowCombo, "Slow Box", "slow_box"),
      makeMatch("slow", ["Alpha"]),
      { typeahead: true, promptBudget: spentBudget },
    );
    expect(searchSlowOut).toMatchObject({ filled: false, reason: "manual", code: "search_slow" });
    expect(searchSlowOut.retryable).toBeUndefined();

    const fillErrOut = await fillRef(brokenRef, makeMatch("broken", ["Value"]));
    expect(fillErrOut).toMatchObject({ filled: false, reason: "manual", code: "fill_error" });
    expect(fillErrOut.retryable).toBeUndefined();
  });

  test("native <select> resolves punctuation-differentiated options (C++ vs C) without collision", async () => {
    const doc = new FakeDoc();
    const skill = doc.body.append(new FakeSelect(doc)) as FakeSelect;
    addOpt(skill, "Select skill...", "");
    addOpt(skill, "C", "c");
    addOpt(skill, "C++", "cpp");
    addOpt(skill, "C#", "csharp");

    const bank = makeBank([makeAnswer("primary language", ["C++"], ["Primary Language"])]);
    const out = await fillAll([scanSelect(skill, "Primary Language")], bank, "jobs.example");
    expect(out[0]).toMatchObject({ filled: true, review: false });
    expect(skill.value).toBe("cpp");
    expect(skill.options[skill.selectedIndex]?.text).toBe("C++");
  });

  test("Workday prompt returns retryable: true only on no_option_matched and not on prompt_slow", async () => {
    const doc = new FakeDoc();
    const box = doc.body.append(new FakeEl(doc, "div"));
    box.attrs["data-uxi-widget-type"] = "multiselect";
    box.attrs["id"] = "prompt-box-1";
    const input = box.append(new FakeInput(doc, () => {})) as FakeInput;
    input.attrs["data-uxi-widget-type"] = "selectinput";
    input.closest = () => box;

    const promptRef: FieldRef = {
      info: baseInfo("Field of Study", "select", [], { automationId: "fieldOfStudy" }),
      els: [input as unknown as HTMLElement],
      widget: "combobox",
      manual: "",
    };

    // Exhausted prompt budget -> prompt_slow, must NOT be retryable
    const spent = newPromptBudget();
    spent.spent = PROMPT_TIMING.total;
    const slowOut = await fillRef(promptRef, makeMatch("field_of_study", ["Computer Science"]), { promptBudget: spent });
    expect(slowOut).toMatchObject({ filled: false, reason: "manual", code: "prompt_slow" });
    expect(slowOut.retryable).toBeUndefined();
  });
});

describe("punctuation-aware choice matching and readback across choice drivers", () => {
  class FakeGroupInput extends FakeEl {
    checked = false;
    labels: FakeEl[] = [];
    value = "";
    type: "checkbox" | "radio";
    group: FakeGroupInput[] = [];
    constructor(doc: FakeDoc, type: "checkbox" | "radio", labelText: string) {
      super(doc, "input");
      this.type = type;
      const lab = doc.body.append(new FakeEl(doc, "label", labelText));
      this.labels = [lab];
    }
    override click(): void {
      if (this.type === "radio") {
        for (const m of this.group) m.checked = false;
        this.checked = true;
      } else {
        this.checked = !this.checked;
      }
      this.dispatchEvent({ type: "click" } as Event);
    }
  }

  function makeGroup(doc: FakeDoc, type: "checkbox" | "radio", labels: string[]): FakeGroupInput[] {
    const els = labels.map(l => doc.body.append(new FakeGroupInput(doc, type, l)) as FakeGroupInput);
    for (const el of els) el.group = els;
    return els;
  }

  test("native checkbox group with C, C++, C# checks only C++ and returns green, and flags partial matches for review", async () => {
    const doc = new FakeDoc();
    const boxes = makeGroup(doc, "checkbox", ["C", "C++", "C#"]);
    const ref: FieldRef = {
      info: baseInfo("Languages", "checkbox", ["C", "C++", "C#"]),
      els: boxes as unknown as HTMLElement[],
      widget: "native",
      manual: "",
    };

    const singleOut = await fillRef(ref, makeMatch("languages", ["C++"]));
    expect(singleOut).toMatchObject({ filled: true, review: false });
    expect(boxes.map(b => b.checked)).toEqual([false, true, false]);

    const allOut = await fillRef(ref, makeMatch("languages", ["C", "C++", "C#"]), { overwrite: true });
    expect(allOut).toMatchObject({ filled: true, review: false });
    expect(boxes.map(b => b.checked)).toEqual([true, true, true]);

    const partialOut = await fillRef(ref, makeMatch("languages", ["C++", "Haskell"]), { overwrite: true });
    expect(partialOut).toMatchObject({ filled: true, review: true });
    expect(boxes.map(b => b.checked)).toEqual([false, true, false]);
  });

  test("native radio group resolves C++, c++, F#, and .NET without collision", async () => {
    const doc = new FakeDoc();
    const radios = makeGroup(doc, "radio", ["C", "C++", "C#", "F#", ".NET"]);
    const ref: FieldRef = {
      info: baseInfo("Primary Language", "radio", ["C", "C++", "C#", "F#", ".NET"]),
      els: radios as unknown as HTMLElement[],
      widget: "native",
      manual: "",
    };

    const cppOut = await fillRef(ref, makeMatch("primary_language", ["C++"]));
    expect(cppOut).toMatchObject({ filled: true, review: false });
    expect(radios.map(r => r.checked)).toEqual([false, true, false, false, false]);

    const lowerOut = await fillRef(ref, makeMatch("primary_language", ["c#"]), { overwrite: true });
    expect(lowerOut).toMatchObject({ filled: true, review: false });
    expect(radios.map(r => r.checked)).toEqual([false, false, true, false, false]);

    const netOut = await fillRef(ref, makeMatch("primary_language", [".net"]), { overwrite: true });
    expect(netOut).toMatchObject({ filled: true, review: false });
    expect(radios.map(r => r.checked)).toEqual([false, false, false, false, true]);
  });

  test("ARIA radio group clicks only C++ (never C) and propagates inferred review flags", async () => {
    const doc = new FakeDoc();
    const clicked: string[] = [];
    const mkAria = (text: string): FakeEl => {
      const el = doc.body.append(new FakeEl(doc, "div", text));
      el.attrs["role"] = "radio";
      el.attrs["aria-checked"] = "false";
      el.on("click", () => {
        clicked.push(text);
        el.setAttribute("aria-checked", "true");
        mutate();
      });
      return el;
    };
    const cEl = mkAria("C");
    const cppEl = mkAria("C++");
    const ref: FieldRef = {
      info: baseInfo("Preferred Language", "radio", ["C", "C++"]),
      els: [cEl as unknown as HTMLElement, cppEl as unknown as HTMLElement],
      widget: "aria-radio",
      manual: "",
    };

    const out = await fillRef(ref, makeMatch("preferred_language", ["C++"]));
    expect(out).toMatchObject({ filled: true, review: false });
    expect(clicked).toEqual(["C++"]);
    expect(cEl.getAttribute("aria-checked")).toBe("false");
    expect(cppEl.getAttribute("aria-checked")).toBe("true");

    // Inferred match on ARIA radio propagates review: true.
    const vetDoc = new FakeDoc();
    const vetOpts = ["I am not a protected veteran", "I identify as a protected veteran"];
    const vetEls = vetOpts.map(t => {
      const el = vetDoc.body.append(new FakeEl(vetDoc, "div", t));
      el.attrs["role"] = "radio";
      el.attrs["aria-checked"] = "false";
      el.on("click", () => { el.setAttribute("aria-checked", "true"); mutate(); });
      return el;
    });
    const vetRef: FieldRef = {
      info: baseInfo("Veteran Status", "radio", vetOpts),
      els: vetEls as unknown as HTMLElement[],
      widget: "aria-radio",
      manual: "",
    };
    const vetOut = await fillRef(vetRef, makeMatch("veteran", ["I am not a veteran"]));
    expect(vetOut).toMatchObject({ filled: true, review: true });
    expect(vetEls[0]!.getAttribute("aria-checked")).toBe("true");
  });

  test("multi-select combobox selects C, C++, and C# without filtering siblings or stalling, and rejects C chip as confirmation for C++", async () => {
    const mkChipCombo = (doc: FakeDoc, id: string, options: string[], ignoreLabels: ReadonlySet<string> = new Set(), initialChips: string[] = []) => {
      const control = doc.body.append(new FakeEl(doc, "div"));
      control.attrs["class"] = "select__control";
      const vc = control.append(new FakeEl(doc, "div"));
      vc.attrs["class"] = "select__value-container select__value-container--is-multi";
      const addChip = (label: string) => {
        const chip = vc.append(new FakeEl(doc, "div"));
        chip.attrs["class"] = "select__multi-value";
        const lbl = chip.append(new FakeEl(doc, "div", label));
        lbl.attrs["class"] = "select__multi-value__label";
      };
      for (const c of initialChips) addChip(c);
      const trigger = vc.append(new FakeInput(doc, () => {})) as FakeInput;
      trigger.attrs["role"] = "combobox";
      trigger.attrs["aria-controls"] = id;
      const list = doc.body.append(new FakeEl(doc, "div"));
      list.attrs["role"] = "listbox";
      list.attrs["aria-multiselectable"] = "true";
      doc.ids.set(id, list);
      const chosen = [...initialChips];
      const render = () => {
        list.children = [];
        for (const t of options) {
          const opt = list.append(new FakeEl(doc, "div", t));
          opt.attrs["role"] = "option";
          opt.on("click", () => {
            if (!ignoreLabels.has(t) && !chosen.includes(t)) {
              chosen.push(t);
              addChip(t);
            }
            list.children = [];
            mutate();
          });
        }
        mutate();
      };
      trigger.on("click", render);
      return {
        trigger,
        values: () => chosen.slice(),
        ref: (label: string): FieldRef => ({
          info: baseInfo(label, "select", [], { multi: true, value: chosen.slice() }),
          els: [trigger as unknown as HTMLElement],
          widget: "combobox",
          manual: "",
        }),
      };
    };

    const t0 = performance.now();
    const okCombo = mkChipCombo(new FakeDoc(), "skills-ok", ["C", "C++", "C#"]);
    const okOut = await fillRef(okCombo.ref("Skills"), makeMatch("skills", ["C", "C++", "C#"]));
    expect(okOut).toMatchObject({ filled: true, review: false });
    expect(okCombo.values()).toEqual(["C", "C++", "C#"]);
    // Must not stall for TYPED_SETTLE_MS (900ms+) per sibling.
    expect(performance.now() - t0).toBeLessThan(800);

    // Existing C chip must never confirm an ignored click on C++ (returns kept_not).
    const failCombo = mkChipCombo(new FakeDoc(), "skills-fail", ["C", "C++"], new Set(["C++"]), ["C"]);
    const failOut = await fillRef(failCombo.ref("Skills"), makeMatch("skills", ["C++"]), { overwrite: true });
    expect(failOut).toMatchObject({ filled: false, reason: "manual", code: "kept_not" });
    expect(failCombo.values()).toEqual(["C"]);
  });
});

describe("conditional single-control checkboxes across rounds", () => {
  test("runRounds + scanForm + fillAll fills all five conditional single-control variants revealed after round 1", async () => {
    installGlobals();
    try {
      const doc = new FDocument();
      const form = doc.el("form");
      doc.body.append(form);

      // Round 1 trigger text field: filling it reveals the conditional section.
      const triggerLbl = doc.el("label", { for: "country" }, "Country");
      const triggerInput = doc.el("input", { id: "country", name: "country", type: "text" }) as FInput;
      form.append(triggerLbl, triggerInput);

      // Round 1 unchecked single checkbox (unmatched): must not be re-attempted in Round 2.
      const r1Box = doc.el("input", { id: "r1-newsletter", name: "newsletter", type: "checkbox" }) as FInput;
      r1Box.addEventListener("click", () => { r1Box.checked = !r1Box.checked; });
      const r1Lbl = doc.el("label", { for: "r1-newsletter" }, "Subscribe to newsletter");
      form.append(r1Box, r1Lbl);

      // Conditional controls revealed only after Country is filled in Round 1.
      let revealed = false;
      let namedBox!: FInput;
      let unnamedBox!: FInput;
      let ariaCheckbox!: ReturnType<FDocument["el"]>;
      let ariaSwitch!: ReturnType<FDocument["el"]>;
      let pressedButton!: ReturnType<FDocument["el"]>;
      let precheckedBox!: FInput;

      const revealConditional = (): void => {
        if (revealed || triggerInput.value.trim() === "") return;
        revealed = true;
        const section = doc.el("div", { id: "conditional-section" });

        // 1. Named single native checkbox
        namedBox = doc.el("input", { id: "cond-named", name: "work_auth_ack", type: "checkbox" }) as FInput;
        namedBox.addEventListener("click", () => { namedBox.checked = !namedBox.checked; });
        section.append(namedBox, doc.el("label", { for: "cond-named" }, "Confirm work authorization"));

        // 2. Unnamed single native checkbox
        unnamedBox = doc.el("input", { id: "cond-unnamed", type: "checkbox" }) as FInput;
        unnamedBox.addEventListener("click", () => { unnamedBox.checked = !unnamedBox.checked; });
        section.append(unnamedBox, doc.el("label", { for: "cond-unnamed" }, "Accept privacy terms"));

        // 3. ARIA checkbox
        ariaCheckbox = doc.el("div", {
          id: "cond-aria-checkbox",
          role: "checkbox",
          "aria-checked": "false",
          "aria-label": "Agree to background check",
        });
        ariaCheckbox.addEventListener("click", () => {
          ariaCheckbox.setAttribute("aria-checked", ariaCheckbox.getAttribute("aria-checked") === "true" ? "false" : "true");
        });
        section.append(ariaCheckbox);

        // 4. ARIA switch
        ariaSwitch = doc.el("button", {
          id: "cond-aria-switch",
          type: "button",
          role: "switch",
          "aria-checked": "false",
          "aria-label": "Enable interview reminders",
        });
        ariaSwitch.addEventListener("click", () => {
          ariaSwitch.setAttribute("aria-checked", ariaSwitch.getAttribute("aria-checked") === "true" ? "false" : "true");
        });
        section.append(ariaSwitch);

        // 5. Single aria-pressed toggle button
        pressedButton = doc.el("button", {
          id: "cond-aria-pressed",
          type: "button",
          "aria-pressed": "false",
          "aria-label": "Open to relocation",
        }, "Open to relocation");
        pressedButton.addEventListener("click", () => {
          pressedButton.setAttribute("aria-pressed", pressedButton.getAttribute("aria-pressed") === "true" ? "false" : "true");
        });
        section.append(pressedButton);

        // Pre-checked conditional single checkbox: must be excluded from Round 2.
        precheckedBox = doc.el("input", { id: "cond-prechecked", name: "already_checked", type: "checkbox" }) as FInput;
        precheckedBox.checked = true;
        precheckedBox.addEventListener("click", () => { precheckedBox.checked = !precheckedBox.checked; });
        section.append(precheckedBox, doc.el("label", { for: "cond-prechecked" }, "Already confirmed consent"));

        form.append(section);
      };
      triggerInput.addEventListener("input", revealConditional);
      triggerInput.addEventListener("change", revealConditional);

      const bank = makeBank([
        { ...makeAnswer("country", ["United States"], ["Country"]), kind: "text" },
        { ...makeAnswer("confirm work authorization", ["Yes"], ["Confirm work authorization"]), kind: "checkbox" },
        { ...makeAnswer("accept privacy terms", ["Yes"], ["Accept privacy terms"]), kind: "checkbox" },
        { ...makeAnswer("agree to background check", ["Yes"], ["Agree to background check"]), kind: "checkbox" },
        { ...makeAnswer("enable interview reminders", ["Yes"], ["Enable interview reminders"]), kind: "checkbox" },
        { ...makeAnswer("open to relocation", ["Yes"], ["Open to relocation"]), kind: "checkbox" },
        { ...makeAnswer("already confirmed consent", ["No"], ["Already confirmed consent"]), kind: "checkbox" },
      ]);

      const roundLabels: string[][] = [];
      let clock = 0;
      const outcomes = await runRounds<FieldRef, FillOutcome>({
        scan: () => scanForm(doc as unknown as Document).refs,
        fill: async (refs, round) => {
          roundLabels.push(refs.map(r => r.info.label));
          return fillAll(refs, bank, "acme.example.com", { overwrite: round === 1 });
        },
        settle: async () => { clock += 250; },
        now: () => clock,
      });

      expect(roundLabels).toEqual([
        ["Country", "Subscribe to newsletter"],
        [
          "Confirm work authorization",
          "Accept privacy terms",
          "Agree to background check",
          "Enable interview reminders",
          "Open to relocation",
        ],
      ]);

      expect(namedBox.checked).toBe(true);
      expect(unnamedBox.checked).toBe(true);
      expect(ariaCheckbox.getAttribute("aria-checked")).toBe("true");
      expect(ariaSwitch.getAttribute("aria-checked")).toBe("true");
      expect(pressedButton.getAttribute("aria-pressed")).toBe("true");
      expect(precheckedBox.checked).toBe(true);
      expect(r1Box.checked).toBe(false);

      const filledLabels = outcomes.filter(o => o.filled).map(o => o.label);
      expect(filledLabels).toEqual([
        "Country",
        "Confirm work authorization",
        "Accept privacy terms",
        "Agree to background check",
        "Enable interview reminders",
        "Open to relocation",
      ]);
    } finally {
      restoreGlobals();
    }
  });
});

