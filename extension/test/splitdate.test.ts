import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, Match } from "../src/types";
import { type FieldRef, readRefValue, scanForm } from "../src/extract";
import { KEPT_NOT, beginFill, fillRef, newPromptBudget, undoFill } from "../src/fill";
import { runRounds, untriedRefs } from "../src/rounds";
import { datePartKept, findDateSelectOption } from "../src/splitdate";
import { FDocument, FElement, FEvent, FInput } from "./wddom";

class FSelect extends FElement {
  options: Array<{ text: string; value: string; selected: boolean; disabled?: boolean }> = [];
  multiple = false;
  private v = "";
  constructor(doc: FDocument) { super(doc, "select"); }
  get value(): string { return this.v; }
  set value(x: string) {
    this.v = String(x);
    let hit = false;
    for (const o of this.options) {
      const on = !hit && o.value === this.v;
      o.selected = on;
      if (on) hit = true;
    }
  }
  get selectedIndex(): number { return this.options.findIndex(o => o.selected); }
  get selectedOptions(): Array<{ text: string; value: string; selected: boolean }> { return this.options.filter(o => o.selected); }
  addOpt(text: string, value = text, disabled = false): void {
    this.options.push({ text, value, selected: false, disabled });
  }
}

const savedGlobals: Record<string, unknown> = {};
beforeAll(() => {
  savedGlobals["Node"] = (globalThis as Record<string, unknown>)["Node"];
  savedGlobals["NodeFilter"] = (globalThis as Record<string, unknown>)["NodeFilter"];
  savedGlobals["MutationObserver"] = (globalThis as Record<string, unknown>)["MutationObserver"];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2, FILTER_SKIP: 3 },
    MutationObserver: class { observe(): void {} disconnect(): void {} },
  });
});
afterAll(() => { Object.assign(globalThis, savedGlobals); });

const makeAnswer = (key: string, value: string[]): Answer => ({
  key, labels: [], kind: "date", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0,
  updatedAt: "2026-01-01T00:00:00Z", review: false,
});
const makeMatch = (key: string, value: string[]): Match => ({
  answer: makeAnswer(key, value), via: "label", score: 0.95, value, review: false,
});

interface ComboOpts {
  initial?: string;
  clearButton?: boolean;
  clearOnBackspace?: boolean;
  placeholderOption?: string;
  openDelayMs?: number;
}

/** Build a React-Select style combobox with configurable clear mechanisms and dynamic options. */
function makeCombo(doc: FDocument, id: string, ariaLabel: string, initialOptions: string[], opts: ComboOpts = {}) {
  const control = doc.el("div", { class: "select__control" });
  const valueContainer = doc.el("div", { class: "select__value-container" });
  const single = doc.el("div", { class: "select__single-value" }, opts.initial ?? "");
  const input = doc.el("input", {
    id, role: "combobox", "aria-label": ariaLabel, "aria-expanded": "false", "aria-controls": `${id}-list`,
  }) as FInput;
  valueContainer.append(single, input);
  control.append(valueContainer);

  if (opts.clearButton) {
    const indicators = doc.el("div", { class: "select__indicators" });
    const clearBtn = doc.el("button", { type: "button", class: "select__clear-indicator", "aria-label": "Clear" }, "×");
    clearBtn.addEventListener("click", () => {
      single.textContent = "";
      input.value = "";
    });
    indicators.append(clearBtn);
    control.append(indicators);
  }

  const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
  let optionEls: FElement[] = [];

  const setOptions = (labels: string[]): void => {
    list.children.length = 0;
    optionEls = [];
    const all = opts.placeholderOption !== undefined ? [opts.placeholderOption, ...labels] : labels;
    for (const label of all) {
      const opt = doc.el("div", { role: "option" }, label);
      opt.css.display = "none";
      opt.addEventListener("click", () => {
        single.textContent = label === opts.placeholderOption ? "" : label;
        input.setAttribute("aria-expanded", "false");
        for (const o of optionEls) o.css.display = "none";
      });
      optionEls.push(opt);
      list.append(opt);
    }
  };
  setOptions(initialOptions);

  const showOptions = (): void => {
    input.setAttribute("aria-expanded", "true");
    for (const o of optionEls) o.css.display = "block";
  };
  input.addEventListener("click", () => {
    if (opts.openDelayMs) setTimeout(showOptions, opts.openDelayMs);
    else showOptions();
  });
  input.addEventListener("keydown", e => {
    if (e.key === "Escape") {
      input.setAttribute("aria-expanded", "false");
      for (const o of optionEls) o.css.display = "none";
    } else if (e.key === "Backspace" && opts.clearOnBackspace) {
      single.textContent = "";
      input.value = "";
    }
  });
  return { control, single, input, list, setOptions };
}

describe("strict numeric and monthIndex verification (NativeInputAdapter)", () => {
  test("datePartKept rejects corrupted or non-matching values without textKept short-circuit", () => {
    const mo = datePartKept("month");
    expect(mo("03", "03")).toBe(true);
    expect(mo("3", "03")).toBe(true);
    expect(mo("March", "03")).toBe(true);
    expect(mo("Mar", "03")).toBe(true);
    expect(mo("NaN", "03")).toBe(false);
    expect(mo("MM", "03")).toBe(false);
    expect(mo("01", "03")).toBe(false);
    expect(mo("13", "03")).toBe(false);
    expect(mo("", "03")).toBe(false);

    const dy = datePartKept("day");
    expect(dy("05", "05")).toBe(true);
    expect(dy("5", "05")).toBe(true);
    expect(dy("DD", "05")).toBe(false);
    expect(dy("15", "05")).toBe(false);
    expect(dy("NaN", "05")).toBe(false);

    const yr = datePartKept("year");
    expect(yr("2022", "2022")).toBe(true);
    expect(yr("2021", "2022")).toBe(false);
    expect(yr("YYYY", "2022")).toBe(false);
    expect(yr("2022-03", "2022")).toBe(false);
  });

  test("rejects silent corrupt fill when page mutates month input to 'NaN' or wrong month, and rolls back", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "corrupt-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "corrupt-y", type: "text", "aria-label": "Year" }) as FInput;
    // Page corrupts written month "03" into "NaN" (non-empty and !== before "", which textKept previously accepted)
    mo.addEventListener("input", () => {
      if (mo.value === "03") queueMicrotask(() => { mo.value = "NaN"; });
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("accepts valid numeric/month reformatting (e.g. '03' -> '3' or 'March')", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "fmt-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "fmt-y", type: "text", "aria-label": "Year" }) as FInput;
    mo.addEventListener("change", () => {
      if (mo.value === "03") mo.value = "March";
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(true);
    expect(mo.value).toBe("March");
    expect(yr.value).toBe("2022");
  });
});

describe("two-pass native <select> matching (NativeSelectAdapter)", () => {
  test("prefers visible o.text over 0-indexed or shifted o.value entries", async () => {
    const doc = new FDocument();
    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    // 0-indexed month values: January=0, February=1, March=2
    mo.addOpt("Select", "");
    mo.addOpt("January", "0");
    mo.addOpt("February", "1");
    mo.addOpt("March", "2");

    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2022", "2022");
    doc.body.append(mo, yr);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    // Want January ("01"): must select text "January" (value "0"), NOT text "February" (value "1")
    const out1 = await fillRef(ref, makeMatch("start date", ["2022-01"]), { overwrite: true });
    expect(out1.filled).toBe(true);
    expect(mo.value).toBe("0");
    expect(mo.options[mo.selectedIndex]?.text).toBe("January");

    // Want February ("02"): must select text "February" (value "1"), NOT text "March" (value "2")
    const out2 = await fillRef(ref, makeMatch("start date", ["2022-02"]), { overwrite: true });
    expect(out2.filled).toBe(true);
    expect(mo.value).toBe("1");
    expect(mo.options[mo.selectedIndex]?.text).toBe("February");

    // Shifted 1-based values with placeholder: Select=1, January=2, February=3 -> want "01" must select January (value "2")
    const shifted = [
      { text: "Select", value: "1", disabled: false },
      { text: "January", value: "2", disabled: false },
      { text: "February", value: "3", disabled: false },
    ] as unknown as HTMLOptionElement[];
    expect(findDateSelectOption(shifted, "month", "01")?.value).toBe("2");
  });

  test("falls back to non-conflicting o.value for localized labels, but rejects conflicting o.text", () => {
    const localized = [
      { text: "Sélectionner", value: "", disabled: false },
      { text: "Janvier", value: "01", disabled: false },
      { text: "Mars", value: "03", disabled: false },
    ] as unknown as HTMLOptionElement[];
    expect(findDateSelectOption(localized, "month", "03")?.value).toBe("03");

    // Conflicting text: value="2" has visible text "January" (month 1 != 2) -> must NOT match month "02"
    const conflictingMonth = [
      { text: "January", value: "2", disabled: false },
    ] as unknown as HTMLOptionElement[];
    expect(findDateSelectOption(conflictingMonth, "month", "02")).toBeNull();

    // Conflicting day text: value="5" has visible text "4" -> must NOT match day "05"
    const conflictingDay = [
      { text: "4", value: "5", disabled: false },
    ] as unknown as HTMLOptionElement[];
    expect(findDateSelectOption(conflictingDay, "day", "05")).toBeNull();

    // Conflicting year text: value="2022" has visible text "2021" -> must NOT match year "2022"
    const conflictingYear = [
      { text: "2021", value: "2022", disabled: false },
    ] as unknown as HTMLOptionElement[];
    expect(findDateSelectOption(conflictingYear, "year", "2022")).toBeNull();
  });
});

describe("post-Escape settle and re-verification (DialogInputAdapter & fillOne)", () => {
  test("single editable dialog text input reports KEPT_NOT when Escape reverts value asynchronously", async () => {
    const doc = new FDocument();
    const wrap = doc.el("div", {});
    const lbl = doc.el("label", { for: "esc-rev" }, "Available Start Date");
    const inp = doc.el("input", { id: "esc-rev", type: "text", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    inp.addEventListener("input", () => { inp.setAttribute("aria-expanded", "true"); });
    inp.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        inp.setAttribute("aria-expanded", "false");
        // Async revert triggered by Escape handler
        queueMicrotask(() => { inp.value = ""; });
      }
    });
    wrap.append(lbl, inp);
    doc.body.append(wrap);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("available start date", ["2026-06-01"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    expect(inp.value).toBe("");
  });

  test("single editable dialog date input reports KEPT_NOT when Escape clears value", async () => {
    const doc = new FDocument();
    const wrap = doc.el("div", {});
    const lbl = doc.el("label", { for: "esc-date" }, "Start Date");
    const inp = doc.el("input", { id: "esc-date", type: "date", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    inp.addEventListener("input", () => { inp.setAttribute("aria-expanded", "true"); });
    inp.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        inp.setAttribute("aria-expanded", "false");
        inp.value = "";
      }
    });
    wrap.append(lbl, inp);
    doc.body.append(wrap);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2026-06-01"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
  });

  test("split-date dialog input catches post-Escape revert and rolls back earlier parts", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "dlg-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "dlg-y", type: "text", "aria-label": "Year", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    yr.addEventListener("input", () => {
      if (yr.value !== "") yr.setAttribute("aria-expanded", "true");
    });
    yr.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        yr.setAttribute("aria-expanded", "false");
        queueMicrotask(() => { yr.value = ""; });
      }
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.widget).toBe("split-date");

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    // Month rolled back cleanly
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });
});

describe("combobox split-date transactional rollback and Undo (ComboboxPartAdapter)", () => {
  test("rolls back Month combobox via clear indicator when Year combobox fails", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "cb-clr-m", "Month", ["March", "April"], { clearButton: true });
    const yr = makeCombo(doc, "cb-clr-y", "Year", ["2020", "2021"], { clearButton: true }); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(mo.single.textContent).toBe("");
    expect(yr.single.textContent).toBe("");
    expect(readRefValue(ref)).toEqual([]);
  });

  test("rolls back Month combobox via Backspace when Year combobox fails", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "cb-bs-m", "Month", ["March", "April"], { clearOnBackspace: true });
    const yr = makeCombo(doc, "cb-bs-y", "Year", ["2020", "2021"], { clearOnBackspace: true });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(mo.single.textContent).toBe("");
    expect(readRefValue(ref)).toEqual([]);
  });

  test("rolls back Month combobox via placeholder option when Year fails", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "cb-ph-m", "Month", ["March", "April"], { placeholderOption: "Select..." });
    const yr = makeCombo(doc, "cb-ph-y", "Year", ["2020", "2021"], { placeholderOption: "Select..." });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(mo.single.textContent).toBe("");
    expect(readRefValue(ref)).toEqual([]);
  });

  test("re-selects previous combobox value on overwrite failure", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "cb-ow-m", "Month", ["January", "March"], { initial: "January" });
    const yr = makeCombo(doc, "cb-ow-y", "Year", ["2020", "2021"], { initial: "2021" }); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]), { overwrite: true });
    expect(out.filled).toBe(false);
    expect(mo.single.textContent).toBe("January");
    expect(yr.single.textContent).toBe("2021");
    expect(readRefValue(ref)).toEqual(["2021-01"]);
  });

  test("undoFill restores filled combobox split date back to empty and back to prior value", async () => {
    // 1. Empty -> filled -> Undo restores to empty
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "undo-m", "Month", ["January", "March"], { clearButton: true });
    const yr = makeCombo(doc, "undo-y", "Year", ["2021", "2022"], { clearButton: true });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    beginFill();
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(true);
    expect(readRefValue(ref)).toEqual(["2022-03"]);

    const undo1 = await undoFill();
    expect(undo1.restored).toBe(1);
    expect(undo1.manual).toBe(0);
    expect(mo.single.textContent).toBe("");
    expect(yr.single.textContent).toBe("");
    expect(readRefValue(ref)).toEqual([]);

    // 2. Pre-filled -> overwritten -> Undo re-selects original values
    mo.single.textContent = "January";
    yr.single.textContent = "2021";
    beginFill();
    const out2 = await fillRef(ref, makeMatch("start date", ["2022-03"]), { overwrite: true });
    expect(out2.filled).toBe(true);
    expect(readRefValue(ref)).toEqual(["2022-03"]);

    const undo2 = await undoFill();
    expect(undo2.restored).toBe(1);
    expect(undo2.manual).toBe(0);
    expect(mo.single.textContent).toBe("January");
    expect(yr.single.textContent).toBe("2021");
    expect(readRefValue(ref)).toEqual(["2021-01"]);
  });

  test("combobox rollback respects Typing.budget when expired", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeCombo(doc, "cb-bud-m", "Month", ["January", "March"], { initial: "January" });
    const yr = makeCombo(doc, "cb-bud-y", "Year", ["2020", "2021"], { initial: "2021", openDelayMs: 5000 });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const budget = newPromptBudget(Date.now() - 1);
    const t0 = Date.now();
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]), { overwrite: true, promptBudget: budget });
    expect(out.filled).toBe(false);
    expect(budget.cut).toBe(true);
    // Bounded: completes well under the 5000ms popup delay
    expect(Date.now() - t0).toBeLessThan(2000);
  });
});

describe("retryable combobox failures and runRounds integration", () => {
  test("list_empty and no_option_matched return retryable: true, while search_slow does not", async () => {
    // Case 1: list_empty
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = makeCombo(doc, "re-emp-m", "Month", ["March"], { clearButton: true });
      const yr = makeCombo(doc, "re-emp-y", "Year", [], { clearButton: true }); // empty list
      row.append(mo.control, yr.control);
      doc.body.append(row, mo.list, yr.list);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.code).toBe("list_empty");
      expect(out.retryable).toBe(true);
      expect(mo.single.textContent).toBe("");
    }

    // Case 2: no_option_matched
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = makeCombo(doc, "re-nom-m", "Month", ["March"], { clearButton: true });
      const yr = makeCombo(doc, "re-nom-y", "Year", ["2020", "2021"], { clearButton: true });
      row.append(mo.control, yr.control);
      doc.body.append(row, mo.list, yr.list);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.code).toBe("no_option_matched");
      expect(out.retryable).toBe(true);
      expect(mo.single.textContent).toBe("");
    }

    // Case 3: search_slow (budget expired) is NOT retryable
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = makeCombo(doc, "re-slow-m", "Month", ["March"], { openDelayMs: 5000 });
      const yr = makeCombo(doc, "re-slow-y", "Year", ["2022"], { openDelayMs: 5000 });
      row.append(mo.control, yr.control);
      doc.body.append(row, mo.list, yr.list);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const budget = newPromptBudget(Date.now() - 1);
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]), { promptBudget: budget });
      expect(out.filled).toBe(false);
      expect(out.code).toBe("search_slow");
      expect(out.retryable).toBeUndefined();
    }
  });

  test("runRounds retries a split-date combobox whose Year list loads in round 2 and fills cleanly", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const trigger = doc.el("input", { id: "country", type: "text", "aria-label": "Country" }) as FInput;
    const mo = makeCombo(doc, "rr-m", "Month", ["March"], { clearButton: true });
    const yr = makeCombo(doc, "rr-y", "Year", [], { clearButton: true }); // loads after round 1
    row.append(mo.control, yr.control);
    doc.body.append(trigger, row, mo.list, yr.list);

    let now = 0;
    const roundsSeen: number[] = [];
    const outcomes = await runRounds({
      scan: () => scanForm(doc as unknown as Document).refs,
      fill: async (refs, round) => {
        roundsSeen.push(round);
        const res = [];
        for (const r of refs) {
          if (r.widget === "split-date") {
            res.push(await fillRef(r, makeMatch("start date", ["2022-03"])));
          } else {
            res.push(await fillRef(r, makeMatch("country", ["United States"])));
          }
        }
        return res;
      },
      settle: async () => {
        now += 50;
        // Dependent Year list finishes loading during settle after round 1
        yr.setOptions(["2021", "2022", "2023"]);
      },
      now: () => now,
    });

    expect(roundsSeen).toEqual([1, 2]);
    expect(mo.single.textContent).toBe("March");
    expect(yr.single.textContent).toBe("2022");
    expect(outcomes.some(o => o.label === "Start Date" && o.filled === false && o.retryable === true)).toBe(true);
    expect(outcomes.some(o => o.label === "Start Date" && o.filled === true)).toBe(true);
    // Confirm field is no longer untried once filled
    const remaining = untriedRefs(new WeakSet(), scanForm(doc as unknown as Document).refs);
    expect(remaining.length).toBe(0);
  });
});
