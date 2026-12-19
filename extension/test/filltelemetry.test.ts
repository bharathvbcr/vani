import { describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import type { FillOutcome } from "../src/fill";
import { type FieldInfo } from "../src/types";
import { validateFillReport } from "../src/fillreportwire";
import { createFillTelemetry } from "../src/fillreport";

function ref(label: string, widget: FieldRef["widget"] = "native"): FieldRef {
  const info: FieldInfo = { kind: "text", label, name: "n", autocomplete: "", automationId: "", options: [], required: false, value: [] };
  return { info, els: [], widget, manual: "" };
}
const out = (o: Partial<FillOutcome>): FillOutcome => ({ label: "x", filled: false, ...o });
const scan = { fields: 4, capped: false, nodesCapped: false, unread: 0 };

function clock() {
  let t = 1000;
  return { now: () => t, tick: (ms: number) => { t += ms; } };
}

describe("createFillTelemetry", () => {
  test("phase times, rounds, first write, calls and slowest add up on a fake clock", () => {
    const c = clock();
    const tel = createFillTelemetry(c.now);
    let end = tel.span("bank"); c.tick(30); end();
    end = tel.span("scan"); c.tick(20); end();
    end = tel.span("meaning"); c.tick(100); end();
    end = tel.span("scan"); c.tick(5); end(); // the same phase adds up
    tel.setRound(1);
    c.tick(10);
    tel.onWritten(); // fillAll calls this at the first write; onField only comes after the pass
    tel.onField(ref("Phone"), out({ reason: "no_match" }), 7);
    tel.onField(ref("City"), out({ filled: true }), 40);
    tel.calls.get = 2; tel.calls.getMs = 15; tel.calls.choose = 1; tel.calls.chooseMs = 9;
    tel.countSimilar(); tel.countSimilar();
    tel.onRound({ round: 1, fillMs: 60, settleMs: 250, filled: 1 });
    tel.setRound(2);
    tel.onField(ref("State"), out({ reason: "no_option" }), 3);
    tel.onRound({ round: 2, fillMs: 8, settleMs: 0, filled: 0, stop: "quiet" });
    c.tick(2);
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "workday", scan, personal: [] })!;
    expect(r).not.toBeNull();
    expect(r.filled).toBe(1);
    expect(r.ms).toEqual({
      total: 30 + 20 + 100 + 5 + 10 + 2, firstWrite: 30 + 20 + 100 + 5 + 10, bank: 30, scan: 25, meaning: 100,
      contacts: 15, choose: 9, rounds: [{ fill: 60, settle: 250 }, { fill: 8, settle: 0 }],
    });
    expect(r.calls).toEqual({ contacts: 2, choose: 1, similar: 2 });
    expect(r.v).toBe(2);
    expect(r.rows.map(x => [x.reason, x.round])).toEqual([["no_match", 1], ["filled", 1], ["no_option", 2]]);
    expect(r.roundsDetail).toEqual([
      { scanned: 0, untried: 0, filled: 1, mutated: false, fillMs: 60, settleMs: 250 },
      { scanned: 0, untried: 0, filled: 0, mutated: false, stop: "quiet", fillMs: 8, settleMs: 0 },
    ]);
    expect(r.slow?.[0]).toEqual({ widget: "native", kind: "text", ms: 40, reason: "filled" });
    expect(validateFillReport(r)).not.toBeNull();
  });

  test("the bank read's native time and chunk count ride in ms only when the read was timed", () => {
    const c = clock();
    const tel = createFillTelemetry(c.now);
    const end = tel.span("bank"); c.tick(1800); end();
    tel.onBankNative({ ms: 1500, chunks: 3 });
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "workday", scan, personal: [] })!;
    expect(r.ms?.bank).toBe(1800);
    expect(r.ms?.bankNative).toBe(1500);
    expect(r.ms?.bankChunks).toBe(3);
    expect(validateFillReport(r)).toEqual(r);

    const untimed = createFillTelemetry(clock().now);
    untimed.onBankNative(undefined);
    const u = untimed.toReport({ trigger: "fill", exit: "done", portal: "workday", scan, personal: [] })!;
    expect(Object.keys(u.ms!)).not.toContain("bankNative");
    expect(Object.keys(u.ms!)).not.toContain("bankChunks");
  });

  test("a hostile native time or chunk count is clamped into the contract, never refused", () => {
    const tel = createFillTelemetry(clock().now);
    tel.onBankNative({ ms: 9e12, chunks: 5e6 });
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: [] })!;
    expect(r.ms?.bankNative).toBe(600_000);
    expect(r.ms?.bankChunks).toBe(1000);
    const neg = createFillTelemetry(clock().now);
    neg.onBankNative({ ms: -5, chunks: 0 });
    const n = neg.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: [] })!;
    expect(n.ms?.bankNative).toBe(0);
    expect(n.ms?.bankChunks).toBe(1);
  });

  test("nothing written leaves firstWrite 0; an empty fill still reports", () => {
    const c = clock();
    const tel = createFillTelemetry(c.now);
    c.tick(5);
    const r = tel.toReport({ trigger: "fill", exit: "no_fields", portal: "other", scan: { ...scan, fields: 0 }, personal: [] })!;
    expect(r.exit).toBe("no_fields");
    expect(r.ms?.firstWrite).toBe(0);
    expect(r.ms?.total).toBe(5);
    expect(r.rows).toEqual([]);
  });

  test("a clock that runs backwards never makes a negative time", () => {
    let t = 100;
    const tel = createFillTelemetry(() => t);
    const end = tel.span("bank");
    t = 50;
    end();
    t = 10;
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: [] })!;
    expect(r.ms?.bank).toBe(0);
    expect(r.ms?.total).toBe(0);
  });

  test("toReport scrubs the error message against the saved values and the personal ones", () => {
    const tel = createFillTelemetry(() => 0);
    const r = tel.toReport({
      trigger: "fill", exit: "threw", portal: "other", scan, personal: ["Ada Lovelace"], values: ["184000 USD"],
      error: { name: "TypeError", message: "bad value 184000 USD for Ada Lovelace", at: [] },
    })!;
    expect(r.error?.message).toBe("bad value [value] for [value]");
  });

  test("a label holding a contact text the page returned is withheld fail-closed", () => {
    const tel = createFillTelemetry(() => 0);
    tel.contactText("Ada Lovelace");
    tel.onField(ref("Is Ada Lovelace your name"), out({ reason: "no_match" }), 1);
    const r = tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: tel.contactTexts() })!;
    expect(r.rows[0]).toMatchObject({ label: "", name: "", automationId: "" });
  });

  test("contact texts and rounds are bounded", () => {
    const tel = createFillTelemetry(() => 0);
    for (let i = 0; i < 500; i++) tel.contactText("text" + i);
    tel.contactText("");
    expect(tel.contactTexts().length).toBe(64);
    for (let i = 1; i <= 20; i++) tel.onRound({ round: i, fillMs: 1, settleMs: 1, filled: 1 });
    expect(tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: [] })!.ms!.rounds.length).toBe(8);
  });

  test("error and meaning pass through to the report", () => {
    const tel = createFillTelemetry(() => 0);
    const r = tel.toReport({
      trigger: "fill", exit: "threw", portal: "other", scan, personal: [], meaning: { state: "down", omitted: 2 },
      error: { name: "TypeError", message: "boom", at: [] },
    })!;
    expect(r.exit).toBe("threw");
    expect(r.meaning).toEqual({ state: "down", omitted: 2 });
    expect(r.error?.name).toBe("TypeError");
  });

  test("a throwing onField consumer is not our concern but an unfilled-only run reports no firstWrite", () => {
    const tel = createFillTelemetry(() => 0);
    tel.onField(ref("A"), out({ reason: "manual" }), 1);
    expect(tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan, personal: [] })!.ms!.firstWrite).toBe(0);
  });
});

// The tracker's step and final-submit hooks, in their own bun process: it replaces ../src/extract with a fake form scan, which must not leak into other test files.
const TRACKER_SCRIPT = "\nimport { mock } from \"bun:test\";\nconst E = process.env.EXT_ROOT + \"/\";\nconst info = (label) => ({ kind: \"text\", label, name: \"\", autocomplete: \"\", automationId: \"\", options: [], required: false, value: [\"blue\"] });\nconst FIELD_EL = { nodeType: 1 };\nconst real = await import(E + \"src/extract\");\nmock.module(E + \"src/extract\", () => ({ ...real, readRefValue: r => r.info.value, scanForm: () => ({ roots: [], refs: [\"A\", \"B\", \"C\"].map(l => ({ info: info(l), els: [FIELD_EL], widget: \"native\", manual: \"\" })) }) }));\nglobalThis.MutationObserver = class { observe() {} disconnect() {} };\nconst { createTracker } = await import(E + \"src/tracker\");\nconst { emptyBank } = await import(E + \"src/types\");\nfunction target() {\n  const l = new Map();\n  return { addEventListener(t, f) { l.set(t, [...(l.get(t) ?? []), f]); }, removeEventListener() {},\n    fire(t, el = FIELD_EL) { const e = Object.assign(new Event(t), { composedPath: () => [el] }); for (const f of l.get(t) ?? []) f(e); } };\n}\nconst sleep = ms => new Promise(r => setTimeout(r, ms));\nconst button = text => { const b = { nodeType: 1, localName: \"button\", textContent: text, value: \"\", closest: () => b, getAttribute: () => null, matches: () => false }; return b; };\nasync function run(act) {\n  const win = Object.assign(target(), { location: { href: \"https://jobs.example/apply\" } });\n  const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: \"visible\" });\n  const log = { steps: [], submits: 0, sends: [] };\n  const t = createTracker({ doc, host: \"jobs.example\", getBank: async () => ({ ...emptyBank() }), isTrusted: () => true, commitMs: 10,\n    send: async (f, ctx) => { log.sends.push(ctx ? ctx.final : null); return { added: f.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }; },\n    onStep: r => log.steps.push(r), onSubmit: () => { log.submits++; } });\n  doc.fire(\"change\"); await sleep(40);\n  await act(doc, win);\n  await sleep(60);\n  t.dispose();\n  return log;\n}\nconst out = {};\nout.next = await run(async doc => { doc.fire(\"click\", button(\"Next\")); });\nout.submit = await run(async doc => { doc.fire(\"click\", button(\"Submit application\")); });\nout.route = await run(async (doc, win) => { win.location.href = \"https://jobs.example/step2\"; win.fire(\"popstate\"); });\nconsole.log(JSON.stringify(out));\n";

describe("tracker hooks the page script reports from", () => {
  const ran = Bun.spawnSync(["bun", "-e", TRACKER_SCRIPT], { env: { ...process.env, EXT_ROOT: import.meta.dir + "/.." } });
  const out = ran.exitCode === 0 ? JSON.parse(ran.stdout.toString().trim().split("\n").at(-1)!) as Record<string, { steps: string[]; submits: number; sends: Array<boolean | null> }> : null;
  test("the helper process ran", () => { expect(ran.stderr.toString()).toBe(""); expect(out).not.toBeNull(); });
  test("Next is a step and its save is not the final submit", () => {
    expect(out!.next).toEqual({ steps: ["next"], submits: 0, sends: [false] });
  });
  test("the final submit click is reported as a submit, never a step, and its save says so", () => {
    expect(out!.submit).toEqual({ steps: [], submits: 1, sends: [true] });
  });
  test("a route change is a step and its save is not final", () => {
    expect(out!.route).toEqual({ steps: ["route change"], submits: 0, sends: [false] });
  });
});
