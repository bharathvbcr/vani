import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  buildLabeledInput,
  buildLabeledSelect,
  buildLabeledTextarea,
  buildSettingRow,
} from "../src/formcontrols";
import { createFakePage, type Any } from "./fakepage";

const g = globalThis as Record<string, unknown>;
const savedDoc = g.document;
const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");

describe("shared form-control builders", () => {
  beforeEach(() => {
    const page = createFakePage("chrome-extension://x/popup.html", [], null);
    g.document = page.doc;
  });

  afterEach(() => {
    g.document = savedDoc;
  });

  test("buildLabeledInput wires label.htmlFor, input.id, optional aria-describedby, and single-control association", () => {
    const res = buildLabeledInput({
      id: "edit-key",
      label: "Question Key",
      type: "text",
      readonly: true,
      description: "Normalized key in your answer bank.",
      fieldClassName: "modal-field",
    });

    expect(res.field.className).toBe("modal-field");
    expect(res.label.htmlFor).toBe("edit-key");
    expect(res.label.getAttribute("for")).toBe("edit-key");
    expect(res.label.textContent).toBe("Question Key");
    expect(res.control.id).toBe("edit-key");
    expect(res.control.type).toBe("text");
    expect(res.control.readOnly).toBe(true);
    expect(res.description).not.toBeNull();
    expect(res.description!.id).toBe("edit-key-desc");
    expect(res.description!.textContent).toBe("Normalized key in your answer bank.");
    expect(res.control.getAttribute("aria-describedby")).toBe("edit-key-desc");
    // Explicit <label for> has no nested controls (single-control association).
    expect((res.label as unknown as Any).kids.length).toBe(0);
    expect((res.field as unknown as Any).kids).toEqual([res.label, res.control, res.description]);
  });

  test("buildLabeledInput omits aria-describedby when no description is provided", () => {
    const res = buildLabeledInput({
      id: "add-label",
      label: "Question or Field Label",
      placeholder: "e.g. Portfolio Website",
    });

    expect(res.label.htmlFor).toBe("add-label");
    expect(res.control.id).toBe("add-label");
    expect(res.control.placeholder).toBe("e.g. Portfolio Website");
    expect(res.description).toBeNull();
    expect(res.control.getAttribute("aria-describedby")).toBeNull();
    expect((res.field as unknown as Any).kids).toEqual([res.label, res.control]);
  });

  test("buildLabeledSelect wires label.htmlFor, options, and optional aria-describedby", () => {
    const res = buildLabeledSelect({
      id: "sort-answers",
      label: "Sort by",
      options: [
        { value: "recent", text: "Recently updated" },
        { value: "alpha", text: "Alphabetical" },
      ],
      description: "Controls saved answers order.",
    });

    expect(res.label.htmlFor).toBe("sort-answers");
    expect(res.control.id).toBe("sort-answers");
    expect((res.control as unknown as Any).kids.length).toBe(2);
    expect((res.control as unknown as Any).kids[0].value).toBe("recent");
    expect((res.control as unknown as Any).kids[0].textContent).toBe("Recently updated");
    expect(res.control.getAttribute("aria-describedby")).toBe("sort-answers-desc");
    expect((res.label as unknown as Any).kids.length).toBe(0);
  });

  test("buildLabeledTextarea wires label.htmlFor, textarea.id, and optional aria-describedby", () => {
    const res = buildLabeledTextarea({
      id: "edit-value",
      label: "Answer Value",
      placeholder: "Enter answer value...",
      fieldClassName: "modal-field",
    });

    expect(res.field.className).toBe("modal-field");
    expect(res.label.htmlFor).toBe("edit-value");
    expect(res.control.id).toBe("edit-value");
    expect(res.control.placeholder).toBe("Enter answer value...");
    expect(res.description).toBeNull();
    expect(res.control.getAttribute("aria-describedby")).toBeNull();
    expect((res.label as unknown as Any).kids.length).toBe(0);
  });

  test("buildSettingRow links setting-title <label for> and setting-desc via aria-describedby for checkbox and select", () => {
    const cb = buildSettingRow({
      kind: "checkbox",
      id: "disabled",
      label: "Disable on this site",
      description: "Vani won't scan or auto-fill on this domain.",
    });
    expect(cb.row.className).toBe("setting-row");
    expect(cb.info.className).toBe("setting-info");
    expect(cb.label.className).toBe("setting-title");
    expect(cb.label.htmlFor).toBe("disabled");
    expect(cb.control.id).toBe("disabled");
    expect(cb.control.type).toBe("checkbox");
    expect(cb.description).not.toBeNull();
    expect(cb.description!.id).toBe("disabled-desc");
    expect(cb.description!.className).toBe("setting-desc");
    expect(cb.control.getAttribute("aria-describedby")).toBe("disabled-desc");
    expect((cb.label as unknown as Any).kids.length).toBe(0);
    expect((cb.row as unknown as Any).kids).toEqual([cb.info, cb.control]);

    const sel = buildSettingRow({
      kind: "select",
      id: "autofill-provider",
      label: "AI review provider",
      description: "Who checks a filled form.",
      controlClassName: "compact-select",
    });
    expect(sel.label.htmlFor).toBe("autofill-provider");
    expect(sel.control.id).toBe("autofill-provider");
    expect(sel.control.className).toBe("compact-select");
    expect(sel.control.getAttribute("aria-describedby")).toBe("autofill-provider-desc");
    expect((sel.label as unknown as Any).kids.length).toBe(0);
  });

  test("builders reject empty or whitespace-only id or label at runtime", () => {
    const empty = "" as string;
    const blank = "   " as string;
    expect(() => buildLabeledInput({ id: empty, label: "Name" })).toThrow();
    expect(() => buildLabeledInput({ id: "name", label: blank })).toThrow();
    expect(() => buildLabeledSelect({ id: blank, label: "Choice" })).toThrow();
    expect(() => buildLabeledTextarea({ id: "bio", label: empty })).toThrow();
    expect(() => buildSettingRow({ kind: "checkbox", id: "flag", label: blank })).toThrow();
  });
});

describe("popup.html static labeling and ARIA14/ARIA16 compliance", () => {
  const allIds = new Set([...popupHtml.matchAll(/\bid="([^"]+)"/g)].map(m => m[1]!));

  test("all Answers, Settings, and Modal controls have explicit <label for> bindings (H44)", () => {
    const requiredLabeledControls = [
      "filter",
      "sort-answers",
      "disabled",
      "selfid",
      "autofill-provider",
      "edit-key",
      "edit-value",
      "add-label",
      "add-value",
    ];
    for (const id of requiredLabeledControls) {
      expect(allIds.has(id)).toBe(true);
      const labelMatch = popupHtml.match(new RegExp(`<label\\b[^>]*\\bfor="${id}"[^>]*>([^<]+)</label>`));
      expect(labelMatch).not.toBeNull();
      expect(labelMatch![1]!.trim().length).toBeGreaterThan(0);
    }
  });

  test("Answers search icon and hidden #import input are marked aria-hidden=true", () => {
    const answersPane = popupHtml.slice(
      popupHtml.indexOf('<section id="tab-answers"'),
      popupHtml.indexOf('<section id="tab-settings"'),
    );
    expect(answersPane).toMatch(/<span class="search-icon"[^>]*aria-hidden="true"/);
    expect(popupHtml).toMatch(/<input\b[^>]*id="import"[^>]*aria-hidden="true"/);
  });

  test("no <label> element wraps more than one form control", () => {
    for (const m of popupHtml.matchAll(/<label\b[^>]*>[\s\S]*?<\/label>/gi)) {
      const controls = [...m[0].matchAll(/<(input|select|textarea|button)\b/gi)];
      expect(controls.length).toBeLessThanOrEqual(1);
    }
  });

  test("ARIA14: every aria-label in popup.html is non-empty", () => {
    const matches = [...popupHtml.matchAll(/\baria-label="([^"]*)"/g)];
    expect(matches.length).toBeGreaterThan(0);
    for (const m of matches) {
      expect(m[1]!.trim().length).toBeGreaterThan(0);
    }
  });

  test("ARIA16 & ARIA1: every aria-labelledby and aria-describedby target ID exists in popup.html", () => {
    const labelledBy = [...popupHtml.matchAll(/\baria-labelledby="([^"]+)"/g)];
    expect(labelledBy.length).toBeGreaterThan(0);
    for (const m of labelledBy) {
      for (const refId of m[1]!.trim().split(/\s+/)) {
        expect(allIds.has(refId)).toBe(true);
      }
    }

    const describedBy = [...popupHtml.matchAll(/\baria-describedby="([^"]+)"/g)];
    expect(describedBy.length).toBeGreaterThanOrEqual(3);
    for (const m of describedBy) {
      for (const refId of m[1]!.trim().split(/\s+/)) {
        expect(allIds.has(refId)).toBe(true);
      }
    }
  });
});
