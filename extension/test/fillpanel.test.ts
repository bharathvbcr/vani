// The panel's Fill: one press, said at once, refused when doubled, and ended by a toast on every path. Run for real with fake deps.
import { describe, expect, test } from "bun:test";
import { FILLING, countsOf, createFillPhase, createPanelFill, isFillCounts, mergedText, stillFilling, totalsOf, totalsText } from "../src/fillpanel";
import { FILL_BUSY } from "../src/frames";
import type { FillOutcome } from "../src/fill";

const counts = { filled: 3, review: 1, left: 2, manual: 1, tooLong: 0, fields: 7, stopped: 0, answered: 2, failed: 0 };

function rig(send: (m: { type: "fillRun"; overwrite: boolean; typeahead: boolean }) => Promise<unknown>, claimHeld = false) {
  const toasts: string[] = [];
  const sent: unknown[] = [];
  const log = { busy: 0, threw: [] as unknown[] };
  const phase = createFillPhase();
  const panel = createPanelFill({
    send: m => { sent.push(m); return send(m); },
    toast: t => { toasts.push(t); },
    // The merged-text tests below are a panel whose own frame had no say (no field in it): fillflow.test.ts covers one that did.
    append: t => { toasts.push(t); },
    own: () => undefined,
    clearOwn: () => undefined,
    phase,
    claimHeld: () => claimHeld,
    busy: () => { log.busy++; },
    threw: e => { log.threw.push(e); },
  });
  return { panel, toasts, sent, log, phase };
}

describe("the panel's Fill", () => {
  test("says Filling at once, before the background has answered, then the merged result", async () => {
    let answer: (v: unknown) => void = () => undefined;
    const r = rig(() => new Promise(res => { answer = res; }));
    const run = r.panel.run(true, false);
    expect(r.toasts).toEqual([FILLING]); // synchronous: nothing was awaited yet
    expect(r.panel.pending()).toBe(true);
    expect(r.sent).toEqual([{ type: "fillRun", overwrite: true, typeahead: false }]);
    answer({ counts });
    await run;
    expect(r.toasts).toEqual([FILLING, "Filled 3 fields, 1 to review (yellow), 2 new questions, 1 to do by hand across 2 frames. Check, then submit yourself."]);
    expect(r.panel.pending()).toBe(false);
  });

  test("a second press before any await is refused with the phase, sends nothing, and reports busy; one press is enough", async () => {
    let answer: (v: unknown) => void = () => undefined;
    const r = rig(() => new Promise(res => { answer = res; }));
    const first = r.panel.run(false, false);
    r.phase.set("reading 4 questions by meaning");
    const second = r.panel.run(false, false);
    await second;
    expect(r.sent.length).toBe(1);
    expect(r.toasts.at(-1)).toBe("Still filling: reading 4 questions by meaning. One press is enough.");
    expect(r.log.busy).toBe(1);
    answer({ counts });
    await first;
    // Settled: the next press starts a fill again.
    const third = r.panel.run(false, false);
    expect(r.sent.length).toBe(2);
    answer({ counts });
    await third;
  });

  test("with no phase yet the second press says starting; a fill held by a message in this frame also refuses", async () => {
    const held = rig(async () => ({ counts }), true);
    await held.panel.run(false, false);
    expect(held.sent).toEqual([]);
    expect(held.toasts).toEqual(["Still filling: starting. One press is enough."]);
    expect(held.log.busy).toBe(1);
  });

  test("the background's busy answer is a Still filling toast and a busy report, not a failure", async () => {
    const r = rig(async () => ({ error: FILL_BUSY }));
    r.phase.set("writing");
    await r.panel.run(false, false);
    expect(r.toasts).toEqual([FILLING, "Still filling: writing. One press is enough."]);
    expect(r.log.busy).toBe(1);
    expect(r.panel.pending()).toBe(false);
  });

  test("every other end is a terminal toast, so Filling never sticks: an error, a malformed reply, a throw", async () => {
    const err = rig(async () => ({ error: "no tab" }));
    await err.panel.run(false, false);
    expect(err.toasts).toEqual([FILLING, "Fill failed: no tab"]);
    const long = rig(async () => ({ error: "x".repeat(5000) }));
    await long.panel.run(false, false);
    expect(long.toasts[1]!.length).toBeLessThan(260);
    for (const bad of [undefined, null, "ok", 7, {}, { counts: {} }, { counts: { ...counts, filled: -1 } }, { counts: { ...counts, filled: 1.5 } }, { counts: { ...counts, failed: "0" } }, { outcomes: [] }]) {
      const r = rig(async () => bad);
      await r.panel.run(false, false);
      expect(r.toasts, JSON.stringify(bad)).toEqual([FILLING, "Fill failed."]);
      expect(r.panel.pending()).toBe(false);
    }
    const boom = new Error("no background");
    const t = rig(async () => { throw boom; });
    await t.panel.run(false, false);
    expect(t.toasts).toEqual([FILLING, "Fill failed."]);
    expect(t.log.threw).toEqual([boom]);
    expect(t.panel.pending()).toBe(false);
  });

  test("frames that did not answer are said, with their count and no text of theirs", async () => {
    const r = rig(async () => ({ counts: { ...counts, answered: 1, failed: 2 } }));
    await r.panel.run(false, false);
    expect(r.toasts[1]).toBe("Filled 3 fields, 1 to review (yellow), 2 new questions, 1 to do by hand. Check, then submit yourself. 2 of 3 frames did not answer; their fields are not counted.");
  });
});

describe("counts", () => {
  const o = (x: Partial<FillOutcome>): FillOutcome => ({ label: "L", filled: false, ...x });
  test("totalsOf and countsOf count outcomes and frames, and carry no label", () => {
    const outcomes = [o({ filled: true }), o({ filled: true, review: true }), o({ reason: "no_match" }), o({ reason: "manual" }), o({ reason: "too_long" }), o({ reason: "refused" })];
    expect(totalsOf(outcomes)).toEqual({ filled: 2, review: 1, left: 1, manual: 1, tooLong: 1 });
    const c = countsOf({ answered: [{ reply: { outcomes } }, { reply: { outcomes: [] } }], failed: [{ error: "frame 4 said a page-controlled thing" }] });
    expect(c).toEqual({ filled: 2, review: 1, left: 1, manual: 1, tooLong: 1, fields: 6, stopped: 0, answered: 2, failed: 1 });
    expect(JSON.stringify(c)).not.toContain("page-controlled");
    expect(isFillCounts(c)).toBe(true);
    expect(totalsText(totalsOf([]))).toBe("Filled 0 fields");
    // Fields found and none filled is "Filled 0 fields"; no field found at all is a different sentence (fillflow.test.ts).
    expect(mergedText({ ...c, filled: 0, review: 0, left: 0, manual: 0, tooLong: 0, answered: 1, failed: 0 })).toBe("Filled 0 fields. Check, then submit yourself.");
  });
  test("isFillCounts refuses a missing, negative, fractional, non-finite, huge or non-number count", () => {
    for (const k of Object.keys(counts) as Array<keyof typeof counts>) {
      for (const v of [undefined, -1, 0.5, NaN, Infinity, 1e9, "1", null]) expect(isFillCounts({ ...counts, [k]: v }), k + String(v)).toBe(false);
    }
    expect(isFillCounts(null)).toBe(false);
    expect(isFillCounts(counts)).toBe(true);
  });
  test("stillFilling names the phase", () => {
    expect(stillFilling("writing")).toBe("Still filling: writing. One press is enough.");
    expect(stillFilling("")).toBe("Still filling: starting. One press is enough.");
  });
});
