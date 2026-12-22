import { describe, expect, test } from "bun:test";
import { type FieldRef, recordFill, recordedFill, writeStatus } from "../src/extract";
import { beginFill, clearMarks, fillAll, fillRef, onFillTeardown, recentGuardedWrites, undoFill, unmarkField } from "../src/fill";
import { createPostFillGuard, type PostFillGuardEntry } from "../src/postfillguard";
import { evaluateWrites } from "../src/readback";
import { emptyBank, type Bank, type Match } from "../src/types";
import { FakeDoc, FakeInput } from "./fakedom";

function inputRef(el: FakeInput, label: string, name = label.toLowerCase()): FieldRef {
  return {
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
    info: {
      kind: "text",
      label,
      name,
      autocomplete: "",
      automationId: "",
      options: [],
      required: false,
      value: [el.value],
    },
  };
}

function makeBank(entries: Array<{ key: string; label: string; value: string }>): Bank {
  const b = emptyBank();
  for (const e of entries) {
    b.answers[e.key] = {
      key: e.key,
      labels: [e.label],
      kind: "text",
      value: [e.value],
      sensitivity: "standard",
      signatures: [],
      uses: 2,
      fills: 1,
      updatedAt: "2026-12-12T12:00:00.000Z",
      review: false,
    };
  }
  return b;
}

function makeMatch(key: string, label: string, value: string): Match {
  return {
    answer: {
      key,
      labels: [label],
      kind: "text",
      value: [value],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-12-12T12:00:00.000Z",
      review: false,
    },
    value: [value],
    via: "label",
    score: 1,
    review: false,
  };
}

/** Minimal event-dispatching document/window shim for testing guard listeners and observers. */
class EventTargetStub {
  listeners = new Map<string, Set<(ev: Event) => void>>();
  addEventListener(type: string, fn: (ev: Event) => void): void {
    let set = this.listeners.get(type);
    if (!set) { set = new Set(); this.listeners.set(type, set); }
    set.add(fn);
  }
  removeEventListener(type: string, fn: (ev: Event) => void): void {
    this.listeners.get(type)?.delete(fn);
  }
  dispatch(type: string, ev: Partial<Event> = {}): void {
    for (const fn of [...(this.listeners.get(type) ?? [])]) fn({ type, ...ev } as Event);
  }
  listenerCount(): number {
    let n = 0;
    for (const set of this.listeners.values()) n += set.size;
    return n;
  }
}

class GuardFakeDoc extends FakeDoc {
  events = new EventTargetStub();
  win = new EventTargetStub();
  constructor() {
    super();
    Object.assign(this.defaultView, {
      addEventListener: (t: string, fn: (ev: Event) => void) => this.win.addEventListener(t, fn),
      removeEventListener: (t: string, fn: (ev: Event) => void) => this.win.removeEventListener(t, fn),
    });
  }
  addEventListener(type: string, fn: (ev: Event) => void): void { this.events.addEventListener(type, fn); }
  removeEventListener(type: string, fn: (ev: Event) => void): void { this.events.removeEventListener(type, fn); }
}

const wait = (ms: number): Promise<void> => new Promise(r => setTimeout(r, ms));

describe("immutable expected fill record (extract.ts + fill.ts)", () => {
  test("in-pass portal wipe without a user event preserves non-blank expected fill record and evaluateWrites reports held: false", async () => {
    const doc = new GuardFakeDoc();
    const first = new FakeInput(doc, () => {});
    // When the second field is written during the same fillAll pass, a portal script wipes the first field in-place.
    const second = new FakeInput(doc, () => { first.value = ""; });

    const r1 = inputRef(first, "First Name", "first_name");
    const r2 = inputRef(second, "Last Name", "last_name");
    const bank = makeBank([
      { key: "first name", label: "First Name", value: "Alex" },
      { key: "last name", label: "Last Name", value: "Sample" },
    ]);

    beginFill();
    const outcomes = await fillAll([r1, r2], bank, "example.invalid");
    expect(outcomes.map(o => o.filled)).toEqual([true, true]);
    expect(first.value).toBe("");
    expect(second.value).toBe("Sample");

    // Immutable expected value stays ["Alex"], NOT overwritten with [""].
    expect(recordedFill(r1.els[0])).toEqual(["Alex"]);
    expect(writeStatus(r1.els[0], [""])).toBe("changed");
    expect(writeStatus(r2.els[0], ["Sample"])).toBe("held");

    // evaluateWrites accurately reports held: false for the portal-wiped field.
    expect(evaluateWrites([r1, r2])).toEqual([
      { label: "First Name", held: false },
      { label: "Last Name", held: true },
    ]);

    // Mutating the array returned by recordFill cannot mutate the stored immutable record.
    const ret = recordFill(r2, "last name", false, false, ["Sample"]);
    ret[0] = "Tampered";
    expect(recordedFill(r2.els[0])).toEqual(["Sample"]);
  });
});

describe("post-fill reconciliation guard (postfillguard.ts)", () => {
  test("restores a portal-wiped field at most once and keeps immutable fill record intact", async () => {
    const doc = new GuardFakeDoc();
    const inp = new FakeInput(doc, () => {});
    const ref = inputRef(inp, "Phone", "phone");
    const match = makeMatch("phone", "Phone", "+1 555-0199");

    beginFill();
    await fillRef(ref, match);
    expect(inp.value).toBe("+1 555-0199");

    let liveObservers = 0;
    let reapplied = 0;
    const lostEntries: PostFillGuardEntry[] = [];
    const attempted = new WeakSet<Element>([ref.els[0]!]);

    const guard = createPostFillGuard({
      entries: recentGuardedWrites(),
      roots: [doc as unknown as Node],
      attempted,
      observe: (_roots, _cb) => {
        liveObservers++;
        return () => { liveObservers--; };
      },
      reapply: async entry => {
        reapplied++;
        const o = await fillRef(entry.ref, entry.match!, { overwrite: true });
        return o.filled;
      },
      onLost: entry => {
        lostEntries.push(entry);
        unmarkField(entry.ref);
      },
      scan: () => ({ refs: [ref], roots: [doc as unknown as Node] }),
      fillFollowUp: async () => ({ outcomes: [] }),
      windowMs: 1500,
      debounceMs: 20,
      pollMs: 30,
      settleMs: 20,
    });

    // Simulate delayed portal wipe after fill finished.
    await wait(50);
    inp.value = "";
    await wait(120);

    // Restored once and holds expected value.
    expect(reapplied).toBe(1);
    expect(inp.value).toBe("+1 555-0199");
    expect(lostEntries.length).toBe(0);
    expect(recordedFill(ref.els[0])).toEqual(["+1 555-0199"]);
    expect(evaluateWrites([ref])).toEqual([{ label: "Phone", held: true }]);
    expect(inp.getAttribute("data-vani-fill")).toBe("ok");

    // Simulate a SECOND portal wipe after reconciliation: must NOT re-apply again, removes outline, evaluateWrites -> held: false.
    inp.value = "";
    await wait(100);

    expect(reapplied).toBe(1);
    expect(inp.value).toBe("");
    expect(lostEntries.length).toBe(1);
    expect(inp.getAttribute("data-vani-fill")).toBeNull();
    expect(recordedFill(ref.els[0])).toEqual(["+1 555-0199"]);
    expect(evaluateWrites([ref])).toEqual([{ label: "Phone", held: false }]);

    guard.stop();
    expect(guard.active()).toBe(false);
    expect(liveObservers).toBe(0);
    expect(doc.events.listenerCount()).toBe(0);
    expect(doc.win.listenerCount()).toBe(0);
  });

  test("detects newly visible untried fields via attribute mutation and runs at most one bounded follow-up round", async () => {
    const doc = new GuardFakeDoc();
    const first = new FakeInput(doc, () => {});
    const revealed1 = new FakeInput(doc, () => {});
    const revealed2 = new FakeInput(doc, () => {});
    const userTouched = new FakeInput(doc, () => {});
    const rFirst = inputRef(first, "First Name", "first_name");
    const rRev1 = inputRef(revealed1, "LinkedIn Profile", "linkedin");
    const rRev2 = inputRef(revealed2, "Website", "website");
    const rUser = inputRef(userTouched, "City", "city");

    let triggerMutation: () => void = () => {};
    let visibleRefs: FieldRef[] = [rFirst];
    const followUpCalls: string[][] = [];
    const attempted = new WeakSet<Element>([rFirst.els[0]!]);

    const guard = createPostFillGuard({
      entries: [],
      roots: [doc as unknown as Node],
      attempted,
      observe: (_roots, cb) => {
        triggerMutation = cb;
        return () => {};
      },
      reapply: async () => true,
      onLost: () => {},
      scan: () => ({ refs: visibleRefs, roots: [doc as unknown as Node] }),
      fillFollowUp: async refs => {
        followUpCalls.push(refs.map(r => r.info.label));
        return { outcomes: refs.map(() => ({ filled: true })) };
      },
      windowMs: 1500,
      debounceMs: 20,
      pollMs: 50,
      settleMs: 10,
    });

    // User edits City before it is scanned: guard must never touch it.
    doc.events.dispatch("input", { isTrusted: true, target: userTouched as unknown as EventTarget });

    // Portal unhides LinkedIn Profile + City via attribute toggle.
    visibleRefs = [rFirst, rRev1, rUser];
    triggerMutation();
    await wait(60);

    expect(followUpCalls).toEqual([["LinkedIn Profile"]]);

    // A second late reveal must NOT trigger a second follow-up round (bounded to at most one).
    visibleRefs = [rFirst, rRev1, rRev2];
    triggerMutation();
    await wait(60);

    expect(followUpCalls.length).toBe(1);

    guard.stop();
  });

  test("trusted user events immediately cancel reconciliation for edited fields with zero race conditions", async () => {
    const doc = new GuardFakeDoc();
    const inp = new FakeInput(doc, () => {});
    const ref = inputRef(inp, "First Name", "first_name");
    const match = makeMatch("first name", "First Name", "Alex");

    beginFill();
    await fillRef(ref, match);
    let reapplied = 0;

    const guard = createPostFillGuard({
      entries: recentGuardedWrites(),
      roots: [doc as unknown as Node],
      attempted: new WeakSet<Element>([ref.els[0]!]),
      observe: () => () => {},
      reapply: async () => { reapplied++; return true; },
      onLost: () => {},
      scan: () => ({ refs: [ref], roots: [doc as unknown as Node] }),
      fillFollowUp: async () => ({ outcomes: [] }),
      windowMs: 1000,
      debounceMs: 10,
      pollMs: 25,
      settleMs: 10,
    });

    // User clears the field via trusted keydown + input.
    doc.events.dispatch("keydown", { isTrusted: true, target: inp as unknown as EventTarget });
    inp.value = "";
    doc.events.dispatch("input", { isTrusted: true, target: inp as unknown as EventTarget });

    await wait(80);
    expect(reapplied).toBe(0);
    expect(inp.value).toBe("");

    guard.stop();
  });

  test("tears down cleanly with zero leaked observers on timeout, submit, navigation, undoFill, and clearMarks", async () => {
    const makeDocGuard = (windowMs = 1500) => {
      const doc = new GuardFakeDoc();
      let liveObservers = 0;
      const guard = createPostFillGuard({
        entries: [],
        roots: [doc as unknown as Node],
        attempted: new WeakSet<Element>(),
        observe: () => {
          liveObservers++;
          return () => { liveObservers--; };
        },
        reapply: async () => true,
        onLost: () => {},
        scan: () => ({ refs: [], roots: [doc as unknown as Node] }),
        fillFollowUp: async () => ({ outcomes: [] }),
        windowMs,
        debounceMs: 20,
        pollMs: 40,
      });
      return { doc, guard, live: () => liveObservers };
    };

    // 1. Window timeout
    const t1 = makeDocGuard(40);
    expect(t1.guard.active()).toBe(true);
    expect(t1.live()).toBe(1);
    await wait(80);
    expect(t1.guard.active()).toBe(false);
    expect(t1.live()).toBe(0);
    expect(t1.doc.events.listenerCount()).toBe(0);
    expect(t1.doc.win.listenerCount()).toBe(0);

    // 2. Form submit
    const t2 = makeDocGuard();
    t2.doc.events.dispatch("submit", { isTrusted: true });
    expect(t2.guard.active()).toBe(false);
    expect(t2.live()).toBe(0);

    // 3. Navigation (popstate)
    const t3 = makeDocGuard();
    t3.doc.win.dispatch("popstate");
    expect(t3.guard.active()).toBe(false);
    expect(t3.live()).toBe(0);

    // 4. undoFill + clearMarks via onFillTeardown
    const t4 = makeDocGuard();
    const unsub4 = onFillTeardown(() => t4.guard.stop());
    await undoFill();
    expect(t4.guard.active()).toBe(false);
    expect(t4.live()).toBe(0);
    unsub4();

    const t5 = makeDocGuard();
    const unsub5 = onFillTeardown(() => t5.guard.stop());
    clearMarks(t5.doc as unknown as ParentNode);
    expect(t5.guard.active()).toBe(false);
    expect(t5.live()).toBe(0);
    unsub5();
  });
});
