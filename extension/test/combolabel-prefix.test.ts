import { afterAll, beforeAll, expect, test } from "bun:test";
import type { Answer, FieldInfo, Match } from "../src/types";
import type { FieldRef } from "../src/extract";
import { fillRef } from "../src/fill";
import { FakeDoc, FakeEl, FakeInput, mutate } from "./fakedom";

// PR #660 review: combobox options whose labels share a prefix longer than the scan's 300-character label cap. The fill
// must choose by the whole label, as it did before the shared option-text reader, not by a cut copy. Synthetic text only.

const saved: Record<string, unknown> = {};
beforeAll(() => {
  for (const k of ["Node", "NodeFilter"]) saved[k] = (globalThis as Record<string, unknown>)[k];
  Object.assign(globalThis, {
    Node: { ELEMENT_NODE: 1 },
    NodeFilter: { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2 },
  });
});
afterAll(() => { Object.assign(globalThis, saved); });

const info = (label: string): FieldInfo =>
  ({ kind: "select", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], multi: false });
const match = (key: string, value: string[]): Match => ({
  answer: { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false } as Answer,
  via: "label", score: 0.9, value, review: false,
});

/** A combobox that lists its options only once opened (lazy), and shows the clicked option's text. */
function lazyCombo(doc: FakeDoc, texts: string[]): { trigger: FakeInput; clicks: string[] } {
  const trigger = doc.body.append(new FakeInput(doc, () => {})) as FakeInput;
  trigger.attrs["role"] = "combobox";
  trigger.attrs["aria-controls"] = "lazy";
  const list = doc.body.append(new FakeEl(doc, "div"));
  list.attrs["role"] = "listbox";
  doc.ids.set("lazy", list);
  const clicks: string[] = [];
  trigger.on("click", () => {
    if (list.children.length) return;
    for (const t of texts) {
      const opt = list.append(new FakeEl(doc, "div", t));
      opt.attrs["role"] = "option";
      opt.on("click", () => { clicks.push(t); trigger.value = t; list.children = []; mutate(); });
    }
    mutate();
  });
  return { trigger, clicks };
}

test("options sharing a 300-character prefix: the saved second option is the one chosen", async () => {
  // One long run of letters across the cut, so neither reader's 300-character copy ends on a space.
  const prefix = "I acknowledge the synthetic policy statement " + "x".repeat(320) + " ";
  expect(prefix.length).toBeGreaterThan(300);
  const a = prefix + "Option alpha";
  const b = prefix + "Option beta";
  const doc = new FakeDoc();
  const c = lazyCombo(doc, [a, b]);
  const ref: FieldRef = { info: info("Policy acknowledgement"), els: [c.trigger as unknown as HTMLElement], widget: "combobox", manual: "" };
  const out = await fillRef(ref, match("policy", [b]));
  expect(c.clicks).toEqual([b]);
  expect(out.filled).toBe(true);
});
