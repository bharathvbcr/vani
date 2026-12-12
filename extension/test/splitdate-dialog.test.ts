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

describe("strict datePartKept on clamped or masked inputs", () => {
  test("clamped year input fails datePartKept, rolls back month, and reports manual (KEPT_NOT)", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));
    const mo = doc.el("input", { id: "clamp-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "clamp-y", type: "text", "aria-label": "Year" }) as FInput;
    yr.addEventListener("input", () => {
      if (yr.value === "2022") yr.value = "2021"; // page clamps year
    });
    row.append(mo, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("graduation date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("masked month or day input that changes the value fails datePartKept and rolls back", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "mask-m", type: "text", "aria-label": "Month" }) as FInput;
    const dy = doc.el("input", { id: "mask-d", type: "text", "aria-label": "Day" }) as FInput;
    const yr = doc.el("input", { id: "mask-y", type: "text", "aria-label": "Year" }) as FInput;
    dy.addEventListener("input", () => {
      if (dy.value === "15") dy.value = "01"; // page clamps day
    });
    row.append(mo, dy, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03-15"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    expect(mo.value).toBe("");
    expect(dy.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("valid numeric/month reformatting (03 -> 3, 05 -> 5) still passes datePartKept", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "fmt-m", type: "text", "aria-label": "Month" }) as FInput;
    const dy = doc.el("input", { id: "fmt-d", type: "text", "aria-label": "Day" }) as FInput;
    const yr = doc.el("input", { id: "fmt-y", type: "text", "aria-label": "Year" }) as FInput;
    mo.addEventListener("input", () => { if (mo.value === "03") mo.value = "3"; });
    dy.addEventListener("input", () => { if (dy.value === "05") dy.value = "5"; });
    row.append(mo, dy, yr);
    doc.body.append(row);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("start date", ["2022-03-05"]));
    expect(out.filled).toBe(true);
    expect(mo.value).toBe("3");
    expect(dy.value).toBe("5");
    expect(yr.value).toBe("2022");
  });
});

describe("two-pass native <select> date option matching", () => {
  test("prefers visible text over 0-indexed and offset option.value attributes for month, day, and year", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));

    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    mo.addOpt("Select", "");
    mo.addOpt("January", "2"); // offset value="2" would falsely match February in single-pass!
    mo.addOpt("February", "3");
    mo.addOpt("March", "4");

    const dy = new FSelect(doc);
    dy.setAttribute("aria-label", "Day");
    dy.addOpt("Select", "");
    dy.addOpt("4", "5"); // offset value="5" would falsely match day 5 in single-pass!
    dy.addOpt("5", "6");

    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2021", "2022"); // offset value="2022" would falsely match 2022 in single-pass!
    yr.addOpt("2022", "2023");

    row.append(mo, dy, yr);
    doc.body.append(row);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo as unknown as HTMLElement, dy as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "day", "year"],
    };

    const out = await fillRef(ref, makeMatch("start date", ["2022-02-05"]));
    expect(out.filled).toBe(true);
    expect(mo.value).toBe("3");
    expect(mo.selectedOptions[0]?.text).toBe("February");
    expect(dy.value).toBe("6");
    expect(dy.selectedOptions[0]?.text).toBe("5");
    expect(yr.value).toBe("2023");
    expect(yr.selectedOptions[0]?.text).toBe("2022");
  });

  test("0-indexed month select picks March (value=2) and refuses conflicting fallback when target month is absent", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));

    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    mo.addOpt("Select", "");
    mo.addOpt("January", "0");
    mo.addOpt("February", "1");
    mo.addOpt("April", "3"); // March missing; value="3" conflicts with text "April"

    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2022", "2022");

    row.append(mo, yr);
    doc.body.append(row);

    const ref: FieldRef = {
      info: { kind: "date", label: "Graduation Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("graduation date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(mo.value).toBe("");
    expect(yr.value).toBe("");
  });

  test("falls back to option.value when no visible text matches and fallback text does not conflict", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));

    const mo = new FSelect(doc);
    mo.setAttribute("aria-label", "Month");
    mo.addOpt("Select", "");
    mo.addOpt("Marzo", "03"); // localized label does not conflict with month 3

    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("'22", "2022");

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
    expect(out.filled).toBe(true);
    expect(mo.value).toBe("03");
    expect(yr.value).toBe("2022");
  });
});

describe("post-Escape dialog revert verification", () => {
  test("single editable dialog input reports manual (KEPT_NOT) when Escape reverts the value", async () => {
    const doc = new FDocument();
    const wrap = doc.el("div", {});
    const lbl = doc.el("label", { for: "esc-rev" }, "Start Date");
    const inp = doc.el("input", { id: "esc-rev", type: "text", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    inp.addEventListener("input", () => { inp.setAttribute("aria-expanded", "true"); });
    inp.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        inp.setAttribute("aria-expanded", "false");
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
    expect(inp.value).toBe("");
  });

  test("split-date dialog input reports manual (KEPT_NOT) and rolls back earlier part when Escape reverts it", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = doc.el("input", { id: "sd-esc-m", type: "text", "aria-label": "Month" }) as FInput;
    const yr = doc.el("input", { id: "sd-esc-y", type: "text", "aria-label": "Year", "aria-haspopup": "dialog", "aria-expanded": "false" }) as FInput;
    yr.addEventListener("input", () => { yr.setAttribute("aria-expanded", "true"); });
    yr.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        yr.setAttribute("aria-expanded", "false");
        yr.value = "";
      }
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

describe("static preflight, combobox rollback, and retryable split dates", () => {
  test("static preflight avoids mutating Month combobox when Year <select> lacks the target option", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "pre-m", "Month", ["March", "April"]);
    let monthClicks = 0;
    mo.input.addEventListener("click", () => { monthClicks++; });
    const yr = new FSelect(doc);
    yr.setAttribute("aria-label", "Year");
    yr.addOpt("Select", "");
    yr.addOpt("2020", "2020"); // 2022 missing
    row.append(mo.control, yr);
    doc.body.append(row, mo.list);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo.input as unknown as HTMLElement, yr as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    expect(monthClicks).toBe(0);
    expect(mo.single.textContent).toBe("");
  });

  test("putBackDate clears first combobox via clear indicator and does not emit unsettled putBackDone", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "clr-m", "Month", ["March", "April"]);
    const clearBtn = doc.el("div", { class: "select__indicator select__clear-indicator", "aria-label": "Clear" });
    clearBtn.addEventListener("click", () => { mo.single.textContent = ""; });
    mo.control.append(clearBtn);
    const yr = reactSelect(doc, "clr-y", "Year", ["2020", "2021"]); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const unsettled: Array<{ ref: FieldRef; settled: boolean }> = [];
    const off = onPutBack((ref, settled) => unsettled.push({ ref, settled }));
    try {
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.reason).toBe("manual");
      expect(out.code).toBe("no_option_matched");
      expect(out.retryable).toBe(true);
      expect(mo.single.textContent).toBe("");
      expect(unsettled).toEqual([]);
    } finally {
      off();
    }
  });

  test("putBackDate clears first combobox via placeholder option when no clear indicator exists", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));
    const mkBtn = (id: string, label: string, opts: string[]) => {
      const btn = doc.el("button", { id, type: "button", "aria-haspopup": "listbox", "aria-label": label, "aria-expanded": "false", "aria-controls": `${id}-list` }, "Select...");
      const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
      const optEls = opts.map(t => {
        const o = doc.el("div", { role: "option" }, t);
        o.box = { x: 0, y: 0, w: 0, h: 0 };
        o.css.display = "none";
        o.addEventListener("click", () => {
          btn.textContent = t;
          btn.setAttribute("aria-expanded", "false");
          for (const x of optEls) { x.box = { x: 0, y: 0, w: 0, h: 0 }; x.css.display = "none"; }
        });
        list.append(o);
        return o;
      });
      btn.addEventListener("click", () => {
        btn.setAttribute("aria-expanded", "true");
        for (const x of optEls) { x.box = { x: 0, y: 0, w: 100, h: 24 }; x.css.display = "block"; }
      });
      btn.addEventListener("keydown", e => {
        if (e.key === "Escape") {
          btn.setAttribute("aria-expanded", "false");
          for (const x of optEls) { x.box = { x: 0, y: 0, w: 0, h: 0 }; x.css.display = "none"; }
        }
      });
      return { btn, list };
    };
    const mo = mkBtn("ph-m", "Month", ["Select...", "March", "April"]);
    const yr = mkBtn("ph-y", "Year", ["Select...", "2020"]); // 2022 missing
    row.append(mo.btn, yr.btn);
    doc.body.append(row, mo.list, yr.list);

    const unsettled: boolean[] = [];
    const off = onPutBack((_ref, settled) => unsettled.push(settled));
    try {
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("graduation date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(out.retryable).toBe(true);
      expect(mo.btn.textContent).toBe("Select...");
      expect(unsettled).toEqual([]);
    } finally {
      off();
    }
  });

  test("putBackDate clears input-backed combobox via input clear when no clear indicator or placeholder exists", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mkInputCombo = (id: string, label: string, opts: string[]) => {
      const inp = doc.el("input", { id, role: "combobox", "aria-label": label, "aria-expanded": "false", "aria-controls": `${id}-list` }) as FInput;
      const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
      const optEls = opts.map(t => {
        const o = doc.el("div", { role: "option" }, t);
        o.css.display = "none";
        o.addEventListener("click", () => {
          inp.value = t;
          inp.setAttribute("aria-expanded", "false");
          for (const x of optEls) x.css.display = "none";
        });
        list.append(o);
        return o;
      });
      inp.addEventListener("click", () => {
        inp.setAttribute("aria-expanded", "true");
        for (const x of optEls) x.css.display = "block";
      });
      inp.addEventListener("keydown", e => {
        if (e.key === "Escape") {
          inp.setAttribute("aria-expanded", "false");
          for (const x of optEls) x.css.display = "none";
        }
      });
      return { inp, list };
    };
    const mo = mkInputCombo("ic-m", "Month", ["March", "April"]);
    const yr = mkInputCombo("ic-y", "Year", ["2020"]); // 2022 missing
    row.append(mo.inp, yr.inp);
    doc.body.append(row, mo.list, yr.list);

    const unsettled: boolean[] = [];
    const off = onPutBack((_ref, settled) => unsettled.push(settled));
    try {
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(mo.inp.value).toBe("");
      expect(unsettled).toEqual([]);
    } finally {
      off();
    }
  });

  test("putBackDate restores previous non-empty combobox value on overwrite failure without emitting unsettled putBackDone", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "rst-m", "Month", ["January", "March"], { initial: "January" });
    const yr = reactSelect(doc, "rst-y", "Year", ["2020", "2021"], { initial: "2020" }); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const unsettled: boolean[] = [];
    const off = onPutBack((_ref, settled) => unsettled.push(settled));
    try {
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]), { overwrite: true });
      expect(out.filled).toBe(false);
      expect(mo.single.textContent).toBe("January");
      expect(yr.single.textContent).toBe("2020");
      expect(unsettled).toEqual([]);
    } finally {
      off();
    }
  });

  test("putBackDate emits putBackDone(ref, false) only when combobox cannot be cleared", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    // No clear indicator, no placeholder option, value lives in .select__single-value (not input.value)
    const mo = reactSelect(doc, "stuck-m", "Month", ["March", "April"]);
    const yr = reactSelect(doc, "stuck-y", "Year", ["2020"]); // 2022 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const unsettled: Array<{ ref: FieldRef; settled: boolean }> = [];
    const off = onPutBack((ref, settled) => unsettled.push({ ref, settled }));
    try {
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
      expect(out.filled).toBe(false);
      expect(mo.single.textContent).toBe("March");
      expect(unsettled.length).toBe(1);
      expect(unsettled[0]!.ref).toBe(ref);
      expect(unsettled[0]!.settled).toBe(false);
    } finally {
      off();
    }
  });

  test("split-date combobox failing with list_empty returns retryable: true, clears Month, and succeeds on round 2 once Year options load", async () => {
    const doc = new FDocument();
    const other = doc.el("input", { id: "company", type: "text", "aria-label": "Company" }) as FInput;
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactSelect(doc, "r2-m", "Month", ["March", "April"]);
    const clearBtn = doc.el("div", { class: "select__indicator select__clear-indicator", "aria-label": "Clear" });
    clearBtn.addEventListener("click", () => { mo.single.textContent = ""; });
    mo.control.append(clearBtn);

    // Year starts with an empty listbox (list_empty in round 1); options are added before round 2.
    const yrControl = doc.el("div", { class: "select__control" });
    const yrSingle = doc.el("div", { class: "select__single-value" }, "");
    const yrInput = doc.el("input", {
      id: "r2-y", role: "combobox", "aria-label": "Year", "aria-expanded": "false", "aria-controls": "r2-y-list",
    }) as FInput;
    yrControl.append(yrSingle, yrInput);
    const yrList = doc.el("div", { id: "r2-y-list", role: "listbox" });
    const yrOptEls: FElement[] = [];
    const addYearOption = (label: string): void => {
      const opt = doc.el("div", { role: "option" }, label);
      opt.css.display = "none";
      opt.addEventListener("click", () => {
        yrSingle.textContent = label;
        yrInput.setAttribute("aria-expanded", "false");
        for (const o of yrOptEls) o.css.display = "none";
      });
      yrOptEls.push(opt);
      yrList.append(opt);
    };
    yrInput.addEventListener("click", () => {
      yrInput.setAttribute("aria-expanded", "true");
      for (const o of yrOptEls) o.css.display = "block";
    });
    yrInput.addEventListener("keydown", e => {
      if (e.key === "Escape") {
        yrInput.setAttribute("aria-expanded", "false");
        for (const o of yrOptEls) o.css.display = "none";
      }
    });

    row.append(mo.control, yrControl);
    doc.body.append(other, row, mo.list, yrList);

    let clock = 0;
    const roundLogs: Array<{ round: number; labels: string[] }> = [];
    const outcomes = await runRounds({
      scan: () => scanForm(doc as unknown as Document).refs,
      fill: async (refs, round) => {
        roundLogs.push({ round, labels: refs.map(r => r.info.label) });
        const out = [];
        for (const r of refs) {
          if (r.info.label === "Company") {
            out.push(await fillRef(r, makeMatch("company", ["Acme"])));
          } else {
            out.push(await fillRef(r, makeMatch("start date", ["2022-03"])));
          }
        }
        return out;
      },
      settle: async () => {
        clock += 50;
        // Year options load while the page settles after round 1
        addYearOption("2021");
        addYearOption("2022");
      },
      now: () => clock,
    });

    expect(roundLogs).toEqual([
      { round: 1, labels: ["Company", "Start Date"] },
      { round: 2, labels: ["Start Date"] },
    ]);
    // Round 1 Start Date failed with list_empty and retryable: true
    expect(outcomes[1]).toMatchObject({ filled: false, reason: "manual", code: "list_empty", retryable: true });
    // Round 2 Start Date succeeded
    expect(outcomes[2]).toMatchObject({ filled: true });
    expect(mo.single.textContent).toBe("March");
    expect(yrSingle.textContent).toBe("2022");
  });
});
