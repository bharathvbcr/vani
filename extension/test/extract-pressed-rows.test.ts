import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { scanForm } from "../src/extract";
import { FDocument, installGlobals, restoreGlobals } from "./wddom";

// Synthetic: a fieldset holding several aria-pressed question rows (extract.pressedGroupOf splits it per row).
beforeAll(() => { installGlobals(); });
afterAll(() => { restoreGlobals(); });

function rowsForm(doc: FDocument) {
  const fs = doc.el("fieldset", { id: "apg-fs" }, doc.el("legend", {}, "Team preferences"));
  const row = (q: string, id: string, pressed: string) => doc.el("div", { class: "row" },
    doc.el("span", {}, q),
    doc.el("button", { type: "button", id: `${id}-yes`, "aria-pressed": pressed === "yes" ? "true" : "false" }, "Yes"),
    doc.el("button", { type: "button", id: `${id}-no`, "aria-pressed": pressed === "no" ? "true" : "false" }, "No"));
  fs.append(row("Open to on-call?", "call", ""), row("Open to travel?", "travel", "yes"));
  doc.body.append(fs);
  return fs;
}

describe("aria-pressed rows inside one fieldset", () => {
  test("each row group is labelled by its own question, not the fieldset legend", () => {
    const doc = new FDocument();
    rowsForm(doc);
    const groups = scanForm(doc as unknown as Document).refs.filter(r => r.widget === "aria-radio");
    expect(groups.map(g => g.info.label)).toEqual(["Open to on-call?", "Open to travel?"]);
    expect(groups.map(g => g.info.value)).toEqual([[], ["Yes"]]);
    expect(groups.every(g => g.info.options.join("/") === "Yes/No")).toBe(true);
  });

  test("[role=button] members' text is not read into the row question", () => {
    const doc = new FDocument();
    const btn = (t: string) => doc.el("div", { role: "button", tabindex: "0", "aria-pressed": "false" }, t);
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Team preferences"),
      doc.el("div", { class: "row" }, "Open to on-call?", btn("Yes"), btn("No")),
      doc.el("div", { class: "row" }, doc.el("label", {}, "Open to travel?"), btn("Yes"), btn("No")));
    doc.body.append(fs);
    const groups = scanForm(doc as unknown as Document).refs.filter(r => r.widget === "aria-radio");
    expect(groups.map(g => g.info.label)).toEqual(["Open to on-call?", "Open to travel?"]);
  });

  test("a fieldset holding one question row keeps the legend", () => {
    const doc = new FDocument();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Open to relocation?"),
      doc.el("div", { class: "row" },
        doc.el("button", { type: "button", "aria-pressed": "false" }, "Yes"),
        doc.el("button", { type: "button", "aria-pressed": "false" }, "No")));
    doc.body.append(fs);
    const groups = scanForm(doc as unknown as Document).refs.filter(r => r.widget === "aria-radio");
    expect(groups.map(g => g.info.label)).toEqual(["Open to relocation?"]);
  });

  test("a row with no wording of its own falls back to the group label", () => {
    const doc = new FDocument();
    const fs = doc.el("fieldset", {}, doc.el("legend", {}, "Shifts"),
      doc.el("div", { class: "row" },
        doc.el("button", { type: "button", "aria-pressed": "false" }, "Day"),
        doc.el("button", { type: "button", "aria-pressed": "false" }, "Night")),
      doc.el("div", { class: "row" }, doc.el("span", {}, "Weekends?"),
        doc.el("button", { type: "button", "aria-pressed": "false" }, "Yes"),
        doc.el("button", { type: "button", "aria-pressed": "false" }, "No")));
    doc.body.append(fs);
    const groups = scanForm(doc as unknown as Document).refs.filter(r => r.widget === "aria-radio");
    expect(groups.map(g => g.info.label)).toEqual(["Shifts", "Weekends?"]);
  });
});
