import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { requireFrameReplies } from "./eval-runner";

// The eval runner scores the DOM after asking the page's frames to Fill (or Save). A frame that
// failed to answer must stop the run as a frame failure, never be scored as a Fill that wrote nothing.
const fan = (over: Record<string, unknown>) => ({ asked: 1, answered: [], failed: [], gone: [], transportFailed: [], replyFailed: [], busy: [], timedOut: [], ...over });
const ok = { frameId: 0, reply: { filled: 0 } };

describe("requireFrameReplies", () => {
  test("accepts a fan-out where every asked frame answered, even with nothing filled", () => {
    expect(() => requireFrameReplies(fan({ answered: [ok] }), "workday step 1 Fill")).not.toThrow();
    expect(() => requireFrameReplies(fan({ asked: 2, answered: [ok, { frameId: 3, reply: { filled: 4 } }], gone: [7] }), "x")).not.toThrow();
  });
  test("refuses a frame that returned an error to Fill", () => {
    expect(() => requireFrameReplies(fan({ answered: [], failed: [{ frameId: 0, error: "boom" }], replyFailed: [0] }), "workday step 1 Fill"))
      .toThrow(/^workday step 1 Fill: 1 frame\(s\) failed .*frame 0 failed: boom$/);
  });
  test("refuses a frame failure next to an answered frame", () => {
    expect(() => requireFrameReplies(fan({ asked: 2, answered: [ok], failed: [{ frameId: 5, error: "frame 5: no answer in 30 s" }], timedOut: [5] }), "greenhouse Fill"))
      .toThrow(/frame 5 failed/);
  });
  test("refuses a fan-out no frame answered", () => {
    expect(() => requireFrameReplies(fan({ asked: 0, gone: [0] }), "lever Fill")).toThrow(/no frame answered/);
  });
  test("refuses a malformed fan-out", () => {
    for (const bad of [null, undefined, 42, "x", {}, { answered: "no", failed: [] }]) {
      expect(() => requireFrameReplies(bad, "Fill")).toThrow(/not a frame fan-out/);
    }
  });
  test("bounds the error text it reports", () => {
    const failed = Array.from({ length: 50 }, (_, i) => ({ frameId: i, error: "x".repeat(5000) }));
    let msg = "";
    try { requireFrameReplies(fan({ asked: 50, failed }), "Fill"); } catch (e) { msg = (e as Error).message; }
    expect(msg.length).toBeGreaterThan(0);
    expect(msg.length).toBeLessThan(2000);
    expect(msg).toContain("50 frame(s) failed");
  });
});

describe("generic data-eval-widget hydrator contract", () => {
  test("eval-runner.ts has zero portal-specific hardcoded combobox IDs and zero innerHTML assignments", () => {
    const src = readFileSync(join(import.meta.dir, "eval-runner.ts"), "utf8");
    expect(src).toContain("data-eval-widget");
    expect(src).not.toContain("question_49918082008");
    expect(src).not.toContain("SELECT_IDS");
    expect(src).not.toMatch(/\.innerHTML\s*=/);
  });
});
