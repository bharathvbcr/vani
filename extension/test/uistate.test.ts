import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createAsyncActionGate, createDirtyRevisionTracker, type GateControl } from "../src/uistate";

function makeControl(withDisabled = true): GateControl & { attrs: Map<string, string>; dataset: Record<string, string | undefined> } {
  const attrs = new Map<string, string>();
  const dataset: Record<string, string | undefined> = {};
  const ctrl: GateControl & { attrs: Map<string, string>; dataset: Record<string, string | undefined> } = {
    attrs,
    dataset,
    setAttribute(name: string, value: string) { attrs.set(name, value); },
    removeAttribute(name: string) { attrs.delete(name); },
  };
  if (withDisabled) ctrl.disabled = false;
  return ctrl;
}

describe("createAsyncActionGate", () => {
  test("serializes concurrent calls, disables controls while in flight, and restores them on completion", async () => {
    const btn = makeControl(true);
    const zone = makeControl(false);
    const busyEvents: boolean[] = [];

    const gate = createAsyncActionGate({
      controls: () => [btn, zone, null, undefined],
      onBusyChange: b => busyEvents.push(b),
    });

    expect(gate.busy()).toBe(false);

    let release: ((v: string) => void) | null = null;
    let runs = 0;
    const p1 = gate.run(() => {
      runs++;
      return new Promise<string>(r => { release = r; });
    });

    expect(gate.busy()).toBe(true);
    expect(btn.disabled).toBe(true);
    expect(btn.attrs.get("aria-busy")).toBe("true");
    expect(btn.attrs.get("aria-disabled")).toBe("true");
    expect(btn.dataset.busy).toBe("true");
    expect(zone.attrs.get("aria-busy")).toBe("true");
    expect(zone.attrs.get("aria-disabled")).toBe("true");
    expect(zone.dataset.busy).toBe("true");

    // Overlapping call is rejected without invoking its callback
    const p2 = await gate.run(() => {
      runs++;
      return "second";
    });
    expect(p2).toEqual({ ran: false });
    expect(runs).toBe(1);

    release!("first");
    const r1 = await p1;
    expect(r1).toEqual({ ran: true, value: "first" });
    expect(gate.busy()).toBe(false);
    expect(btn.disabled).toBe(false);
    expect(btn.attrs.has("aria-busy")).toBe(false);
    expect(btn.attrs.has("aria-disabled")).toBe(false);
    expect(btn.dataset.busy).toBeUndefined();
    expect(zone.attrs.has("aria-busy")).toBe(false);
    expect(zone.attrs.has("aria-disabled")).toBe(false);
    expect(busyEvents).toEqual([true, false]);

    // Subsequent run succeeds once idle
    const r3 = await gate.run(() => "third");
    expect(r3).toEqual({ ran: true, value: "third" });
    expect(runs).toBe(1);
  });

  test("restores busy state and controls when the action throws or rejects", async () => {
    const btn = makeControl(true);
    const gate = createAsyncActionGate({ controls: () => [btn] });

    await expect(gate.run(async () => { throw new Error("boom"); })).rejects.toThrow("boom");
    expect(gate.busy()).toBe(false);
    expect(btn.disabled).toBe(false);
    expect(btn.attrs.has("aria-busy")).toBe(false);
  });

  test("respects canEnable predicate when restoring controls", async () => {
    const allowed = makeControl(true);
    const locked = makeControl(true);
    let allowLocked = false;

    const gate = createAsyncActionGate({
      controls: () => [allowed, locked],
      canEnable: el => el !== locked || allowLocked,
    });

    await gate.run(async () => {
      expect(allowed.disabled).toBe(true);
      expect(locked.disabled).toBe(true);
    });

    expect(allowed.disabled).toBe(false);
    expect(locked.disabled).toBe(true);
    expect(locked.attrs.get("aria-disabled")).toBe("true");

    allowLocked = true;
    await gate.run(() => undefined);
    expect(locked.disabled).toBe(false);
    expect(locked.attrs.has("aria-disabled")).toBe(false);
  });
});

describe("createDirtyRevisionTracker", () => {
  test("tracks dirty state across saves and detects concurrent edits", () => {
    const tracker = createDirtyRevisionTracker();
    expect(tracker.isDirty()).toBe(false);
    expect(tracker.snapshot()).toBe(0);

    const r1 = tracker.markDirty();
    expect(r1).toBe(1);
    expect(tracker.isDirty()).toBe(true);

    // Save starts at rev 1; no concurrent edits -> markSaved(1) cleans tracker
    const snap1 = tracker.snapshot();
    expect(tracker.markSaved(snap1)).toBe(true);
    expect(tracker.isDirty()).toBe(false);

    // Edit starts at rev 2, save snapshots rev 2, user types again (rev 3) while save is in flight
    tracker.markDirty();
    const snap2 = tracker.snapshot();
    expect(snap2).toBe(2);
    tracker.markDirty();
    expect(tracker.snapshot()).toBe(3);

    // Saving rev 2 must NOT mark rev 3 clean
    expect(tracker.markSaved(snap2)).toBe(false);
    expect(tracker.isDirty()).toBe(true);

    // Saving rev 3 marks it clean
    expect(tracker.markSaved(3)).toBe(true);
    expect(tracker.isDirty()).toBe(false);
  });

  test("ignores invalid or future snapshot revisions and supports reset()", () => {
    const tracker = createDirtyRevisionTracker();
    tracker.markDirty();
    expect(tracker.markSaved(-1)).toBe(false);
    expect(tracker.markSaved(99)).toBe(false);
    expect(tracker.markSaved(Number.NaN)).toBe(false);
    expect(tracker.isDirty()).toBe(true);

    tracker.reset();
    expect(tracker.isDirty()).toBe(false);
  });
});

describe("uistate.ts ASCII contract", () => {
  test("extension/src/uistate.ts is pure ASCII", () => {
    const bytes = readFileSync(join(import.meta.dir, "../src/uistate.ts"));
    expect(bytes.findIndex(b => b > 0x7f)).toBe(-1);
  });
});
