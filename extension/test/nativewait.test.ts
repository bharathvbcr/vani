// The time a Fill has left bounds each native wait it makes (nativewait.ts): the page's ask and the background's call. Fake timers
// stand in for a Mac app that has stopped answering; Date.now() advances with them.
import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { DEADLINE_REPLY, MAX_BUDGET_MS, askWithin, budgeted, budgetField, validBudget } from "../src/nativewait";
import { parseResumeGet, runResume } from "../src/resume";
import { parseCoverGet } from "../src/cover";
import { readChoice, readGet } from "../src/contacts";

beforeEach(() => { jest.useFakeTimers(); });
afterEach(() => { jest.useRealTimers(); });

/** Let promise continuations run, then move the clock and drain chained continuations. */
async function advance(ms: number): Promise<void> {
  for (let i = 0; i < 5; i++) await Promise.resolve();
  jest.advanceTimersByTime(ms);
  for (let i = 0; i < 32; i++) await Promise.resolve();
}
const never = (): Promise<unknown> => new Promise(() => undefined);
const settled = <T>(p: Promise<T>): { done: boolean; value?: T } => {
  const s: { done: boolean; value?: T } = { done: false };
  void p.then(v => { s.done = true; s.value = v; });
  return s;
};

describe("askWithin", () => {
  test("without a deadline it is the ask itself, with no budget", async () => {
    let seen: unknown[] = [];
    expect(await askWithin(undefined, async (...a) => { seen = a; return "reply"; })).toBe("reply");
    expect(seen).toEqual([]);
  });

  test("past the deadline nothing is asked", async () => {
    let asked = 0;
    for (const until of [Date.now(), Date.now() - 1, Date.now() - 60_000, Number.NaN]) {
      expect(await askWithin(until, async () => { asked++; return "reply"; })).toEqual(DEADLINE_REPLY);
    }
    expect(asked).toBe(0);
  });

  test("an ask that never answers is cut at the deadline, and was given the time left", async () => {
    const t0 = Date.now();
    let budget: number | undefined;
    const p = settled(askWithin(t0 + 4000, b => { budget = b; return never(); }));
    await advance(3999);
    expect(p.done).toBe(false);
    await advance(1);
    expect(p.done).toBe(true);
    expect(p.value).toEqual(DEADLINE_REPLY);
    expect(budget).toBe(4000);
    expect(Date.now() - t0).toBe(4000);
  });

  test("an answer in time is the answer, and the budget is never above the cap", async () => {
    let budget = 0;
    expect(await askWithin(Date.now() + 10 * MAX_BUDGET_MS, async b => { budget = b ?? -1; return { found: false }; })).toEqual({ found: false });
    expect(budget).toBe(MAX_BUDGET_MS);
  });

  test("a failure of the ask is the caller's, before or after the cut, and a late one is not an unhandled rejection", async () => {
    await expect(askWithin(Date.now() + 1000, async () => { throw new Error("no worker"); })).rejects.toThrow("no worker");
    let fail: (e: Error) => void = () => undefined;
    const p = settled(askWithin(Date.now() + 1000, () => new Promise((_, rej) => { fail = rej; })));
    await advance(1000);
    expect(p.value).toEqual(DEADLINE_REPLY);
    fail(new Error("late"));
    await advance(0);
  });
});

describe("budgeted", () => {
  const slow = (answer: unknown, ms: number) => (_msg: object, own: number) => new Promise<unknown>(res => { setTimeout(() => res(answer), Math.min(ms, own)); });

  test("without a budget it is the transport call itself", () => {
    const native = async () => 1;
    expect(budgeted(native, undefined)).toBe(native);
  });

  test("each call waits min(its own limit, what is left); a call that outlives it is cut, and the next does not start", async () => {
    const t0 = Date.now();
    const calls: number[] = [];
    const native = (_m: object, ms: number): Promise<unknown> => { calls.push(ms); return never(); };
    const call = budgeted(native, 3000);
    const a = settled(call({ op: "get" }, 10_000));
    await advance(3000);
    expect(a.value).toEqual(DEADLINE_REPLY);
    expect(Date.now() - t0).toBe(3000);
    expect(await call({ op: "get" }, 10_000)).toEqual(DEADLINE_REPLY);
    expect(calls, "the second call was never made").toEqual([3000]);
  });

  test("a transport whose own limit (the budget) fires before the cut is still the cut, not its timeout's reply", async () => {
    // The port's retry of a failed connect re-reads Date.now() and can arm its timer 1 ms short of the budget's, so its "timed
    // out" (native()'s unreachable reply) settles at the moment of the cut, before the cut's own timer has run. That race
    // decided resumeGet's reply in fillbudget-bg.test.ts on about half of solo runs. Here it is made to happen every time: the
    // transport's timer is armed 1 ms short and, as a real clock does, the clock it settles on already reads the cut.
    const unreachable = { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
    const t0 = Date.now();
    const call = budgeted((_m, ms) => new Promise(res => { setTimeout(() => { jest.setSystemTime(t0 + 200); res(unreachable); }, ms - 1); }), 200);
    const a = settled(call({ op: "resumeGet" }, 10_000));
    await advance(199);
    expect(a.done, "settled on the transport's timer, before the cut's").toBe(true);
    expect(a.value).toEqual(DEADLINE_REPLY);
  });

  test("an error reply inside the budget is still that reply", async () => {
    const unreachable = { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
    expect(await budgeted(async () => unreachable, 200)({ op: "resumeGet" }, 10_000)).toEqual(unreachable);
  });

  test("a call whose own limit is shorter keeps it", async () => {
    const calls: number[] = [];
    const call = budgeted(async (_m, ms) => { calls.push(ms); return "ok"; }, 12_000);
    await call({}, 8000);
    expect(calls).toEqual([8000]);
  });

  test("the legacy-key second fetch gets only what the first left, and none once nothing is", async () => {
    const t0 = Date.now();
    const seen: number[] = [];
    const native = (): Promise<unknown> => new Promise(res => { setTimeout(() => res({ found: false }), seen.length === 1 ? 9900 : 40); });
    const call = budgeted((_m, ms) => { seen.push(ms); return native(); }, 10_000);
    const url = "https://utaustin.wd1.myworkdayjobs.com/en-US/UTstaff/job/AUSTIN%2C-TX/FDE_R_1/apply/applyManually";
    const p = settled(runResume({ type: "resumeGet", url }, op => call(op, 10_000)));
    await advance(9900);
    await advance(40);
    expect(seen, "the second fetch was made with the 100 ms that were left").toEqual([10_000, 100]);
    expect(p.value).toMatchObject({ found: false });
    expect(Date.now() - t0).toBeLessThanOrEqual(10_000);

    const late = budgeted(slow({ found: false }, 10_000), 10_000);
    const calls: object[] = [];
    const q = settled(runResume({ type: "resumeGet", url }, op => { calls.push(op); return late(op, 10_000); }));
    await advance(10_000);
    expect(q.value).toEqual(DEADLINE_REPLY);
    expect(calls, "the first fetch was cut, so there is no second").toHaveLength(1);
  });
});

describe("a cut wait reads as the reasons these calls already have", () => {
  test("resume: resume_unavailable, the reason an unreachable app gives", () => {
    expect(parseResumeGet(DEADLINE_REPLY)).toMatchObject({ ok: false, reason: "resume_unavailable" });
    expect(parseResumeGet({ error: "the Vani Apply Mac app isn't reachable", code: "unreachable" })).toMatchObject({ ok: false, reason: "resume_unavailable" });
  });
  test("cover: cover_unavailable", () => {
    expect(parseCoverGet(DEADLINE_REPLY)).toMatchObject({ ok: false, reason: "cover_unavailable" });
  });
  test("contacts: not_run, and never the absent flag that makes it a no_match", () => {
    expect(readGet(DEADLINE_REPLY)).toMatchObject({ status: "not_run" });
    expect(readGet(DEADLINE_REPLY)).not.toHaveProperty("absent");
    expect(readChoice(DEADLINE_REPLY)).toMatchObject({ status: "not_run" });
    expect(readChoice(DEADLINE_REPLY)).not.toHaveProperty("absent");
  });
});

describe("the whole of a Fill's native waits", () => {
  /** What a Workday Fill does with a Mac app that has stopped answering: the Resume/CV field's fetch (with its legacy-key second
   *  fetch), a cover letter, the contacts of three fields, and a choose. Each is one wait after another, as fields are filled. */
  async function fill(hard: number | undefined): Promise<{ elapsed: number; made: number; lastStart: number }> {
    const t0 = Date.now();
    let made = 0;
    let lastStart = 0;
    const native = (_m: object, ms: number): Promise<unknown> => {
      made++;
      lastStart = Date.now() - t0;
      return new Promise(res => setTimeout(() => res({ error: "x", code: "unreachable" }), ms));
    };
    const url = "https://utaustin.wd1.myworkdayjobs.com/en-US/UTstaff/job/AUSTIN%2C-TX/FDE_R_1/apply/applyManually";
    const bg = (own: number, budget: number | undefined) => budgeted(native, budget)({ op: "x" }, own);
    // The page's side: the ask, whose budget the background gets.
    const ask = (own: number): Promise<unknown> => askWithin(hard, budget => bg(own, budget));
    const resume = () => askWithin(hard, budget => runResume({ type: "resumeGet", url }, op => budgeted(native, budget)(op, 10_000)));
    const run = (async () => {
      await resume();
      await ask(10_000); // cover
      for (let i = 0; i < 3; i++) await ask(8000); // contacts get
      await ask(45_000); // choose
    })();
    const done = settled(run);
    for (let i = 0; i < 400 && !done.done; i++) await advance(250);
    return { elapsed: Date.now() - t0, made, lastStart };
  }

  test("ends by the hard deadline, and no call starts after it", async () => {
    const hard = Date.now() + 15_000;
    const r = await fill(hard);
    expect(r.elapsed).toBeLessThanOrEqual(15_000);
    expect(r.lastStart).toBeLessThan(15_000);
  });

  test("the same waits with no deadline (a call outside a Fill) run to their own limits", async () => {
    const r = await fill(undefined);
    expect(r.elapsed).toBeGreaterThan(15_000);
  });

  test("a Fill with time to spare is not shortened: each wait is its own", async () => {
    const hard = Date.now() + 15_000;
    let answered = 0;
    const call = budgeted(async () => { answered++; return { found: false }; }, 15_000);
    for (let i = 0; i < 5; i++) expect(await askWithin(hard, () => call({}, 10_000))).toEqual({ found: false });
    expect(answered).toBe(5);
  });
});

describe("the budget field", () => {
  test("only a finite number above zero and at most a minute is a budget", () => {
    for (const ok of [1, 200, 14_999.5, MAX_BUDGET_MS]) expect(validBudget(ok), String(ok)).toBe(true);
    for (const bad of [0, -1, MAX_BUDGET_MS + 1, Infinity, -Infinity, NaN, "200", null, undefined, {}, [], true]) expect(validBudget(bad), String(bad)).toBe(false);
  });
  test("a call outside a Fill adds nothing to its message", () => {
    expect(budgetField(undefined)).toEqual({});
    expect(budgetField(250)).toEqual({ budgetMs: 250 });
  });
});
