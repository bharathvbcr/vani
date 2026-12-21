// Hooks the fill report reads: per-round timing in runRounds, per-field outcomes and a shared contacts.choose
// allowance in fillAll, and corrections in the tracker. All additive: the callers that pass none behave as before.
import { afterAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { emptyBank, type FieldInfo } from "../src/types";
import type { FieldRef } from "../src/extract";
import { type ChooseBudget, type FillCalls, clearMarks, fillAll } from "../src/fill";
import { type RoundStats, runRounds } from "../src/rounds";

// --- rounds ---------------------------------------------------------------------------------------

interface FakeEl { id: string; isConnected: boolean }
interface FakeRef { id: string; els: FakeEl[]; info: { value: string[] } }
const refOf = (id: string): FakeRef => ({ id, els: [{ id, isConnected: true }], info: { value: [] } });

function rig(over: { fills?: Record<number, boolean>; fillCost?: number; settleCost?: number; scans?: FakeRef[][]; initial?: FakeRef[] } = {}) {
  const s = { clock: 0, scanCalls: 0, filled: [] as string[][], stats: [] as RoundStats[] };
  const scans = over.scans ?? [];
  const deps = {
    scan: () => { s.scanCalls++; return scans[s.scanCalls - 1] ?? scans.at(-1) ?? []; },
    fill: async (refs: FakeRef[], round: number) => {
      s.filled.push(refs.map(r => r.id)); s.clock += over.fillCost ?? 10;
      return refs.map(() => ({ filled: over.fills?.[round] ?? true }));
    },
    settle: async () => { s.clock += over.settleCost ?? 5; },
    now: () => s.clock,
    onRound: (st: RoundStats) => { s.stats.push(st); },
    ...(over.initial ? { initial: over.initial } : {}),
  };
  return { s, deps };
}

describe("runRounds hooks", () => {
  test("initial is round 1's refs and scan is not called for it; stats name each round", async () => {
    const a = refOf("a"); const b = refOf("b");
    const { s, deps } = rig({ initial: [a], scans: [[a, b]] });
    await runRounds(deps);
    expect(s.filled).toEqual([["a"], ["b"]]);
    expect(s.scanCalls).toBe(2); // the rescans after rounds 1 and 2; round 1 itself did not scan
    expect(s.stats).toEqual([
      { round: 1, fillMs: 10, settleMs: 5, filled: 1, scanned: 1, untried: 1, mutated: false },
      { round: 2, fillMs: 10, settleMs: 5, filled: 1, scanned: 2, untried: 1, mutated: false, stop: "nothing_new" },
    ]);
  });

  test("without initial, round 1 scans as before", async () => {
    const { s, deps } = rig({ scans: [[refOf("a")]], fills: { 1: false } });
    await runRounds(deps);
    expect(s.scanCalls).toBe(1);
    expect(s.filled).toEqual([["a"]]);
  });

  test("a round that filled nothing stops as quiet, with no settle time", async () => {
    const { s, deps } = rig({ scans: [[refOf("a")]], fills: { 1: false } });
    await runRounds(deps);
    expect(s.stats).toEqual([{ round: 1, fillMs: 10, settleMs: 0, filled: 0, scanned: 1, untried: 1, mutated: false, stop: "quiet" }]);
  });

  test("the round limit stops as max_rounds", async () => {
    const f = [refOf("a"), refOf("b"), refOf("c")];
    const { s, deps } = rig({ scans: [[f[0]!], [f[0]!, f[1]!], [f[0]!, f[1]!, f[2]!]] });
    await runRounds(deps, { maxRounds: 2 });
    expect(s.stats.map(x => x.stop)).toEqual([undefined, "max_rounds"]);
  });

  test("an exhausted budget stops as budget, before or after the settle", async () => {
    const before = rig({ scans: [[refOf("a")]], fillCost: 100 });
    await runRounds(before.deps, { budgetMs: 100 });
    expect(before.s.stats).toEqual([{ round: 1, fillMs: 100, settleMs: 0, filled: 1, scanned: 1, untried: 1, mutated: false, stop: "budget" }]);
    const after = rig({ scans: [[refOf("a")]], fillCost: 10, settleCost: 200 });
    await runRounds(after.deps, { budgetMs: 100 });
    expect(after.s.stats).toEqual([{ round: 1, fillMs: 10, settleMs: 200, filled: 1, scanned: 1, untried: 1, mutated: false, stop: "budget" }]);
  });

  test("an empty initial scan still reports one round", async () => {
    const { s, deps } = rig({ initial: [] });
    expect(await runRounds(deps)).toEqual([]);
    expect(s.scanCalls).toBe(0);
    expect(s.stats).toEqual([{ round: 1, fillMs: 10, settleMs: 0, filled: 0, scanned: 0, untried: 0, mutated: false, stop: "quiet" }]);
  });
});

// --- fillAll --------------------------------------------------------------------------------------

class Ev { constructor(public type: string) {} }
class Doc {
  hidden = false;
  body = { append() {} };
  defaultView = { Event: Ev, InputEvent: Ev, HTMLInputElement: class {}, HTMLTextAreaElement: class {}, requestAnimationFrame: (cb: () => void) => { cb(); return 1; } };
}
class Box {
  localName = "input"; type = "text"; value = ""; isConnected = true;
  style: Record<string, string> = {}; attrs: Record<string, string> = {};
  ownerDocument = new Doc();
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  dispatchEvent(): boolean { return true; }
  focus(): void {}
  blur(): void {}
}
const info = (label: string): FieldInfo => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] });
const fieldRef = (label: string): FieldRef => ({ info: info(label), els: [new Box() as unknown as HTMLElement], widget: "native", manual: "" });

describe("fillAll hooks", () => {
  afterAll(() => clearMarks({ querySelectorAll: () => [] } as unknown as ParentNode));

  test("onField is called once per field, in order, with the outcome and its time; values never travel", async () => {
    let t = 0;
    const refs = [fieldRef("Hobby 1"), fieldRef("Hobby 2"), fieldRef("Hobby 3")];
    const seen: Array<[string, string | undefined, number]> = [];
    const out = await fillAll(refs, emptyBank(), "jobs.example", {
      now: () => (t += 7),
      onField: (r, o, ms) => { seen.push([r.info.label, o.reason, ms]); },
    });
    expect(out.map(o => o.reason)).toEqual(["no_match", "no_match", "no_match"]);
    expect(seen).toEqual([["Hobby 1", "no_match", 7], ["Hobby 2", "no_match", 7], ["Hobby 3", "no_match", 7]]);
  });

  test("an onField that throws does not change the fill", async () => {
    const out = await fillAll([fieldRef("Hobby 1"), fieldRef("Hobby 2")], emptyBank(), "jobs.example", {
      onField: () => { throw new Error("boom"); },
    });
    expect(out.map(o => o.reason)).toEqual(["no_match", "no_match"]);
  });

  test("no fields: onField is never called", async () => {
    let n = 0;
    expect(await fillAll([], emptyBank(), "jobs.example", { onField: () => { n++; } })).toEqual([]);
    expect(n).toBe(0);
  });

  test("a shared choose budget holds across two fills (rounds), and time spent counts against it", async () => {
    const budget: ChooseBudget = { chooseLeft: 3, chooseMsLeft: 1000 };
    const calls: FillCalls = { get: 0, getMs: 0, choose: 0, chooseMs: 0 };
    let asked = 0; let t = 0;
    const contacts = { get: async () => ({ status: "missing" as const }), choose: async () => { asked++; return { status: "none" as const }; } };
    const opts = { contacts, chooseBudget: budget, calls, now: () => (t += 10) };
    const one = await fillAll([fieldRef("Hobby 1"), fieldRef("Hobby 2")], emptyBank(), "jobs.example", opts);
    const two = await fillAll([fieldRef("Hobby 3"), fieldRef("Hobby 4")], emptyBank(), "jobs.example", opts);
    expect(asked).toBe(3);
    expect(budget.chooseLeft).toBe(0);
    expect(one.map(o => o.reason)).toEqual(["no_match", "no_match"]);
    expect(two.map(o => o.reason)).toEqual(["no_match", "not_run"]);
    expect(calls.choose).toBe(3);
    expect(calls.chooseMs).toBe(30);
    expect(budget.chooseMsLeft).toBe(970);
  });

  test("an exhausted time allowance asks no more", async () => {
    const budget: ChooseBudget = { chooseLeft: 10, chooseMsLeft: 15 };
    let asked = 0; let t = 0;
    const out = await fillAll([fieldRef("Hobby 1"), fieldRef("Hobby 2"), fieldRef("Hobby 3")], emptyBank(), "jobs.example", {
      contacts: { get: async () => ({ status: "missing" }), choose: async () => { asked++; return { status: "none" }; } },
      chooseBudget: budget, now: () => (t += 20),
    });
    expect(asked).toBe(1);
    expect(out.map(o => o.reason)).toEqual(["no_match", "not_run", "not_run"]);
  });

  test("after the first not_run answer choose is not called again, in this fill or the next", async () => {
    const budget: ChooseBudget = { chooseLeft: 8, chooseMsLeft: 1000 };
    let asked = 0;
    const contacts = { get: async () => ({ status: "missing" as const }), choose: async () => { asked++; return { status: "not_run" as const }; } };
    const one = await fillAll([fieldRef("Hobby 1"), fieldRef("Hobby 2")], emptyBank(), "jobs.example", { contacts, chooseBudget: budget });
    const two = await fillAll([fieldRef("Hobby 3")], emptyBank(), "jobs.example", { contacts, chooseBudget: budget });
    expect(asked).toBe(1);
    expect([...one, ...two].map(o => o.reason)).toEqual(["not_run", "not_run", "not_run"]);
  });

  test("without a budget a not_run answer also stops further asks in the same fill", async () => {
    let asked = 0;
    const out = await fillAll([fieldRef("Hobby 1"), fieldRef("Hobby 2")], emptyBank(), "jobs.example", {
      contacts: { get: async () => ({ status: "missing" }), choose: async () => { asked++; return { status: "not_run" }; } },
    });
    expect(asked).toBe(1);
    expect(out.map(o => o.reason)).toEqual(["not_run", "not_run"]);
  });

  test("calls counts contacts.get too", async () => {
    const calls: FillCalls = { get: 0, getMs: 0, choose: 0, chooseMs: 0 };
    let t = 0;
    const r = fieldRef("Email"); r.info.kind = "email"; r.info.autocomplete = "email";
    await fillAll([r], emptyBank(), "jobs.example", {
      contacts: { get: async () => ({ status: "value", text: "ada@example.com" }), choose: async () => ({ status: "empty" }) },
      calls, now: () => (t += 4),
    });
    expect(calls.get).toBe(1);
    expect(calls.getMs).toBe(4);
    expect(calls.choose).toBe(0);
  });
});

// --- tracker --------------------------------------------------------------------------------------

describe("tracker onCorrection", () => {
  test("fires once on a trusted edit over a filled field, and not otherwise", async () => {
    const p = Bun.spawn([process.execPath, "run", join(import.meta.dir, "fillhooks-tracker-run.ts")], { stdout: "pipe", stderr: "pipe" });
    const [text, err] = await Promise.all([new Response(p.stdout).text(), new Response(p.stderr).text()]);
    expect(await p.exited, err).toBe(0);
    const s = JSON.parse(text.trim().split("\n").pop() ?? "{}") as Record<string, number>;
    expect(s.afterPointer, "a click that changes nothing").toBe(0);
    expect(s.trustedEdit, "one correction for one element however many events").toBe(1);
    expect(s.trustedWho).toBe(1);
    expect(s.unwritten, "a field Fill never wrote").toBe(1);
    expect(s.untouchedHeld, "a filled field left as Fill wrote it").toBe(1);
    expect(s.untrustedEdit, "a page script's events").toBe(0);
    expect(s.afterForget, "Fill's record was cleared").toBe(0);
    expect(s.cleared, "emptying a filled field is a correction").toBe(1);
    expect(s.throwingStillSends, "a throwing callback leaves the capture alone").toBeGreaterThan(0);
  }, 20_000);
});
