import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Answer, Match } from "../src/types";
import { emptyBank } from "../src/types";
import { COMBO_WRAPPER_DEPTH, comboExpanded, comboWrapperOf } from "../src/domwidget";
import { hasValueDisplay, isComboPart, isMultiWidget, ownedListbox, readRefValue, readWidgetValue, scanForm } from "../src/extract";
import { fillRef } from "../src/fill";
import { signature } from "../src/normalize";
import { createTracker } from "../src/tracker";
import { FDocument, FElement, FEvent, FInput, installGlobals, restoreGlobals } from "./wddom";

// Fixture tests for wrapper comboboxes (<div role="combobox"><input type="text"></div>)
// and searchable split phone / split date comboboxes. All values and labels are synthetic.

class LiveMO {
  static live = new Set<LiveMO>();
  constructor(private cb: () => void) {}
  observe(): void { LiveMO.live.add(this); }
  disconnect(): void { LiveMO.live.delete(this); }
  deliver(): void { if (LiveMO.live.has(this)) this.cb(); }
}

function notifyMutations(): void {
  for (const o of [...LiveMO.live]) queueMicrotask(() => o.deliver());
}

beforeAll(() => {
  installGlobals();
  (globalThis as Record<string, unknown>).MutationObserver = LiveMO;
});
afterAll(() => {
  LiveMO.live.clear();
  restoreGlobals();
});

const answer = (key: string, value: string[]): Answer => ({
  key,
  labels: [key],
  kind: "text",
  value,
  sensitivity: "standard",
  signatures: [],
  uses: 1,
  fills: 0,
  updatedAt: "2026-12-01T00:00:00Z",
  review: false,
});
const match = (key: string, value: string[]): Match => ({
  answer: answer(key, value),
  via: "label",
  score: 0.95,
  value,
  review: false,
});

interface WrapperComboCfg {
  label?: string;
  labelledby?: { id: string; text: string };
  wrapperId?: string;
  wrapperName?: string;
  automationId?: string;
  required?: boolean;
  inputPlaceholder?: string;
  initialValue?: string;
  listboxId?: string;
  listboxAttr?: "aria-controls" | "aria-owns";
  /** Render options only after typing when true; otherwise render on click. */
  searchOnly?: boolean;
  /** Options offered (filtered by typed text when searchOnly is true). */
  options?: string[];
  /** Track aria-expanded on the wrapper element. */
  trackExpandedOnWrapper?: boolean;
  /** Ignore the first click (to exercise driveCombo's retry check on wrapper aria-expanded="false"). */
  ignoreFirstClick?: boolean;
  /** Unowned popup (appended to body without aria-controls/aria-owns, to exercise foreignList). */
  unownedPopup?: boolean;
  /** Extra secondary textbox inside wrapper that must be claimed. */
  extraTextbox?: boolean;
}

function makeDoc(): FDocument {
  const doc = new FDocument();
  (doc.defaultView as unknown as { MutationObserver: typeof LiveMO }).MutationObserver = LiveMO;
  return doc;
}

function makeWrapperCombo(doc: FDocument, cfg: WrapperComboCfg, parent: FElement = doc.body) {
  if (cfg.labelledby) {
    parent.append(doc.el("span", { id: cfg.labelledby.id }, cfg.labelledby.text));
  }
  const wrapperAttrs: Record<string, string> = { role: "combobox" };
  if (cfg.label) wrapperAttrs["aria-label"] = cfg.label;
  if (cfg.labelledby) wrapperAttrs["aria-labelledby"] = cfg.labelledby.id;
  if (cfg.wrapperId) wrapperAttrs["id"] = cfg.wrapperId;
  if (cfg.wrapperName) wrapperAttrs["name"] = cfg.wrapperName;
  if (cfg.automationId) wrapperAttrs["data-automation-id"] = cfg.automationId;
  if (cfg.required) wrapperAttrs["aria-required"] = "true";
  if (cfg.trackExpandedOnWrapper) wrapperAttrs["aria-expanded"] = "false";
  if (!cfg.unownedPopup && cfg.listboxId) wrapperAttrs[cfg.listboxAttr ?? "aria-controls"] = cfg.listboxId;

  const wrapper = doc.el("div", wrapperAttrs);
  const inputAttrs: Record<string, string> = { type: "text" };
  if (cfg.inputPlaceholder) inputAttrs["placeholder"] = cfg.inputPlaceholder;
  const input = doc.el("input", inputAttrs) as FInput;
  if (cfg.initialValue) input.value = cfg.initialValue;
  wrapper.append(input);

  if (cfg.extraTextbox) {
    wrapper.append(doc.el("div", { role: "textbox" }));
  }
  parent.append(wrapper);

  let list: FElement | null = null;
  if (!cfg.unownedPopup && cfg.listboxId) {
    list = doc.el("div", { role: "listbox", id: cfg.listboxId });
    doc.body.append(list);
  }

  const state = {
    wrapper,
    input,
    clicks: [] as string[],
    typed: [] as string[],
    openClicks: 0,
  };

  const allOptions = cfg.options ?? [];
  const render = (texts: string[]): void => {
    if (!list) {
      const attrs: Record<string, string> = { role: "listbox" };
      if (cfg.listboxId) attrs["id"] = cfg.listboxId;
      list = doc.el("div", attrs);
      doc.body.append(list);
    }
    list.childNodes = [];
    if (cfg.trackExpandedOnWrapper) wrapper.setAttribute("aria-expanded", texts.length > 0 ? "true" : "false");
    for (const t of texts) {
      const opt = doc.el("div", { role: "option" }, t);
      opt.addEventListener("click", () => {
        state.clicks.push(t);
        input.value = t;
        if (list) list.childNodes = [];
        if (cfg.trackExpandedOnWrapper) wrapper.setAttribute("aria-expanded", "false");
        notifyMutations();
      });
      list.append(opt);
    }
    notifyMutations();
  };

  input.addEventListener("click", () => {
    state.openClicks++;
    if (cfg.ignoreFirstClick && state.openClicks === 1) return;
    if (!cfg.searchOnly) render(allOptions);
    else if (cfg.trackExpandedOnWrapper) {
      wrapper.setAttribute("aria-expanded", "true");
      notifyMutations();
    }
  });
  input.addEventListener("input", () => {
    state.typed.push(input.value);
    const q = input.value.trim().toLowerCase();
    const matched = q ? allOptions.filter(o => o.toLowerCase().includes(q)) : (cfg.searchOnly ? [] : allOptions);
    setTimeout(() => render(matched), 10);
  });

  return state;
}

describe("wrapper combobox promotion during scanForm", () => {
  test("promotes nested editable input to ref.els[0], inherits wrapper metadata, claims secondary textboxes, and preserves bank signature", () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      labelledby: { id: "lbl-country", text: "Country of residence" },
      wrapperId: "country_combo",
      automationId: "country-picker",
      required: true,
      inputPlaceholder: "Type to search...",
      listboxId: "lb-country",
      listboxAttr: "aria-owns",
      options: ["Alpha Land", "Beta Republic"],
      extraTextbox: true,
    });

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.widget).toBe("combobox");
    expect(ref.els).toEqual([combo.input as unknown as HTMLElement]);
    expect(ref.info.label).toBe("Country of residence");
    expect(ref.info.name).toBe("country_combo");
    expect(ref.info.automationId).toBe("country-picker");
    expect(ref.info.required).toBe(true);
    expect(comboWrapperOf(combo.input as unknown as Element)).toBe(combo.wrapper as unknown as HTMLElement);
    expect(isComboPart(combo.input as unknown as HTMLElement)).toBe(true);
    expect(ownedListbox(combo.input as unknown as HTMLElement)).toBe(doc.getElementById("lb-country") as unknown as HTMLElement);

    // Signature stays identical to a legacy wrapper-based FieldInfo.
    expect(signature("boards.example.test", ref.info)).toBe(
      signature("boards.example.test", { name: "country_combo", automationId: "country-picker" }),
    );
  });

  test("does not unwrap non-editable inputs (hidden, checkbox, radio), readonly/disabled inputs, or multi-input wrappers", () => {
    const doc = makeDoc();

    for (const badType of ["hidden", "checkbox", "radio"]) {
      const w = doc.el("div", { role: "combobox", "aria-label": `Button combo ${badType}` });
      w.append(doc.el("input", { type: badType }));
      doc.body.append(w);
    }

    const roWrap = doc.el("div", { role: "combobox", "aria-label": "Readonly combo" });
    const roInp = doc.el("input", { type: "text", readonly: "" }) as FInput;
    roInp.readOnly = true;
    roWrap.append(roInp);
    doc.body.append(roWrap);

    const multiWrap = doc.el("div", { role: "combobox", "aria-label": "Two input combo" });
    multiWrap.append(doc.el("input", { type: "text" }), doc.el("input", { type: "text" }));
    doc.body.append(multiWrap);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(5);
    for (const r of refs) {
      expect(r.widget).toBe("combobox");
      expect(r.els[0]!.localName).toBe("div");
    }
  });
});

describe("pre-filled readback and overwrite protection on wrapper comboboxes", () => {
  test("readWidgetValue, readRefValue, and fillRef(overwrite: false) read pre-filled nested input values", async () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      label: "City",
      initialValue: "Gamma City",
      listboxId: "lb-city",
      options: ["Gamma City", "Delta Town"],
    });

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.info.value).toEqual(["Gamma City"]);
    expect(readWidgetValue(ref.els[0]!)).toEqual(["Gamma City"]);
    expect(readRefValue(ref)).toEqual(["Gamma City"]);

    const out = await fillRef(ref, match("city", ["Delta Town"]), { overwrite: false, typeahead: true });
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("has_value");
    expect(combo.input.value).toBe("Gamma City");
    expect(combo.typed).toEqual([]);
  });
});

describe("typeahead, wrapper-owned listboxes, foreignList, and retry in driveCombo", () => {
  test("typeahead: true types into promoted input, selects from wrapper-owned listbox, and verifies without kept_not", async () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      label: "Preferred City",
      listboxId: "lb-pref-city",
      listboxAttr: "aria-controls",
      searchOnly: true,
      trackExpandedOnWrapper: true,
      options: ["Gamma City", "Delta Town", "Epsilon Port"],
    });

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, match("city", ["Gamma City"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(out.review).toBe(false);
    expect(combo.typed).toEqual(["Gamma City"]);
    expect(combo.clicks).toEqual(["Gamma City"]);
    expect(readRefValue(ref)).toEqual(["Gamma City"]);
  });

  test("foreignList does not reject options when the enclosing wrapper sets aria-expanded=true or owns the listbox ID", async () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      label: "Region",
      unownedPopup: true,
      trackExpandedOnWrapper: true,
      searchOnly: true,
      options: ["North Region", "South Region"],
    });

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, match("region", ["South Region"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(combo.clicks).toEqual(["South Region"]);
    expect(readRefValue(ref)).toEqual(["South Region"]);
  });

  test("driveCombo retries opening when wrapper reports aria-expanded=false", async () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      label: "Department",
      listboxId: "lb-dept",
      trackExpandedOnWrapper: true,
      ignoreFirstClick: true,
      options: ["Engineering", "Operations"],
    });

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, match("dept", ["Engineering"]), { typeahead: false });
    expect(out.filled).toBe(true);
    expect(combo.openClicks).toBe(2);
    expect(combo.clicks).toEqual(["Engineering"]);
    expect(combo.typed).toEqual([]);
  });

  test("typeahead: false never types into a promoted wrapper combobox", async () => {
    const doc = makeDoc();
    const combo = makeWrapperCombo(doc, {
      label: "Remote Search Field",
      listboxId: "lb-remote",
      searchOnly: true,
      options: ["Gamma City"],
    });

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, match("city", ["Gamma City"]), { typeahead: false });
    expect(out.filled).toBe(false);
    expect(combo.typed).toEqual([]);
    expect(combo.input.value).toBe("");
  });
});

describe("searchable split phone and split date wrapper comboboxes", () => {
  test("fillRef forwards typeahead into split phone calling-code combobox when enabled and skips typing when disabled", async () => {
    const buildSplitPhone = () => {
      const doc = makeDoc();
      const row = doc.el("div", { class: "field phone-row" });
      doc.body.append(row);
      const code = makeWrapperCombo(doc, {
        label: "Country code",
        listboxId: "lb-cc",
        searchOnly: true,
        trackExpandedOnWrapper: true,
        options: ["United States (+1)", "United Kingdom (+44)", "Germany (+49)"],
      }, row);
      const num = doc.el("input", { type: "tel", "aria-label": "Phone number" }) as FInput;
      row.append(num);
      return { doc, code, num };
    };

    // With typeahead: true -> types "+44", selects option, fills national number.
    const on = buildSplitPhone();
    const refsOn = scanForm(on.doc as unknown as Document).refs;
    expect(refsOn.length).toBe(1);
    expect(refsOn[0]!.widget).toBe("split-phone");
    const resOn = await fillRef(refsOn[0]!, match("phone", ["+44 20 7946 0958"]), { typeahead: true });
    expect(resOn.filled).toBe(true);
    expect(on.code.typed).toEqual(["+44"]);
    expect(on.code.clicks).toEqual(["United Kingdom (+44)"]);
    expect(on.num.value).toBe("20 7946 0958");
    expect(readRefValue(refsOn[0]!)).toEqual(["+44 20 7946 0958"]);

    // With typeahead: false -> never types into calling-code combobox.
    const off = buildSplitPhone();
    const refsOff = scanForm(off.doc as unknown as Document).refs;
    expect(refsOff.length).toBe(1);
    const resOff = await fillRef(refsOff[0]!, match("phone", ["+44 20 7946 0958"]), { typeahead: false });
    expect(resOff.filled).toBe(false);
    expect(off.code.typed).toEqual([]);
  });

  test("fillRef forwards typeahead into split date combobox parts when enabled and skips typing when disabled", async () => {
    const buildSplitDate = () => {
      const doc = makeDoc();
      const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Start date"));
      const row = doc.el("div");
      fs.append(row);
      doc.body.append(fs);
      const month = makeWrapperCombo(doc, {
        label: "Month",
        listboxId: "lb-month",
        searchOnly: true,
        trackExpandedOnWrapper: true,
        options: ["01", "05", "12"],
      }, row);
      const year = makeWrapperCombo(doc, {
        label: "Year",
        listboxId: "lb-year",
        searchOnly: true,
        trackExpandedOnWrapper: true,
        options: ["2022", "2023", "2024"],
      }, row);
      return { doc, month, year };
    };

    // With typeahead: true -> types "05" and "2024", selects options, reads back "2024-05".
    const on = buildSplitDate();
    const refsOn = scanForm(on.doc as unknown as Document).refs;
    expect(refsOn.length).toBe(1);
    expect(refsOn[0]!.widget).toBe("split-date");
    const resOn = await fillRef(refsOn[0]!, match("start date", ["2024-05"]), { typeahead: true });
    expect(resOn.filled).toBe(true);
    expect(on.month.typed).toEqual(["05"]);
    expect(on.year.typed).toEqual(["2024"]);
    expect(readRefValue(refsOn[0]!)).toEqual(["2024-05"]);

    // With typeahead: false -> never types into date comboboxes.
    const off = buildSplitDate();
    const refsOff = scanForm(off.doc as unknown as Document).refs;
    expect(refsOff.length).toBe(1);
    const resOff = await fillRef(refsOff[0]!, match("start date", ["2024-05"]), { typeahead: false });
    expect(resOff.filled).toBe(false);
    expect(off.month.typed).toEqual([]);
    expect(off.year.typed).toEqual([]);
  });
});

describe("a typed search that finds nothing puts the part's earlier text back", () => {
  test("split phone: a calling code already shown stays when the typed code lists no option", async () => {
    const doc = makeDoc();
    const row = doc.el("div", { class: "field phone-row" });
    doc.body.append(row);
    const code = makeWrapperCombo(doc, {
      label: "Country code",
      listboxId: "lb-cc-keep",
      searchOnly: true,
      trackExpandedOnWrapper: true,
      initialValue: "+1",
      options: ["United States (+1)", "Germany (+49)"],
    }, row);
    const num = doc.el("input", { type: "tel", "aria-label": "Phone number", value: "" }) as FInput;
    row.append(num);
    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("split-phone");
    const res = await fillRef(refs[0]!, match("phone", ["+44 20 7946 0958"]), { typeahead: true, overwrite: true });
    expect(res.filled).toBe(false);
    expect(code.typed).toContain("+44");
    expect(code.clicks).toEqual([]);
    expect(code.input.value).toBe("+1");
  }, 20000);

  test("split phone: text the person typed during the search is never replaced", async () => {
    const doc = makeDoc();
    const row = doc.el("div", { class: "field phone-row" });
    doc.body.append(row);
    const code = makeWrapperCombo(doc, {
      label: "Country code",
      listboxId: "lb-cc-theirs",
      searchOnly: true,
      trackExpandedOnWrapper: true,
      initialValue: "+1",
      options: ["United States (+1)", "Germany (+49)"],
    }, row);
    // The person types over Fill's search text while it waits (no input event: the fixture's own search stays quiet).
    code.input.addEventListener("input", () => { if (code.input.value === "+44") setTimeout(() => { code.input.value = "+33"; }, 50); });
    const num = doc.el("input", { type: "tel", "aria-label": "Phone number", value: "" }) as FInput;
    row.append(num);
    const refs = scanForm(doc as unknown as Document).refs;
    const res = await fillRef(refs[0]!, match("phone", ["+44 20 7946 0958"]), { typeahead: true, overwrite: true });
    expect(res.filled).toBe(false);
    expect(code.input.value).toBe("+33");
  }, 20000);

  test("split date: a month already shown stays when the typed month lists no option", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Start date"));
    const row = doc.el("div");
    fs.append(row);
    doc.body.append(fs);
    const month = makeWrapperCombo(doc, {
      label: "Month",
      listboxId: "lb-month-keep",
      searchOnly: true,
      trackExpandedOnWrapper: true,
      initialValue: "03",
      options: ["01", "03", "12"],
    }, row);
    const year = makeWrapperCombo(doc, {
      label: "Year",
      listboxId: "lb-year-keep",
      searchOnly: true,
      trackExpandedOnWrapper: true,
      initialValue: "2022",
      options: ["2022", "2023", "2024"],
    }, row);
    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("split-date");
    const res = await fillRef(refs[0]!, match("start date", ["2024-05"]), { typeahead: true, overwrite: true });
    expect(res.filled).toBe(false);
    expect(month.typed).toContain("05");
    expect(month.input.value).toBe("03");
    expect(year.input.value).toBe("2022");
  }, 20000);
});

describe("wrapper combobox identity stays the wrapper's", () => {
  // A promoted input that has an id or name of its own (react-select style "x-input") must not change the field's bank
  // signature or label: answers saved against the wrapper before promotion must still be found.
  test("an inner input with its own id, name and label keeps the wrapper's name, automation id and label", () => {
    const doc = makeDoc();
    doc.body.append(doc.el("span", { id: "lbl-team" }, "Preferred team"));
    const wrapper = doc.el("div", { role: "combobox", id: "team_combo", "aria-labelledby": "lbl-team", "aria-controls": "lb-team" });
    const input = doc.el("input", { type: "text", id: "team-select-input-7", name: "teamSearch", "aria-label": "Search" }) as FInput;
    wrapper.append(input);
    doc.body.append(wrapper);
    doc.body.append(doc.el("div", { role: "listbox", id: "lb-team" }));

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    const ref = refs[0]!;
    expect(ref.els).toEqual([input as unknown as HTMLElement]);
    expect(ref.info.label).toBe("Preferred team");
    expect(ref.info.name).toBe("team_combo");
    expect(signature("boards.example.test", ref.info)).toBe(
      signature("boards.example.test", { name: "team_combo", automationId: "" }),
    );
  });

  test("a wrapper with no identity of its own takes the inner input's", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Office location", "aria-controls": "lb-office" });
    const input = doc.el("input", { type: "text", name: "officeLocation" }) as FInput;
    wrapper.append(input);
    doc.body.append(wrapper);
    doc.body.append(doc.el("div", { role: "listbox", id: "lb-office" }));

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.info.label).toBe("Office location");
    expect(ref.info.name).toBe("officeLocation");
  });
});

describe("a promoted wrapper combobox keeps the wrapper's readback and picker restriction", () => {
  // <div role=combobox><span>chosen</span><input></div>: the chosen value is the wrapper's text, not the empty input's.
  test("the wrapper's shown value is the field's value, and overwrite: false keeps it", async () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Region", "aria-controls": "lb-region" });
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(doc.el("span", {}, "Alpha Land"), input);
    doc.body.append(wrapper);
    const list = doc.el("div", { role: "listbox", id: "lb-region" });
    list.append(doc.el("div", { role: "option" }, "Alpha Land"), doc.el("div", { role: "option" }, "Beta Republic"));
    doc.body.append(list);

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.els).toEqual([input as unknown as HTMLElement]);
    expect(ref.info.value).toEqual(["Alpha Land"]);
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["Alpha Land"]);

    const out = await fillRef(ref, match("region", ["Beta Republic"]), { overwrite: false, typeahead: true });
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("has_value");
    expect(input.value).toBe("");
  });

  test("placeholder text on the wrapper is not a value", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Region" });
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(doc.el("span", {}, "Select..."), input);
    doc.body.append(wrapper);
    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.els).toEqual([input as unknown as HTMLElement]);
    expect(ref.info.value).toEqual([]);
  });

  test("a wrapper that opens a dialog or grid picker stays manual after promotion", () => {
    for (const hp of ["dialog", "grid"]) {
      const doc = makeDoc();
      const wrapper = doc.el("div", { role: "combobox", "aria-label": "Start date", "aria-haspopup": hp });
      const input = doc.el("input", { type: "text" }) as FInput;
      wrapper.append(input);
      doc.body.append(wrapper);
      const ref = scanForm(doc as unknown as Document).refs[0]!;
      expect(ref.els).toEqual([input as unknown as HTMLElement]);
      expect(ref.manual).toBe("date or dialog picker");
    }
  });
});

describe("unified promoted wrapper combobox helpers (search, toggles, depth, readback, retry, tracker)", () => {
  test("Req 1: labeled wrapper with <input type=search aria-label=Search> scans as 1 combobox with wrapper label; unlabeled search wrapper is dropped", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Country", "aria-controls": "lb-country-search" });
    const searchInput = doc.el("input", { type: "search", "aria-label": "Search" }) as FInput;
    wrapper.append(searchInput);
    doc.body.append(wrapper);
    doc.body.append(doc.el("div", { role: "listbox", id: "lb-country-search" }));

    const unlabeled = doc.el("div", { role: "combobox" });
    unlabeled.append(doc.el("input", { type: "search", "aria-label": "Search" }));
    doc.body.append(unlabeled);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.widget).toBe("combobox");
    expect(refs[0]!.els).toEqual([searchInput as unknown as HTMLElement]);
    expect(refs[0]!.info.label).toBe("Country");
  });

  test("Req 2 & Req 4: nested listbox toggle buttons are claimed (1 FieldRef), allow valueScope discovery, and do not claim unrelated nested comboboxes", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Work location", "aria-controls": "lb-loc" });
    const singleVal = doc.el("span", { class: "single-value" }, "Gamma City");
    const input = doc.el("input", { type: "text" }) as FInput;
    const nativeToggle = doc.el("button", { type: "button", "aria-haspopup": "listbox", "aria-label": "Open options" }, "v");
    const roleToggle = doc.el("span", { role: "button", "aria-haspopup": "listbox", "aria-label": "Toggle" });
    wrapper.append(singleVal, input, nativeToggle, roleToggle);
    doc.body.append(wrapper);
    doc.body.append(doc.el("div", { role: "listbox", id: "lb-loc" }));

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(1);
    expect(refs[0]!.els).toEqual([input as unknown as HTMLElement]);
    expect(hasValueDisplay(input as unknown as HTMLElement)).toBe(true);
    expect(refs[0]!.info.value).toEqual(["Gamma City"]);

    // Unrelated nested [role=combobox] inside a wrapper must not be claimed.
    const doc2 = makeDoc();
    const outer = doc2.el("div", { role: "combobox", "aria-label": "Outer question" });
    const outerInput = doc2.el("input", { type: "text" }) as FInput;
    const inner = doc2.el("div", { role: "combobox", "aria-label": "Inner question" });
    const innerToggle = doc2.el("button", { type: "button", "aria-haspopup": "listbox", "aria-label": "Inner toggle" }, "v");
    inner.append(innerToggle);
    outer.append(outerInput, inner);
    doc2.body.append(outer);

    const refs2 = scanForm(doc2 as unknown as Document).refs;
    expect(refs2.length).toBe(2);
    expect(refs2.map(r => r.info.label)).toEqual(["Outer question", "Inner question"]);
  });

  test("Req 3: empty multi-select wrapper 4 to 6 levels above promoted <input> sets isMultiWidget and info.multi and routes to fillMulti", async () => {
    expect(COMBO_WRAPPER_DEPTH).toBe(6);
    for (const depth of [4, 5, 6]) {
      const doc = makeDoc();
      const wrapper = doc.el("div", {
        role: "combobox",
        class: "custom-multi-select",
        "aria-label": `Skills depth ${depth}`,
        "aria-controls": `lb-skills-${depth}`,
      });
      let cur = wrapper;
      for (let i = 1; i < depth; i++) {
        const inner = doc.el("div", { class: `layer-${i}` });
        cur.append(inner);
        cur = inner;
      }
      const input = doc.el("input", { type: "text" }) as FInput;
      cur.append(input);
      doc.body.append(wrapper);

      const list = doc.el("div", { role: "listbox", id: `lb-skills-${depth}` });
      doc.body.append(list);

      const selected: string[] = [];
      const renderList = () => {
        list.childNodes = [];
        for (const optText of ["TypeScript", "Go", "Rust"]) {
          const opt = doc.el("div", { role: "option" }, optText);
          opt.addEventListener("click", () => {
            if (!selected.includes(optText)) {
              selected.push(optText);
              wrapper.append(doc.el("span", { class: "multi-value__label" }, optText));
            }
            list.childNodes = [];
            notifyMutations();
          });
          list.append(opt);
        }
        notifyMutations();
      };
      input.addEventListener("click", renderList);

      const refs = scanForm(doc as unknown as Document).refs;
      expect(refs.length).toBe(1);
      const ref = refs[0]!;
      expect(ref.els).toEqual([input as unknown as HTMLElement]);
      expect(isMultiWidget(input as unknown as HTMLElement)).toBe(true);
      expect(ref.info.multi).toBe(true);

      const res = await fillRef(ref, match("skills", ["TypeScript", "Go"]), { typeahead: false });
      expect(res.filled).toBe(true);
      expect(selected).toEqual(["TypeScript", "Go"]);
      expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["TypeScript", "Go"]);
    }
  });

  test("Req 5: readWidgetValue prefers non-placeholder wrapper display text over un-cleared input query, ignores static labels, and driveCombo verifies without kept_not", async () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Country", "aria-controls": "lb-country-rb", "aria-expanded": "false" });
    const display = doc.el("span", {}, "Select...");
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(display, input);
    doc.body.append(wrapper);
    const list = doc.el("div", { role: "listbox", id: "lb-country-rb" });
    doc.body.append(list);

    const render = (opts: string[]) => {
      list.childNodes = [];
      wrapper.setAttribute("aria-expanded", opts.length > 0 ? "true" : "false");
      for (const o of opts) {
        const opt = doc.el("div", { role: "option" }, o);
        opt.addEventListener("click", () => {
          // Renders chosen option in wrapper without clearing the typed query in input.
          display.textContent = o;
          list.childNodes = [];
          wrapper.setAttribute("aria-expanded", "false");
          notifyMutations();
        });
        list.append(opt);
      }
      notifyMutations();
    };
    input.addEventListener("click", () => { wrapper.setAttribute("aria-expanded", "true"); notifyMutations(); });
    input.addEventListener("input", () => {
      const q = input.value.trim().toLowerCase();
      setTimeout(() => render(q ? ["United States", "United Kingdom"].filter(x => x.toLowerCase().includes(q) || q === "us") : []), 10);
    });

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    expect(ref.info.value).toEqual([]);

    // Pre-verify readWidgetValue with un-cleared query + committed display text.
    input.value = "US";
    display.textContent = "United States";
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["United States"]);

    // Static label inside wrapper must not be mistaken for a chosen value; falls back to input.value.
    display.textContent = "Country";
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["US"]);

    // Placeholder text falls back to input.value when non-empty, or [] when empty.
    display.textContent = "Select...";
    input.value = "";
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual([]);

    // Full driveCombo flow: typeahead types "United States", click sets wrapper text while leaving input query non-matching.
    const doc2 = makeDoc();
    const w2 = doc2.el("div", { role: "combobox", "aria-label": "Country", "aria-controls": "lb-country-rb2", "aria-expanded": "false" });
    const d2 = doc2.el("span", {}, "");
    const i2 = doc2.el("input", { type: "text" }) as FInput;
    w2.append(d2, i2);
    doc2.body.append(w2);
    const l2 = doc2.el("div", { role: "listbox", id: "lb-country-rb2" });
    doc2.body.append(l2);
    i2.addEventListener("click", () => {
      l2.childNodes = [];
      w2.setAttribute("aria-expanded", "true");
      const opt = doc2.el("div", { role: "option" }, "United States");
      opt.addEventListener("click", () => {
        i2.value = "US"; // un-cleared query text
        d2.textContent = "United States";
        l2.childNodes = [];
        w2.setAttribute("aria-expanded", "false");
        notifyMutations();
      });
      l2.append(opt);
      notifyMutations();
    });

    const ref2 = scanForm(doc2 as unknown as Document).refs[0]!;
    const out = await fillRef(ref2, match("country", ["United States"]), { typeahead: true });
    expect(out.filled).toBe(true);
    expect(out.detail).toBeUndefined();
    expect(readWidgetValue(i2 as unknown as HTMLElement)).toEqual(["United States"]);
  });

  test("Req 6: comboExpanded uses ?? precedence so explicit trigger aria-expanded=true prevents spurious retry when wrapper has stale aria-expanded=false", async () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Office", "aria-controls": "lb-office-exp", "aria-expanded": "false" });
    const input = doc.el("input", { type: "text", "aria-expanded": "true" }) as FInput;
    wrapper.append(input);
    doc.body.append(wrapper);
    doc.body.append(doc.el("div", { role: "listbox", id: "lb-office-exp" }));

    expect(comboExpanded(input as unknown as Element)).toBe("true");
    input.removeAttribute("aria-expanded");
    expect(comboExpanded(input as unknown as Element)).toBe("false");

    // Re-set explicit aria-expanded="true" on trigger while wrapper stays "false": driveCombo must not retry-click.
    input.setAttribute("aria-expanded", "true");
    let clicks = 0;
    input.addEventListener("click", () => { clicks++; });
    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const out = await fillRef(ref, match("office", ["Remote"]), { typeahead: false });
    expect(out.filled).toBe(false);
    expect(clicks).toBe(1);
  });

  test("Req 7: tracker indexes promoted combobox wrapper so wrapper, toggle, and popup option clicks record pending answers and fire onCorrection", async () => {
    const fireTrusted = (el: FElement, type: string) => {
      const ev = new FEvent(type, { bubbles: true, cancelable: true });
      ev.trusted = true;
      el.dispatchEvent(ev);
    };

    const buildTrackerCase = () => {
      const doc = makeDoc();
      const wrapper = doc.el("div", { role: "combobox", "aria-label": "Country", "aria-controls": "lb-tr-country" });
      const display = doc.el("span", {}, "");
      const input = doc.el("input", { type: "text" }) as FInput;
      const toggle = doc.el("button", { type: "button", "aria-haspopup": "listbox", "aria-label": "Toggle" }, "v");
      wrapper.append(display, input, toggle);
      doc.body.append(wrapper);
      const list = doc.el("div", { role: "listbox", id: "lb-tr-country" });
      const opt1 = doc.el("div", { role: "option" }, "Alpha Land");
      const opt2 = doc.el("div", { role: "option" }, "Beta Republic");
      for (const opt of [opt1, opt2]) {
        opt.addEventListener("click", () => {
          display.textContent = opt.textContent;
          input.value = opt.textContent;
        });
      }
      list.append(opt1, opt2);
      doc.body.append(list);

      const corrections: string[] = [];
      const tracker = createTracker({
        doc: doc as unknown as Document,
        host: "boards.example.test",
        getBank: async () => emptyBank(),
        send: async () => ({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
        isTrusted: (ev) => (ev as unknown as FEvent).trusted === true,
        commitMs: 10,
        onCorrection: (ref) => { corrections.push(ref.info.label); },
      });
      return { doc, wrapper, display, input, toggle, opt1, opt2, tracker, corrections };
    };

    // 1. Clicking wrapper + option records selection in pending.
    {
      const c = buildTrackerCase();
      fireTrusted(c.wrapper, "pointerdown");
      fireTrusted(c.opt1, "click");
      expect(c.tracker.pendingCount()).toBe(1);
      c.tracker.dispose();
    }

    // 2. Clicking toggle button + option records selection in pending.
    {
      const c = buildTrackerCase();
      fireTrusted(c.toggle, "pointerdown");
      fireTrusted(c.opt1, "click");
      expect(c.tracker.pendingCount()).toBe(1);
      c.tracker.dispose();
    }

    // 3. Clicking popup [role=option] directly (without prior input click) resolves via popupOwner -> wrapper -> FieldRef,
    //    records pending, and fires onCorrection when the field was filled by Vani.
    {
      const c = buildTrackerCase();
      const ref = scanForm(c.doc as unknown as Document).refs[0]!;
      const filled = await fillRef(ref, match("country", ["Alpha Land"]), { typeahead: false });
      expect(filled.filled).toBe(true);

      // User manually opens via toggle and picks a different option in the wrapper-owned popup.
      fireTrusted(c.toggle, "pointerdown");
      fireTrusted(c.opt2, "click");
      expect(c.tracker.pendingCount()).toBe(1);
      expect(c.corrections).toEqual(["Country"]);
      c.tracker.dispose();
    }
  });
});

describe("multi-select detection stays on the widget's own wrapper", () => {
  test("a page-level multi-select container 5 to 7 levels up does not make a single widget multi", () => {
    for (const depth of [5, 6, 7]) {
      const doc = makeDoc();
      const section = doc.el("section", { class: "multi-select-questions" });
      let cur = section;
      for (let i = 1; i < depth; i++) {
        const inner = doc.el("div", { class: `row-${i}` });
        cur.append(inner);
        cur = inner;
      }
      const text = doc.el("input", { type: "text", "aria-label": "Preferred name" }) as FInput;
      const trigger = doc.el("div", { role: "combobox", "aria-label": "Office", tabindex: "0" });
      cur.append(text, trigger);
      doc.body.append(section);
      expect(isMultiWidget(text as unknown as HTMLElement)).toBe(false);
      expect(isMultiWidget(trigger as unknown as HTMLElement)).toBe(false);
    }
  });

  test("a promoted input still finds its own multi wrapper up to COMBO_WRAPPER_DEPTH levels up", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", class: "custom-multi-select", "aria-label": "Skills" });
    let cur = wrapper;
    for (let i = 1; i < COMBO_WRAPPER_DEPTH; i++) {
      const inner = doc.el("div", { class: `layer-${i}` });
      cur.append(inner);
      cur = inner;
    }
    const input = doc.el("input", { type: "text" }) as FInput;
    cur.append(input);
    doc.body.append(wrapper);
    expect(isMultiWidget(input as unknown as HTMLElement)).toBe(true);
  });
});

describe("a wrapper combobox's shown value leaves out its label", () => {
  // <div role=combobox aria-label=Country><span>Country</span><span>Canada</span><input></div>: the wrapper's text is
  // "Country" + "Canada"; only "Canada" is the chosen value.
  test("a label element inside the wrapper is not part of the value", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Country" });
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(doc.el("span", {}, "Country"), doc.el("span", {}, "Canada"), input);
    doc.body.append(wrapper);
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["Canada"]);
    // An un-cleared search query in the input still loses to the shown value.
    input.value = "can";
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["Canada"]);
  });

  test("an aria-labelledby element inside the wrapper is not part of the value", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-labelledby": "lbl-ctry" });
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(doc.el("span", { id: "lbl-ctry" }, "Country of residence"), doc.el("span", {}, "Canada"), input);
    doc.body.append(wrapper);
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["Canada"]);
  });

  test("a wrapper showing only its label falls back to the input's value", () => {
    const doc = makeDoc();
    const wrapper = doc.el("div", { role: "combobox", "aria-label": "Country" });
    const input = doc.el("input", { type: "text" }) as FInput;
    wrapper.append(doc.el("label", {}, "Country"), input);
    doc.body.append(wrapper);
    input.value = "Canada";
    expect(readWidgetValue(input as unknown as HTMLElement)).toEqual(["Canada"]);
  });
});
