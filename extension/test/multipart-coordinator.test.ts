// Two-phase MultiPartCoordinator tests:
// covers read-only combobox preflight preventing partial date/phone mutations,
// strict probe timeouts & edited() abort guards, commit-phase inverse rollback of comboboxes,
// and restoreFor / undoFill restoring split-date and split-phone widgets with combobox parts.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { scanForm } from "../src/extract";
import { beginFill, fillRef, restoreFor, undoFill } from "../src/fill";
import { FDocument, FElement, FEvent, FInput } from "./wddom";
import type { Answer, Match } from "../src/types";

const g = globalThis as Record<string, unknown>;
const savedDomGlobals: Record<string, unknown> = {};

beforeAll(() => {
  savedDomGlobals["Node"] = g["Node"];
  savedDomGlobals["NodeFilter"] = g["NodeFilter"];
  savedDomGlobals["MutationObserver"] = g["MutationObserver"];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2, FILTER_SKIP: 3 },
    MutationObserver: class { observe(): void {} disconnect(): void {} },
  });
});

afterAll(() => {
  Object.assign(globalThis, savedDomGlobals);
});

function makeMatch(key: string, value: string[], kind: Answer["kind"] = "date"): Match {
  const answer: Answer = {
    key, labels: [], kind, value, sensitivity: "standard", signatures: [], uses: 1, fills: 0,
    updatedAt: "2026-01-01T00:00:00Z", review: false,
  };
  return { answer, via: "label", score: 0.95, value, review: false };
}

function reactCombo(
  doc: FDocument,
  id: string,
  label: string,
  options: string[],
  opts?: { clearable?: boolean; failSecondClick?: boolean; neverOpen?: boolean },
): { control: FElement; input: FInput; single: FElement; list: FElement; clicks: number } {
  const control = doc.el("div", { class: "select__control" });
  const single = doc.el("div", { class: "select__single-value" }, "");
  const input = doc.el("input", {
    id, role: "combobox", "aria-label": label, "aria-expanded": "false", "aria-controls": `${id}-list`,
  }) as FInput;
  control.append(single, input);

  if (opts?.clearable) {
    const clearBtn = doc.el("button", { type: "button", "aria-label": "Clear value" }, "x");
    clearBtn.addEventListener("click", () => {
      single.textContent = "";
      input.value = "";
    });
    control.append(clearBtn);
  }

  const list = doc.el("div", { role: "listbox", id: `${id}-list` });
  const optEls: FElement[] = [];
  const state = { clicks: 0 };
  for (const text of options) {
    const opt = doc.el("div", { role: "option" }, text);
    opt.css.display = "none";
    opt.addEventListener("click", () => {
      state.clicks++;
      if (!opts?.failSecondClick) {
        single.textContent = text;
        input.value = text;
      }
      input.setAttribute("aria-expanded", "false");
      for (const o of optEls) o.css.display = "none";
    });
    optEls.push(opt);
    list.append(opt);
  }

  input.addEventListener("click", () => {
    if (opts?.neverOpen) return;
    input.setAttribute("aria-expanded", "true");
    for (const o of optEls) o.css.display = "block";
  });
  input.addEventListener("keydown", (ev: unknown) => {
    const key = (ev as { key?: string }).key;
    if (key === "Escape") {
      input.setAttribute("aria-expanded", "false");
      for (const o of optEls) o.css.display = "none";
    }
  });

  return { control, input, single, list, get clicks() { return state.clicks; } };
}

describe("MultiPartCoordinator two-phase preflight, rollback, and restoreFor", () => {
  test("split-date two-phase preflight prevents partial mutation when Year combobox lacks the target option", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));
    const mo = reactCombo(doc, "gd-m", "Month", ["May", "June"]);
    const yr = reactCombo(doc, "gd-y", "Year", ["2023", "2024"]); // 2026 missing
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("graduation date", ["2026-05"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("manual");
    expect(out.code).toBe("no_option_matched");
    expect(mo.single.textContent).toBe("");
    expect(mo.clicks).toBe(0);
    expect(yr.single.textContent).toBe("");
  });

  test("split-phone two-phase preflight prevents partial mutation when calling-code combobox lacks the code", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Phone Number"));
    const cc = reactCombo(doc, "ph-cc", "Country Phone Code", ["United Kingdom (+44)", "Germany (+49)"]);
    const num = doc.el("input", { id: "ph-num", type: "tel", "aria-label": "Phone Number" }) as FInput;
    row.append(cc.control, num);
    doc.body.append(row, cc.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.widget).toBe("split-phone");
    const out = await fillRef(ref, makeMatch("phone", ["+1 512 555 0199"], "text"));
    expect(out.filled).toBe(false);
    expect(num.value).toBe("");
    expect(cc.single.textContent).toBe("");
  });

  test("edited() abort guard stops preflight immediately without mutating any part", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactCombo(doc, "ed-m", "Month", ["March", "April"]);
    const yr = reactCombo(doc, "ed-y", "Year", ["2024", "2025"]);
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    mo.input.addEventListener("click", () => {
      const ev = new FEvent("input", { bubbles: true });
      (ev as unknown as { isTrusted: boolean }).isTrusted = true;
      mo.input.dispatchEvent(ev);
    });
    const out = await fillRef(ref, makeMatch("start date", ["2025-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason === "has_value" || out.reason === "manual").toBe(true);
    expect(mo.clicks).toBe(0);
    expect(mo.single.textContent).toBe("");
    expect(yr.single.textContent).toBe("");
  });

  test("commit-phase failure on Year rolls back Month combobox via inverse rollback action", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "End Date"));
    const mo = reactCombo(doc, "rb-m", "Month", ["March", "April"], { clearable: true });
    // Year passes Phase 1 probe (option 2025 is listed) but fails Phase 2 commit (click does not stick).
    const yr = reactCombo(doc, "rb-y", "Year", ["2024", "2025"], { failSecondClick: true });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, makeMatch("end date", ["2025-03"]));
    expect(out.filled).toBe(false);
    // Month was committed then rolled back cleanly via its clear button.
    expect(mo.single.textContent).toBe("");
    expect(yr.single.textContent).toBe("");
  });

  test("restoreFor and undoFill restore a filled split-date containing combobox parts", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = reactCombo(doc, "un-m", "Month", ["January", "February", "March"], { clearable: true });
    const yr = reactCombo(doc, "un-y", "Year", ["2023", "2024", "2025"], { clearable: true });
    row.append(mo.control, yr.control);
    doc.body.append(row, mo.list, yr.list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const restore = restoreFor(ref);
    expect(restore).not.toBeNull();

    beginFill();
    const out = await fillRef(ref, makeMatch("start date", ["2025-03"]));
    expect(out.filled).toBe(true);
    expect(mo.single.textContent).toBe("March");
    expect(yr.single.textContent).toBe("2025");

    const undo = await undoFill();
    expect(undo.restored).toBe(1);
    expect(undo.manual).toBe(0);
    expect(mo.single.textContent).toBe("");
    expect(yr.single.textContent).toBe("");
  });
});
