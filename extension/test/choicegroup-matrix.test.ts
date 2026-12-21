import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { choiceModeOf, hasChoiceValue, isChoiceOn } from "../src/choicegroup";
import { readRefValue, sameValues, scanForm } from "../src/extract";
import { beginFill, fillAll, undoFill } from "../src/fill";
import { WIDGETS } from "../src/fillreportwire";
import { auditForm, hasValue as auditHasValue } from "../src/formaudit";
import { valueChoice } from "../src/match";
import { evaluateWrites } from "../src/readback";
import { askableChoice } from "../src/suggest";
import { emptyBank, type Answer, type FieldInfo } from "../src/types";
import { mergeCapture } from "../src/bank";
import { FDocument, type FElement, installGlobals, restoreGlobals } from "./wddom";

const NOW = new Date("2026-12-20T00:00:00.000Z");

beforeAll(() => { installGlobals(); });
afterAll(() => { restoreGlobals(); });

function wireNativeCheckbox(el: FElement): FElement {
  el.addEventListener("click", () => {
    el.checked = !el.checked;
  });
  return el;
}

function wireNativeRadios(els: FElement[]): void {
  for (const el of els) {
    el.addEventListener("click", () => {
      for (const other of els) other.checked = other === el;
    });
  }
}

function wireAriaToggle(el: FElement, attr: "aria-checked" | "aria-pressed"): FElement {
  el.addEventListener("click", () => {
    el.setAttribute(attr, el.getAttribute(attr) === "true" ? "false" : "true");
  });
  return el;
}

function wireAriaSingle(els: FElement[], attr: "aria-checked" | "aria-pressed", toggleOff = false): void {
  for (const el of els) {
    el.addEventListener("click", () => {
      const was = el.getAttribute(attr) === "true";
      if (toggleOff && was) {
        el.setAttribute(attr, "false");
        return;
      }
      for (const other of els) other.setAttribute(attr, other === el ? "true" : "false");
    });
  }
}

function bankWith(entries: Array<{ info: FieldInfo; value: string[] }>) {
  return mergeCapture(
    emptyBank(),
    entries.map(e => ({ ...e.info, value: e.value })),
    "jobs.example.invalid",
    NOW,
  ).bank;
}

describe("choicegroup adapter matrix: single-toggle, single-choice, multi-choice across native, ARIA, and aria-pressed", () => {
  test("single-toggle: native checkbox, ARIA checkbox/switch, and standalone aria-pressed share extraction, audit, fill, readback, and undo", async () => {
    const doc = new FDocument();

    const nativeCb = wireNativeCheckbox(doc.el("input", { type: "checkbox", id: "t-native", required: "" }));
    const ariaCb = wireAriaToggle(doc.el("div", { role: "checkbox", id: "t-aria-cb", "aria-checked": "false", "aria-required": "true", tabindex: "0" }, "Accept code of conduct"), "aria-checked");
    const ariaSw = wireAriaToggle(doc.el("div", { role: "switch", id: "t-aria-sw", "aria-checked": "false", "aria-required": "true", tabindex: "0" }, "Enable status updates"), "aria-checked");
    const pressedSolo = wireAriaToggle(doc.el("button", { type: "button", id: "t-pressed", "aria-pressed": "false", "aria-required": "true" }, "Receive job alerts"), "aria-pressed");

    doc.body.append(
      doc.el("div", { class: "field" }, doc.el("label", { for: "t-native" }, nativeCb, "I agree to terms")),
      doc.el("div", { class: "field" }, ariaCb),
      doc.el("div", { class: "field" }, ariaSw),
      doc.el("div", { class: "field" }, pressedSolo),
    );

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(4);
    for (const r of refs) {
      expect(WIDGETS as readonly string[]).toContain(r.widget);
      expect(choiceModeOf(r)).toBe("single-toggle");
      expect(r.info.kind).toBe("checkbox");
      expect(r.info.required).toBe(true);
      expect(r.info.value).toEqual([]);
      expect(sameValues(readRefValue(r), r.info.value)).toBe(true);
      expect(hasChoiceValue(r)).toBe(false);
      expect(auditHasValue(r)).toBe(false);
      expect(askableChoice(r)).toBeNull();
    }

    const beforeAudit = auditForm(refs);
    expect(beforeAudit.totalFields).toBe(4);
    expect(beforeAudit.missedCount).toBe(4);
    expect(beforeAudit.isReadyToSubmit).toBe(false);
    expect(beforeAudit.missed.every(m => m.reason === "empty_required")).toBe(true);

    const bank = bankWith(refs.map(r => ({ info: r.info, value: ["yes"] })));
    beginFill();
    const outcomes = await fillAll(refs, bank, "jobs.example.invalid");
    expect(outcomes.every(o => o.filled)).toBe(true);

    const afterRefs = scanForm(doc as unknown as Document).refs;
    for (const r of afterRefs) {
      expect(isChoiceOn(r.els[0]!)).toBe(true);
      expect(r.info.value).toEqual(["yes"]);
      expect(readRefValue(r)).toEqual(["yes"]);
      expect(auditHasValue(r)).toBe(true);
    }
    expect(evaluateWrites(afterRefs).every(w => w.held)).toBe(true);
    expect(auditForm(afterRefs).isReadyToSubmit).toBe(true);

    await undoFill();
    for (const r of scanForm(doc as unknown as Document).refs) {
      expect(isChoiceOn(r.els[0]!)).toBe(false);
      expect(r.info.value).toEqual([]);
      expect(readRefValue(r)).toEqual([]);
      expect(auditHasValue(r)).toBe(false);
    }
    expect(auditForm(scanForm(doc as unknown as Document).refs).missedCount).toBe(4);
  });

  test("single-toggle keeps saved answer bank compatibility for previously captured yes/no answers", async () => {
    const doc = new FDocument();
    const cb = wireNativeCheckbox(doc.el("input", { type: "checkbox", id: "opt-in" }));
    doc.body.append(doc.el("label", { for: "opt-in" }, cb, "Subscribe to newsletter"));

    const ref = scanForm(doc as unknown as Document).refs[0]!;
    const savedNo: Answer = {
      key: "subscribe to newsletter",
      labels: ["subscribe to newsletter"],
      kind: "checkbox",
      value: ["no"],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: NOW.toISOString(),
    };
    expect(valueChoice(ref.info, savedNo)).toEqual({ value: ["no"], inferred: false });

    const bank = { ...emptyBank(), answers: { [savedNo.key]: savedNo } };
    beginFill();
    const outcomes = await fillAll([ref], bank, "jobs.example.invalid");
    expect(outcomes[0]?.filled).toBe(true);
    expect(cb.checked).toBe(false);
    expect(readRefValue(ref)).toEqual([]);
    expect(evaluateWrites([ref]).every(w => w.held)).toBe(true);
  });

  test("single-choice: nameless native radios in separate containers do not collide; ARIA radios and aria-pressed fill and restore", async () => {
    const doc = new FDocument();

    // Two nameless native radio groups in separate containers (fieldset + plain div row)
    const r1a = doc.el("input", { type: "radio", required: "" });
    const r1b = doc.el("input", { type: "radio" });
    wireNativeRadios([r1a, r1b]);
    const fs1 = doc.el("fieldset", {},
      doc.el("legend", {}, "Preferred work mode"),
      doc.el("label", {}, r1a, "Remote"),
      doc.el("label", {}, r1b, "Hybrid"),
    );

    const r2a = doc.el("input", { type: "radio", required: "" });
    const r2b = doc.el("input", { type: "radio" });
    wireNativeRadios([r2a, r2b]);
    const div2 = doc.el("div", { class: "question" },
      doc.el("span", {}, "Open to travel?"),
      doc.el("label", {}, r2a, "Yes"),
      doc.el("label", {}, r2b, "No"),
    );

    // ARIA radiogroup
    const ar1 = doc.el("div", { role: "radio", "aria-checked": "false", tabindex: "0" }, "Full-time");
    const ar2 = doc.el("div", { role: "radio", "aria-checked": "false", tabindex: "0" }, "Contract");
    wireAriaSingle([ar1, ar2], "aria-checked");
    const ariaGroup = doc.el("div", { role: "radiogroup", "aria-label": "Employment type", "aria-required": "true" }, ar1, ar2);

    // aria-pressed single-choice group
    const ap1 = doc.el("button", { type: "button", "aria-pressed": "false" }, "Morning");
    const ap2 = doc.el("button", { type: "button", "aria-pressed": "false" }, "Evening");
    wireAriaSingle([ap1, ap2], "aria-pressed", true);
    const pressedGroup = doc.el("fieldset", { "aria-required": "true" }, doc.el("legend", {}, "Preferred shift"), ap1, ap2);

    doc.body.append(fs1, div2, ariaGroup, pressedGroup);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(4);
    expect(refs.map(r => r.info.label)).toEqual([
      "Preferred work mode",
      "Open to travel?",
      "Employment type",
      "Preferred shift",
    ]);
    expect(refs.map(r => r.info.options)).toEqual([
      ["Remote", "Hybrid"],
      ["Yes", "No"],
      ["Full-time", "Contract"],
      ["Morning", "Evening"],
    ]);
    for (const r of refs) {
      expect(WIDGETS as readonly string[]).toContain(r.widget);
      expect(choiceModeOf(r)).toBe("single-choice");
      expect(r.info.kind).toBe("radio");
      expect(r.info.value).toEqual([]);
      expect(sameValues(readRefValue(r), r.info.value)).toBe(true);
      expect(auditHasValue(r)).toBe(false);
      expect(askableChoice(r)).toEqual(r.info.options);
    }

    expect(auditForm(refs).missedCount).toBe(4);

    const bank = bankWith([
      { info: refs[0]!.info, value: ["Hybrid"] },
      { info: refs[1]!.info, value: ["No"] },
      { info: refs[2]!.info, value: ["Full-time"] },
      { info: refs[3]!.info, value: ["Evening"] },
    ]);
    beginFill();
    const outcomes = await fillAll(refs, bank, "jobs.example.invalid");
    expect(outcomes.every(o => o.filled)).toBe(true);

    const afterRefs = scanForm(doc as unknown as Document).refs;
    expect(afterRefs.map(r => r.info.value)).toEqual([["Hybrid"], ["No"], ["Full-time"], ["Evening"]]);
    expect(afterRefs.every(r => sameValues(readRefValue(r), r.info.value))).toBe(true);
    expect(evaluateWrites(afterRefs).every(w => w.held)).toBe(true);
    expect(auditForm(afterRefs).isReadyToSubmit).toBe(true);

    await undoFill();
    expect(readRefValue(refs[0]!)).toEqual([]);
    expect(readRefValue(refs[1]!)).toEqual([]);
    // [role=radio] with no prior selection cannot be clicked blank; aria-pressed can.
    expect(readRefValue(refs[3]!)).toEqual([]);
  });

  test("multi-choice: nameless native checkboxes, ARIA checkbox groups, and multi-select aria-pressed fill all options, read back, and undo", async () => {
    const doc = new FDocument();

    // Nameless native checkbox group inside fieldset
    const nc1 = wireNativeCheckbox(doc.el("input", { type: "checkbox" }));
    const nc2 = wireNativeCheckbox(doc.el("input", { type: "checkbox" }));
    const nc3 = wireNativeCheckbox(doc.el("input", { type: "checkbox" }));
    const nativeGroup = doc.el("fieldset", { "aria-required": "true" },
      doc.el("legend", {}, "Programming languages"),
      doc.el("label", {}, nc1, "Go"),
      doc.el("label", {}, nc2, "TypeScript"),
      doc.el("label", {}, nc3, "Rust"),
    );

    // Multi-option ARIA checkbox group inside role=group
    const ac1 = wireAriaToggle(doc.el("div", { role: "checkbox", "aria-checked": "false", tabindex: "0" }, "San Francisco"), "aria-checked");
    const ac2 = wireAriaToggle(doc.el("div", { role: "checkbox", "aria-checked": "false", tabindex: "0" }, "New York"), "aria-checked");
    const ac3 = wireAriaToggle(doc.el("div", { role: "checkbox", "aria-checked": "false", tabindex: "0" }, "Seattle"), "aria-checked");
    const ariaGroup = doc.el("div", { role: "group", "aria-label": "Preferred offices", "aria-required": "true" }, ac1, ac2, ac3);

    // Multi-select aria-pressed group (aria-multiselectable=true)
    const ap1 = wireAriaToggle(doc.el("button", { type: "button", "aria-pressed": "false" }, "Backend"), "aria-pressed");
    const ap2 = wireAriaToggle(doc.el("button", { type: "button", "aria-pressed": "false" }, "Frontend"), "aria-pressed");
    const ap3 = wireAriaToggle(doc.el("button", { type: "button", "aria-pressed": "false" }, "Systems"), "aria-pressed");
    const pressedMulti = doc.el("div", { role: "group", "aria-label": "Areas of interest", "aria-multiselectable": "true", "aria-required": "true" }, ap1, ap2, ap3);

    // Multi-select aria-pressed group inferred from "select all that apply" wording
    const ap4 = wireAriaToggle(doc.el("button", { type: "button", "aria-pressed": "false" }, "Weekdays"), "aria-pressed");
    const ap5 = wireAriaToggle(doc.el("button", { type: "button", "aria-pressed": "false" }, "Weekends"), "aria-pressed");
    const pressedPromptMulti = doc.el("fieldset", { "aria-required": "true" },
      doc.el("legend", {}, "Availability (select all that apply)"),
      ap4,
      ap5,
    );

    // Two unrelated standalone nameless checkboxes outside any fieldset/group must NOT merge
    const soloA = wireNativeCheckbox(doc.el("input", { type: "checkbox", id: "solo-a" }));
    const soloB = wireNativeCheckbox(doc.el("input", { type: "checkbox", id: "solo-b" }));
    const formWrap = doc.el("div", { class: "loose" },
      doc.el("label", { for: "solo-a" }, soloA, "Acknowledge handbook"),
      doc.el("label", { for: "solo-b" }, soloB, "Opt into events"),
    );

    doc.body.append(nativeGroup, ariaGroup, pressedMulti, pressedPromptMulti, formWrap);

    const refs = scanForm(doc as unknown as Document).refs;
    expect(refs.length).toBe(6);

    const multiRefs = refs.slice(0, 4);
    expect(multiRefs.map(r => r.info.label)).toEqual([
      "Programming languages",
      "Preferred offices",
      "Areas of interest",
      "Availability (select all that apply)",
    ]);
    for (const r of multiRefs) {
      expect(WIDGETS as readonly string[]).toContain(r.widget);
      expect(choiceModeOf(r)).toBe("multi-choice");
      expect(r.info.kind).toBe("checkbox");
      expect(r.info.multi).toBe(true);
      expect(r.info.value).toEqual([]);
      expect(sameValues(readRefValue(r), r.info.value)).toBe(true);
      expect(auditHasValue(r)).toBe(false);
      expect(askableChoice(r)).toBeNull();
    }

    // Standalone nameless checkboxes stayed separate single-toggles
    expect(refs.slice(4).map(r => choiceModeOf(r))).toEqual(["single-toggle", "single-toggle"]);
    expect(refs.slice(4).map(r => r.info.label)).toEqual(["Acknowledge handbook", "Opt into events"]);

    expect(auditForm(multiRefs).missedCount).toBe(4);

    const bank = bankWith([
      { info: multiRefs[0]!.info, value: ["Go", "Rust"] },
      { info: multiRefs[1]!.info, value: ["San Francisco", "Seattle"] },
      { info: multiRefs[2]!.info, value: ["Backend", "Systems"] },
      { info: multiRefs[3]!.info, value: ["Weekdays", "Weekends"] },
    ]);
    beginFill();
    const outcomes = await fillAll(multiRefs, bank, "jobs.example.invalid");
    expect(outcomes.every(o => o.filled)).toBe(true);

    const afterMulti = scanForm(doc as unknown as Document).refs.slice(0, 4);
    expect(afterMulti.map(r => r.info.value)).toEqual([
      ["Go", "Rust"],
      ["San Francisco", "Seattle"],
      ["Backend", "Systems"],
      ["Weekdays", "Weekends"],
    ]);
    expect(afterMulti.every(r => sameValues(readRefValue(r), r.info.value))).toBe(true);
    expect(evaluateWrites(afterMulti).every(w => w.held)).toBe(true);
    expect(auditForm(afterMulti).isReadyToSubmit).toBe(true);

    await undoFill();
    const undoneMulti = scanForm(doc as unknown as Document).refs.slice(0, 4);
    for (const r of undoneMulti) {
      expect(r.info.value).toEqual([]);
      expect(readRefValue(r)).toEqual([]);
      expect(auditHasValue(r)).toBe(false);
    }
    expect(auditForm(undoneMulti).missedCount).toBe(4);
  });
});
