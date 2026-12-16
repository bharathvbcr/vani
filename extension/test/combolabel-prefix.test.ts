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

// PR #660 review round 2: native radio and checkbox groups whose labels pass the scan's 300-character cut. The fill reads
// and verifies the labels past the cut, as Fill did before the shared reader. Synthetic text only.

class GroupInput extends FakeEl {
  checked = false;
  labels: FakeEl[] = [];
  value = "";
  group: GroupInput[] = [];
  onClick: () => void = () => {};
  constructor(doc: FakeDoc, public type: "checkbox" | "radio", labelText: string) {
    super(doc, "input");
    this.labels = [doc.body.append(new FakeEl(doc, "label", labelText))];
  }
  click(): void {
    if (this.type === "radio") { for (const m of this.group) m.checked = false; this.checked = true; }
    else this.checked = !this.checked;
    this.onClick();
  }
}

function group(doc: FakeDoc, type: "checkbox" | "radio", labels: string[]): GroupInput[] {
  const els = labels.map(l => doc.body.append(new GroupInput(doc, type, l)) as GroupInput);
  for (const el of els) el.group = els;
  return els;
}

const groupInfo = (label: string, kind: "radio" | "checkbox", options: string[]): FieldInfo =>
  ({ kind, label, name: "", autocomplete: "", automationId: "", options, required: false, value: [], multi: kind === "checkbox" });

const longPrefix = "I acknowledge the synthetic policy statement " + "x".repeat(320) + " ";

for (const kind of ["radio", "checkbox"] as const) {
  test(`native ${kind}: the saved option is chosen over an earlier one sharing its 300-character prefix`, async () => {
    const exact = longPrefix + "Yes";
    const qualified = longPrefix + "Yes, with the synthetic conditions";
    const doc = new FakeDoc();
    const els = group(doc, kind, [qualified, exact, "No"]);
    const ref: FieldRef = { info: groupInfo("Policy acknowledgement", kind, [qualified, exact, "No"]), els: els as unknown as HTMLElement[], widget: "native", manual: "" };
    const out = await fillRef(ref, match("policy", [exact]));
    expect(els.map(e => e.checked)).toEqual([false, true, false]);
    expect(out.filled).toBe(true);
  });

  test(`native ${kind}: a label that changes past character 300 on click is not reported filled`, async () => {
    const accept = longPrefix + "Accept";
    const doc = new FakeDoc();
    const els = group(doc, kind, [accept, "No"]);
    els[0]!.onClick = () => { els[0]!.labels[0]!.text = longPrefix + "Decline"; };
    const ref: FieldRef = { info: groupInfo("Policy acknowledgement", kind, [accept, "No"]), els: els as unknown as HTMLElement[], widget: "native", manual: "" };
    const out = await fillRef(ref, match("policy", [accept]));
    expect(out.filled).toBe(false);
  });
}
