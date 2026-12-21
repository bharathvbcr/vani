// The meaning check's native timing (simcache.ts): what the background reads off a similar reply, how it keeps the calls
// of each frame, and how they join the fill report (ms.similar) without the page naming them.
import { describe, expect, test } from "bun:test";
import { MAX_REPORT_BYTES, MAX_REPORT_BYTES_V1, MAX_SIMILAR_CALLS, type FillReport, validateFillReport } from "../src/fillreportwire";
import { SIMILAR_TIMING_SLACK_MS, createSimilarTimings, splitSimilarTiming, withSimilarCalls } from "../src/simcache";

const base: FillReport = {
  v: 1, trigger: "fill", exit: "done", portal: "other",
  scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 }, filled: 2, rowsDropped: 0,
  rows: [{ reason: "no_match", kind: "text", widget: "native", cls: "standard", label: "Pronouns", name: "pn", automationId: "", autocomplete: "", required: false, options: 0 }],
  ms: { total: 4000, firstWrite: 900, bank: 100, scan: 20, meaning: 2100, contacts: 0, choose: 0, rounds: [{ fill: 800, settle: 100 }] },
  calls: { contacts: 0, choose: 0, similar: 2 },
};

describe("splitSimilarTiming", () => {
  const reply = { available: true, split: 1, private: false, pairs: [] };
  test("a well-formed timing is read and always taken off the reply", () => {
    for (const timing of [
      { ms: 960, via: "oneshot" }, { ms: 95, via: "resident", warm: true }, { ms: 1010, via: "resident", warm: false },
      { ms: 1890, via: "fallback" }, { ms: 0, via: "oneshot" },
    ]) {
      const raw = { ...reply, timing };
      const got = splitSimilarTiming(raw);
      expect(got.timing).toEqual(timing as never);
      expect(got.reply).toEqual(reply);
      expect("timing" in raw).toBe(true); // the input is not changed
    }
  });
  test("anything else is no timing, and the key still goes", () => {
    for (const timing of [
      null, 7, "960", [], {}, { ms: -1, via: "oneshot" }, { ms: 1.5, via: "oneshot" }, { ms: "9", via: "oneshot" },
      { ms: 600_001, via: "oneshot" }, { ms: 9, via: "cache" }, { ms: 9, via: "warp" }, { ms: 9 },
      { ms: 9, via: "resident" }, { ms: 9, via: "resident", warm: "yes" }, { ms: 9, via: "oneshot", warm: true },
      { ms: 9, via: "fallback", warm: false }, { ms: 9, via: "oneshot", extra: 1 },
    ]) {
      const got = splitSimilarTiming({ ...reply, timing });
      expect(got.timing).toBeNull();
      expect(got.reply).toEqual(reply);
    }
  });
  test("a reply without timing, or not an object, passes through", () => {
    expect(splitSimilarTiming(reply)).toEqual({ reply, timing: null });
    for (const x of [null, undefined, "x", 3, [1]]) expect(splitSimilarTiming(x)).toEqual({ reply: x, timing: null });
    const err = { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
    expect(splitSimilarTiming(err)).toEqual({ reply: err, timing: null });
  });
});

describe("createSimilarTimings", () => {
  function clock(t0 = 1_000_000) { let t = t0; return { now: () => t, at: (x: number) => { t = x; }, add: (d: number) => { t += d; } }; }

  test("each call is kept by frame with its wall time and what answered it", () => {
    const c = clock();
    const s = createSimilarTimings(c.now);
    const a = s.start("3:0"); c.add(1480); a({ ms: 960, via: "oneshot" });
    const b = s.start("3:0"); c.add(3); b("cache");
    const d = s.start("3:0"); c.add(240); d({ ms: 95, via: "resident", warm: true });
    const e = s.start("3:0"); c.add(12); e(null);
    const other = s.start("3:2"); c.add(5); other({ ms: 1, via: "oneshot" });
    expect(s.take("3:0", 10_000)).toEqual([
      { via: "oneshot", wall: 1480, native: 960 },
      { via: "cache", wall: 3 },
      { via: "resident", wall: 240, native: 95, warm: true },
      { via: "untimed", wall: 12 },
    ]);
    expect(s.take("3:0", 10_000)).toEqual([]); // taken once
    expect(s.take("3:2", 10_000)).toEqual([{ via: "oneshot", wall: 5, native: 1 }]);
  });

  test("calls that began before the fill (its total plus the slack) are not the fill's, and are dropped", () => {
    const c = clock();
    const s = createSimilarTimings(c.now);
    s.start("1:0")("cache");                       // long before
    c.add(60_000);
    const inWindow = s.start("1:0"); c.add(10); inWindow("cache");
    c.add(4000);
    expect(s.take("1:0", 4000 + 10)).toEqual([{ via: "cache", wall: 10 }]);
    // Just inside the slack is kept; just outside is not.
    const k = clock(); const s2 = createSimilarTimings(k.now);
    s2.start("1:0")("cache"); k.add(100 + SIMILAR_TIMING_SLACK_MS);
    expect(s2.take("1:0", 100)).toHaveLength(1);
    s2.start("1:0")("cache"); k.add(101 + SIMILAR_TIMING_SLACK_MS);
    expect(s2.take("1:0", 100)).toHaveLength(0);
  });

  test("a call still running at the report is reported as pending and never lands in a later report", () => {
    const c = clock();
    const s = createSimilarTimings(c.now);
    const late = s.start("2:0");
    c.add(4100);
    expect(s.take("2:0", 5000)).toEqual([{ via: "pending", wall: 4100 }]);
    c.add(500); late({ ms: 4500, via: "oneshot" });
    expect(s.take("2:0", 60_000)).toEqual([]);
  });

  test("bounded: at most MAX_SIMILAR_CALLS in a report, a bounded list per frame, a bounded number of frames, old ones pruned", () => {
    const c = clock();
    const s = createSimilarTimings(c.now);
    for (let i = 0; i < 100; i++) { const f = s.start("9:0"); c.add(1); f("cache"); }
    const got = s.take("9:0", 60_000);
    expect(got.length).toBe(MAX_SIMILAR_CALLS);
    for (let i = 0; i < 200; i++) s.start(`f${i}:0`)("cache");
    expect(s.frames()).toBeLessThanOrEqual(64);
    expect(s.take("f0:0", 60_000)).toEqual([]);  // the least recent frame went first
    expect(s.take("f199:0", 60_000)).toHaveLength(1);
    s.start("old:0")("cache");
    c.add(16 * 60_000);
    s.start("new:0")("cache");
    expect(s.take("old:0", 60 * 60_000)).toEqual([]);
  });
});

describe("withSimilarCalls", () => {
  const calls = [{ via: "oneshot" as const, wall: 1480, native: 960 }, { via: "cache" as const, wall: 3 }];

  test("the background's calls join a fill report with timing, and the result is a valid report", () => {
    const r = withSimilarCalls(base, calls);
    expect(r.ms?.similar).toEqual(calls);
    expect(validateFillReport(r)).toEqual(r);
    expect(base.ms?.similar).toBeUndefined(); // the input is not changed
  });

  test("whatever the page put in ms.similar is dropped, on every trigger", () => {
    const forged = { ...base, ms: { ...base.ms!, similar: [{ via: "resident" as const, wall: 1, native: 1, warm: true }] } };
    expect(withSimilarCalls(forged, []).ms?.similar).toBeUndefined();
    expect(withSimilarCalls(forged, calls).ms?.similar).toEqual(calls);
    const step = { ...forged, trigger: "step" as const };
    expect(withSimilarCalls(step, calls).ms?.similar).toBeUndefined();
  });

  test("no calls, no ms block, or not a fill: nothing is attached", () => {
    expect(withSimilarCalls(base, []).ms?.similar).toBeUndefined();
    const { ms: _ms, ...noMs } = base;
    expect(withSimilarCalls(noMs, calls).ms).toBeUndefined();
    expect(withSimilarCalls({ ...base, trigger: "submit" }, calls).ms?.similar).toBeUndefined();
  });

  test("a report the calls would push past the wire's size keeps its rows: the calls are cut, then dropped", () => {
    // Rows of the longest label and ids the wire keeps, the last row's id cut until the report sits just under the cap.
    const bytes = (r: FillReport): number => new TextEncoder().encode(JSON.stringify(r)).length;
    const row = (i: number, id: number) => ({ ...base.rows[0]!, label: `Question ${i} `.padEnd(150, "w"), name: `q${i}`.padEnd(80, "n"), automationId: "a".repeat(id) });
    let id = 80;
    let big: FillReport = { ...base, rows: Array.from({ length: 80 }, (_, i) => row(i, id)) };
    while (bytes(big) > MAX_REPORT_BYTES_V1 - 40 && id > 0) { id--; big = { ...big, rows: Array.from({ length: 80 }, (_, i) => row(i, id)) }; }
    for (let last = id; bytes(big) < MAX_REPORT_BYTES_V1 - 40 && last < 80; last++) big = { ...big, rows: [...big.rows.slice(0, -1), row(79, last + 1)] };
    expect(bytes(big)).toBeGreaterThan(MAX_REPORT_BYTES_V1 - 200);
    expect(validateFillReport(big)).toEqual(big);
    const many = Array.from({ length: MAX_SIMILAR_CALLS }, (_, i) => ({ via: "oneshot" as const, wall: 1000 + i, native: 900 + i }));
    const r = withSimilarCalls(big, many);
    expect(r.rows).toEqual(big.rows);
    expect(new TextEncoder().encode(JSON.stringify(r)).length).toBeLessThanOrEqual(MAX_REPORT_BYTES_V1);
    expect(validateFillReport(r)).toEqual(r);
    expect((r.ms?.similar ?? []).length).toBeLessThan(MAX_SIMILAR_CALLS);
    expect(MAX_REPORT_BYTES).toBe(64 * 1024);
  });
});
