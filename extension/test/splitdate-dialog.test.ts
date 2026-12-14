import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, Match } from "../src/types";
import { type FieldRef, onPutBack, readRefValue, scanForm } from "../src/extract";
import { KEPT_NOT, beginFill, fillRef, newPromptBudget, undoFill } from "../src/fill";
import { runRounds } from "../src/rounds";
import { FDocument, FElement, FEvent, FInput } from "./wddom";

// Synthetic tests for combobox split dates, editable dialog/grid inputs, and verified non-Workday split-date writes.

class FSelect extends FElement {
  options: Array<{ text: string; value: string; selected: boolean }> = [];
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
  addOpt(text: string, value = text): void { this.options.push({ text, value, selected: false }); }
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
const makeMatch = (key: string, value: string[]): Match => ({ answer: makeAnswer(key, value), via: "label", score: 0.95, value, review: false });

/** Build a React-Select style combobox whose listbox opens on click and updates .select__single-value on option click. */
function reactSelect(doc: FDocument, id: string, ariaLabel: string, options: string[], opts: { initial?: string; openDelayMs?: number } = {}) {
  const control = doc.el("div", { class: "select__control" });
  const single = doc.el("div", { class: "select__single-value" }, opts.initial ?? "");
  const input = doc.el("input", {
    id, role: "combobox", "aria-label": ariaLabel, "aria-expanded": "false", "aria-controls": `${id}-list`,
  }) as FInput;
  control.append(single, input);

  const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
  const optionEls: FElement[] = [];
  for (const label of options) {
    const opt = doc.el("div", { role: "option" }, label);
    opt.css.display = "none";
    opt.addEventListener("click", () => {
      single.textContent = label;
      input.setAttribute("aria-expanded", "false");
      for (const o of optionEls) o.css.display = "none";
    });
    optionEls.push(opt);
    list.append(opt);
  }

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
    }
  });
  return { control, single, input, list };
}

describe("combobox split dates", () => {
  test("merges adjacent React-Select Month and Year comboboxes, reads ISO via readRefValue, fills via driveCombo, and restoreFor returns null", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "start-month", "Month", ["January", "February", "March", "April"]);
    const yr = reactSelect(doc, "start-year", "Year", ["2021", "2022", "2023"]);
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.widget).toBe("split-date");
    expect(ref.info.kind).toBe("date");
    expect(ref.info.label).toBe("Start Date");
    expect(ref.parts).toEqual(["month", "year"]);
    expect(ref.info.value).toEqual([]);
    expect(readRefValue(ref)).toEqual([]);

    beginFill();
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(true);
    expect(mo.single.textContent).toBe("March");
    expect(yr.single.textContent).toBe("2022");
    expect(readRefValue(ref)).toEqual(["2022-03"]);

    // Subsequent fill without overwrite sees hasValue === true via readWidgetValue
    const again = await fillRef(ref, makeMatch("start date", ["2023-01"]));
    expect(again.filled).toBe(false);
    expect(again.reason).toBe("has_value");

    // restoreFor returns null for split dates with combobox parts -> undo reports manual, not restored
    const undo = await undoFill();
    expect(undo.restored).toBe(0);
    expect(undo.manual).toBe(1);
  });

  test("supports button[aria-haspopup=listbox] Month/Day/Year combobox split dates", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));
    const mkBtn = (id: string, label: string, opts: string[]) => {
      const btn = doc.el("button", { id, type: "button", "aria-haspopup": "listbox", "aria-label": label, "aria-expanded": "false", "aria-controls": `${id}-list` }, "Select...");
      const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
      const optEls = opts.map(t => {
        const o = doc.el("div", { role: "option" }, t);
        o.box = { x: 0, y: 0, w: 0, h: 0 };
        o.addEventListener("click", () => {
          btn.textContent = t;
          btn.setAttribute("aria-expanded", "false");
          for (const x of optEls) x.box = { x: 0, y: 0, w: 0, h: 0 };
        });
        list.append(o);
        return o;
      });
      btn.addEventListener("click", () => {
        btn.setAttribute("aria-expanded", "true");
        for (const x of optEls) x.box = { x: 0, y: 0, w: 100, h: 24 };
      });
      return { btn, list };
    };
    const mo = mkBtn("grad-m", "Month", ["May", "June"]);
    const dy = mkBtn("grad-d", "Day", ["5", "15", "25"]);
    const yr = mkBtn("grad-y", "Year", ["2024", "2025"]);
    row.append(mo.btn, dy.btn, yr.btn);
    doc.body.append(row, mo.list, dy.list, yr.list);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.widget).toBe("split-date");
    expect(ref.parts).toEqual(["month", "day", "year"]);

    const out = await fillRef(ref, makeMatch("graduation date", ["2024-05-05"]));
    expect(out.filled).toBe(true);
    expect(readRefValue(ref)).toEqual(["2024-05-05"]);
  });

  test("combobox split date respects Typing.budget when popup is slow", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "End Date"));
    // Neither combobox opens in time; budget is already expired so re-open wait is skipped immediately
    const mo = reactSelect(doc, "slow-m", "Month", ["March"], { openDelayMs: 5000 });
    const yr = reactSelect(doc, "slow-y", "Year", ["2022"], { openDelayMs: 5000 });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const budget = newPromptBudget(Date.now() - 1);
    const out = await fillRef(ref, makeMatch("end date", ["2022-03"]), { promptBudget: budget });
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(budget.cut).toBe(true);
  });

  test("Workday prompt inputs never merge into split-date fields", () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mkPrompt = (id: string, label: string) => {
      const box = doc.el("div", { "data-uxi-widget-type": "multiselect" });
      const inp = doc.el("input", { id, "data-uxi-widget-type": "selectinput", "aria-label": label });
      box.append(inp);
      return box;
    };
    row.append(mkPrompt("wd-m", "Month"), mkPrompt("wd-y", "Year"));
    doc.body.append(row);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(2);
    expect(refs.every(r => r.widget === "combobox")).toBe(true);
    expect(refs.some(r => r.widget === "split-date")).toBe(false);
  });

  test("combobox split date where Month succeeds and Year fails never returns ok", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "fail-m", "Month", ["March", "April"]);
    const yr = reactSelect(doc, "fail-y", "Year", ["2020", "2021"]); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
  });
});

describe("editable dialog and grid inputs", () => {
  test("editable <input aria-haspopup=dialog|grid> extracts with manual:'', fills via writeKept, and sends Escape if dialog opens", async () => {
    for (const hp of ["dialog", "grid"] as const) {
      const doc = new FDocument();
      const wrap = doc.el("div", {});
      const lbl = doc.el("label", { for: "cal-1" }, "Available Start Date");
      const inp = doc.el("input", { id: "cal-1", type: "text", "aria-haspopup": hp, "aria-expanded": "false" }) as FInput;
      const popup = doc.el("div", { role: hp });
      popup.box = { x: 0, y: 0, w: 0, h: 0 };
      let escaped = false;
      inp.addEventListener("input", () => {
        inp.setAttribute("aria-expanded", "true");
        popup.box = { x: 0, y: 0, w: 200, h: 200 };
      });
      inp.addEventListener("keydown", e => {
        if (e.key === "Escape") {
          escaped = true;
          inp.setAttribute("aria-expanded", "false");
          popup.box = { x: 0, y: 0, w: 0, h: 0 };
        }
      });
      wrap.append(lbl, inp, popup);
      doc.body.append(wrap);

      const refs = scanForm(doc as unknown as Document).refs;
      expect(refs.length).toBe(1);
      expect(refs[0]!.manual).toBe("");

      const out = await fillRef(refs[0]!, makeMatch("available start date", ["2026-06-01"]));
      expect(out.filled).toBe(true);
      expect(inp.value).toBe("2026-06-01");
      expect(escaped).toBe(true);
    }
  });

  test("editable <input role=combobox aria-haspopup=dialog> routes to writeKept instead of driveCombo and sends Escape", async () => {
    const doc = new FDocument();
    const wrap = doc.el("div", {});
    const lbl = doc.el("label", { for: "cal-cb" }, "Start Date");
    const inp = doc.el("input", { id: "cal-cb", type: "text", role: "combobox", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    let escaped = false;
    inp.addEventListener("input", () => { inp.setAttribute("aria-expanded", "true"); });
    inp.addEventListener("keydown", e => { if (e.key === "Escape") { escaped = true; inp.setAttribute("aria-expanded", "false"); } });
    wrap.append(lbl, inp);
    doc.body.append(wrap);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("combobox");
    expect(refs[0]!.manual).toBe("");

    const out = await fillRef(refs[0]!, makeMatch("start date", ["2026-06-01"]));
    expect(out.filled).toBe(true);
    expect(inp.value).toBe("2026-06-01");
    expect(escaped).toBe(true);
  });

  test("editable <input aria-haspopup=dialog> reports manual (KEPT_NOT) if page clears the typed text", async () => {
    const doc = new FDocument();
    const wrap = doc.el("div", {});
    const lbl = doc.el("label", { for: "cal-rev" }, "Start Date");
    const inp = doc.el("input", { id: "cal-rev", type: "text", "aria-haspopup": "dialog" }) as FInput;
    inp.addEventListener("input", () => { queueMicrotask(() => { inp.value = ""; }); });
    wrap.append(lbl, inp);
    doc.body.append(wrap);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.manual).toBe("");
    const out = await fillRef(ref, makeMatch("start date", ["2026-06-01"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
  });

  test("read-only inputs, buttons, and non-input comboboxes with aria-haspopup=dialog|grid stay manual:'date or dialog picker'", async () => {
    const doc = new FDocument();
    const roDialog = doc.el("input", { id: "ro-d", type: "text", "aria-haspopup": "dialog", "aria-label": "RO Dialog" }) as FInput;
    roDialog.readOnly = true;
    const roGrid = doc.el("input", { id: "ro-g", type: "text", "aria-haspopup": "grid", "aria-label": "RO Grid" }) as FInput;
    roGrid.readOnly = true;
    const roCombo = doc.el("input", { id: "ro-c", type: "text", role: "combobox", "aria-haspopup": "dialog", "aria-label": "RO Combo" }) as FInput;
    roCombo.readOnly = true;
    const btnCombo = doc.el("button", { id: "btn-d", type: "button", role: "combobox", "aria-haspopup": "dialog", "aria-label": "Btn Dialog" }, "Pick");
    const divCombo = doc.el("div", { id: "div-g", role: "combobox", "aria-haspopup": "grid", "aria-label": "Div Grid" }, "Pick");
    doc.body.append(roDialog, roGrid, roCombo, btnCombo, divCombo);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(5);
    for (const r of refs) {
      expect(r.manual).toBe("date or dialog picker");
      const out = await fillRef(r, makeMatch(r.info.label, ["2026-06-01"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
    }
  });
});

describe("verified non-Workday split-date writes and rollback", () => {
  test("retries with setTextAsTyped when an input reverts after settle, and rolls back all parts on second revert", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "m1", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "y1", type: "text", "aria-label": "Year" }) as FInput;
    let typedRetrySeen = false;
    yr.addEventListener("input", (e: FEvent) => {
      if (e.inputType === "insertText") typedRetrySeen = true;
      // Always revert after settle (both setText and setTextAsTyped)
      if (yr.value !== "") queueMicrotask(() => { yr.value = ""; });
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.widget).toBe("split-date");

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(typedRetrySeen).toBe(true);
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    // Month was rolled back to ""
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("succeeds when first write reverts but setTextAsTyped retry sticks", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "m2", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "y2", type: "text", "aria-label": "Year" }) as FInput;
    yr.addEventListener("input", (e: FEvent) => {
      // Only revert plain setText (no inputType); keep setTextAsTyped (inputType === "insertText")
      if (e.inputType !== "insertText" && yr.value !== "") queueMicrotask(() => { yr.value = ""; });
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(true);
    expect(mo.value).toBe("03");
    expect(yr.value).toBe("2022");
  });

  test("rolls back Month <select> when Year <select> has no matching option", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    mo.addOpt("Select", "");
    mo.addOpt("March", "03");
    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2020", "2020"); // 2022 missing
    row.append(mo, yr);
    doc.body.append(row);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("rolls back Month <select> when Year <select> reverts after settle", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    mo.addOpt("Select", "");
    mo.addOpt("March", "03");
    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2022", "2022");
    yr.addEventListener("change", () => {
      if (yr.value !== "") queueMicrotask(() => { yr.value = ""; });
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("post-loop verification catches when writing Year resets Month and rolls back Year", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "m-cross", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "y-cross", type: "text", "aria-label": "Year" }) as FInput;
    yr.addEventListener("change", () => { if (yr.value === "2022") mo.value = ""; });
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

  test("hidden tab supplies recheck so confirmLate catches late revert and rolls back the non-Workday split date", async () => {
    const doc = new FDocument();
    doc.hidden = true;
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "m-hid", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "y-hid", type: "text", "aria-label": "Year" }) as FInput;
    yr.addEventListener("change", () => {
      // Revert 15ms later: past the MessageChannel turn in hidden tabs, caught by confirmLate's 50ms wait
      if (yr.value === "2022") setTimeout(() => { yr.value = ""; }, 15);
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
});

describe("date verification, select matching, Escape re-check, preflight, and retry hardening", () => {
  test("datePartKept rejects clamped and masked numeric/month values and rolls back", async () => {
    // Clamped year: writing "2022" gets clamped to "2020" by page handler
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = doc.el("input", { id: "cl-m", type: "text", "aria-label": "Month" }) as FInput;
      const yr = doc.el("input", { id: "cl-y", type: "text", "aria-label": "Year" }) as FInput;
      yr.addEventListener("input", () => { if (yr.value === "2022") yr.value = "2020"; });
      row.append(mo, yr);
      doc.body.append(row);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.detail).toBe(KEPT_NOT);
      expect(mo.value).toBe("");
      expect(yr.value).toBe("");
    }

    // Masked year: writing "2022" gets replaced with mask "____"
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = doc.el("input", { id: "mk-m", type: "text", "aria-label": "Month" }) as FInput;
      const yr = doc.el("input", { id: "mk-y", type: "text", "aria-label": "Year" }) as FInput;
      yr.addEventListener("input", () => { if (yr.value !== "") yr.value = "____"; });
      row.append(mo, yr);
      doc.body.append(row);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.detail).toBe(KEPT_NOT);
      expect(mo.value).toBe("");
    }

    // Clamped month: writing "03" gets clamped to "04"
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = doc.el("input", { id: "cm-m", type: "text", "aria-label": "Month" }) as FInput;
      const yr = doc.el("input", { id: "cm-y", type: "text", "aria-label": "Year" }) as FInput;
      mo.addEventListener("input", () => { if (mo.value === "03") mo.value = "04"; });
      row.append(mo, yr);
      doc.body.append(row);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.detail).toBe(KEPT_NOT);
      expect(yr.value).toBe("");
    }

    // Valid numeric/month reformatting ("03" -> "March", "05" -> "5") is still accepted
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = doc.el("input", { id: "rf-m", type: "text", "aria-label": "Month" }) as FInput;
      const dy = doc.el("input", { id: "rf-d", type: "text", "aria-label": "Day" }) as FInput;
      const yr = doc.el("input", { id: "rf-y", type: "text", "aria-label": "Year" }) as FInput;
      mo.addEventListener("input", () => { if (mo.value === "03") mo.value = "March"; });
      dy.addEventListener("input", () => { if (dy.value === "05") dy.value = "5"; });
      row.append(mo, dy, yr);
      doc.body.append(row);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03-05"]));
      expect(out.filled).toBe(true);
      expect(mo.value).toBe("March");
      expect(dy.value).toBe("5");
      expect(yr.value).toBe("2022");
    }
  });

  test("native <select> date parts prefer visible option text over raw option.value and reject mismatched text on fallback", async () => {
    // Offset values: February has value="3", March has value="4" -> must pick March (value="4"), not February (value="3")
    {
      const doc = new FDocument();
      const mo = new FSelect(doc);
      mo.addOpt("Select", "");
      mo.addOpt("February", "3");
      mo.addOpt("March", "4");
      const yr = new FSelect(doc);
      yr.addOpt("Select", "");
      yr.addOpt("2021", "2022");
      yr.addOpt("2022", "2023");
      doc.body.append(mo, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(true);
      expect(mo.value).toBe("4");
      expect(mo.selectedOptions[0]?.text).toBe("March");
      expect(yr.value).toBe("2023");
      expect(yr.selectedOptions[0]?.text).toBe("2022");
    }

    // Missing target label: February has value="3" and March is absent -> must NOT fall back to February
    {
      const doc = new FDocument();
      const mo = new FSelect(doc);
      mo.addOpt("Select", "");
      mo.addOpt("February", "3");
      mo.addOpt("April", "5");
      const yr = new FSelect(doc);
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
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("no_option");
      expect(mo.value).toBe("");
      expect(yr.value).toBe("");
    }

    // Non-date-part label: falls back to option.value when o.text is not a different date part
    {
      const doc = new FDocument();
      const mo = new FSelect(doc);
      mo.addOpt("Select", "");
      mo.addOpt("M03 (Spring)", "03");
      const yr = new FSelect(doc);
      yr.addOpt("Select", "");
      yr.addOpt("Class of 2022", "2022");
      doc.body.append(mo, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(true);
      expect(mo.value).toBe("03");
      expect(yr.value).toBe("2022");
    }
  });

  test("Escape revert on single editable dialog input reports reason:'manual' with KEPT_NOT", async () => {
    for (const type of ["text", "date"] as const) {
      const doc = new FDocument();
      const wrap = doc.el("div", {});
      const lbl = doc.el("label", { for: `esc-${type}` }, "Start Date");
      const inp = doc.el("input", { id: `esc-${type}`, type, "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
      inp.addEventListener("input", () => { inp.setAttribute("aria-expanded", "true"); });
      inp.addEventListener("keydown", e => {
        if (e.key === "Escape") {
          inp.setAttribute("aria-expanded", "false");
          // Page cancels the pending edit asynchronously on Escape
          queueMicrotask(() => { inp.value = ""; });
        }
      });
      wrap.append(lbl, inp);
      doc.body.append(wrap);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2026-06-01"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.detail).toBe(KEPT_NOT);
    }
  });

  test("Escape revert on split-date dialog input rolls back and reports reason:'manual' with KEPT_NOT", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "sd-esc-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "sd-esc-y", type: "text", "aria-label": "Year", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    yr.addEventListener("input", () => { yr.setAttribute("aria-expanded", "true"); });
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
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("two-phase preflight aborts on structural issues up front and defers post-combobox <select> matching", async () => {
    // Case 1: pre-combobox <select> Month missing March + combobox Year -> Phase 1 aborts before clicking combobox
    {
      const doc = new FDocument();
      const mo = new FSelect(doc);
      mo.setAttribute("aria-label", "Month");
      mo.addOpt("Select", "");
      mo.addOpt("January", "1");
      const yr = reactSelect(doc, "pf-sel-y", "Year", ["2021", "2022"]);
      let comboClicked = false;
      yr.input.addEventListener("click", () => { comboClicked = true; });
      doc.body.append(mo, yr.control, yr.list);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo as unknown as HTMLElement, yr.input as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("no_option");
      expect(comboClicked).toBe(false);
      expect(yr.single.textContent).toBe("");
    }

    // Case 2: combobox Month + tooLong <input maxlength="2"> Year -> Phase 1 aborts before clicking combobox
    {
      const doc = new FDocument();
      const mo = reactSelect(doc, "pf-len-m", "Month", ["March", "April"]);
      let comboClicked = false;
      mo.input.addEventListener("click", () => { comboClicked = true; });
      const yr = doc.el("input", { id: "pf-len-y", type: "text", "aria-label": "Year", maxlength: "2" }) as FInput;
      doc.body.append(mo.control, mo.list, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo.input as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("too_long");
      expect(comboClicked).toBe(false);
      expect(mo.single.textContent).toBe("");
    }

    // Case 3: combobox Month + Workday prompt input Year -> Phase 1 aborts before clicking combobox
    {
      const doc = new FDocument();
      const mo = reactSelect(doc, "pf-pr-m", "Month", ["March", "April"]);
      let comboClicked = false;
      mo.input.addEventListener("click", () => { comboClicked = true; });
      const yrBox = doc.el("div", { "data-uxi-widget-type": "multiselect" });
      const yr = doc.el("input", { id: "pf-pr-y", "data-uxi-widget-type": "selectinput", "aria-label": "Year" }) as FInput;
      yrBox.append(yr);
      doc.body.append(mo.control, mo.list, yrBox);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo.input as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(comboClicked).toBe(false);
      expect(mo.single.textContent).toBe("");
    }

    // Case 4: combobox Month + post-combobox <select> Year still missing 2022 after deferred wait -> fails and reports putBackDone(ref, false)
    {
      const doc = new FDocument();
      const mo = reactSelect(doc, "pf-def-m", "Month", ["March", "April"]);
      const yr = new FSelect(doc);
      yr.setAttribute("aria-label", "Year");
      yr.addOpt("Select", "");
      yr.addOpt("2020", "2020");
      doc.body.append(mo.control, mo.list, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo.input as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const putBacks: Array<{ ref: FieldRef; settled: boolean }> = [];
      const unsub = onPutBack((r, settled) => { putBacks.push({ ref: r, settled }); });
      try {
        const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
        expect(out.filled).toBe(false);
        expect(out.reason).toBe("no_option");
        expect(putBacks).toEqual([{ ref, settled: false }]);
      } finally {
        unsub();
      }
    }
  });

  test("deferred post-combobox <select> matching succeeds when options populate dynamically, including default option ranges", async () => {
    // Subcase 1: placeholder-only <select> Year populates asynchronously after Month combobox selection
    {
      const doc = new FDocument();
      const mo = reactSelect(doc, "dyn-ph-m", "Month", ["March", "April"]);
      const yr = new FSelect(doc);
      yr.setAttribute("aria-label", "Year");
      yr.addOpt("Select", "");
      mo.list.children[0]!.addEventListener("click", () => {
        setTimeout(() => { yr.addOpt("2022", "2022"); }, 25);
      });
      doc.body.append(mo.control, mo.list, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo.input as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(true);
      expect(mo.single.textContent).toBe("March");
      expect(yr.value).toBe("2022");
    }

    // Subcase 2: Day <select> starts with default range 1..28; picking March combobox asynchronously adds 29..31
    {
      const doc = new FDocument();
      const mo = reactSelect(doc, "dyn-day-m", "Month", ["February", "March"]);
      const day = new FSelect(doc);
      day.setAttribute("aria-label", "Day");
      day.addOpt("Day", "");
      for (let d = 1; d <= 28; d++) day.addOpt(String(d), String(d));
      const yr = new FSelect(doc);
      yr.setAttribute("aria-label", "Year");
      yr.addOpt("Year", "");
      yr.addOpt("2022", "2022");
      mo.list.children[1]!.addEventListener("click", () => {
        setTimeout(() => {
          day.addOpt("29", "29");
          day.addOpt("30", "30");
          day.addOpt("31", "31");
        }, 25);
      });
      doc.body.append(mo.control, mo.list, day, yr);

      const ref: FieldRef = {
        info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
        els: [mo.input as unknown as HTMLElement, day as unknown as HTMLElement, yr as unknown as HTMLElement],
        widget: "split-date",
        manual: "",
        parts: ["month", "day", "year"],
      };
      const out = await fillRef(ref, makeMatch("start date", ["2022-03-31"]));
      expect(out.filled).toBe(true);
      expect(mo.single.textContent).toBe("March");
      expect(day.value).toBe("31");
      expect(yr.value).toBe("2022");
    }
  });

  test("first-part combobox list_empty and no_option_matched return retryable:true and retry in runRounds; second-part failure is not retryable", async () => {
    for (const mode of ["list_empty", "no_option_matched"] as const) {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      // A sibling field that succeeds in round 1 so runRounds advances to round 2
      const other = doc.el("input", { id: `other-${mode}`, type: "text", "aria-label": "Role" }) as FInput;
      const initialMonthOpts = mode === "list_empty" ? [] : ["January", "February"];
      const mo = reactSelect(doc, `rt-m-${mode}`, "Month", initialMonthOpts);
      const yr = reactSelect(doc, `rt-y-${mode}`, "Year", ["2021", "2022"]);
      row.append(mo.control, yr.control);
      doc.body.append(other, row, mo.list, yr.list);

      let nowMs = 0;
      const seenRounds: number[] = [];
      const outcomes = await runRounds({
        scan: () => scanForm(doc as unknown as Document).refs,
        fill: async (refs, round) => {
          seenRounds.push(round);
          if (round === 2) {
            // Options finish loading before round 2
            const march = doc.el("div", { role: "option" }, "March");
            march.css.display = "none";
            march.addEventListener("click", () => {
              mo.single.textContent = "March";
              mo.input.setAttribute("aria-expanded", "false");
              march.css.display = "none";
            });
            mo.list.append(march);
            mo.input.addEventListener("click", () => { march.css.display = "block"; });
          }
          const out = [];
          for (const r of refs) {
            const m = r.widget === "split-date"
              ? makeMatch("start date", ["2022-03"])
              : makeMatch("role", ["Engineer"]);
            out.push(await fillRef(r, m));
          }
          return out;
        },
        settle: async () => { nowMs += 10; },
        now: () => nowMs,
      });

      expect(seenRounds).toEqual([1, 2]);
      const round1Split = outcomes.find(o => o.label === "Start Date" && !o.filled);
      expect(round1Split).toBeDefined();
      expect(round1Split!.reason).toBe("manual");
      expect(round1Split!.code).toBe(mode);
      expect(round1Split!.retryable).toBe(true);

      const round2Split = outcomes.find(o => o.label === "Start Date" && o.filled);
      expect(round2Split).toBeDefined();
      expect(mo.single.textContent).toBe("March");
      expect(yr.single.textContent).toBe("2022");
    }

    // Second-part combobox failure after first-part success: not retryable and first combobox stays populated (no heuristic clear click)
    {
      const doc = new FDocument();
      const row = doc.el("fieldset", {});
      row.append(doc.el("legend", {}, "Start Date"));
      const mo = reactSelect(doc, "nr-m", "Month", ["March", "April"]);
      const yr = reactSelect(doc, "nr-y", "Year", ["2020", "2021"]); // 2022 missing
      row.append(mo.control, yr.control);
      doc.body.append(row, mo.list, yr.list);

      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.code).toBe("no_option_matched");
      expect(out.retryable).toBeUndefined();
      expect(mo.single.textContent).toBe("March");
    }
  });
});
