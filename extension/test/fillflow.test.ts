// Fill-flow gaps: what the panel shows after a tab-wide fill (its own frame's result is kept), the reply's exit and field count,
// the empty-frame notice, a closed panel that reopens only where asked, and the panel's Fill and Undo that only a person may press.
import { describe, expect, test } from "bun:test";
import { NO_FIELDS_TEXT, countsOf, createFillPhase, createPanelFill, isFillCounts, mergedText, ownOf, panelResult, replyOf, totalsOf, type FillCounts, type OwnFill } from "../src/fillpanel";
import { ACCEPT, type ContentHandlers, contentListener, mergeFill } from "../src/frames";
import { checkToContent, isFillReply } from "../src/messages";
import { trustedClick } from "../src/pageui";
import { matchField } from "../src/match";
import { mergeCapture } from "../src/bank";
import { similarAllowed } from "../src/similar";
import { emptyBank, type FieldInfo } from "../src/types";
import type { FillOutcome } from "../src/fill";

const o = (x: Partial<FillOutcome>): FillOutcome => ({ label: "L", filled: false, ...x });
const counts = (over: Partial<FillCounts> = {}): FillCounts => ({ filled: 3, review: 1, left: 2, manual: 0, tooLong: 0, fields: 6, stopped: 0, answered: 1, failed: 0, ...over });
const own = (over: Partial<OwnFill> = {}): OwnFill => ({ exit: "done", fields: 6, totals: { filled: 3, review: 1, left: 2, manual: 0, tooLong: 0 }, ...over });

describe("the reply says why it has no outcomes", () => {
  test("a bare reply (an older frame, attachResume) is still a reply, and says nothing about why", () => {
    expect(isFillReply({ outcomes: [] })).toBe(true);
    expect(isFillReply({ outcomes: [{ label: "x", filled: true }] })).toBe(true);
    expect(ownOf({ outcomes: [] }).exit).toBe("unknown");
  });

  test("exit and fields are checked when present: a known exit and a bounded whole count", () => {
    for (const exit of ["done", "no_fields", "no_bank", "disabled"]) expect(isFillReply({ outcomes: [], exit, fields: 0 }), exit).toBe(true);
    for (const exit of ["", "threw", "DONE", "timeout", 1, null, {}, ["done"]]) expect(isFillReply({ outcomes: [], exit }), JSON.stringify(exit)).toBe(false);
    for (const fields of [-1, 0.5, NaN, Infinity, 1e9, "3", null, {}]) expect(isFillReply({ outcomes: [], exit: "done", fields }), String(fields)).toBe(false);
    expect(isFillReply({ outcomes: [], exit: "done", fields: 12 })).toBe(true);
    // The fan-out takes a reply the same check refuses for a failed frame, so a hostile frame cannot put a made-up exit into the totals.
    expect(ACCEPT.fill({ outcomes: [], exit: "bogus" })).toBe(false);
    expect(ACCEPT.attachResume({ outcomes: [] })).toBe(true);
  });

  test("replyOf: no field anywhere is no_fields, one field (scanned or filled later) is done", () => {
    expect(replyOf([], 0)).toEqual({ outcomes: [], exit: "no_fields", fields: 0 });
    expect(replyOf([], 4)).toEqual({ outcomes: [], exit: "done", fields: 4 });
    // Round 2 can find fields the first scan did not: the frame is not empty.
    const later = [o({ filled: true })];
    expect(replyOf(later, 0)).toEqual({ outcomes: later, exit: "done", fields: 1 });
  });

  test("mergeFill keeps returning the outcomes", () => {
    expect(mergeFill({ asked: 1, answered: [{ frameId: 0, reply: replyOf([o({ filled: true })], 1) }], failed: [], gone: [] }).length).toBe(1);
  });
});

describe("counts carry the field total and the stopped frames", () => {
  test("fields add up per frame; a reply with no count falls back to its outcomes; stopped counts no_bank and disabled", () => {
    const r = countsOf({
      answered: [
        { reply: { outcomes: [o({ filled: true }), o({ reason: "no_match" })], exit: "done", fields: 5 } },
        { reply: { outcomes: [o({ filled: true })] } },
        { reply: { outcomes: [], exit: "no_bank", fields: 0 } },
        { reply: { outcomes: [], exit: "disabled", fields: 0 } },
        { reply: { outcomes: [], exit: "no_fields", fields: 0 } },
      ],
      failed: [{}],
    });
    expect(r).toMatchObject({ filled: 2, left: 1, fields: 6, stopped: 2, answered: 5, failed: 1 });
    expect(isFillCounts(r)).toBe(true);
  });

  test("isFillCounts needs fields and stopped, bounded whole numbers", () => {
    const c = counts();
    expect(isFillCounts(c)).toBe(true);
    for (const k of ["fields", "stopped"] as const) {
      for (const v of [undefined, -1, 0.5, NaN, Infinity, 1e9, "1", null]) expect(isFillCounts({ ...c, [k]: v }), k + String(v)).toBe(false);
    }
  });
});

describe("what the panel shows after the fan-out returns", () => {
  test("its own frame had fields and no other frame did anything: the frame's own toast stays", () => {
    expect(panelResult(own(), counts())).toBeNull();
  });

  test("it stays when the frame stopped (no saved answers, or Vani off here) and nothing else happened", () => {
    expect(panelResult(own({ exit: "no_bank", fields: 0, totals: totalsOf([]) }), counts({ filled: 0, review: 0, left: 0, fields: 0, stopped: 1 }))).toBeNull();
    expect(panelResult(own({ exit: "disabled", fields: 0, totals: totalsOf([]) }), counts({ filled: 0, review: 0, left: 0, fields: 0, stopped: 1 }))).toBeNull();
  });

  test("another frame with fields adds a short tab line, never replaces the frame's own result", () => {
    const r = panelResult(own(), counts({ filled: 5, review: 1, left: 3, fields: 9, answered: 2 }));
    expect(r).toEqual({ append: "Whole page: Filled 5 fields, 1 to review (yellow), 3 new questions across 2 frames." });
  });

  test("a frame that did not answer adds a tab line too, and so does one that stopped", () => {
    const failed = panelResult(own(), counts({ answered: 1, failed: 2 }));
    expect(failed).toEqual({ append: "Whole page: Filled 3 fields, 1 to review (yellow), 2 new questions. 2 of 3 frames did not answer; their fields are not counted." });
    const stopped = panelResult(own(), counts({ answered: 2, stopped: 1 }));
    expect(stopped && "append" in stopped ? stopped.append : "").toContain("1 frame stopped");
  });

  test("its own frame threw: its Fill failed toast stays, and the tab line says what the others did", () => {
    const r = panelResult(own({ exit: "threw", fields: 0, totals: totalsOf([]) }), counts({ answered: 1, failed: 1, filled: 1, left: 0, review: 0, fields: 1 }));
    expect(r).toMatchObject({ append: expect.stringContaining("1 of 2 frames did not answer") });
  });

  test("its own frame had no fields (a form in a child frame), or gave no answer: the merged result alone", () => {
    const merged = { replace: mergedText(counts({ answered: 2, fields: 6 })) };
    expect(panelResult(own({ exit: "no_fields", fields: 0, totals: totalsOf([]) }), counts({ answered: 2 }))).toEqual(merged);
    expect(panelResult(undefined, counts({ answered: 2 }))).toEqual(merged);
    expect(panelResult(own({ exit: "unknown", fields: 0, totals: totalsOf([]) }), counts({ answered: 2 }))).toEqual(merged);
  });

  test("no field anywhere says so, in the one sentence the empty-frame notice says", () => {
    const none = counts({ filled: 0, review: 0, left: 0, fields: 0, answered: 2 });
    expect(mergedText(none)).toBe(NO_FIELDS_TEXT);
    expect(NO_FIELDS_TEXT).toBe("Vani found no form fields on this page.");
    expect(panelResult(own({ exit: "no_fields", fields: 0, totals: totalsOf([]) }), none)).toEqual({ replace: NO_FIELDS_TEXT });
    // Some frame did not answer: the fields of that frame are unknown, so it is not claimed that there are none.
    const some = mergedText({ ...none, answered: 1, failed: 1 });
    expect(some).not.toBe(NO_FIELDS_TEXT);
    expect(some).toContain("1 of 2 frames did not answer");
  });

  test("every frame stopped is not 'no fields' and is not 'Filled 0'", () => {
    const text = mergedText(counts({ filled: 0, review: 0, left: 0, fields: 0, stopped: 2, answered: 2 }));
    expect(text).toContain("Fill stopped");
    expect(text).not.toContain("Filled 0");
    expect(text).not.toBe(NO_FIELDS_TEXT);
  });

  test("a mix of filled and stopped frames says both", () => {
    const text = mergedText(counts({ answered: 2, stopped: 1 }));
    expect(text).toContain("Filled 3 fields");
    expect(text).toContain("1 frame stopped");
  });
});

describe("the panel's Fill keeps its own frame's toast", () => {
  /** `ownResult` is what this frame's own fill sets while the background's fan-out runs (the fill message reaches it during the send). */
  function rig(reply: unknown, ownResult: OwnFill | undefined, stillHolding = false) {
    const toasts: string[] = [];
    const appended: string[] = [];
    let cleared = 0;
    let current: OwnFill | undefined;
    let frameAnswers = true;
    let held = false; // this frame's fill message arrived during the send and has not ended
    const panel = createPanelFill({
      send: async () => { if (frameAnswers) current = ownResult; if (stillHolding) held = true; return reply; },
      toast: t => { toasts.push(t); },
      append: t => { appended.push(t); },
      own: () => current,
      clearOwn: () => { cleared++; current = undefined; },
      phase: createFillPhase(),
      claimHeld: () => held,
      busy: () => undefined,
      threw: () => undefined,
    });
    return { panel, toasts, appended, cleared: () => cleared, frameStopsAnswering: () => { frameAnswers = false; } };
  }

  test("the single-frame case toasts Filling and nothing after it", async () => {
    const r = rig({ counts: counts() }, own());
    await r.panel.run(false, false);
    expect(r.toasts).toEqual(["Filling…"]);
    expect(r.appended).toEqual([]);
  });

  test("the result of an earlier press is forgotten before the next one asks", async () => {
    const r = rig({ counts: counts({ answered: 2 }) }, own());
    await r.panel.run(false, false);
    expect(r.cleared()).toBe(1);
    expect(r.toasts).toEqual(["Filling…"]); // its own frame answered with everything the tab found: nothing to add

    // This press's own frame never answered (busy, timed out): the old result is not reused, so the merged text shows.
    r.frameStopsAnswering();
    await r.panel.run(false, false);
    expect(r.toasts.at(-1)).toBe(mergedText(counts({ answered: 2 })));
  });

  test("another frame's work is appended, and an own frame with no fields gets the merged text", async () => {
    const more = rig({ counts: counts({ answered: 2, fields: 9, filled: 5 }) }, own());
    await more.panel.run(false, false);
    expect(more.toasts).toEqual(["Filling…"]);
    expect(more.appended).toEqual(["Whole page: Filled 5 fields, 1 to review (yellow), 2 new questions across 2 frames."]);
    const child = rig({ counts: counts({ answered: 2 }) }, own({ exit: "no_fields", fields: 0, totals: totalsOf([]) }));
    await child.panel.run(false, false);
    expect(child.toasts.at(-1)).toBe(mergedText(counts({ answered: 2 })));
    expect(child.appended).toEqual([]);
  });
  test("its progress toast stays: no answer yet is not 'no fields' and not a result", async () => {
    // The fan-out gave up on this slow frame: nothing answered, one frame failed, and this frame's own fill still holds its lock.
    const slow = { counts: counts({ filled: 0, review: 0, left: 0, fields: 0, answered: 0, failed: 1 }) };
    const r = rig(slow, undefined, true);
    await r.panel.run(false, false);
    expect(r.toasts).toEqual(["Filling…"]);
    expect(r.appended).toEqual([]);
  });

  test("with the lock free and no answer, the merged text says no frame answered, and never claims no fields", async () => {
    const text = mergedText(counts({ filled: 0, review: 0, left: 0, fields: 0, answered: 0, failed: 1 }));
    expect(text).toBe("1 of 1 frames did not answer; their fields are not counted.");
    expect(text).not.toContain("no form fields");
    const r = rig({ counts: counts({ filled: 0, review: 0, left: 0, fields: 0, answered: 0, failed: 1 }) }, undefined, false);
    await r.panel.run(false, false);
    expect(r.toasts.at(-1)).toBe(text);
  });
});

describe("the empty-frame notice and a reopening Fill are content messages like the rest", () => {
  const handlers = (calls: string[]): ContentHandlers => ({
    scan: async () => { calls.push("scan"); return { fields: 0, matched: 0, host: "h", disabled: false }; },
    fill: async (overwrite, typeahead, reopen) => { calls.push(`fill ${String(overwrite)} ${String(typeahead)} ${String(reopen)}`); return { outcomes: [] }; },
    capture: async () => { calls.push("capture"); return { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },
    noFields: () => { calls.push("noFields"); },
    appliedShow: null,
  });
  const send = async (h: ContentHandlers, msg: unknown): Promise<unknown> => new Promise(res => {
    const async = contentListener(h)(msg, {} as chrome.runtime.MessageSender, res);
    if (!async) return;
  });

  test("noFields is a known message and does not fall through to a save", async () => {
    expect(checkToContent({ type: "noFields" })).toEqual({ msg: { type: "noFields" } as never });
    const calls: string[] = [];
    expect(await send(handlers(calls), { type: "noFields" })).toEqual({ shown: true });
    expect(calls).toEqual(["noFields"]);
    expect(ACCEPT.noFields({ shown: true })).toBe(true);
    expect(ACCEPT.noFields("x")).toBe(false);
  });

  test("a frame with no handler for it says it showed nothing and still saves nothing", async () => {
    const calls: string[] = [];
    const h = handlers(calls);
    delete h.noFields;
    expect(await send(h, { type: "noFields" })).toEqual({ shown: false });
    expect(calls).toEqual([]);
  });

  test("reopen is an optional boolean on fill, and reaches the frame's fill", async () => {
    expect(checkToContent({ type: "fill", reopen: true })).toEqual({ msg: { type: "fill", reopen: true } as never });
    expect(checkToContent({ type: "fill", overwrite: true, typeahead: false, reopen: false })).toEqual({ msg: { type: "fill", overwrite: true, typeahead: false, reopen: false } as never });
    for (const reopen of ["yes", 1, null, {}]) expect(checkToContent({ type: "fill", reopen })).toEqual({ error: "malformed fill message" });
    const calls: string[] = [];
    await send(handlers(calls), { type: "fill", overwrite: true, reopen: true });
    await send(handlers(calls), { type: "fill" });
    expect(calls).toEqual(["fill true undefined true", "fill undefined undefined undefined"]);
  });
});

describe("the panel's Fill and Undo take a person's click only", () => {
  const click = (isTrusted: boolean): Event => ({ isTrusted } as unknown as Event);

  test("a click the page scripted does nothing; a click the browser made for a person runs", () => {
    let ran = 0;
    const press = trustedClick(() => { ran++; });
    press(click(false));
    expect(ran).toBe(0);
    press(click(true));
    expect(ran).toBe(1);
  });

  test("only a true isTrusted counts: a page cannot fake it with a lookalike value", () => {
    let ran = 0;
    const press = trustedClick(() => { ran++; });
    for (const v of [undefined, null, 1, "true", {}, 0]) press({ isTrusted: v } as unknown as Event);
    press({} as unknown as Event);
    expect(ran).toBe(0);
  });

  test("the check can be injected, as the tracker's is", () => {
    let ran = 0;
    trustedClick(() => { ran++; }, () => true)(click(false));
    expect(ran).toBe(1);
  });
});

describe("a control whose only label was a generated id has no label, and an empty label is inert", () => {
  const field = (over: Partial<FieldInfo>): FieldInfo => ({ kind: "text", label: "", name: "5be4429e4fb210015d5c0a29346c0001", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over });

  test("it is not matched, not saved as a bank key and not sent to the meaning check, where the same field with a label is", () => {
    const labelled = field({ label: "Department", value: ["synthetic answer"] });
    const bare = field({ value: ["synthetic answer"] });
    // Controls: the labelled field is saved, matched and may be read by meaning, so the bare one's absence below is the label's.
    const bank = mergeCapture(emptyBank(), [labelled], "jobs.example", new Date()).bank;
    expect(Object.keys(bank.answers)).toEqual(["department"]);
    expect(matchField({ ...labelled, value: [] }, bank, "jobs.example", Date.now(), null)).not.toBeNull();
    expect(similarAllowed(labelled)).toBe(true);
    // The same field with no label: nothing is saved, nothing is matched against a bank that holds the labelled answer, nothing is asked.
    expect(Object.keys(mergeCapture(emptyBank(), [bare], "jobs.example", new Date()).bank.answers)).toEqual([]);
    expect(matchField({ ...bare, value: [] }, bank, "jobs.example", Date.now(), null)).toBeNull();
    expect(similarAllowed(bare)).toBe(false);
  });
});
