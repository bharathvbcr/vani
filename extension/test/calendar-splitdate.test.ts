import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, FieldInfo, Match } from "../src/types";
import type { FieldRef } from "../src/extract";
import { COMBO_FILL_CAP_MS, KEPT_NOT, MAX_DIALOG_STEPS, fillRef, matchesSavedDate, newPromptBudget } from "../src/fill";
import { FakeDoc, FakeEl, FakeInput, FEvent, later, mutate } from "./fakedom";

// Extend FakeDoc / FakeEl just enough for select, readonly, disabled, and KeyboardEvent.key.
class KeyEvent extends FEvent {
  key: string;
  constructor(type: string, init?: { key?: string; inputType?: string }) {
    super(type, init);
    this.key = init?.key ?? "";
  }
}

class SelectOption {
  selected = false;
  constructor(public text: string, public value: string) {}
}

class FakeSelect extends FakeEl {
  options: SelectOption[] = [];
  multiple = false;
  private cur = "";
  onWrite?: () => void;
  constructor(doc: FakeDoc) { super(doc, "select"); }
  get value(): string { return this.cur; }
  set value(v: string) {
    const idx = this.options.findIndex(o => o.value === v);
    this.cur = idx >= 0 ? v : "";
    this.options.forEach((o, i) => { o.selected = i === idx; });
    this.onWrite?.();
  }
  get selectedIndex(): number { return this.options.findIndex(o => o.value === this.cur); }
}

class DateInput extends FakeInput {
  readOnly = false;
  disabled = false;
}

class CalButton extends FakeEl {
  disabled = false;
  constructor(doc: FakeDoc, text = "") { super(doc, "button", text); }
}

function makeDoc(): FakeDoc {
  const doc = new FakeDoc();
  (doc.defaultView as Record<string, unknown>)["KeyboardEvent"] = KeyEvent;
  return doc;
}

function fieldInfo(p: Partial<FieldInfo>): FieldInfo {
  return { kind: "date", label: "Start date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}

function matchFor(v: string, key = "start date"): Match {
  const answer: Answer = {
    key, labels: [key], kind: "date", value: [v], sensitivity: "standard", signatures: [], uses: 1, fills: 0,
    updatedAt: "2026-01-01T00:00:00.000Z", review: false,
  };
  return { answer, via: "label", score: 1, value: [v], review: false };
}

/** Build a combobox trigger + listbox controlled via aria-controls. */
function makeComboPart(doc: FakeDoc, id: string, options: string[], opts: { tag?: "input" | "button"; revertOnPick?: boolean; onPick?: (v: string) => void } = {}) {
  const tag = opts.tag ?? "button";
  const trigger = tag === "input" ? new DateInput(doc, () => {}) : new CalButton(doc, "Select");
  trigger.setAttribute("role", "combobox");
  trigger.setAttribute("aria-haspopup", "listbox");
  trigger.setAttribute("aria-expanded", "false");
  trigger.setAttribute("aria-controls", `${id}-lb`);
  doc.body.append(trigger);

  const lb = new FakeEl(doc, "div");
  lb.setAttribute("id", `${id}-lb`);
  lb.setAttribute("role", "listbox");
  lb.rendered = false;
  doc.ids.set(`${id}-lb`, lb);
  doc.body.append(lb);

  const optionEls: FakeEl[] = [];
  for (const label of options) {
    const o = new FakeEl(doc, "div", label);
    o.setAttribute("role", "option");
    o.setAttribute("aria-selected", "false");
    o.rendered = false;
    o.on("click", () => {
      if (opts.revertOnPick) {
        // Accept momentarily, then revert in a microtask.
        if (tag === "input") (trigger as DateInput).value = label;
        else trigger.text = label;
        queueMicrotask(() => {
          if (tag === "input") (trigger as DateInput).value = "";
          else trigger.text = "Select";
        });
      } else {
        if (tag === "input") (trigger as DateInput).value = label;
        else trigger.text = label;
        optionEls.forEach(x => x.setAttribute("aria-selected", x === o ? "true" : "false"));
      }
      lb.rendered = false;
      optionEls.forEach(x => { x.rendered = false; });
      trigger.setAttribute("aria-expanded", "false");
      opts.onPick?.(label);
      mutate(doc);
    });
    lb.append(o);
    optionEls.push(o);
  }

  trigger.on("click", () => {
    lb.rendered = true;
    optionEls.forEach(x => { x.rendered = true; });
    trigger.setAttribute("aria-expanded", "true");
    mutate(doc);
  });
  trigger.on("keydown", e => {
    if ((e as KeyEvent).key === "Escape") {
      lb.rendered = false;
      optionEls.forEach(x => { x.rendered = false; });
      trigger.setAttribute("aria-expanded", "false");
      mutate(doc);
    }
  });

  return { trigger, lb };
}

const MONTH_LABELS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];

/** Build a calendar dialog popup with header, prev/next month buttons, and role="grid" day cells. */
function makeCalendarPicker(
  doc: FakeDoc,
  opts: {
    initialYear: number;
    initialMonth: number; // 1..12
    readOnly?: boolean;
    asCombobox?: boolean;
    popupRole?: "dialog" | "grid";
    linked?: boolean;
    rejectTyped?: boolean;
    formatValue?: (y: number, m: number, d: number) => string;
    rejectPick?: boolean;
    noGrid?: boolean;
  },
) {
  let curY = opts.initialYear;
  let curM = opts.initialMonth;
  let openedCount = 0;
  let escapedCount = 0;
  let navClicks = 0;

  let settingFromPick = false;
  const trigger: FakeEl = opts.asCombobox
    ? new CalButton(doc, "Select date")
    : new DateInput(doc, () => {
        if (opts.rejectTyped && !settingFromPick && trigger instanceof DateInput && trigger.value !== "") {
          queueMicrotask(() => { trigger.value = ""; });
        }
      });

  if (trigger instanceof DateInput) {
    trigger.readOnly = opts.readOnly === true;
  } else {
    trigger.setAttribute("role", "combobox");
  }
  trigger.setAttribute("aria-haspopup", opts.popupRole ?? "dialog");
  if (opts.linked) trigger.setAttribute("aria-controls", "cal-popup");
  doc.body.append(trigger);

  const popup = new FakeEl(doc, "div");
  popup.setAttribute("id", "cal-popup");
  popup.setAttribute("role", opts.popupRole ?? "dialog");
  popup.rendered = false;
  if (opts.linked) doc.ids.set("cal-popup", popup);
  doc.body.append(popup);

  const header = new FakeEl(doc, "h2", `${MONTH_LABELS[curM - 1]} ${curY}`);
  header.setAttribute("aria-live", "polite");
  const prevBtn = new CalButton(doc, "‹");
  prevBtn.setAttribute("aria-label", "Previous month");
  const nextBtn = new CalButton(doc, "›");
  nextBtn.setAttribute("aria-label", "Next month");
  const grid = new FakeEl(doc, "div");
  grid.setAttribute("role", "grid");

  const renderGrid = () => {
    header.text = `${MONTH_LABELS[curM - 1]} ${curY}`;
    grid.children = [];
    if (opts.noGrid) return;
    // Include one outside-month cell with day "15" to verify outside-month filtering!
    const outside = new FakeEl(doc, "div");
    outside.setAttribute("role", "gridcell");
    outside.setAttribute("data-outside-month", "true");
    const outsideBtn = new CalButton(doc, "15");
    outside.append(outsideBtn);
    grid.append(outside);

    for (let d = 1; d <= 28; d++) {
      const cell = new FakeEl(doc, "div");
      cell.setAttribute("role", "gridcell");
      const btn = new CalButton(doc, String(d));
      btn.setAttribute("aria-label", `${MONTH_LABELS[curM - 1]} ${d}, ${curY}`);
      btn.on("click", () => {
        if (!opts.rejectPick) {
          const formatted = opts.formatValue
            ? opts.formatValue(curY, curM, d)
            : `${String(curM).padStart(2, "0")}/${String(d).padStart(2, "0")}/${curY}`;
          if (trigger instanceof DateInput) { settingFromPick = true; trigger.value = formatted; settingFromPick = false; }
          else trigger.text = formatted;
        }
        popup.rendered = false;
        mutate(doc);
      });
      cell.append(btn);
      grid.append(cell);
    }
  };

  prevBtn.on("click", () => {
    navClicks++;
    curM--;
    if (curM < 1) { curM = 12; curY--; }
    renderGrid();
    mutate(doc);
  });
  nextBtn.on("click", () => {
    navClicks++;
    curM++;
    if (curM > 12) { curM = 1; curY++; }
    renderGrid();
    mutate(doc);
  });

  if (!opts.noGrid) {
    popup.append(prevBtn);
    popup.append(header);
    popup.append(nextBtn);
    if (opts.popupRole === "grid") {
      // Grid itself is the popup: cells directly inside popup
      popup.append(grid);
    } else {
      popup.append(grid);
    }
  } else {
    popup.append(new FakeEl(doc, "p", "Unsupported custom widget"));
  }
  renderGrid();

  trigger.on("click", () => {
    openedCount++;
    popup.rendered = true;
    mutate(doc);
  });
  const onEscape = (e: FEvent) => {
    if ((e as KeyEvent).key === "Escape") {
      escapedCount++;
      popup.rendered = false;
      mutate(doc);
    }
  };
  trigger.on("keydown", onEscape);
  popup.on("keydown", onEscape);

  const ref: FieldRef = {
    info: fieldInfo({ label: "Start date", kind: "date" }),
    els: [trigger as unknown as HTMLElement],
    widget: opts.asCombobox ? "combobox" : "native",
    manual: "",
    dialogPicker: true,
  };

  return {
    ref,
    trigger,
    popup,
    stats: () => ({ openedCount, escapedCount, navClicks, open: popup.rendered }),
  };
}

let savedNode: unknown;
let savedFilter: unknown;

beforeAll(() => {
  savedNode = (globalThis as Record<string, unknown>)["Node"];
  savedFilter = (globalThis as Record<string, unknown>)["NodeFilter"];
  (globalThis as Record<string, unknown>)["Node"] = { ELEMENT_NODE: 1 };
  (globalThis as Record<string, unknown>)["NodeFilter"] = { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 };
});

afterAll(() => {
  (globalThis as Record<string, unknown>)["Node"] = savedNode;
  (globalThis as Record<string, unknown>)["NodeFilter"] = savedFilter;
});

describe("matchesSavedDate", () => {
  test("recognizes ISO, US, EU, and named-month date formats", () => {
    const target = { y: "2026", m: "06", d: "15" };
    expect(matchesSavedDate("2026-06-15", target)).toBe(true);
    expect(matchesSavedDate("06/15/2026", target)).toBe(true);
    expect(matchesSavedDate("6/15/2026", target)).toBe(true);
    expect(matchesSavedDate("15/06/2026", target)).toBe(true);
    expect(matchesSavedDate("15.06.2026", target)).toBe(true);
    expect(matchesSavedDate("June 15, 2026", target)).toBe(true);
    expect(matchesSavedDate("Jun 15, 2026", target)).toBe(true);
    expect(matchesSavedDate("15 Jun 2026", target)).toBe(true);
    expect(matchesSavedDate("2026-06-14", target)).toBe(false);
    expect(matchesSavedDate("2026-07-15", target)).toBe(false);
    expect(matchesSavedDate("Select date", target)).toBe(false);
    expect(matchesSavedDate("", target)).toBe(false);
  });
});

describe("combobox split-date filling and rollback", () => {
  test("fills Month and Year comboboxes via driveCombo and confirms both values", async () => {
    const doc = makeDoc();
    const m = makeComboPart(doc, "m", MONTH_LABELS);
    const y = makeComboPart(doc, "y", ["2022", "2023", "2024", "2025"]);
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m.trigger as unknown as HTMLElement, y.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(true);
    expect(m.trigger.text).toBe("May");
    expect(y.trigger.text).toBe("2024");
  });

  test("hasValue skips already-filled combobox split-date and does not skip empty button combobox", async () => {
    const doc = makeDoc();
    const m = makeComboPart(doc, "m", MONTH_LABELS);
    const y = makeComboPart(doc, "y", ["2024"]);
    m.trigger.text = "May";
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m.trigger as unknown as HTMLElement, y.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("has_value");
  });

  test("rolls back Month input when Year combobox fails or reverts", async () => {
    const doc = makeDoc();
    const m = new DateInput(doc, () => {});
    doc.body.append(m);
    const y = makeComboPart(doc, "y", ["2024"], { revertOnPick: true });
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m as unknown as HTMLElement, y.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(m.value).toBe("");
  });
});

describe("verified non-Workday split-date filling", () => {
  test("verifies native input parts with writeKept and rolls back on revert", async () => {
    const doc = makeDoc();
    const m = new DateInput(doc, () => {});
    const y = new DateInput(doc, () => {
      // Page reverts year write on next microtask
      if (y.value !== "") queueMicrotask(() => { y.value = ""; });
    });
    doc.body.append(m);
    doc.body.append(y);
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m as unknown as HTMLElement, y as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    // Month was rolled back to ""
    expect(m.value).toBe("");
    expect(y.value).toBe("");
  });

  test("catches later part resetting earlier part via post-loop re-read and rolls back", async () => {
    const doc = makeDoc();
    const m = new DateInput(doc, () => {});
    const y = new DateInput(doc, () => {
      if (y.value === "2024") m.value = ""; // writing year clears month
    });
    doc.body.append(m);
    doc.body.append(y);
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m as unknown as HTMLElement, y as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(m.value).toBe("");
    expect(y.value).toBe("");
  });

  test("rolls back native select Month when Year select has no matching option", async () => {
    const doc = makeDoc();
    const m = new FakeSelect(doc);
    m.options = [new SelectOption("Select", ""), new SelectOption("May", "05")];
    const y = new FakeSelect(doc);
    y.options = [new SelectOption("Select", ""), new SelectOption("2023", "2023")]; // missing 2024
    doc.body.append(m);
    doc.body.append(y);
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m as unknown as HTMLElement, y as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("no_option");
    expect(m.value).toBe("");
  });

  test("hidden tab supplies recheck and confirmLate rolls back late revert on non-Workday split-date", async () => {
    const doc = makeDoc();
    doc.hidden = true;
    const m = new DateInput(doc, () => {});
    const y = new DateInput(doc, () => {
      if (y.value === "2024") {
        // Revert after settle (1 event loop turn in hidden tab) but before confirmLate (50ms)
        later(15, () => { y.value = ""; });
      }
    });
    doc.body.append(m);
    doc.body.append(y);
    const ref: FieldRef = {
      info: fieldInfo({ label: "From" }),
      els: [m as unknown as HTMLElement, y as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, matchFor("2024-05", "from"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.detail).toBe(KEPT_NOT);
    // Rolled back by confirmLate -> putBackDate
    expect(m.value).toBe("");
    expect(y.value).toBe("");
  });
});

describe("two-stage calendar dialog date driver", () => {
  test("Stage 1: editable dialog input fills via writeKept without opening the calendar popup", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 4, readOnly: false, linked: true });

    const out = await fillRef(cal.ref, matchFor("2026-06-15"));
    expect(out.filled).toBe(true);
    expect((cal.trigger as DateInput).value).toBe("2026-06-15");
    expect(cal.stats().openedCount).toBe(0);
  });

  test("Stage 1 -> Stage 2 fallback: editable input that rejects typed text opens calendar and picks date", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 4, readOnly: false, rejectTyped: true, linked: true });

    const out = await fillRef(cal.ref, matchFor("2026-06-15"));
    expect(out.filled).toBe(true);
    expect((cal.trigger as DateInput).value).toBe("06/15/2026");
    expect(cal.stats().openedCount).toBe(1);
    expect(cal.stats().navClicks).toBe(2); // April -> May -> June
  });

  test("Stage 2: read-only input opens dialog, navigates forward across months, picks day, and verifies", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, {
      initialYear: 2026,
      initialMonth: 3,
      readOnly: true,
      linked: false, // newly mounted dialog without aria-controls
      formatValue: (y, m, d) => `${MONTH_LABELS[m - 1]} ${d}, ${y}`,
    });

    const out = await fillRef(cal.ref, matchFor("2026-06-15"));
    expect(out.filled).toBe(true);
    expect((cal.trigger as DateInput).value).toBe("June 15, 2026");
    expect(cal.stats().navClicks).toBe(3); // Mar -> Apr -> May -> Jun
    expect(cal.stats().open).toBe(false);
  });

  test("Stage 2: combobox with role=grid popup navigates backward across year boundary", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, {
      initialYear: 2026,
      initialMonth: 2,
      asCombobox: true,
      popupRole: "grid",
      linked: true,
    });

    const out = await fillRef(cal.ref, matchFor("2025-11-20"));
    expect(out.filled).toBe(true);
    expect(cal.trigger.text).toBe("11/20/2025");
    expect(cal.stats().navClicks).toBe(3); // Feb 2026 -> Jan 2026 -> Dec 2025 -> Nov 2025
  });

  test("Stage 2: unsupported popup without calendar grid closes with Escape and reports manual", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 4, readOnly: true, noGrid: true, linked: true });

    const out = await fillRef(cal.ref, matchFor("2026-06-15"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(cal.stats().escapedCount).toBeGreaterThan(0);
    expect(cal.stats().open).toBe(false);
  });

  test("Stage 2: distant date exceeding MAX_DIALOG_STEPS bails out cleanly with Escape", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 6, readOnly: true, linked: true });

    const out = await fillRef(cal.ref, matchFor("1995-03-10"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(cal.stats().navClicks).toBeLessThanOrEqual(MAX_DIALOG_STEPS);
    expect(cal.stats().navClicks).toBe(0); // failed fast before clicking
    expect(cal.stats().escapedCount).toBeGreaterThan(0);
    expect(cal.stats().open).toBe(false);
  });

  test("Stage 2: exhausted Typing.budget stops cleanly and reports manual", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 4, readOnly: true, linked: true });
    const budget = newPromptBudget();
    budget.comboSpent = COMBO_FILL_CAP_MS; // exhausted

    const out = await fillRef(cal.ref, matchFor("2026-06-15"), { promptBudget: budget });
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(budget.cut).toBe(true);
    expect(cal.stats().openedCount).toBe(0);
  });

  test("Stage 2: failed post-pick verification closes with Escape and reports manual", async () => {
    const doc = makeDoc();
    const cal = makeCalendarPicker(doc, { initialYear: 2026, initialMonth: 6, readOnly: true, rejectPick: true, linked: true });

    const out = await fillRef(cal.ref, matchFor("2026-06-15"));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(cal.stats().escapedCount).toBeGreaterThan(0);
  });
});
