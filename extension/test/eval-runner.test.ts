import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { AutofillRequest } from "../src/autofilljob";
import {
  WIDGET_SHIM_JS,
  mergeAutofillResult,
  parseAutofillResult,
  parseTurnMs,
  requireFrameReplies,
  requireSimilarCallsOk,
  resolveReviewOutcome,
  reviewDeadlines,
} from "./eval-runner";
import { FDocument, FElement, FEvent, FInput, installGlobals, restoreGlobals } from "./wddom";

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

describe("requireSimilarCallsOk", () => {
  test("accepts empty call list or calls with 2xx status and available: true", () => {
    expect(() => requireSimilarCallsOk([], "workday step 1 Stage 2 Fill")).not.toThrow();
    expect(() => requireSimilarCallsOk([
      { startedAt: 1, resolvedAt: 2, texts: 4, split: 2, status: 200, available: true },
    ], "workday step 1 Stage 2 Fill")).not.toThrow();
  });

  test("fails Stage 2 when /similar returns a non-2xx HTTP status", () => {
    expect(() => requireSimilarCallsOk([
      { startedAt: 1, resolvedAt: 2, texts: 4, split: 2, status: 502, available: false, reason: "HTTP 502 (bad_gateway: live similar server unreachable)" },
    ], "workday step 1 Stage 2 Fill")).toThrow(/workday step 1 Stage 2 Fill: 1 \/similar call\(s\) failed: call 0: HTTP 502, available=false/);
  });

  test("fails Stage 2 when /similar returns 200 with available: false", () => {
    expect(() => requireSimilarCallsOk([
      { startedAt: 1, resolvedAt: 2, texts: 4, split: 2, status: 200, available: false, reason: "model unavailable" },
    ], "ashby step 2 Stage 2 Fill")).toThrow(/HTTP 200, available=false \(model unavailable\)/);
  });

  test("rejects malformed call lists", () => {
    expect(() => requireSimilarCallsOk(null, "Stage 2 Fill")).toThrow(/similar\.calls is not an array/);
    expect(() => requireSimilarCallsOk([null], "Stage 2 Fill")).toThrow(/malformed record/);
  });
});

describe("resolveReviewOutcome", () => {
  const sampleReq = { v: 1, job: { company: "Acme", title: "SWE", description: "", url: "https://example.com" }, fields: [], bank: [] } as unknown as AutofillRequest;

  test("returns the captured request and parsed result when /autofill succeeded", () => {
    expect(resolveReviewOutcome({
      calls: 1,
      lastRequest: sampleReq,
      lastStatus: 200,
      lastError: null,
      lastReply: {
        fields: [{ id: "a2", action: "set", text: "Two weeks", from: ["earliest start date"], basis: "bank", confidence: "high", reason: "from bank" }],
        kept: 2,
        rejected: [{ id: "a9", why: "fabricated" }],
        withheld: 3,
      },
    })).toEqual({
      request: sampleReq,
      result: {
        fields: [{ id: "a2", action: "set", text: "Two weeks", from: ["earliest start date"], basis: "bank", confidence: "high", reason: "from bank" }],
        kept: 2,
        rejected: [{ id: "a9", why: "fabricated" }],
        withheld: 3,
      },
    });
  });

  test("propagates /autofill HTTP errors from lastError into requestError", () => {
    expect(resolveReviewOutcome({
      calls: 1,
      lastRequest: sampleReq,
      lastStatus: 500,
      lastError: "HTTP 500 (internal_error): parse replay fields: invalid character",
      lastReply: { error: "parse replay fields: invalid character", code: "internal_error", status: 500 },
    })).toEqual({
      request: null,
      requestError: "HTTP 500 (internal_error): parse replay fields: invalid character",
    });
  });

  test("propagates non-2xx lastStatus into requestError even if lastError is unset", () => {
    expect(resolveReviewOutcome({
      calls: 1,
      lastRequest: sampleReq,
      lastStatus: 404,
      lastError: null,
      lastReply: { error: "no recorded rework reply", code: "bad_request" },
    })).toEqual({
      request: null,
      requestError: "HTTP 404 (bad_request): no recorded rework reply",
    });
  });

  test("returns default requestError when Review built no request", () => {
    expect(resolveReviewOutcome({
      calls: 0,
      lastRequest: null,
      lastStatus: null,
      lastError: null,
      lastReply: null,
    })).toEqual({
      request: null,
      requestError: "Review built no request for this page",
    });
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

describe("live rework turn budget", () => {
  test("replay keeps the default /autofill post deadline and Review wait", () => {
    expect(reviewDeadlines(undefined)).toEqual({ postMs: undefined, waitMs: 25_000 });
  });

  test("a live turn stretches both deadlines past the turn", () => {
    const d = reviewDeadlines(150_000);
    expect(d.postMs).toBeGreaterThan(150_000);
    expect(d.waitMs).toBeGreaterThan(d.postMs ?? 0);
  });

  test("a short live turn never shortens the defaults", () => {
    const d = reviewDeadlines(1_000);
    expect(d.waitMs).toBeGreaterThanOrEqual(25_000);
    expect(d.postMs).toBeGreaterThanOrEqual(60_000);
  });

  test("--rework-turn-ms takes whole positive milliseconds only", () => {
    expect(parseTurnMs(undefined)).toBeUndefined();
    expect(parseTurnMs("150000")).toBe(150_000);
    for (const bad of ["", "0", "-5", "1.5", "2junk", "600001"]) {
      expect(() => parseTurnMs(bad)).toThrow();
    }
  });
});

describe("dropzone hydrator: Delete clears the attachment", () => {
  beforeAll(() => installGlobals());
  afterAll(() => restoreGlobals());

  test("a Workday-style Delete clears the input's and its parent's markers, so a probe no longer reads the file", async () => {
    const doc = new FDocument();
    const group = doc.el("div", { role: "group" });
    const upload = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
    const input = doc.el("input", { type: "file", "data-eval-widget": JSON.stringify({ kind: "dropzone", previewMode: "workday", clearInput: true }) }) as FInput;
    upload.append(input);
    const items = doc.el("div", { "data-automation-id": "file-upload-items" });
    group.append(upload, items);
    doc.body.append(group);
    // The shim builds its preview with document.createElement; the fake document's builder is el().
    Object.defineProperty(doc, "createElement", { configurable: true, value: (tag: string) => doc.el(tag, {}) });
    const proto = FElement.prototype as unknown as Record<string, unknown>;
    const hadAppendChild = Object.prototype.hasOwnProperty.call(proto, "appendChild");
    if (!hadAppendChild) proto.appendChild = function (this: FElement, c: FElement) { this.append(c); return c; };
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    g.document = doc;
    try {
      new Function(WIDGET_SHIM_JS)();
      Object.defineProperty(input, "files", { configurable: true, value: [{ name: "resume-sample.pdf" }] });
      input.dispatchEvent(new FEvent("change", { bubbles: true }));
      await new Promise(r => setTimeout(r, 80));
      expect(input.getAttribute("data-eval-uploaded-file")).toBe("resume-sample.pdf");
      expect(upload.getAttribute("data-eval-uploaded-file")).toBe("resume-sample.pdf");
      const del = items.querySelector('[data-automation-id="delete-file"]');
      expect(del).not.toBeNull();
      del!.dispatchEvent(new FEvent("click", { bubbles: true }));
      expect(items.querySelector('[data-automation-id="file-upload-item"]')).toBeNull();
      expect(input.getAttribute("data-eval-uploaded-file")).toBeNull();
      expect(upload.getAttribute("data-eval-uploaded-file")).toBeNull();
      expect(input.value).toBe("");
    } finally {
      g.document = prevDoc;
      if (!hadAppendChild) delete proto.appendChild;
    }
  });
});

describe("parseAutofillResult and mergeAutofillResult", () => {
  test("normalizes Go autofill.Result JSON including nil fields and omitted counts", () => {
    expect(parseAutofillResult({ fields: null, kept: 3 })).toEqual({ fields: [], kept: 3 });
    expect(parseAutofillResult({ fields: [{ id: "a0", action: "flag", reason: "ambiguous" }], kept: 1, withheld: 2 })).toEqual({
      fields: [{ id: "a0", action: "flag", reason: "ambiguous" }],
      kept: 1,
      withheld: 2,
    });
    expect(parseAutofillResult(null)).toBeUndefined();
    expect(parseAutofillResult("not-an-object")).toBeUndefined();
    expect(parseAutofillResult({ fields: "bad" })).toBeUndefined();
  });

  test("merges multi-step autofill results with s<step>_ ID prefixes and sums kept and withheld", () => {
    const step1 = {
      fields: [
        { id: "a0", action: "set", text: "Go", from: ["lang"], basis: "bank", confidence: "high" },
        { id: "a1", action: "flag", reason: "needs review" },
      ],
      kept: 2,
      rejected: [{ id: "a2", why: "invalid option" }],
      withheld: 3,
    };
    const step2 = {
      fields: [
        { id: "a0", action: "set", from: ["work authorization"], basis: "bank", value_withheld: true },
      ],
      kept: 4,
      rejected: [{ id: "a5", why: "unknown field" }],
      withheld: 2,
    };

    const afterStep1 = mergeAutofillResult(null, step1, "s1_");
    const merged = mergeAutofillResult(afterStep1, step2, "s2_");

    expect(merged).toEqual({
      fields: [
        { id: "s1_a0", action: "set", text: "Go", from: ["lang"], basis: "bank", confidence: "high" },
        { id: "s1_a1", action: "flag", reason: "needs review" },
        { id: "s2_a0", action: "set", from: ["work authorization"], basis: "bank", value_withheld: true },
      ],
      kept: 6,
      rejected: [
        { id: "s1_a2", why: "invalid option" },
        { id: "s2_a5", why: "unknown field" },
      ],
      withheld: 5,
    });
    // Inputs are not mutated.
    expect(step1.fields[0]!.id).toBe("a0");
    expect(step1.rejected[0]!.id).toBe("a2");
    expect(step2.fields[0]!.id).toBe("a0");
  });

  test("preserves unprefixed IDs for single-step portals and omits empty rejected/withheld", () => {
    const single = mergeAutofillResult(null, { fields: [{ id: "a3", action: "set", text: "Yes" }], kept: 1 }, "");
    expect(single).toEqual({ fields: [{ id: "a3", action: "set", text: "Yes" }], kept: 1 });
    expect("rejected" in single).toBe(false);
    expect("withheld" in single).toBe(false);
  });
});
