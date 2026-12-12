// Fill writes what the meaning phase cannot change before the phase ends (fillAll's early/hold), and the rest after it:
// one pass, one outcome array in the refs' order, one undo. awaitsMeaning (similar.ts) is the test both sides share.
import { afterAll, describe, expect, test } from "bun:test";
import type { FieldRef } from "../src/extract";
import { beginFill, clearMarks, fillAll, undoCount, undoFill } from "../src/fill";
import { createFillTelemetry } from "../src/fillreport";
import { ROUNDS_BUDGET_MS, createPausableClock, runRounds } from "../src/rounds";
import { awaitsMeaning, emptyReport, settleBySimilarity } from "../src/similar";
import { type Answer, type FieldInfo, type Match, emptyBank } from "../src/types";

class Ev { constructor(public type: string) {} }
class Doc {
  hidden = false;
  body = { append() {} };
  defaultView = { Event: Ev, InputEvent: Ev, HTMLInputElement: class {}, HTMLTextAreaElement: class {}, requestAnimationFrame: (cb: () => void) => { cb(); return 1; } };
}
/** A text box that tells the test when it is written. */
class Box {
  localName = "input"; type = "text"; isConnected = true; maxLength = -1;
  style: Record<string, string> = {}; attrs: Record<string, string> = {};
  ownerDocument = new Doc();
  private v = "";
  constructor(public name: string, private log: string[], public onWrite: () => void = () => undefined) {}
  get value(): string { return this.v; }
  set value(x: string) { this.v = x; this.log.push(this.name + "=" + x); this.onWrite(); }
  getAttribute(n: string): string | null { return this.attrs[n] ?? null; }
  setAttribute(n: string, v: string): void { this.attrs[n] = v; }
  removeAttribute(n: string): void { delete this.attrs[n]; }
  dispatchEvent(): boolean { return true; }
  closest(): null { return null; }
  focus(): void {}
  blur(): void {}
}
const info = (label: string): FieldInfo => ({ kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] });
const answer = (key: string, value: string): Answer => ({ key, labels: [], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false });
const match = (key: string, value = "ok"): Match => ({ answer: answer(key, value), via: "label", score: 0.9, value: [value], review: false });
const ref = (box: Box, label: string): FieldRef => ({ info: info(label), els: [box as unknown as HTMLElement], widget: "native", manual: "" });
const tick = (ms: number) => new Promise<void>(r => setTimeout(r, ms));

describe("fillAll: early fields first, a hold, then the rest", () => {
  afterAll(() => clearMarks({ querySelectorAll: () => [] } as unknown as ParentNode));

  // Refs are [late, early, early2] on purpose: the outcomes must come back in this order, not in the order they were written.
  function setup(log: string[]) {
    const late = ref(new Box("late", log), "Late");
    const early = ref(new Box("early", log), "Early");
    const early2 = ref(new Box("early2", log), "Early2");
    const refs = [late, early, early2];
    const matches = new Map(refs.map(r => [r, match("k" + r.info.label)] as const));
    return { refs, late, early, early2, matches, isEarly: (r: FieldRef) => r !== late };
  }

  test("early fields are written before the hold ends, the late one after it, and the outcomes are in the refs' order", async () => {
    const log: string[] = [];
    const s = setup(log);
    let release: () => void = () => undefined;
    const gate = new Promise<void>(r => { release = r; });
    const heldWith: number[] = [];
    const run = fillAll(s.refs, emptyBank(), "jobs.example", {
      matches: s.matches, early: s.isEarly, hold: async ({ filled }) => { heldWith.push(filled); log.push("hold"); await gate; log.push("released"); },
    });
    await tick(20);
    expect(log).toEqual(["early=ok", "early2=ok", "hold"]); // the late field has not been touched
    expect(heldWith).toEqual([2]);
    release();
    const out = await run;
    expect(log).toEqual(["early=ok", "early2=ok", "hold", "released", "late=ok"]);
    expect(out.map(o => [o.label, o.filled])).toEqual([["Late", true], ["Early", true], ["Early2", true]]);
  });

  test("the first write is reported from the early pass, before the hold ends", async () => {
    let t = 0;
    const tel = createFillTelemetry(() => t);
    const log: string[] = [];
    const s = setup(log);
    const out = await fillAll(s.refs, emptyBank(), "jobs.example", {
      matches: s.matches, early: s.isEarly, onWritten: tel.onWritten, onField: tel.onField,
      hold: async () => { t += 3000; },
    });
    expect(out.every(o => o.filled)).toBe(true);
    t += 1;
    expect(tel.toReport({ trigger: "fill", exit: "done", portal: "other", scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 }, personal: [] })!.ms?.firstWrite).toBe(0);
  });

  test("one Undo puts back both passes, and an early field a late write changed is still undone", async () => {
    const log: string[] = [];
    const s = setup(log);
    // The late write resets the first early field, as a country change resets its state list.
    let reset = false;
    (s.late.els[0] as unknown as Box).onWrite = () => { if (!reset) { reset = true; (s.early.els[0] as unknown as { value: string }).value = "reset"; } };
    beginFill();
    const out = await fillAll(s.refs, emptyBank(), "jobs.example", { matches: s.matches, early: s.isEarly, hold: async () => { await tick(5); } });
    expect(out.every(o => o.filled)).toBe(true);
    expect(undoCount()).toBe(3);
    const report = await undoFill();
    expect(report).toMatchObject({ restored: 3, edited: 0 });
    for (const r of s.refs) expect((r.els[0] as unknown as Box).value).toBe("");
  });

  test("a late field that left the page while the hold waited is reported detached, and the early ones stay written", async () => {
    const log: string[] = [];
    const s = setup(log);
    const out = await fillAll(s.refs, emptyBank(), "jobs.example", {
      matches: s.matches, early: s.isEarly, hold: async () => { (s.late.els[0] as unknown as Box).isConnected = false; },
    });
    expect(out.map(o => [o.filled, o.reason])).toEqual([[false, "detached"], [true, undefined], [true, undefined]]);
    expect(log).toEqual(["early=ok", "early2=ok"]);
  });

  test("a hold that throws is a hold that ended: the late field is still filled", async () => {
    const log: string[] = [];
    const s = setup(log);
    const out = await fillAll(s.refs, emptyBank(), "jobs.example", { matches: s.matches, early: s.isEarly, hold: async () => { throw new Error("boom"); } });
    expect(out.map(o => o.filled)).toEqual([true, true, true]);
    expect(log.at(-1)).toBe("late=ok");
  });

  test("nothing left for after the wait: no wait. Only one of the two options: the order is unchanged", async () => {
    const log: string[] = [];
    const s = setup(log);
    let held = 0;
    await fillAll(s.refs, emptyBank(), "jobs.example", { matches: s.matches, early: () => true, hold: async () => { held++; } });
    expect(held).toBe(0);
    const log2: string[] = [];
    const t = setup(log2);
    await fillAll(t.refs, emptyBank(), "jobs.example", { matches: t.matches, early: t.isEarly });
    await fillAll(t.refs, emptyBank(), "jobs.example", { matches: t.matches, hold: async () => { held++; } });
    expect(held).toBe(0);
    expect(log2.slice(0, 3)).toEqual(["late=ok", "early=ok", "early2=ok"]);
  });
});

describe("awaitsMeaning and the phase agree", () => {
  const f = (label: string, p: Partial<FieldInfo> = {}, manual = ""): { info: FieldInfo; manual: string } => ({ manual, info: { ...info(label), ...p } });
  const withAlt = (): Match => ({ ...match("a"), alternative: { answer: answer("b", "other"), value: ["other"], wording: "Another wording" } } as Match);

  test("a sure match waits for nothing; none, or one with an alternative, waits; a closed or barred field does not", () => {
    const sure = f("Notice period"), none = f("Favourite colour"), alt = f("Start date"), manual = f("Salary", {}, "x"), full = f("Pay", { value: ["1"] });
    const essay = f("Why do you want to work here?"), contact = f("Email address"), file = f("CV", { kind: "file" });
    const m = new Map<typeof sure, Match | null>([[sure, match("s")], [none, null], [alt, withAlt()], [manual, null], [full, null], [essay, null], [contact, null], [file, null]]);
    const ask = (r: typeof sure, overwrite = false) => awaitsMeaning(r, m, overwrite);
    expect([ask(sure), ask(none), ask(alt)]).toEqual([false, true, true]);
    expect([ask(manual), ask(full), ask(essay), ask(contact), ask(file)]).toEqual([false, false, false, false, false]);
    expect(ask(full, true)).toBe(true); // Fill will replace what is there
    expect(ask(f("Unseen"))).toBe(false); // not in the map: the phase never saw it
  });

  test("every field the phase changes is one awaitsMeaning said yes to beforehand", async () => {
    const bank = emptyBank();
    bank.answers["notice"] = { ...answer("notice", "30 days"), labels: ["Notice period"] };
    const fields = ["Notice period", "when can you start", "Favourite colour", "Why do you want to work here?", "Email address"].map(l => f(l));
    const sureMatch = match("notice", "30 days");
    const matches = new Map<(typeof fields)[number], Match | null>(fields.map((r, i) => [r, i === 0 ? sureMatch : null]));
    const before = new Map(matches);
    const yes = new Set(fields.filter(r => awaitsMeaning(r, matches, false)));
    const ask = async (req: { texts: string[]; split: number; private: boolean }) => ({
      available: true, split: req.split, private: req.private,
      pairs: Array.from({ length: req.split }, (_, a) => ({ a, b: req.split, cos: 0.99, tier: "likely" })),
    });
    await settleBySimilarity(fields, matches, ask as never, { bank, host: "jobs.example" }, emptyReport());
    const changed = fields.filter(r => matches.get(r) !== before.get(r));
    expect(changed.length).toBeGreaterThan(0); // the fake host did settle something, so this is not vacuous
    for (const r of changed) expect(yes.has(r)).toBe(true);
    expect(yes.has(fields[0]!)).toBe(false);
  });
});

describe("the meaning wait is off the rounds' clock", () => {
  test("a wait longer than the whole budget leaves rounds 2 and 3 alive; on the plain clock they would not start", async () => {
    for (const excluded of [true, false]) {
      let clock = 0;
      const c = createPausableClock(() => clock);
      const refs = [1, 2, 3].map(i => ({ id: i, els: [{ isConnected: true }] as unknown as Element[], info: { value: [] as string[] } }));
      let page: typeof refs = [refs[0]!];
      const rounds: number[] = [];
      await runRounds({
        scan: () => page.slice(),
        fill: async (todo, round) => {
          rounds.push(round);
          if (round === 1) {
            const wait = Promise.resolve().then(() => { clock += ROUNDS_BUDGET_MS * 2; });
            await (excluded ? c.excluding(wait) : wait);
          }
          page = [refs[round] ?? refs[2]!]; // what this round's fills made appear
          return todo.map(() => ({ filled: true }));
        },
        settle: async () => { clock += 250; },
        now: excluded ? c.now : () => clock,
      });
      expect(rounds).toEqual(excluded ? [1, 2, 3] : [1]);
    }
  });

  test("only the excluded wait is off: work around it is on, a rejected wait still ends its exclusion", async () => {
    let clock = 0;
    const c = createPausableClock(() => clock);
    clock += 100;
    await c.excluding(Promise.resolve().then(() => { clock += 400; }));
    clock += 50;
    expect(c.now()).toBe(150);
    await c.excluding(Promise.reject(new Error("x"))).catch(() => undefined);
    await expect(c.excluding(Promise.resolve(7))).resolves.toBe(7);
    expect(c.now()).toBe(150);
  });
});
