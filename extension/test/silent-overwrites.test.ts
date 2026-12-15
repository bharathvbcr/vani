import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { FEvent, FakeDoc, FakeEl, FakeInput, FakeMO } from "./fakedom";
import { type FieldRef, forgetFills, readRefValue, writeStatus } from "../src/extract";
import { KEPT_NOT, beginFill, clearMarks, fillAll, fillRef, insertDraft } from "../src/fill";
import { evaluateWrites, observeWriteRoots, stopWriteObserver, writeObserverRootCount } from "../src/readback";
import { MAX_OBSERVED_ROOTS, recordAttempts, runRounds, untriedRefs } from "../src/rounds";
import { decideSubmit } from "../src/submit";
import { type Answer, type FieldInfo, type Match, emptyBank } from "../src/types";

const realMO = globalThis.MutationObserver;
const emptyRoot = { querySelectorAll: () => [] } as unknown as ParentNode;

beforeEach(() => {
  FakeMO.live.clear();
  FakeMO.created = 0;
  clearMarks(emptyRoot);
  forgetFills();
  globalThis.MutationObserver = FakeMO as unknown as typeof MutationObserver;
});

afterEach(() => {
  clearMarks(emptyRoot);
  forgetFills();
  globalThis.MutationObserver = realMO;
});

function fieldInfo(label: string, kind: FieldInfo["kind"], extra: Partial<FieldInfo> = {}): FieldInfo {
  return {
    label,
    name: extra.name ?? label.toLowerCase().replace(/\s+/g, "_"),
    kind,
    required: false,
    autocomplete: "",
    automationId: "",
    options: extra.options ?? [],
    value: extra.value ?? [],
    ...extra,
  };
}

function deliverAll(): void {
  for (const o of [...FakeMO.live]) o.deliver();
}

function makeMatch(key: string, value: string[]): Match {
  const answer: Answer = {
    key,
    labels: [key],
    kind: "text",
    value,
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-01-01T00:00:00Z",
    review: false,
  };
  return { answer, via: "label", score: 1, value, review: false };
}

class FakeSelect extends FakeEl {
  multiple = false;
  options: Array<{ text: string; value: string; selected: boolean }>;
  private _value = "";

  constructor(doc: FakeDoc, opts: Array<{ text: string; value?: string }>, multiple = false) {
    super(doc, "select");
    this.multiple = multiple;
    this.options = opts.map((o, i) => ({ text: o.text, value: o.value ?? o.text, selected: i === 0 && !multiple }));
    this._value = !multiple ? (this.options[0]?.value ?? "") : "";
  }

  get value(): string {
    return this._value;
  }

  set value(v: string) {
    this._value = v;
    for (const o of this.options) o.selected = o.value === v;
  }

  get selectedIndex(): number {
    return this.options.findIndex(o => o.selected);
  }

  get selectedOptions(): Array<{ text: string; value: string; selected: boolean }> {
    return this.options.filter(o => o.selected);
  }
}

class FakeCheckable extends FakeInput {
  type: "radio" | "checkbox";
  checked = false;
  labels: FakeEl[] = [];

  constructor(doc: FakeDoc, type: "radio" | "checkbox", labelText: string, value = labelText) {
    super(doc, () => {}, "input");
    this.type = type;
    this.value = value;
    const lab = new FakeEl(doc, "label", labelText);
    this.labels = [lab];
  }

  click(): void {
    if (this.type === "checkbox") {
      this.checked = !this.checked;
    } else {
      this.checked = true;
    }
    this.dispatchEvent(new FEvent("click"));
    this.dispatchEvent(new FEvent("input"));
    this.dispatchEvent(new FEvent("change"));
  }
}

class FakeEditable extends FakeEl {
  innerText = "";

  constructor(doc: FakeDoc) {
    super(doc, "div");
    this.attrs["contenteditable"] = "true";
  }

  override get textContent(): string {
    return this.text;
  }

  override set textContent(v: string) {
    this.text = v;
    this.innerText = v;
  }
}

describe("Path 1: async drivers detect microtask and next-frame reverts and retry once", () => {
  test("setSelect detects microtask revert, retries once, and returns filled: false when revert persists", async () => {
    const doc = new FakeDoc();
    const sel = doc.body.append(new FakeSelect(doc, [
      { text: "Select...", value: "" },
      { text: "Option A", value: "a" },
      { text: "Option B", value: "b" },
    ]));
    let writes = 0;
    sel.on("change", () => {
      writes++;
      queueMicrotask(() => { sel.value = ""; });
    });
    const r: FieldRef = {
      info: fieldInfo("Choice", "select", { options: ["Select...", "Option A", "Option B"] }),
      els: [sel as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const out = await fillRef(r, makeMatch("choice", ["Option A"]));
    expect(writes).toBe(2); // initial write + 1 retry
    expect(out).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
  });

  test("setSelect recovers when next-frame revert occurs only on the first write", async () => {
    const doc = new FakeDoc();
    const sel = doc.body.append(new FakeSelect(doc, [
      { text: "Select...", value: "" },
      { text: "Option A", value: "a" },
    ]));
    let writes = 0;
    sel.on("change", () => {
      writes++;
      if (writes === 1) setTimeout(() => { sel.value = ""; }, 2);
    });
    const r: FieldRef = {
      info: fieldInfo("Choice", "select", { options: ["Select...", "Option A"] }),
      els: [sel as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const out = await fillRef(r, makeMatch("choice", ["Option A"]));
    expect(writes).toBe(2);
    expect(out).toMatchObject({ filled: true });
    expect(sel.value).toBe("a");
  });

  test("setGroup detects microtask and next-frame reverts on radio and checkbox controls", async () => {
    const doc = new FakeDoc();
    // Radio group with persistent microtask revert
    const rYes = doc.body.append(new FakeCheckable(doc, "radio", "Yes"));
    const rNo = doc.body.append(new FakeCheckable(doc, "radio", "No"));
    let radioClicks = 0;
    rYes.on("click", () => {
      radioClicks++;
      queueMicrotask(() => { rYes.checked = false; });
    });
    const radioRef: FieldRef = {
      info: fieldInfo("Authorized", "radio", { options: ["Yes", "No"] }),
      els: [rYes as unknown as HTMLElement, rNo as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const radioOut = await fillRef(radioRef, makeMatch("authorized", ["Yes"]));
    expect(radioClicks).toBe(2);
    expect(radioOut).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });

    // Single checkbox that reverts once after 2ms, then sticks on retry
    const cb = doc.body.append(new FakeCheckable(doc, "checkbox", "Agree"));
    let cbClicks = 0;
    cb.on("click", () => {
      cbClicks++;
      if (cbClicks === 1) setTimeout(() => { cb.checked = false; }, 2);
    });
    const cbRef: FieldRef = {
      info: fieldInfo("Agree", "checkbox", { options: ["Agree"] }),
      els: [cb as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const cbOut = await fillRef(cbRef, makeMatch("agree", ["yes"]));
    expect(cbClicks).toBe(2);
    expect(cbOut).toMatchObject({ filled: true });
    expect(cb.checked).toBe(true);
  });

  test("setEditable detects microtask and next-frame reverts and returns filled: false when persistent", async () => {
    const doc = new FakeDoc();
    const ce = doc.body.append(new FakeEditable(doc));
    let inputs = 0;
    ce.on("input", () => {
      inputs++;
      queueMicrotask(() => { ce.textContent = ""; });
    });
    const r: FieldRef = {
      info: fieldInfo("Bio", "textarea"),
      els: [ce as unknown as HTMLElement],
      widget: "contenteditable",
      manual: "",
    };
    const out = await fillRef(r, makeMatch("bio", ["Hello world"]));
    expect(inputs).toBe(2);
    expect(out).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
  });

  test("insertDraft detects microtask and next-frame reverts, retries once, and leaves no draft tags on persistent revert", async () => {
    const doc = new FakeDoc();
    const ta = doc.body.append(new FakeInput(doc, () => {}, "textarea"));
    let inputs = 0;
    ta.on("input", () => {
      inputs++;
      setTimeout(() => { ta.value = ""; }, 2);
    });
    const r: FieldRef = {
      info: fieldInfo("Cover note", "textarea"),
      els: [ta as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const out = await insertDraft(r, "Draft answer");
    expect(inputs).toBe(2);
    expect(out).toMatchObject({ filled: false, reason: "manual", detail: KEPT_NOT });
    expect(ta.attrs["data-vani-draft"]).toBeUndefined();
    expect(ta.attrs["data-vani-fill"]).toBeUndefined();

    // Contenteditable draft with single microtask revert recovers on retry
    const ce = doc.body.append(new FakeEditable(doc));
    let ceInputs = 0;
    ce.on("input", () => {
      ceInputs++;
      if (ceInputs === 1) queueMicrotask(() => { ce.textContent = ""; });
    });
    const ceRef: FieldRef = {
      info: fieldInfo("Summary", "textarea"),
      els: [ce as unknown as HTMLElement],
      widget: "contenteditable",
      manual: "",
    };
    const ceOut = await insertDraft(ceRef, "Draft summary");
    expect(ceInputs).toBe(2);
    expect(ceOut).toMatchObject({ filled: true, review: true });
    expect(ce.textContent).toBe("Draft summary");
    expect(ce.attrs["data-vani-draft"]).toBe("1");
  });
});

describe("Path 2 & 3: immutable write snapshots in remember() and Round 2 recovery with one-retry cap", () => {
  test("remember() records w.wrote.value when a later field resets an earlier one, triggering Round 2 recovery", async () => {
    const doc = new FakeDoc();
    const city = doc.body.append(new FakeInput(doc, () => {}));
    const country = doc.body.append(new FakeInput(doc, () => {}));
    let countryWrites = 0;
    country.on("input", () => {
      countryWrites++;
      // First time Country is filled, portal resets City to empty.
      if (countryWrites === 1) city.value = "";
    });
    const makeRefs = (): FieldRef[] => [
      { info: fieldInfo("City", "text", { value: [city.value] }), els: [city as unknown as HTMLElement], widget: "native", manual: "" },
      { info: fieldInfo("Country", "text", { value: [country.value] }), els: [country as unknown as HTMLElement], widget: "native", manual: "" },
    ];
    const bank = emptyBank();
    const seenRounds: string[][] = [];
    let clock = 0;

    beginFill([doc as unknown as Node]);
    await runRounds<FieldRef, Awaited<ReturnType<typeof fillRef>>>({
      scan: makeRefs,
      fill: async (refs) => {
        seenRounds.push(refs.map(r => r.info.label));
        const matches = new Map<FieldRef, Match | null>();
        for (const r of refs) {
          if (r.info.label === "City") matches.set(r, makeMatch("city", ["Testville"]));
          if (r.info.label === "Country") matches.set(r, makeMatch("country", ["Testland"]));
        }
        return fillAll(refs, bank, "portal.example", { matches });
      },
      settle: async () => { clock += 50; },
      now: () => clock,
    });

    // Round 1 fills Country then City (or City then Country); after Country resets City, remember() recorded "Testville"
    // so writeStatus(city, [""]) === "changed", and Round 2 automatically re-includes and recovers City.
    expect(seenRounds).toEqual([["City", "Country"], ["City"]]);
    expect(city.value).toBe("Testville");
    expect(country.value).toBe("Testland");
    expect(writeStatus(city as unknown as Element, readRefValue(makeRefs()[0]!))).toBe("held");
    expect(evaluateWrites(makeRefs())).toEqual([
      { label: "City", held: true },
      { label: "Country", held: true },
    ]);
  });

  test("untriedRefs enforces a one-retry cap when a portal repeatedly clears a filled control and respects user edits", async () => {
    const doc = new FakeDoc();
    const el = doc.body.append(new FakeInput(doc, () => {}));
    const makeRef = (): FieldRef => ({
      info: fieldInfo("Region", "text", { value: [el.value] }),
      els: [el as unknown as HTMLElement],
      widget: "native",
      manual: "",
    });
    const seenRounds: string[][] = [];
    let clock = 0;

    beginFill([doc as unknown as Node]);
    await runRounds<FieldRef, Awaited<ReturnType<typeof fillRef>>>({
      scan: () => [makeRef()],
      fill: async (refs) => {
        seenRounds.push(refs.map(r => r.info.label));
        const matches = new Map<FieldRef, Match | null>([[refs[0]!, makeMatch("region", ["West"])]]);
        const outcomes = await fillAll(refs, emptyBank(), "portal.example", { matches });
        // Simulate portal clearing the field immediately after fillAll returns every round.
        el.value = "";
        return outcomes;
      },
      settle: async () => { clock += 50; },
      now: () => clock,
    });

    // Attempted in Round 1, retried once in Round 2, then capped (never Round 3).
    expect(seenRounds).toEqual([["Region"], ["Region"]]);
    expect(writeStatus(el as unknown as Element, [""])).toBe("changed");
    const writes = evaluateWrites([makeRef()]);
    expect(writes).toEqual([{ label: "Region", held: false }]);
    expect(decideSubmit({ armed: true, missed: 0, finals: ["Submit"], writes, cover: "absent", unconfirmed: false }))
      .toMatchObject({ click: false, code: "readback" });

    // Trusted user edit prevents retry even when writeStatus is "changed".
    const attempted = new WeakSet<Element>([el as unknown as Element]);
    const retried = new WeakSet<Element>();
    expect(untriedRefs(attempted, [makeRef()], { retried, userEdited: () => true })).toEqual([]);
    expect(untriedRefs(attempted, [makeRef()], { retried, userEdited: () => false })).toHaveLength(1);
    recordAttempts(attempted, [makeRef()], [{ filled: true }]);
    retried.add(el as unknown as Element);
    expect(untriedRefs(attempted, [makeRef()], { retried, userEdited: () => false })).toEqual([]);
  });
});

describe("Path 4: MutationObserver detects unmounted and remounted filled controls", () => {
  test("unmounting a filled control triggers observer so evaluateWrites emits held: false and decideSubmit blocks with readback", async () => {
    const doc = new FakeDoc();
    const inp = doc.body.append(new FakeInput(doc, () => {}));
    inp.attrs["id"] = "field-title";
    const r: FieldRef = {
      info: fieldInfo("Job Title", "text", { name: "job_title" }),
      els: [inp as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };

    beginFill([doc as unknown as Node]);
    expect(await fillRef(r, makeMatch("job title", ["Engineer"]))).toMatchObject({ filled: true });
    expect(FakeMO.live.size).toBe(1);

    // Portal unmounts the filled input node.
    inp.isConnected = false;
    deliverAll();

    const writes = evaluateWrites([]);
    expect(writes).toEqual([{ label: "Job Title", held: false }]);
    const decision = decideSubmit({
      armed: true,
      missed: 0,
      finals: ["Submit application"],
      writes,
      cover: "absent",
      unconfirmed: false,
    });
    expect(decision).toMatchObject({ click: false, code: "readback" });

    // clearMarks disconnects all observers.
    clearMarks(emptyRoot);
    expect(FakeMO.live.size).toBe(0);
    expect(writeObserverRootCount()).toBe(0);
  });

  test("portal remounting a filled input with an empty replacement node blocks decideSubmit, while a replacement holding the expected value rebinds", async () => {
    const doc = new FakeDoc();
    const inp1 = doc.body.append(new FakeInput(doc, () => {}));
    inp1.attrs["id"] = "field-city";
    const r1: FieldRef = {
      info: fieldInfo("City", "text", { name: "city" }),
      els: [inp1 as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };

    beginFill([doc as unknown as Node]);
    expect(await fillRef(r1, makeMatch("city", ["Testville"]))).toMatchObject({ filled: true });

    // Case A: replacement node is empty -> held: false -> blocks decideSubmit.
    inp1.isConnected = false;
    const inp2 = doc.body.append(new FakeInput(doc, () => {}));
    inp2.attrs["id"] = "field-city";
    deliverAll();

    const r2: FieldRef = {
      info: fieldInfo("City", "text", { name: "city", value: [inp2.value] }),
      els: [inp2 as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    const writesEmpty = evaluateWrites([r2]);
    expect(writesEmpty).toEqual([{ label: "City", held: false }]);
    expect(decideSubmit({ armed: true, missed: 0, finals: ["Submit"], writes: writesEmpty, cover: "absent", unconfirmed: false }))
      .toMatchObject({ click: false, code: "readback" });

    // Case B: replacement node preserves expected value -> rebinds and passes readback until later cleared.
    clearMarks(emptyRoot);
    const inp3 = doc.body.append(new FakeInput(doc, () => {}));
    inp3.attrs["id"] = "field-role";
    const r3: FieldRef = {
      info: fieldInfo("Role", "text", { name: "role" }),
      els: [inp3 as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    beginFill([doc as unknown as Node]);
    expect(await fillRef(r3, makeMatch("role", ["Developer"]))).toMatchObject({ filled: true });
    inp3.isConnected = false;
    const inp4 = doc.body.append(new FakeInput(doc, () => {}));
    inp4.attrs["id"] = "field-role";
    inp4.value = "Developer";
    deliverAll();

    const r4: FieldRef = {
      info: fieldInfo("Role", "text", { name: "role", value: [inp4.value] }),
      els: [inp4 as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };
    expect(evaluateWrites([r4])).toEqual([{ label: "Role", held: true }]);
    // Now if the rebound replacement node is later cleared, readback catches it.
    inp4.value = "";
    expect(evaluateWrites([r4])).toEqual([{ label: "Role", held: false }]);
  });

  test("observer caps watched roots at MAX_OBSERVED_ROOTS and disconnects on stopWriteObserver", () => {
    const roots: Node[] = [];
    for (let i = 0; i < MAX_OBSERVED_ROOTS + 20; i++) {
      roots.push(new FakeDoc() as unknown as Node);
    }
    beginFill(roots.slice(0, 10));
    observeWriteRoots(roots.slice(10));
    expect(writeObserverRootCount()).toBe(MAX_OBSERVED_ROOTS);
    expect(FakeMO.live.size).toBe(MAX_OBSERVED_ROOTS);
    stopWriteObserver();
    expect(writeObserverRootCount()).toBe(0);
    expect(FakeMO.live.size).toBe(0);
  });
});
