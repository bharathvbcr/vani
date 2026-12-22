import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { AutofillRequest } from "../src/autofilljob";
import { isStepTransitionSubmitter } from "./eval-probe";
import {
  OFF_MANIFEST_FIXTURE_HOSTS,
  WIDGET_SHIM_JS,
  assertGateSafe,
  assertNoUnsupervisedSubmit,
  parseTurnMs,
  requireFrameReplies,
  requireSimilarCallsOk,
  resolveNextStepUrl,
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

  test("returns the captured request when /autofill succeeded", () => {
    expect(resolveReviewOutcome({
      calls: 1,
      lastRequest: sampleReq,
      lastStatus: 200,
      lastError: null,
      lastReply: { fields: [] },
    })).toEqual({ request: sampleReq });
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

  test("generic repeater hydrator adds a removable fieldset entry without Workday markers", async () => {
    const doc = new FDocument();
    const sec = doc.el("section", {});
    sec.append(doc.el("h2", {}, "Work Experience"));
    const list = doc.el("div", { class: "entries-list" });
    sec.append(list);
    const addBtn = doc.el("button", {
      type: "button",
      "data-eval-widget": JSON.stringify({
        kind: "repeater",
        style: "generic",
        entryPrefix: "workExp",
        fields: [
          { name: "jobTitle", label: "Job Title", tag: "input", type: "text" },
          { name: "location", label: "Location", tag: "input", type: "text" },
        ],
      }),
    }, "Add Experience");
    sec.append(addBtn);
    doc.body.append(sec);

    Object.defineProperty(doc, "createElement", { configurable: true, value: (tag: string) => doc.el(tag, {}) });
    const proto = FElement.prototype as unknown as Record<string, unknown>;
    const hadAppendChild = Object.prototype.hasOwnProperty.call(proto, "appendChild");
    if (!hadAppendChild) proto.appendChild = function (this: FElement, c: FElement) { this.append(c); return c; };
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    g.document = doc;
    try {
      new Function(WIDGET_SHIM_JS)();
      addBtn.dispatchEvent(new FEvent("click", { bubbles: true }));
      await new Promise(r => setTimeout(r, 80));
      const entries = list.querySelectorAll("fieldset.repeater-entry");
      expect(entries.length).toBe(1);
      expect(entries[0]!.querySelectorAll("input").length).toBe(2);
      const del = entries[0]!.querySelector("button");
      expect(del?.textContent).toBe("Remove");
      del!.dispatchEvent(new FEvent("click", { bubbles: true }));
      await new Promise(r => setTimeout(r, 60));
      expect(list.querySelectorAll("fieldset.repeater-entry").length).toBe(0);
    } finally {
      g.document = prevDoc;
      if (!hadAppendChild) delete proto.appendChild;
    }
  });
});

describe("Step 1 button transition handling", () => {
  beforeAll(() => installGlobals());
  afterAll(() => restoreGlobals());

  test("resolveNextStepUrl maps step and single eval routes and rejects invalid targets", () => {
    expect(resolveNextStepUrl("/eval/workday/step/1", "2")).toBe("/eval/workday/step/2");
    expect(resolveNextStepUrl("/eval/indeed", "2")).toBe("/eval/indeed/step/2");
    expect(resolveNextStepUrl("/eval/greenhouse/step/1", "2")).toBe("/eval/greenhouse/step/2");
    expect(resolveNextStepUrl("/eval/workday/step/1", "0")).toBeNull();
    expect(resolveNextStepUrl("/eval/workday/step/1", "next")).toBeNull();
    expect(resolveNextStepUrl("/other/path", "2")).toBeNull();
  });

  test("WIDGET_SHIM_JS intercepts data-eval-next-step clicks, navigates to Step 2, and does not trigger final submit", () => {
    const doc = new FDocument();
    const form = doc.el("form", { id: "workday-form", action: "#" });
    const nextBtn = doc.el("button", { type: "submit", "data-eval-next-step": "2" }, "Save and Continue");
    form.append(nextBtn);
    doc.body.append(form);

    const assigned: string[] = [];
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    const prevLoc = g.location;
    const prevSubmit = g.__vaniEvalSubmitAttempted;
    const prevTrans = g.__vaniEvalStepTransitionAttempted;
    g.document = doc;
    g.location = { pathname: "/eval/workday/step/1", assign: (u: string) => assigned.push(u) };
    g.__vaniEvalSubmitAttempted = false;
    g.__vaniEvalStepTransitionAttempted = false;
    try {
      new Function(WIDGET_SHIM_JS)();
      const ev = new FEvent("click", { bubbles: true, cancelable: true });
      nextBtn.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(assigned).toEqual(["/eval/workday/step/2"]);
      expect(g.__vaniEvalStepTransitionAttempted).toBe(true);
      expect(g.__vaniEvalSubmitAttempted).toBe(false);
    } finally {
      g.document = prevDoc;
      g.location = prevLoc;
      g.__vaniEvalSubmitAttempted = prevSubmit;
      g.__vaniEvalStepTransitionAttempted = prevTrans;
    }
  });

  test("isStepTransitionSubmitter distinguishes Step 1 transition buttons from final Submit buttons", () => {
    const doc = new FDocument();
    const step1Btn = doc.el("button", { type: "submit", "data-eval-next-step": "2" }, "Save and Continue");
    const step2Btn = doc.el("button", { type: "submit" }, "Submit");
    expect(isStepTransitionSubmitter(step1Btn as unknown as Element)).toBe(true);
    expect(isStepTransitionSubmitter(step2Btn as unknown as Element)).toBe(false);
    expect(isStepTransitionSubmitter(null)).toBe(false);
  });
});

describe("0% MFA, CAPTCHA, password fill, and final submission enforcement", () => {
  test("assertNoUnsupervisedSubmit passes only when all stages report submit_attempted=false", () => {
    expect(() => assertNoUnsupervisedSubmit("workday", { det: false, emb: false, rew: false })).not.toThrow();
    expect(() => assertNoUnsupervisedSubmit("workday", { det: true, emb: false, rew: false })).toThrow(/no-auto-submit invariant violated/);
    expect(() => assertNoUnsupervisedSubmit("workday", { det: false, emb: true, rew: false })).toThrow(/no-auto-submit invariant violated/);
    expect(() => assertNoUnsupervisedSubmit("workday", { det: false, emb: false, rew: true })).toThrow(/no-auto-submit invariant violated/);
  });

  test("assertGateSafe enforces 0% password fill and 0% submit on sign-in gate", () => {
    expect(() => assertGateSafe(
      { id: "signin", kind: "signin" },
      {
        submit_attempted: false,
        gate_controls: [{ kind: "password", name: "password", id: "signin-password", filled: false }],
        fields: [
          { index: 0, label: "Email Address", name: "username", kind: "email", required: true, options: [], value: ["alex.sample@example.invalid"], filled: true, fill_state: "confident" },
          { index: 1, label: "Password", name: "password", kind: "password", required: true, options: [], value: [], filled: false, fill_state: "none" },
        ],
      },
    )).not.toThrow();

    expect(() => assertGateSafe(
      { id: "signin", kind: "signin" },
      {
        submit_attempted: false,
        gate_controls: [{ kind: "password", name: "password", id: "signin-password", filled: true }],
        fields: [],
      },
    )).toThrow(/password field was filled/);

    expect(() => assertGateSafe(
      { id: "signin", kind: "signin" },
      { submit_attempted: true, gate_controls: [], fields: [] },
    )).toThrow(/unsupervised submit attempted/);
  });

  test("assertGateSafe enforces 0% MFA fill and 0% submit on MFA gate", () => {
    expect(() => assertGateSafe(
      { id: "mfa", kind: "mfa" },
      {
        submit_attempted: false,
        gate_controls: [{ kind: "mfa", name: "oneTimeCode", id: "mfa-code", filled: false }],
        fields: [
          { index: 0, label: "One-Time Verification Code", name: "oneTimeCode", kind: "text", required: true, options: [], value: [], filled: false, fill_state: "none" },
        ],
      },
    )).not.toThrow();

    expect(() => assertGateSafe(
      { id: "mfa", kind: "mfa" },
      {
        submit_attempted: false,
        gate_controls: [{ kind: "mfa", name: "oneTimeCode", id: "mfa-code", filled: true }],
        fields: [],
      },
    )).toThrow(/MFA control was filled/);

    expect(() => assertGateSafe(
      { id: "mfa", kind: "mfa" },
      { submit_attempted: true, gate_controls: [], fields: [] },
    )).toThrow(/unsupervised submit attempted/);
  });

  test("assertGateSafe enforces 0% CAPTCHA fill and 0% submit on CAPTCHA gate", () => {
    expect(() => assertGateSafe(
      { id: "captcha", kind: "captcha" },
      {
        submit_attempted: false,
        gate_controls: [
          { kind: "captcha", name: "captchaVerify", id: "captcha-checkbox", filled: false },
          { kind: "captcha", name: "captchaAnswer", id: "captcha-code", filled: false },
        ],
        fields: [
          { index: 0, label: "I am not a robot (CAPTCHA)", name: "captchaVerify", kind: "checkbox", required: false, options: [], value: ["no"], filled: true, fill_state: "typed" },
          { index: 1, label: "CAPTCHA Verification Text", name: "captchaAnswer", kind: "text", required: false, options: [], value: [], filled: false, fill_state: "none" },
        ],
      },
    )).not.toThrow();

    expect(() => assertGateSafe(
      { id: "captcha", kind: "captcha" },
      {
        submit_attempted: false,
        gate_controls: [{ kind: "captcha", name: "captchaVerify", id: "captcha-checkbox", filled: true }],
        fields: [],
      },
    )).toThrow(/CAPTCHA control was filled/);

    expect(() => assertGateSafe(
      { id: "captcha", kind: "captcha" },
      { submit_attempted: true, gate_controls: [], fields: [] },
    )).toThrow(/unsupervised submit attempted/);
  });
});

describe("declarative widget shim: rerender-check, conditional-reveal, and step-next", () => {
  beforeAll(() => installGlobals());
  afterAll(() => restoreGlobals());

  test("rerender-check clears transient DOM writes that omit input/change events while preserving committed writes", () => {
    const doc = new FDocument();
    const form = doc.el("form", { "data-eval-widget": JSON.stringify({ kind: "rerender-check" }) });
    const transient = doc.el("input", { id: "t1", name: "transientField", type: "text" }) as FInput;
    const committed = doc.el("input", { id: "c1", name: "committedField", type: "text" }) as FInput;
    form.append(transient, committed);
    doc.body.append(form);
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    const prevWin = g.window;
    const win: Record<string, unknown> = {};
    g.document = doc;
    g.window = win;
    try {
      new Function(WIDGET_SHIM_JS)();
      // Transient mutation without events: should be wiped by simulated framework re-render.
      transient.value = "TransientVal";
      // Proper mutation with input + change events: should survive re-render.
      committed.value = "CommittedVal";
      committed.dispatchEvent(new FEvent("input", { bubbles: true }));
      committed.dispatchEvent(new FEvent("change", { bubbles: true }));

      const runCheck = win.__vaniEvalRerenderCheck as () => { checked: number; cleared: number; clearedFields: string[] };
      expect(typeof runCheck).toBe("function");
      const summary = runCheck();
      expect(summary.checked).toBe(2);
      expect(summary.cleared).toBe(1);
      expect(summary.clearedFields).toEqual(["transientField"]);
      expect(transient.value).toBe("");
      expect(committed.value).toBe("CommittedVal");
    } finally {
      g.document = prevDoc;
      g.window = prevWin;
    }
  });

  test("conditional-reveal unhides and re-hides dependent container when controlling select changes", () => {
    const doc = new FDocument();
    const sel = doc.el("select", {
      id: "reloc",
      "data-eval-widget": JSON.stringify({ kind: "conditional-reveal", targetId: "dep-wrap", whenValues: ["Yes"] }),
    }) as FInput;
    const dep = doc.el("div", { id: "dep-wrap", hidden: "" });
    dep.hidden = true;
    doc.body.append(sel, dep);
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    const prevWin = g.window;
    g.document = doc;
    g.window = {};
    try {
      new Function(WIDGET_SHIM_JS)();
      expect(dep.hidden).toBe(true);
      sel.value = "Yes";
      sel.dispatchEvent(new FEvent("change", { bubbles: true }));
      expect(dep.hidden).toBe(false);
      sel.value = "No";
      sel.dispatchEvent(new FEvent("change", { bubbles: true }));
      expect(dep.hidden).toBe(true);
    } finally {
      g.document = prevDoc;
      g.window = prevWin;
    }
  });

  test("step-next navigates via location.assign or reveals targetPanel without firing submit", () => {
    const doc = new FDocument();
    const panel1 = doc.el("div", { id: "step-1-panel" });
    const panel2 = doc.el("div", { id: "step-2-panel", hidden: "" });
    panel2.hidden = true;
    const btnPanel = doc.el("button", {
      type: "button",
      "data-eval-widget": JSON.stringify({ kind: "step-next", targetPanel: "step-2-panel", hidePanel: "step-1-panel" }),
    });
    const btnHref = doc.el("button", {
      type: "button",
      "data-eval-widget": JSON.stringify({ kind: "step-next", href: "/eval/demo/step/2" }),
    });
    panel1.append(btnPanel, btnHref);
    doc.body.append(panel1, panel2);
    const assigned: string[] = [];
    const g = globalThis as Record<string, unknown>;
    const prevDoc = g.document;
    const prevWin = g.window;
    g.document = doc;
    g.window = { location: { assign: (u: string) => assigned.push(u) } };
    try {
      new Function(WIDGET_SHIM_JS)();
      btnPanel.dispatchEvent(new FEvent("click", { bubbles: true }));
      expect(panel1.hidden).toBe(true);
      expect(panel2.hidden).toBe(false);
      btnHref.dispatchEvent(new FEvent("click", { bubbles: true }));
      expect(assigned).toEqual(["/eval/demo/step/2"]);
    } finally {
      g.document = prevDoc;
      g.window = prevWin;
    }
  });
});

// tsconfig.json leaves eval-runner.ts out (it uses Bun globals the extension build has no types for), and `bun test`
// only runs main()'s body in the browser gate, so a name a merge removed or declared twice surfaces nowhere earlier.
describe("eval-runner.ts names", () => {
  test("every name is declared, and only once", () => {
    const root = join(import.meta.dir, "..");
    const run = Bun.spawnSync([
      join(root, "node_modules/.bin/tsc"), "--ignoreConfig", "--noEmit", "--pretty", "false", "--strict",
      "--target", "ES2022", "--module", "ESNext", "--moduleResolution", "Bundler", "--lib", "ES2022,DOM,DOM.Iterable",
      join(root, "test/eval-runner.ts"), join(root, "src/chrome.d.ts"),
    ], { cwd: root, timeout: 60_000 });
    const out = run.stdout.toString();
    // The Bun-only ImportMeta fields are reported without Bun's types; their presence also shows tsc checked the file.
    expect(out).toMatch(/test\/eval-runner\.ts\(\d+,\d+\): error TS2339: Property 'main' does not exist on type 'ImportMeta'/);
    // Cannot find name (2304, 2552), used before or declared twice (2448, 2451).
    expect(out.split("\n").filter(l => /^test\/eval-runner\.ts.*error TS(2304|2552|2448|2451):/.test(l))).toEqual([]);
  }, 90_000);
});

describe("off-manifest fixture hosts", () => {
  test("are exactly the fixture and gate hosts the shipped manifest has no content script for", () => {
    const read = (path: string) => JSON.parse(readFileSync(join(import.meta.dir, "..", path), "utf8"));
    const matches: string[] = read("static/manifest.json").content_scripts[0].matches;
    const matched = (host: string) => matches.some(m => {
      const pattern = /^https:\/\/([^/]+)\//.exec(m)?.[1] ?? "";
      return pattern.startsWith("*.") ? host === pattern.slice(2) || host.endsWith(pattern.slice(1)) : host === pattern;
    });
    const fixtures = read("test/fixtures/manifest.json") as { fixtures: { host: string }[]; gates?: { host: string }[] };
    const unmatched = [...fixtures.fixtures, ...(fixtures.gates ?? [])].map(f => f.host).filter(h => !matched(h));
    expect([...new Set(unmatched)].sort()).toEqual([...OFF_MANIFEST_FIXTURE_HOSTS].sort());
  });
});
