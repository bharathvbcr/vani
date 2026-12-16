import { describe, expect, test } from "bun:test";
import type { ReviewSource } from "../src/autofilljob";
import { mergeCapture } from "../src/bank";
import { type FieldInfo, emptyBank } from "../src/types";
import {
  annotateEvalWidgets,
  capturedFields,
  formatWidgetDescriptor,
  parseWidgetDescriptor,
  upsertManifestSteps,
} from "./eval-capture";

const NOW = new Date("2026-12-12T12:00:00.000Z");

function field(label: string, name: string, value: string[]): FieldInfo {
  return { kind: "text", label, name, autocomplete: "", automationId: "", options: [], required: false, value };
}

describe("eval harness capture between steps", () => {
  test("a value Fill wrote keeps its provenance, so the carried bank does not learn Vani's own fill", () => {
    const saved = field("Favourite tool", "tool", ["Hammer"]);
    const bank = mergeCapture(emptyBank(), [saved], "seed.example", NOW).bank;
    const key = Object.keys(bank.answers)[0]!;
    const before = structuredClone(bank.answers[key]!);

    const src: ReviewSource = { info: field("Favourite tool", "toolOnStep1", []), value: ["Hammer"], filledBy: { key, review: false } };
    const caps = capturedFields([src]);
    expect(caps).toHaveLength(1);
    expect(caps[0]!.filledBy).toEqual({ key, review: false });

    const after = mergeCapture(bank, caps, "portal.example", NOW).bank.answers[key]!;
    expect(after.uses).toBe(before.uses);
    expect(after.signatures).toEqual(before.signatures);
  });

  test("a value Fill did not write is captured as the person's, with no provenance", () => {
    const src: ReviewSource = { info: field("Favourite tool", "tool", []), value: ["Saw"] };
    const caps = capturedFields([src, { info: field("Empty", "empty", []), value: ["  "] }]);
    expect(caps).toHaveLength(1);
    expect(caps[0]!.value).toEqual(["Saw"]);
    expect("filledBy" in caps[0]!).toBe(false);
  });
});

describe("eval-capture widget descriptors and multi-step manifest helper", () => {
  test("formatWidgetDescriptor and parseWidgetDescriptor round-trip cleanly", () => {
    const desc = { kind: "combobox" as const, multi: true, options: ["Go", "TypeScript", "Rust"] };
    const encoded = formatWidgetDescriptor(desc);
    expect(encoded).toContain('"kind":"combobox"');
    expect(encoded).toContain('"multi":true');
    const parsed = parseWidgetDescriptor(encoded);
    expect(parsed).toEqual(desc);
  });

  test("annotateEvalWidgets detects combobox, prompt, listbox, split-date, repeater, and dropzone", () => {
    const html = `
      <div class="select__control"><input role="combobox" id="c1"></div>
      <div data-uxi-widget-type="multiselect" id="p1"><input data-uxi-widget-type="selectinput"></div>
      <button aria-haspopup="listbox" id="lb1">Select One</button>
      <div data-automation-id="dateInputWrapper"><input data-automation-id="dateSectionMonth-input"></div>
      <div data-automation-id="Work-Experience"><button data-automation-id="add-button">Add</button></div>
      <div data-automation-id="file-upload-drop-zone"><input type="file"></div>
    `;
    const res = annotateEvalWidgets(html);
    expect(res.annotated).toBeGreaterThanOrEqual(6);
    expect(res.html).toContain('"kind":"combobox"');
    expect(res.html).toContain('"kind":"prompt"');
    expect(res.html).toContain('"kind":"listbox"');
    expect(res.html).toContain('"kind":"split-date"');
    expect(res.html).toContain('"kind":"repeater"');
    expect(res.html).toContain('"kind":"dropzone"');
  });

  test("upsertManifestSteps merges and sorts steps by step number", () => {
    const s1 = upsertManifestSteps([], { step: 2, name: "Questions", file: "a-step2.html" });
    const s2 = upsertManifestSteps(s1, { step: 1, name: "Profile", file: "a.html" });
    const s3 = upsertManifestSteps(s2, { step: 2, name: "Screening", file: "a-step2.html" });
    expect(s3).toEqual([
      { step: 1, name: "Profile", file: "a.html" },
      { step: 2, name: "Screening", file: "a-step2.html" },
    ]);
  });
});
