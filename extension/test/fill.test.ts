// Cascading dropdowns, live native <select> option refresh, gated Round 2 retries,
// and two-phase search-box memo promotion. Fake DOM (fakedom.ts); all data is synthetic.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { type FillOutcome, TYPE_TO_SEARCH, fillAll } from "../src/fill";
import { hasParentFillInPass, runRounds, summarizeFilledParents } from "../src/rounds";
import { createSearchMemo } from "../src/searchmemo";
import { type Answer, type Bank, type FieldInfo, type Match, emptyBank } from "../src/types";
import { FakeDoc, FakeEl, FakeInput, mutate } from "./fakedom";

const saved: Record<string, unknown> = {};
beforeAll(() => {
  for (const k of ["Node", "NodeFilter"]) saved[k] = (globalThis as Record<string, unknown>)[k];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

interface FakeOption { value: string; text: string; selected: boolean }

class FakeSelect extends FakeEl {
  options: FakeOption[] = [];
  multiple = false;
  selectedIndex = -1;
  private v = "";
  constructor(doc: FakeDoc, initial: Array<{ value: string; text: string }> = []) {
    super(doc, "select");
    this.setOptions(initial);
  }
  setOptions(list: Array<{ value: string; text: string }>): void {
    this.options = list.map(o => ({ value: o.value, text: o.text, selected: false }));
    this.v = this.options[0]?.value ?? "";
    this.selectedIndex = this.options.length > 0 ? 0 : -1;
  }
  get value(): string { return this.v; }
  set value(next: string) {
    const idx = this.options.findIndex(o => o.value === next);
    if (idx >= 0) {
      this.v = next;
      this.selectedIndex = idx;
      this.options.forEach((o, i) => { o.selected = i === idx; });
    }
  }
  get selectedOptions(): FakeOption[] { return this.options.filter(o => o.selected); }
}

const info = (label: string, over: Partial<FieldInfo> = {}): FieldInfo => ({
  kind: "select", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over,
});

const answer = (key: string, value: string, kind: FieldInfo["kind"] = "select"): Answer => ({
  key, labels: [key], kind, value: [value], sensitivity: "standard", signatures: [], uses: 2, fills: 0,
  updatedAt: "2026-12-01T00:00:00Z", review: false,
});

function bankWith(entries: Array<[string, string]>): Bank {
  const b = emptyBank();
  for (const [k, v] of entries) b.answers[k] = answer(k, v);
  return b;
}

function selectRef(el: FakeSelect, label: string, name = ""): FieldRef {
  return {
    info: info(label, {
      name,
      options: el.options.map(o => o.text),
      value: el.value !== "" && el.selectedIndex >= 0 ? [el.options[el.selectedIndex]!.text] : [],
    }),
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
  };
}

function comboWidget(doc: FakeDoc, parent: FakeEl, id: string, label: string, name: string, getOptions: () => string[], onChoose?: () => void) {
  const trigger = parent.append(new FakeInput(doc, () => {})) as FakeInput;
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = id;
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set(id, list);
  const seen = { clicks: 0 };
  trigger.on("click", () => {
    seen.clicks++;
    list.children = [];
    for (const t of getOptions()) {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      opt.on("click", () => { trigger.value = t; list.children = []; onChoose?.(); mutate(); });
    }
    mutate();
  });
  const scan = (): FieldRef => ({
    info: info(label, { name, value: trigger.value ? [trigger.value] : [] }),
    els: [trigger as unknown as HTMLElement],
    widget: "combobox",
    manual: "",
  });
  return { trigger, seen, scan };
}

describe("synchronous Country-to-State <select> cascade", () => {
  test("fills both Country and State in Round 1 via placeOrder and live <select> option refresh, even when opts.matches carries null for State", async () => {
    const doc = new FakeDoc();
    const stateEl = doc.body.append(new FakeSelect(doc, [{ value: "", text: "Select state" }])) as FakeSelect;
    const countryEl = doc.body.append(new FakeSelect(doc, [
      { value: "", text: "Select country" },
      { value: "US", text: "United States" },
      { value: "CA", text: "Canada" },
    ])) as FakeSelect;
    // Selecting Country synchronously populates State options in the same tick.
    countryEl.on("change", () => {
      if (countryEl.value === "US") {
        stateEl.setOptions([
          { value: "", text: "Select state" },
          { value: "CA", text: "California" },
          { value: "TX", text: "Texas" },
        ]);
      }
    });

    const bank = bankWith([["country", "United States"], ["state", "Texas"]]);
    // State appears before Country in DOM order; pre-fill settled map cached null for placeholder-only State.
    const stateRef = selectRef(stateEl, "State", "state");
    const countryRef = selectRef(countryEl, "Country", "country");
    const countryMatch: Match = { answer: bank.answers.country!, via: "label", score: 1, value: ["United States"], review: false };
    const carried = new Map<FieldRef, Match | null>([[stateRef, null], [countryRef, countryMatch]]);

    const out = await fillAll([stateRef, countryRef], bank, "jobs.example.test", { matches: carried });
    expect(out.map(o => [o.label, o.filled])).toEqual([["State", true], ["Country", true]]);
    expect(countryEl.value).toBe("US");
    expect(stateEl.value).toBe("TX");
    expect(stateRef.info.options).toEqual(["Select state", "California", "Texas"]);
  });
});

describe("asynchronous <select> cascade across rounds", () => {
  test("State whose options load during settle is re-admitted by option-fingerprint change and fills in Round 2", async () => {
    const doc = new FakeDoc();
    const countryEl = doc.body.append(new FakeSelect(doc, [
      { value: "", text: "Select country" },
      { value: "US", text: "United States" },
    ])) as FakeSelect;
    const stateEl = doc.body.append(new FakeSelect(doc, [{ value: "", text: "Select state" }])) as FakeSelect;
    const bank = bankWith([["country", "United States"], ["state", "Texas"]]);

    const roundsSeen: string[][] = [];
    let clock = 0;
    const scan = (): FieldRef[] => [selectRef(countryEl, "Country", "country"), selectRef(stateEl, "State", "state")];
    const outcomes = await runRounds<FieldRef, FillOutcome>({
      scan,
      fill: async (refs, round) => {
        roundsSeen.push(refs.map(r => r.info.label));
        // Round 1 carries null for placeholder-only State, as content.ts settled does.
        const matches = round === 1
          ? new Map<FieldRef, Match | null>([
              [refs[0]!, { answer: bank.answers.country!, via: "label", score: 1, value: ["United States"], review: false }],
              [refs[1]!, null],
            ])
          : undefined;
        return fillAll(refs, bank, "jobs.example.test", matches ? { matches } : {});
      },
      settle: async () => {
        clock += 250;
        // Options arrive asynchronously during settle after Country was selected.
        if (countryEl.value === "US" && stateEl.options.length === 1) {
          stateEl.setOptions([
            { value: "", text: "Select state" },
            { value: "TX", text: "Texas" },
          ]);
        }
      },
      now: () => clock,
    });

    expect(roundsSeen).toEqual([["Country", "State"], ["State"]]);
    expect(countryEl.value).toBe("US");
    expect(stateEl.value).toBe("TX");
    expect(outcomes.filter(o => o.filled).map(o => o.label)).toEqual(["Country", "State"]);
  });
});

describe("dependent combobox retry and two-phase SearchMemo", () => {
  test("dependent State combobox retries in Round 2 without poisoning SearchMemo, while an unrelated static search box in another section is not re-probed", async () => {
    const doc = new FakeDoc();
    const addrSection = doc.body.append(new FakeEl(doc, "fieldset"));
    const otherSection = doc.body.append(new FakeEl(doc, "fieldset"));
    let stateReady = false;
    const country = comboWidget(doc, addrSection, "lb-country", "Country", "country", () => ["United States", "Canada"]);
    const state = comboWidget(doc, addrSection, "lb-state", "State", "state", () => (stateReady ? ["California", "Texas"] : []));
    const staticSearch = comboWidget(doc, otherSection, "lb-office", "Preferred office", "office", () => []);

    const bank = bankWith([
      ["country", "United States"],
      ["state", "Texas"],
      ["preferred office", "Austin"],
    ]);
    const memo = createSearchMemo();
    const pendingEmpty = new Map<Element, FieldRef>();
    const roundsSeen: string[][] = [];
    let clock = 0;

    await runRounds<FieldRef, FillOutcome>({
      scan: () => [country.scan(), state.scan(), staticSearch.scan()],
      fill: async refs => {
        roundsSeen.push(refs.map(r => r.info.label));
        const out = await fillAll(refs, bank, "boards.example", {
          searchBoxes: memo,
          onEmptySearchBox: ref => { if (ref.els[0]) pendingEmpty.set(ref.els[0], ref); },
        });
        if (pendingEmpty.size > 0) {
          const summary = summarizeFilledParents(refs, out);
          for (let i = 0; i < refs.length; i++) {
            const el = refs[i]!.els[0];
            if (!el || !pendingEmpty.has(el)) continue;
            if (out[i]?.filled || hasParentFillInPass(refs[i]!, i, summary)) pendingEmpty.delete(el);
          }
        }
        return out;
      },
      settle: async () => {
        clock += 250;
        if (country.trigger.value === "United States") stateReady = true;
      },
      now: () => clock,
    });
    for (const ref of pendingEmpty.values()) await memo.add("boards.example", ref.info);

    // Round 2 retries only State, NOT Preferred office.
    expect(roundsSeen).toEqual([["Country", "State", "Preferred office"], ["State"]]);
    expect(country.trigger.value).toBe("United States");
    expect(state.trigger.value).toBe("Texas");
    expect(staticSearch.seen.clicks).toBe(1);
    // Neither State (filled + parent filled) nor Preferred office (only 1 provisional strike) is blocked yet.
    expect(await memo.has("boards.example", state.scan().info)).toBe(false);
    expect(await memo.has("boards.example", staticSearch.scan().info)).toBe(false);
  });

  test("combobox opening empty while a parent field fills is never promoted to blocked status, and filling clears any prior strike", async () => {
    const doc = new FakeDoc();
    const bank = bankWith([["country", "United States"], ["state", "Texas"]]);
    const memo = createSearchMemo();

    // Run 1 and Run 2: Country fills while State opens empty -> zero strikes recorded for State.
    for (let run = 0; run < 2; run++) {
      const country = comboWidget(doc, doc.body, `lb-c-${run}`, "Country", "country", () => ["United States"]);
      const state = comboWidget(doc, doc.body, `lb-s-${run}`, "State", "state", () => []);
      const out = await fillAll([country.scan(), state.scan()], bank, "boards.example", { searchBoxes: memo });
      expect(out[0]?.filled).toBe(true);
      expect(out[1]).toMatchObject({ filled: false, reason: "manual", detail: TYPE_TO_SEARCH, code: "list_empty" });
    }
    expect(await memo.has("boards.example", { name: "state", automationId: "" })).toBe(false);

    // Give State 1 standalone provisional strike, then let it fill -> strike is cleared.
    await memo.add("boards.example", { name: "state", automationId: "" });
    const stateWorking = comboWidget(doc, doc.body, "lb-s-ok", "State", "state", () => ["Texas"]);
    const [filled] = await fillAll([stateWorking.scan()], bank, "boards.example", { searchBoxes: memo });
    expect(filled?.filled).toBe(true);
    // One subsequent empty probe should still only be strike 1 (not blocked).
    await memo.add("boards.example", { name: "state", automationId: "" });
    expect(await memo.has("boards.example", { name: "state", automationId: "" })).toBe(false);
  });
});
