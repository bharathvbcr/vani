// Tests for independent content scripts inside same-origin child iframes:
// - extract.ts walk() stays in its own document and never descends into iframe/frame elements;
// - frames.ts pickSubmitReply() lets a child frame submit or report real errors when the parent frame is empty;
// - frames.ts mergeTopPanelState() combines top + child frame coverage/audit/portal and drops gone frames on step transitions;
// - background.ts relays frameState -> top frame, topContext -> child frames, and jumpToFrameMissed -> child frame, with strict sender policy;
// - content.ts boots inside a same-origin child iframe (window.parent.document accessible, window.top !== window),
//   never mounts a floating panel inside the child iframe, publishes frameState, receives topContext, and clears state on pagehide.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { scanForm } from "../src/extract";
import {
  type FanOut, type SubmitPageReply, mergeTopPanelState, pickSubmitReply,
} from "../src/frames";
import { coverageOf } from "../src/coverage";
import { emptyBank } from "../src/types";
import type { ChildFrameState, ScanReply, TopFrameContext } from "../src/messages";
import { createFakePage } from "./fakepage";

describe("extract.ts: walk does not descend into same-origin iframes", () => {
  test("parent scanForm ignores iframe and frame elements so child frames are never double-counted", () => {
    const childDoc: Record<string, unknown> = {
      nodeType: 9,
      defaultView: { getComputedStyle: () => ({ visibility: "visible" }) },
    };
    const childInput = {
      nodeType: 1, localName: "input", isConnected: true, style: {},
      ownerDocument: childDoc,
      type: "text", maxLength: -1, value: "", tabIndex: 0, parentElement: null, textContent: "",
      getAttribute: (n: string) => (n === "aria-label" ? "Email" : n === "type" ? "text" : null),
      setAttribute() {}, removeAttribute() {},
      getRootNode: () => childDoc,
      getClientRects: () => [{}],
      matches: (sel: string) => sel.includes("input"),
      closest: () => null,
    };
    childDoc.querySelectorAll = (sel: string) => (sel === "*" ? [childInput] : []);
    const iframeEl = {
      nodeType: 1, localName: "iframe", contentDocument: childDoc,
      matches: () => false,
      shadowRoot: null,
    };
    const frameEl = {
      nodeType: 1, localName: "frame", contentDocument: childDoc,
      matches: () => false,
      shadowRoot: null,
    };
    const parentDoc = {
      nodeType: 9,
      defaultView: { getComputedStyle: () => ({ visibility: "visible" }) },
      querySelectorAll: (sel: string) => (sel === "*" ? [iframeEl, frameEl] : []),
    };

    const parentScan = scanForm(parentDoc as unknown as ParentNode);
    expect(parentScan.refs.length).toBe(0);
    expect(parentScan.roots.length).toBe(1);

    const childScan = scanForm(childDoc as unknown as ParentNode);
    expect(childScan.refs.length).toBe(1);
    expect(childScan.refs[0]!.info.label).toBe("Email");
  });
});

describe("frames.ts: pickSubmitReply across parent and child frames", () => {
  const mkFanOut = (answered: Array<{ frameId: number; reply: SubmitPageReply }>): FanOut<SubmitPageReply> => ({
    asked: answered.length,
    answered,
    failed: [],
    gone: [],
  });

  test("succeeds when empty parent frame has zero submit controls and child iframe submits", () => {
    const r = mkFanOut([
      { frameId: 0, reply: { sent: false, empty: true, code: "controls", detail: "Expected one submit control, found none." } },
      { frameId: 5, reply: { sent: true } },
    ]);
    expect(pickSubmitReply(r)).toEqual({ sent: true });
  });

  test("succeeds even if parent frame omits empty flag and returns controls error", () => {
    const r = mkFanOut([
      { frameId: 0, reply: { sent: false, code: "controls", detail: "Expected one submit control, found none." } },
      { frameId: 5, reply: { sent: true } },
    ]);
    expect(pickSubmitReply(r)).toEqual({ sent: true });
  });

  test("prefers child frame's real audit error over empty parent frame's controls error", () => {
    const r = mkFanOut([
      { frameId: 0, reply: { sent: false, empty: true, code: "controls", detail: "Expected one submit control, found none." } },
      { frameId: 5, reply: { sent: false, code: "audit", detail: "2 required fields are still missed." } },
    ]);
    expect(pickSubmitReply(r)).toEqual({ sent: false, code: "audit", detail: "2 required fields are still missed." });
  });

  test("prefers child frame's unconfirmed error over empty parent frame", () => {
    const r = mkFanOut([
      { frameId: 0, reply: { sent: false, empty: true, code: "controls", detail: "Expected one submit control, found none." } },
      { frameId: 5, reply: { sent: false, code: "unconfirmed", detail: "No confirmation is visible." } },
    ]);
    expect(pickSubmitReply(r)).toEqual({ sent: false, code: "unconfirmed", detail: "No confirmation is visible." });
  });

  test("falls back to parent controls error when every frame on the page is empty", () => {
    const r = mkFanOut([
      { frameId: 0, reply: { sent: false, empty: true, code: "controls", detail: "Expected one submit control, found none." } },
    ]);
    expect(pickSubmitReply(r)).toEqual({ sent: false, empty: true, code: "controls", detail: "Expected one submit control, found none." });
  });

  test("returns undefined when no frame answered", () => {
    expect(pickSubmitReply(mkFanOut([]))).toBeUndefined();
  });
});

describe("frames.ts: mergeTopPanelState across multi-step iframe navigation", () => {
  const emptyTop: { reply: ScanReply; bankUnreadable: boolean } = {
    bankUnreadable: false,
    reply: {
      fields: 0,
      matched: 0,
      host: "careers.acme.icims.com",
      disabled: false,
      coverage: coverageOf([], null, "careers.acme.icims.com"),
      audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true },
      portal: { id: "icims", name: "iCIMS", badge: "iCIMS", isJobBoard: false },
    },
  };

  test("aggregates empty top frame with child iframe step 1, then replaces with step 2 without stale fields", () => {
    const children = new Map<number, ChildFrameState>();
    const step1Cov = coverageOf(
      [
        { info: { label: "First Name", name: "fn", id: "fn", kind: "text", required: true, options: [], value: [], autocomplete: "", placeholder: "", section: "", automationId: "" }, manual: "" },
        { info: { label: "Last Name", name: "ln", id: "ln", kind: "text", required: true, options: [], value: [], autocomplete: "", placeholder: "", section: "", automationId: "" }, manual: "" },
      ],
      emptyBank(),
      "careers.acme.icims.com",
    );
    children.set(5, {
      host: "careers.acme.icims.com",
      disabled: false,
      bankUnreadable: false,
      coverage: step1Cov,
      audit: {
        totalFields: 2,
        missedCount: 2,
        missed: [
          { id: "missed-0", label: "First Name", kind: "text", reason: "empty_required", description: 'Required field "First Name" is empty.', refIndex: 0 },
          { id: "missed-1", label: "Last Name", kind: "text", reason: "empty_required", description: 'Required field "Last Name" is empty.', refIndex: 1 },
        ],
        fileMissing: false,
        isReadyToSubmit: false,
      },
      portal: { id: "icims", name: "iCIMS", badge: "iCIMS", isJobBoard: false, stepInfo: { currentStep: 1, totalSteps: 3 } },
    });

    const m1 = mergeTopPanelState(emptyTop, children);
    expect(m1.coverage.found).toBe(2);
    expect(m1.coverage.questions.every(q => q.frameId === 5)).toBe(true);
    expect(m1.audit.missedCount).toBe(2);
    expect(m1.audit.missed[0]!.frameId).toBe(5);
    expect(m1.portal?.stepInfo).toEqual({ currentStep: 1, totalSteps: 3 });

    // Step 1 unloads (gone) -> cleared
    children.delete(5);
    const mGone = mergeTopPanelState(emptyTop, children);
    expect(mGone.coverage.found).toBe(0);
    expect(mGone.audit.missedCount).toBe(0);

    // Step 2 loads in child iframe
    const step2Cov = coverageOf(
      [
        { info: { label: "Work Authorization", name: "auth", id: "auth", kind: "select", required: true, options: ["Yes", "No"], value: [], autocomplete: "", placeholder: "", section: "", automationId: "" }, manual: "" },
        { info: { label: "Resume", name: "res", id: "res", kind: "file", required: true, options: [], value: [], autocomplete: "", placeholder: "", section: "", automationId: "" }, manual: "" },
        { info: { label: "Years of experience", name: "yrs", id: "yrs", kind: "text", required: false, options: [], value: [], autocomplete: "", placeholder: "", section: "", automationId: "" }, manual: "" },
      ],
      emptyBank(),
      "careers.acme.icims.com",
    );
    children.set(5, {
      host: "careers.acme.icims.com",
      disabled: false,
      bankUnreadable: false,
      coverage: step2Cov,
      audit: {
        totalFields: 3,
        missedCount: 1,
        missed: [
          { id: "missed-1", label: "Resume", kind: "file", reason: "unattached_file", description: 'Required file "Resume" is not attached.', refIndex: 1 },
        ],
        fileMissing: true,
        isReadyToSubmit: false,
      },
      portal: { id: "icims", name: "iCIMS", badge: "iCIMS", isJobBoard: false, stepInfo: { currentStep: 2, totalSteps: 3 } },
    });

    const m2 = mergeTopPanelState(emptyTop, children);
    expect(m2.coverage.found).toBe(3);
    expect(m2.coverage.unknownLabels).not.toContain("First Name");
    expect(m2.audit.missedCount).toBe(1);
    expect(m2.audit.missed[0]!.label).toBe("Resume");
    expect(m2.audit.missed[0]!.frameId).toBe(5);
    expect(m2.audit.fileMissing).toBe(true);
    expect(m2.portal?.stepInfo).toEqual({ currentStep: 2, totalSteps: 3 });
  });
});

describe("content.ts inside a same-origin child iframe", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome };
  const page = createFakePage(
    "https://careers.acme.icims.com/jobs/1234/candidate?in_iframe=1",
    ["First Name", "Last Name", "Why do you want to work here?"],
    null,
  );
  const winListeners: Record<string, Array<(e: unknown) => void>> = {};
  const sentMessages: Array<Record<string, unknown>> = [];
  let listener: Listener | undefined;

  const topCtx: TopFrameContext = {
    applicationKey: "careers.acme.icims.com/jobs/1234/job",
    job: {
      company: "Acme Corp",
      title: "Staff Software Engineer",
      description: "Build reliable distributed systems and developer tooling at Acme Corp with Go and TypeScript.",
    },
    portal: { id: "icims", name: "iCIMS", badge: "iCIMS", isJobBoard: false },
  };

  const askContent = (msg: unknown): Promise<unknown> =>
    new Promise(resolve => {
      listener!(msg, {}, r => resolve(r));
    });

  const installChildChrome = (): void => {
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendMessage(msg: Record<string, unknown>) {
          sentMessages.push(msg);
          if (msg.type === "frameReady") return Promise.resolve({ ok: true, topContext: topCtx });
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          return Promise.resolve({ ok: true });
        },
      },
    };
  };

  beforeAll(async () => {
    page.install();
    // Simulate a same-origin child iframe: window.top !== window AND window.parent.document is accessible!
    const parentWin = { document: { title: "Outer iCIMS Posting" } };
    page.view.parent = parentWin;
    page.view.top = parentWin;
    page.view.addEventListener = (type: string, fn: (e: unknown) => void) => {
      (winListeners[type] ??= []).push(fn);
    };
    installChildChrome();
    await import("../src/content.ts?same-origin-child-iframe");
    await new Promise(r => setTimeout(r, 120));
  });

  afterAll(() => {
    page.restore();
    g.chrome = saved.chrome;
  });

  test("boots its own content script, registers frameReady, and never mounts a floating panel", () => {
    expect(page.view.__vaniApply).toBe(true);
    expect(listener).toBeDefined();
    expect(sentMessages.some(m => m.type === "frameReady")).toBe(true);
    expect(page.mounted.length).toBe(0);
  });

  test("keeps appliedShow and crawlToVani restricted to top frame", async () => {
    expect(await askContent({ type: "appliedShow" })).toEqual({ shown: false });
    expect(await askContent({ type: "crawlToVani", saveSearch: false, mode: "status" })).toEqual({ ok: false, error: "not top frame" });
  });

  test("publishes frameState with coverage and audit to the top-frame panel bridge", () => {
    const states = sentMessages.filter(m => m.type === "frameState" && m.state);
    expect(states.length).toBeGreaterThan(0);
    const latest = states.at(-1)!.state as ChildFrameState;
    expect(latest.coverage?.found).toBe(3);
    expect(latest.audit?.totalFields).toBe(3);
  });

  test("inherits topContext job and portal for scan replies", async () => {
    const scan = (await askContent({ type: "scan" })) as ScanReply;
    expect(scan.fields).toBe(3);
    expect(scan.job?.company).toBe("Acme Corp");
    expect(scan.job?.title).toBe("Staff Software Engineer");
    expect(scan.portal?.id).toBe("icims");
  });

  test("sends frameState gone:true on pagehide when navigating away", () => {
    installChildChrome();
    const before = sentMessages.filter(m => m.type === "frameState" && m.gone === true).length;
    for (const fn of winListeners.pagehide ?? []) fn({ type: "pagehide" });
    const after = sentMessages.filter(m => m.type === "frameState" && m.gone === true).length;
    expect(after).toBe(before + 1);
  });

  test("returns empty:true on submitPage when the frame has zero fields and zero submit controls", async () => {
    page.setLabels([]);
    const res = (await askContent({ type: "submitPage", armed: true })) as SubmitPageReply;
    expect(res.sent).toBe(false);
    expect(res.empty).toBe(true);
    expect(res.code).toBe("controls");
  });
});

describe("background.ts: cross-frame bridge routing", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  const tabSent: Array<{ tabId: number; msg: unknown; frameId?: number }> = [];
  const removed: Array<(tabId: number) => void> = [];

  const ask = (msg: unknown, sender: object): Promise<unknown> =>
    new Promise(resolve => {
      listener!(msg, sender, r => resolve(r));
    });

  const installBgChrome = (): void => {
    const on = { addListener() {} };
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendNativeMessage(_app: string, _m: object, cb: (r: unknown) => void) { cb(undefined); },
        connectNative() { throw new Error("no host"); },
        lastError: undefined,
      },
      storage: {
        local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
        session: undefined,
      },
      tabs: {
        onUpdated: on,
        onRemoved: { addListener(cb: (tabId: number) => void) { removed.push(cb); } },
        query: async () => [],
        sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
          tabSent.push({ tabId, msg, frameId: opts?.frameId });
          return { ok: true };
        },
      },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: on },
    };
  };

  beforeAll(async () => {
    installBgChrome();
    await import("../src/background.ts?same-origin-bridge");
  });

  afterAll(() => {
    g.chrome = saved.chrome;
    g.browser = saved.browser;
  });

  test("relays topContext to subframes, returns it on step-2 frameReady, relays frameState to top frame, and relays jumpToFrameMissed", async () => {
    installBgChrome();
    const topSender = { tab: { id: 88 }, frameId: 0, url: "https://careers.acme.icims.com/jobs/1234/job" };
    const subSender = { tab: { id: 88, url: "https://careers.acme.icims.com/jobs/1234/job" }, frameId: 5, url: "https://careers.acme.icims.com/jobs/1234/candidate?in_iframe=1" };
    const ctx: TopFrameContext = {
      applicationKey: "careers.acme.icims.com/jobs/1234/job",
      job: { company: "Acme", title: "Engineer", description: "Great engineering role at Acme with Go and TypeScript." },
      portal: { id: "icims", name: "iCIMS", badge: "iCIMS", isJobBoard: false },
    };

    expect(await ask({ type: "frameReady" }, topSender)).toEqual({ ok: true });
    expect(await ask({ type: "frameReady" }, subSender)).toEqual({ ok: true });

    // Top frame publishes topContext -> forwarded to subframe 5
    expect(await ask({ type: "topContext", context: ctx }, topSender)).toEqual({ ok: true });
    expect(tabSent.some(s => s.tabId === 88 && s.frameId === 5 && (s.msg as { type?: string }).type === "topContext")).toBe(true);

    // Step 2 subframe registers -> receives cached topContext immediately in frameReady reply
    const subStep2 = { tab: { id: 88, url: "https://careers.acme.icims.com/jobs/1234/job" }, frameId: 6, url: "https://careers.acme.icims.com/jobs/1234/step2?in_iframe=1" };
    expect(await ask({ type: "frameReady" }, subStep2)).toEqual({ ok: true, topContext: ctx });

    // Subframe publishes frameState -> forwarded to top frame (frameId 0)
    const state: ChildFrameState = { host: "careers.acme.icims.com", disabled: false, bankUnreadable: false };
    expect(await ask({ type: "frameState", state }, subStep2)).toEqual({ ok: true });
    expect(tabSent.some(s => s.tabId === 88 && s.frameId === 0 && (s.msg as { type?: string; frameId?: number }).type === "childFrameState" && (s.msg as { frameId?: number }).frameId === 6)).toBe(true);

    // Top frame asks to jump to missed field in subframe 6 -> forwarded as jumpToMissed to frame 6
    expect(await ask({ type: "jumpToFrameMissed", frameId: 6, index: 2 }, topSender)).toEqual({ ok: true });
    expect(tabSent.some(s => s.tabId === 88 && s.frameId === 6 && (s.msg as { type?: string; index?: number }).type === "jumpToMissed" && (s.msg as { index?: number }).index === 2)).toBe(true);

    // Subframe unloads -> gone:true forwarded to top frame (frameId 0)
    expect(await ask({ type: "frameState", gone: true }, subStep2)).toEqual({ ok: true });
    expect(tabSent.some(s => s.tabId === 88 && s.frameId === 0 && (s.msg as { type?: string; gone?: boolean }).type === "childFrameState" && (s.msg as { gone?: boolean }).gone === true)).toBe(true);

    // Sender policy: topFrame cannot send frameState; subframe cannot send topContext or jumpToFrameMissed
    expect(await ask({ type: "frameState", state }, topSender)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "topContext", context: ctx }, subSender)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "jumpToFrameMissed", frameId: 6, index: 0 }, subSender)).toMatchObject({ code: "bad_request" });

    // Tab removal clears cached context
    for (const cb of removed) cb(88);
    expect(await ask({ type: "frameReady" }, subStep2)).toEqual({ ok: true });
  });
});
