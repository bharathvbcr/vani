import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import {
  MAX_LABEL,
  OWN_TEXT_SKIP,
  byIds,
  comboOptionText,
  optionLabel,
  ownText,
} from "../src/optiontext";
import {
  MAX_LABEL as EXTRACT_MAX_LABEL,
  OWN_TEXT_SKIP as EXTRACT_OWN_TEXT_SKIP,
  comboOptions,
  committedWidgetValue,
  ownText as extractOwnText,
  readRefValue,
  scanForm,
} from "../src/extract";
import { fillAll, fillRef } from "../src/fill";
import { matchField } from "../src/match";
import { MAX_PROMPT_LABEL, promptLabel } from "../src/workdayprompt";
import { FDocument, FElement, FInput, installGlobals, restoreGlobals } from "./wddom";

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

function makeDoc(): FDocument {
  const doc = new FDocument();
  (doc.defaultView as unknown as { MutationObserver: typeof LiveMO }).MutationObserver = LiveMO;
  return doc;
}

function wireNativeChoice(input: FInput, group?: FInput[]): void {
  input.addEventListener("click", () => {
    if (input.type === "radio") {
      for (const peer of group ?? [input]) peer.checked = false;
      input.checked = true;
    } else {
      input.checked = !input.checked;
    }
  });
}

function makeBank(entries: Array<{ key: string; labels: string[]; kind: Answer["kind"]; value: string[] }>): Bank {
  const b = emptyBank();
  for (const e of entries) {
    b.answers[e.key] = {
      key: e.key,
      labels: e.labels,
      kind: e.kind,
      value: e.value,
      sensitivity: "standard",
      signatures: [],
      uses: 2,
      fills: 0,
      updatedAt: "2026-12-01T00:00:00Z",
      review: false,
    };
  }
  return b;
}

describe("optiontext shared module contract", () => {
  test("optiontext.ts has zero imports from extract.ts or fill.ts and extract.ts re-exports OWN_TEXT_SKIP/ownText/MAX_LABEL", () => {
    const src = readFileSync(join(import.meta.dir, "..", "src", "optiontext.ts"), "utf8");
    expect(src).not.toMatch(/from\s+["']\.\/extract["']/);
    expect(src).not.toMatch(/from\s+["']\.\/fill["']/);
    expect(EXTRACT_OWN_TEXT_SKIP).toBe(OWN_TEXT_SKIP);
    expect(extractOwnText).toBe(ownText);
    expect(EXTRACT_MAX_LABEL).toBe(MAX_LABEL);
  });

  test("preserves MAX_LABEL truncation in ownText, optionLabel, and comboOptionText", () => {
    const doc = makeDoc();
    const long = "A".repeat(MAX_LABEL + 50);
    const opt = doc.el("div", { role: "option" }, long);
    doc.body.append(opt);
    expect(ownText(opt as unknown as Element)).toHaveLength(MAX_LABEL);
    expect(comboOptionText(opt as unknown as Element)).toHaveLength(MAX_LABEL);
    expect(optionLabel(opt as unknown as HTMLElement)).toHaveLength(MAX_LABEL);
  });

  test("comboOptionText prefers visible ownText over verbose aria-label and falls back to aria-labelledby / aria-label when ownText is empty", () => {
    const doc = makeDoc();
    doc.body.append(doc.el("span", { id: "lbl-ca" }, "Canada"));

    const withVerboseAria = doc.el(
      "div",
      { role: "option", "aria-label": "United States (North America, primary region)" },
      doc.el("span", { "aria-hidden": "true" }, "*"),
      " United States",
    );
    const withLabelledBy = doc.el(
      "div",
      { role: "option", "aria-labelledby": "lbl-ca" },
      doc.el("span", { "aria-hidden": "true" }, "*"),
    );
    const withAriaLabelOnly = doc.el(
      "div",
      { role: "option", "aria-label": "Germany" },
      doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser")),
    );
    doc.body.append(withVerboseAria, withLabelledBy, withAriaLabelOnly);

    expect(comboOptionText(withVerboseAria as unknown as Element)).toBe("United States");
    expect(comboOptionText(withLabelledBy as unknown as Element)).toBe("Canada");
    expect(comboOptionText(withAriaLabelOnly as unknown as Element)).toBe("Germany");
    expect(byIds("lbl-ca", withLabelledBy as unknown as Element)).toBe("Canada");
  });
});

describe("five reproduced ATS option-label mismatch cases end-to-end", () => {
  const HOST = "jobs.example.com";

  test("case 1: native radio group labeled via aria-labelledby fills through scanForm -> matchField -> fillAll", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Are you legally authorized to work?"));
    const yesText = doc.el("span", { id: "auth-yes-lbl" }, "Yes");
    const noText = doc.el("span", { id: "auth-no-lbl" }, "No");
    const rYes = doc.el("input", { type: "radio", name: "work_auth", value: "opt_1", "aria-labelledby": "auth-yes-lbl" }) as FInput;
    const rNo = doc.el("input", { type: "radio", name: "work_auth", value: "opt_2", "aria-labelledby": "auth-no-lbl" }) as FInput;
    wireNativeChoice(rYes, [rYes, rNo]);
    wireNativeChoice(rNo, [rYes, rNo]);
    fs.append(rYes, yesText, rNo, noText);
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    expect(refs).toHaveLength(1);
    expect(refs[0]!.info.options).toEqual(["Yes", "No"]);

    const bank = makeBank([
      { key: "work_auth", labels: ["Are you legally authorized to work?"], kind: "radio", value: ["Yes"] },
    ]);
    expect(matchField(refs[0]!.info, bank, HOST)).not.toBeNull();

    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes).toHaveLength(1);
    expect(outcomes[0]!.filled).toBe(true);
    expect(rYes.checked).toBe(true);
    expect(rNo.checked).toBe(false);
    expect(readRefValue(refs[0]!)).toEqual(["Yes"]);
  });

  test("case 2: native radio group with inline svg fallback text inside label fills cleanly", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Work Arrangement"));
    const rRemote = doc.el("input", { type: "radio", name: "arrangement", value: "r1" }) as FInput;
    const rOnsite = doc.el("input", { type: "radio", name: "arrangement", value: "r2" }) as FInput;
    wireNativeChoice(rRemote, [rRemote, rOnsite]);
    wireNativeChoice(rOnsite, [rRemote, rOnsite]);
    const lRemote = doc.el(
      "label",
      {},
      rRemote,
      doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser"), doc.el("text", {}, "SVGs not supported by this browser")),
      "Remote",
    );
    const lOnsite = doc.el(
      "label",
      {},
      rOnsite,
      doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser")),
      "On-site",
    );
    fs.append(lRemote, lOnsite);
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    expect(refs).toHaveLength(1);
    expect(refs[0]!.info.options).toEqual(["Remote", "On-site"]);

    const bank = makeBank([
      { key: "arrangement", labels: ["Work Arrangement"], kind: "radio", value: ["Remote"] },
    ]);
    expect(matchField(refs[0]!.info, bank, HOST)).not.toBeNull();

    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes[0]!.filled).toBe(true);
    expect(rRemote.checked).toBe(true);
    expect(readRefValue(refs[0]!)).toEqual(["Remote"]);
  });

  test("case 3: native checkbox group with aria-hidden decorative children inside label fills cleanly", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Preferred Locations"));
    const cSf = doc.el("input", { type: "checkbox", name: "locs", value: "sf" }) as FInput;
    const cNy = doc.el("input", { type: "checkbox", name: "locs", value: "ny" }) as FInput;
    const cAu = doc.el("input", { type: "checkbox", name: "locs", value: "au" }) as FInput;
    wireNativeChoice(cSf);
    wireNativeChoice(cNy);
    wireNativeChoice(cAu);
    fs.append(
      doc.el("label", {}, cSf, doc.el("span", { "aria-hidden": "true" }, "[check]"), " San Francisco"),
      doc.el("label", {}, cNy, doc.el("span", { "aria-hidden": "true" }, "[check]"), " New York"),
      doc.el("label", {}, cAu, doc.el("span", { "aria-hidden": "true" }, "[check]"), " Austin"),
    );
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    expect(refs).toHaveLength(1);
    expect(refs[0]!.info.options).toEqual(["San Francisco", "New York", "Austin"]);

    const bank = makeBank([
      { key: "locs", labels: ["Preferred Locations"], kind: "checkbox", value: ["San Francisco", "Austin"] },
    ]);
    expect(matchField(refs[0]!.info, bank, HOST)).not.toBeNull();

    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes[0]!.filled).toBe(true);
    expect(cSf.checked).toBe(true);
    expect(cNy.checked).toBe(false);
    expect(cAu.checked).toBe(true);
    expect(readRefValue(refs[0]!)).toEqual(["San Francisco", "Austin"]);
  });

  test("case 4: ARIA combobox with aria-hidden icons and svg fallbacks in options and SINGLE display fills and passes readback", async () => {
    const doc = makeDoc();
    const wrap = doc.el("div", { class: "select-control" });
    const singleVal = doc.el("div", { class: "select__single-value" });
    const trigger = doc.el("input", {
      type: "text",
      role: "combobox",
      "aria-label": "Country",
      "aria-controls": "country-lb",
      "aria-expanded": "false",
    }) as FInput;
    wrap.append(singleVal, trigger);
    const lb = doc.el("div", { role: "listbox", id: "country-lb" });
    doc.body.append(wrap, lb);

    const renderOptions = () => {
      lb.childNodes.length = 0;
      const items = [
        { text: "United States", icon: "flag-us" },
        { text: "Canada", icon: "flag-ca" },
      ];
      for (const item of items) {
        const opt = doc.el(
          "div",
          { role: "option" },
          doc.el("span", { "aria-hidden": "true" }, "check-icon"),
          doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser")),
          ` ${item.text}`,
        );
        opt.addEventListener("click", () => {
          singleVal.childNodes.length = 0;
          singleVal.append(
            doc.el("span", { "aria-hidden": "true" }, item.icon),
            doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser")),
            ` ${item.text}`,
          );
          lb.childNodes.length = 0;
          trigger.setAttribute("aria-expanded", "false");
          notifyMutations();
        });
        lb.append(opt);
      }
      trigger.setAttribute("aria-expanded", "true");
      notifyMutations();
    };
    trigger.addEventListener("click", renderOptions);

    const { refs } = scanForm(doc as unknown as Document);
    expect(refs).toHaveLength(1);

    const bank = makeBank([
      { key: "country", labels: ["Country"], kind: "select", value: ["United States"] },
    ]);
    expect(matchField(refs[0]!.info, bank, HOST)).not.toBeNull();

    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes[0]!.filled).toBe(true);
    expect(committedWidgetValue(trigger as unknown as HTMLElement)).toEqual(["United States"]);
    expect(readRefValue(refs[0]!)).toEqual(["United States"]);
  });

  test("case 5: ARIA combobox with aria-labelledby options (empty ownText) fills and passes readback, while verbose aria-label does not override visible ownText", async () => {
    const doc = makeDoc();
    doc.body.append(
      doc.el("span", { id: "dept-eng" }, "Engineering"),
      doc.el("span", { id: "dept-des" }, "Design"),
    );

    const trigger = doc.el("button", {
      type: "button",
      role: "combobox",
      "aria-label": "Department",
      "aria-controls": "dept-lb",
      "aria-expanded": "false",
    }, "Select...");
    const lb = doc.el("div", { role: "listbox", id: "dept-lb" });
    doc.body.append(trigger, lb);

    const renderOptions = () => {
      lb.childNodes.length = 0;
      const optEng = doc.el(
        "div",
        { role: "option", "aria-labelledby": "dept-eng" },
        doc.el("span", { "aria-hidden": "true" }, "*"),
      );
      const optDes = doc.el(
        "div",
        { role: "option", "aria-labelledby": "dept-des" },
        doc.el("span", { "aria-hidden": "true" }, "*"),
      );
      for (const [opt, label] of [[optEng, "Engineering"], [optDes, "Design"]] as const) {
        opt.addEventListener("click", () => {
          trigger.childNodes.length = 0;
          trigger.append(label);
          opt.setAttribute("aria-selected", "true");
          lb.childNodes.length = 0;
          trigger.setAttribute("aria-expanded", "false");
          notifyMutations();
        });
        lb.append(opt);
      }
      trigger.setAttribute("aria-expanded", "true");
      notifyMutations();
    };
    trigger.addEventListener("click", renderOptions);

    const { refs } = scanForm(doc as unknown as Document);
    expect(refs).toHaveLength(1);

    const bank = makeBank([
      { key: "department", labels: ["Department"], kind: "select", value: ["Engineering"] },
    ]);
    expect(matchField(refs[0]!.info, bank, HOST)).not.toBeNull();

    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes[0]!.filled).toBe(true);
    expect(readRefValue(refs[0]!)).toEqual(["Engineering"]);

    // Also verify verbose aria-label on an option with visible ownText does not break readback.
    const doc2 = makeDoc();
    const trig2 = doc2.el("button", {
      type: "button",
      role: "combobox",
      "aria-label": "Role Level",
      "aria-controls": "lvl-lb",
    }, "Select...");
    const lb2 = doc2.el("div", { role: "listbox", id: "lvl-lb" });
    doc2.body.append(trig2, lb2);
    trig2.addEventListener("click", () => {
      lb2.childNodes.length = 0;
      const opt = doc2.el("div", { role: "option", "aria-label": "Senior (5+ years experience)" }, "Senior");
      opt.addEventListener("click", () => {
        trig2.childNodes.length = 0;
        trig2.append("Senior");
        lb2.childNodes.length = 0;
        notifyMutations();
      });
      lb2.append(opt);
      notifyMutations();
    });
    const scan2 = scanForm(doc2 as unknown as Document);
    const bank2 = makeBank([{ key: "level", labels: ["Role Level"], kind: "select", value: ["Senior"] }]);
    const out2 = await fillAll(scan2.refs, bank2, HOST);
    expect(out2[0]!.filled).toBe(true);
  });
});

describe("setGroup guards, workdayprompt alignment, and scan-to-fill parity", () => {
  const HOST = "jobs.example.com";

  test("setGroup rejects fill when post-click optionLabel text mutates", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Sponsorship"));
    const rYes = doc.el("input", { type: "radio", name: "sponsor", value: "y" }) as FInput;
    const rNo = doc.el("input", { type: "radio", name: "sponsor", value: "n" }) as FInput;
    const lYes = doc.el("label", {}, rYes, "Yes");
    const lNo = doc.el("label", {}, rNo, "No");
    rYes.addEventListener("click", () => {
      rYes.checked = true;
      // Adversarial page mutates the label text during click.
      lYes.childNodes.length = 0;
      lYes.append(rYes, "Different Label");
    });
    fs.append(lYes, lNo);
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    const bank = makeBank([
      { key: "sponsor", labels: ["Sponsorship"], kind: "radio", value: ["Yes"] },
    ]);
    const outcomes = await fillAll(refs, bank, HOST);
    expect(outcomes[0]!.filled).toBe(false);
    expect(outcomes[0]!.reason).toBe("no_option");
  });

  test("setGroup falls back to optionLabel when scanned ref.info.options length differs from ref.els", async () => {
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Relocation"));
    const rYes = doc.el("input", { type: "radio", name: "reloc", value: "1", "aria-labelledby": "reloc-yes" }) as FInput;
    const rNo = doc.el("input", { type: "radio", name: "reloc", value: "2", "aria-labelledby": "reloc-no" }) as FInput;
    wireNativeChoice(rYes, [rYes, rNo]);
    wireNativeChoice(rNo, [rYes, rNo]);
    fs.append(
      rYes,
      doc.el("span", { id: "reloc-yes" }, "Yes"),
      rNo,
      doc.el("span", { id: "reloc-no" }, "No"),
    );
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    const ref = refs[0]!;
    // Simulate stale/mismatched scanned options length.
    ref.info.options = ["Stale Only"];
    const m = {
      answer: makeBank([{ key: "reloc", labels: ["Relocation"], kind: "radio", value: ["Yes"] }]).answers["reloc"]!,
      via: "label" as const,
      score: 0.95,
      value: ["Yes"],
      review: false,
    };
    const res = await fillRef(ref, m, { overwrite: true });
    expect(res.filled).toBe(true);
    expect(rYes.checked).toBe(true);
  });

  test("setGroup reads the options as they are at fill time, not as the scan saw them", async () => {
    // The page re-rendered the group between scan and Fill with the same number of options in another order. A fill keyed on
    // the scanned labels would click the input now labelled "No" and, as that label does not change on the click, report it filled.
    const doc = makeDoc();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Relocation"));
    const r1 = doc.el("input", { type: "radio", name: "reloc", value: "1", "aria-labelledby": "reloc-1" }) as FInput;
    const r2 = doc.el("input", { type: "radio", name: "reloc", value: "2", "aria-labelledby": "reloc-2" }) as FInput;
    wireNativeChoice(r1, [r1, r2]);
    wireNativeChoice(r2, [r1, r2]);
    const s1 = doc.el("span", { id: "reloc-1" }, "Yes");
    const s2 = doc.el("span", { id: "reloc-2" }, "No");
    fs.append(r1, s1, r2, s2);
    doc.body.append(fs);

    const { refs } = scanForm(doc as unknown as Document);
    const ref = refs[0]!;
    expect(ref.info.options).toEqual(["Yes", "No"]);
    s1.textContent = "No";
    s2.textContent = "Yes";
    const m = {
      answer: makeBank([{ key: "reloc", labels: ["Relocation"], kind: "radio", value: ["Yes"] }]).answers["reloc"]!,
      via: "label" as const,
      score: 0.95,
      value: ["Yes"],
      review: false,
    };
    const res = await fillRef(ref, m, { overwrite: true });
    expect(res.filled).toBe(true);
    expect(r2.checked).toBe(true);
    expect(r1.checked).toBe(false);
  });

  test("workdayprompt promptLabel uses ownText fallback when data-automation-label is absent and preserves truncation sentinel", () => {
    const doc = makeDoc();
    const optNoAttr = doc.el(
      "div",
      { "data-automation-id": "promptOption" },
      doc.el("svg", {}, doc.el("title", {}, "SVGs not supported by this browser")),
      doc.el("span", { "aria-hidden": "true" }, "icon"),
      " Computer Science",
    );
    const optWithAttr = doc.el(
      "div",
      { "data-automation-id": "promptOption", "data-automation-label": "Data Science" },
      "Ignored inner text",
    );
    const overlong = doc.el(
      "div",
      { "data-automation-id": "promptOption" },
      "X".repeat(MAX_PROMPT_LABEL + 20),
    );
    doc.body.append(optNoAttr, optWithAttr, overlong);

    expect(promptLabel(optNoAttr as unknown as Element)).toBe("Computer Science");
    expect(promptLabel(optWithAttr as unknown as Element)).toBe("Data Science");
    expect(promptLabel(overlong as unknown as Element)).toHaveLength(MAX_PROMPT_LABEL + 1);
  });

  test("parity: scanForm, comboOptions, fillAll, and readback produce identical labels for native groups and ARIA comboboxes", async () => {
    const doc = makeDoc();

    // 1. Native radio group mixing aria-labelledby, svg fallback, and aria-hidden
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Primary Track"));
    const r1 = doc.el("input", { type: "radio", name: "track", value: "t1", "aria-labelledby": "track-be" }) as FInput;
    const r2 = doc.el("input", { type: "radio", name: "track", value: "t2" }) as FInput;
    const r3 = doc.el("input", { type: "radio", name: "track", value: "t3" }) as FInput;
    wireNativeChoice(r1, [r1, r2, r3]);
    wireNativeChoice(r2, [r1, r2, r3]);
    wireNativeChoice(r3, [r1, r2, r3]);
    fs.append(
      r1,
      doc.el("span", { id: "track-be" }, doc.el("span", { "aria-hidden": "true" }, "#"), " Backend"),
      doc.el("label", {}, r2, doc.el("svg", {}, doc.el("title", {}, "SVGs not supported")), " Frontend"),
      doc.el("label", {}, r3, doc.el("span", { "aria-hidden": "true" }, "*"), " Systems"),
    );

    // 2. ARIA combobox with pre-rendered owned listbox mixing svg, aria-hidden, and aria-labelledby
    doc.body.append(doc.el("span", { id: "cb-opt-3" }, "Hybrid"));
    const comboWrap = doc.el("div", { class: "combo-wrap" });
    const single = doc.el("div", { class: "combo__single-value" });
    const combo = doc.el("input", {
      type: "text",
      role: "combobox",
      "aria-label": "Schedule",
      "aria-controls": "sched-lb",
    }) as FInput;
    comboWrap.append(single, combo);
    const lb = doc.el("div", { role: "listbox", id: "sched-lb" });
    const o1 = doc.el("div", { role: "option" }, doc.el("span", { "aria-hidden": "true" }, "v"), " Full-time");
    const o2 = doc.el("div", { role: "option" }, doc.el("svg", {}, doc.el("title", {}, "SVGs not supported")), " Contract");
    const o3 = doc.el("div", { role: "option", "aria-labelledby": "cb-opt-3" }, doc.el("span", { "aria-hidden": "true" }, "*"));
    for (const [o, cleanVal] of [[o1, "Full-time"], [o2, "Contract"], [o3, "Hybrid"]] as const) {
      o.addEventListener("click", () => {
        for (const peer of [o1, o2, o3]) peer.removeAttribute("aria-selected");
        o.setAttribute("aria-selected", "true");
        single.childNodes.length = 0;
        single.append(doc.el("span", { "aria-hidden": "true" }, "dot"), ` ${cleanVal}`);
        notifyMutations();
      });
      lb.append(o);
    }
    doc.body.append(fs, comboWrap, lb);

    const { refs } = scanForm(doc as unknown as Document);
    const radioRef = refs.find(r => r.info.label === "Primary Track")!;
    const comboRef = refs.find(r => r.info.label === "Schedule")!;

    // Scan vs shared helper parity
    const expectedRadio = ["Backend", "Frontend", "Systems"];
    expect(radioRef.info.options).toEqual(expectedRadio);
    expect(radioRef.els.map(e => optionLabel(e))).toEqual(expectedRadio);

    const expectedCombo = ["Full-time", "Contract", "Hybrid"];
    expect(comboRef.info.options).toEqual(expectedCombo);
    expect(comboOptions(combo as unknown as HTMLElement)).toEqual(expectedCombo);
    expect([o1, o2, o3].map(e => comboOptionText(e as unknown as Element))).toEqual(expectedCombo);

    // Fill & readback parity
    const bank = makeBank([
      { key: "track", labels: ["Primary Track"], kind: "radio", value: ["Systems"] },
      { key: "schedule", labels: ["Schedule"], kind: "select", value: ["Hybrid"] },
    ]);
    const outcomes = await fillAll([radioRef, comboRef], bank, HOST);
    expect(outcomes.map(o => o.filled)).toEqual([true, true]);
    expect(readRefValue(radioRef)).toEqual(["Systems"]);
    expect(committedWidgetValue(combo as unknown as HTMLElement)).toEqual(["Hybrid"]);
    expect(readRefValue(comboRef)).toEqual(["Hybrid"]);
  });
});
