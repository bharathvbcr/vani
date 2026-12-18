import { describe, expect, test } from "bun:test";
import { computeStepFingerprint, compareStepFingerprints, createStepLifecycle } from "../src/steplifecycle";
import { isTrackedUpload, noteVaniAttach, resetUploadedFields } from "../src/formaudit";
import { advanceUploadStepGeneration, getUploadStepGeneration, noteUploadPending, resetUploadsSent, setUploadState, uploadWasSent } from "../src/wdupload";
import { createResumeOffer } from "../src/resumeoffer";
import { fillAll } from "../src/fill";
import type { FieldRef } from "../src/extract";
import type { PortalInfo } from "../src/portal";
import { emptyBank } from "../src/types";
import { checkToContent } from "../src/messages";
import { contentListener } from "../src/frames";
import { createTracker } from "../src/tracker";
import { readFileSync } from "node:fs";
import { join } from "node:path";

function fakeRef(label: string, opts: { kind?: FieldRef["info"]["kind"]; name?: string; automationId?: string } = {}): FieldRef {
  return {
    info: {
      kind: opts.kind ?? "text",
      label,
      name: opts.name ?? "",
      autocomplete: "",
      automationId: opts.automationId ?? "",
      options: [],
      required: false,
      value: [],
    },
    els: [],
    widget: "native",
    manual: "",
  };
}

function fakeHeadingDoc(headings: string[], ariaStep?: string) {
  const headingNodes = headings.map(text => ({
    isConnected: true,
    textContent: text,
    getAttribute: () => null,
    style: {},
    ownerDocument: null,
  }));
  const stepNode = ariaStep
    ? { textContent: ariaStep, getAttribute: () => null }
    : null;
  return {
    querySelector(sel: string) {
      if (sel === "[aria-current='step']") return stepNode;
      return null;
    },
    querySelectorAll(sel: string) {
      if (sel.includes("h1")) return headingNodes;
      return [];
    },
  };
}

function fakeFileInput(opts: { origin?: string; pathname?: string; name?: string; id?: string; auto?: string } = {}): HTMLInputElement {
  const attrs: Record<string, string> = {};
  if (opts.auto) attrs["data-automation-id"] = opts.auto;
  return {
    tagName: "INPUT",
    localName: "input",
    type: "file",
    name: opts.name ?? "resume",
    id: opts.id ?? "resume-input",
    isConnected: true,
    files: { length: 0 },
    ownerDocument: { location: { origin: opts.origin ?? "https://acme.wd5.myworkdayjobs.com", pathname: opts.pathname ?? "/en-US/Careers/apply" } },
    getAttribute: (k: string) => attrs[k] ?? null,
    setAttribute: (k: string, v: string) => { attrs[k] = v; },
    closest: () => null,
    parentElement: null,
  } as unknown as HTMLInputElement;
}

describe("DOM step fingerprinting and transition confirmation", () => {
  test("computes deterministic fingerprint from step metadata, visible headings, and field identities", () => {
    const doc = fakeHeadingDoc(["My Information", "Contact Details"]);
    const refs = [
      fakeRef("Last Name", { name: "lastName" }),
      fakeRef("First Name", { name: "firstName" }),
    ];
    const portal = {
      id: "workday",
      name: "Workday ATS",
      badge: "Workday",
      icon: "",
      isATS: true,
      isJobBoard: false,
      isMultiStep: true,
      stepInfo: { currentStep: 1, totalSteps: 4, stepName: "My Information" },
      tips: [],
    } satisfies PortalInfo;

    const fp1 = computeStepFingerprint(doc, refs, portal);
    const fp2 = computeStepFingerprint(doc, [...refs].reverse(), portal);
    expect(fp1.key).toBe(fp2.key);
    expect(fp1.stepMeta).toBe("1/4:my information");
    expect(fp1.headings).toEqual(["my information", "contact details"]);
    expect(fp1.fieldIds).toEqual(["text|firstname", "text|lastname"]);
  });

  test("confirms same-URL step transition on stepInfo change or field turnover after Next click", () => {
    const step1 = computeStepFingerprint(
      fakeHeadingDoc(["Contact Information"]),
      [fakeRef("First Name", { name: "first" }), fakeRef("Last Name", { name: "last" }), fakeRef("Email", { name: "email" })],
      { id: "workday", name: "Workday ATS", badge: "Workday", icon: "", isATS: true, isJobBoard: false, isMultiStep: true, stepInfo: { currentStep: 1, totalSteps: 4, stepName: "My Information" }, tips: [] },
    );
    const step2 = computeStepFingerprint(
      fakeHeadingDoc(["My Experience"]),
      [fakeRef("Resume", { kind: "file", name: "resume" }), fakeRef("LinkedIn", { name: "linkedin" })],
      { id: "workday", name: "Workday ATS", badge: "Workday", icon: "", isATS: true, isJobBoard: false, isMultiStep: true, stepInfo: { currentStep: 2, totalSteps: 4, stepName: "My Experience" }, tips: [] },
    );

    expect(compareStepFingerprints(step1, step2, { advancePending: true })).toMatchObject({ changed: true, reason: "step_meta" });

    // Even without stepInfo metadata (e.g. generic SPA modal), field turnover confirms transition.
    const liStep1 = computeStepFingerprint(
      fakeHeadingDoc(["Contact info"]),
      [fakeRef("Email", { name: "email" }), fakeRef("Phone", { name: "phone" })],
    );
    const liStep2 = computeStepFingerprint(
      fakeHeadingDoc(["Resume"]),
      [fakeRef("Upload resume", { kind: "file", name: "resume" }), fakeRef("Portfolio URL", { name: "portfolio" })],
    );
    expect(compareStepFingerprints(liStep1, liStep2, { advancePending: true })).toMatchObject({ changed: true, reason: "field_turnover" });
  });

  test("does not reset on stalled validation click, accordion expansion, date picker, or conditional follow-up field", () => {
    const baseRefs = [
      fakeRef("First Name", { name: "first" }),
      fakeRef("Last Name", { name: "last" }),
      fakeRef("Email", { name: "email" }),
      fakeRef("Work Authorization", { kind: "radio", name: "workAuth" }),
    ];
    const doc = fakeHeadingDoc(["Application Questions"]);
    const baseFp = computeStepFingerprint(doc, baseRefs);

    // 1. Stalled validation click on Next: same fields remain mounted.
    expect(compareStepFingerprints(baseFp, baseFp, { advancePending: true }).changed).toBe(false);

    // 2. Conditional follow-up field revealed on the same step (no prior fields removed).
    const withFollowUp = computeStepFingerprint(doc, [...baseRefs, fakeRef("Visa Type", { name: "visaType" })]);
    expect(compareStepFingerprints(baseFp, withFollowUp, { advancePending: false }).changed).toBe(false);
    expect(compareStepFingerprints(baseFp, withFollowUp, { advancePending: true }).changed).toBe(false);

    // 3. Expanding an optional accordion adding 2 fields (no prior fields removed).
    const withAccordion = computeStepFingerprint(doc, [
      ...baseRefs,
      fakeRef("Optional Start Date", { kind: "date", name: "startDate" }),
      fakeRef("Optional End Date", { kind: "date", name: "endDate" }),
    ]);
    expect(compareStepFingerprints(baseFp, withAccordion, { advancePending: false }).changed).toBe(false);
  });

  test("preserves Step 1 fingerprint across transient loading spinner and confirms when Step 2 mounts", () => {
    const resets: string[] = [];
    let now = 1000;
    const lc = createStepLifecycle({ onReset: r => resets.push(r), now: () => now });

    const step1 = computeStepFingerprint(fakeHeadingDoc(["Step 1"]), [fakeRef("First", { name: "a" }), fakeRef("Last", { name: "b" })]);
    const spinner = computeStepFingerprint(fakeHeadingDoc([]), []);
    const step2 = computeStepFingerprint(fakeHeadingDoc(["Step 2"]), [fakeRef("Resume", { kind: "file", name: "resume" }), fakeRef("Notes", { name: "notes" })]);

    expect(lc.evaluateScan(step1).transitioned).toBe(false);
    lc.noteAdvanceIntent("next", now);
    now += 200;
    // Loading spinner with 0 fields must not trigger a premature reset or erase step1.
    expect(lc.evaluateScan(spinner).transitioned).toBe(false);
    expect(resets).toEqual([]);
    now += 400;
    // Step 2 mounts: transition confirmed!
    const res = lc.evaluateScan(step2);
    expect(res.transitioned).toBe(true);
    expect(res.generation).toBe(1);
    expect(resets).toEqual(["step change"]);
    expect(lc.hasPendingAdvance(now)).toBe(false);
  });
});

describe("unified step-reset coordinator integration (status, uploads, resumeOffer)", () => {
  test("confirmed same-URL transition clears panelDismissed, submitUnconfirmed, frozen statusMain, uploads, and resumeOffer; stalled validation preserves them", async () => {
    resetUploadedFields();
    let panelDismissed = true;
    let submitUnconfirmed = true;
    let statusMain = "Filled 3 fields";
    let heldUntil = Date.now() + 30_000;

    const uiCalls: string[] = [];
    const offer = createResumeOffer({
      ui: {
        ask: text => uiCalls.push(`ask:${text.slice(0, 20)}`),
        busy: text => uiCalls.push(`busy:${text}`),
        done: text => uiCalls.push(`done:${text}`),
        hide: () => uiCalls.push("hide"),
      },
      currentUrl: () => "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply",
      job: () => ({ company: "Acme", title: "Engineer", description: "Build systems" }),
      find: async () => ({ key: null }),
      build: async () => ({}),
      pick: async () => null,
      save: async () => ({}),
      recent: async () => null,
      useRecent: async () => ({ ok: false, reason: "no_resume", detail: "none" }),
      attach: async () => ({ outcomes: [], transportFailed: [0] }),
      open: async () => ({}),
    });

    // Step 1: upload tracked and resume offer dismissed.
    const step1File = fakeFileInput({ name: "resume", id: "file-upload", auto: "file-upload-input-ref" });
    noteVaniAttach(step1File);
    noteUploadPending(step1File);
    setUploadState(step1File, "confirmed");
    expect(offer.offerAfterFill([{ label: "Resume", filled: false, reason: "no_resume" }])).toBe(true);
    offer.dismiss();
    // Dismissed offer stays suppressed on Step 1.
    expect(offer.offerAfterFill([{ label: "Resume", filled: false, reason: "no_resume" }])).toBe(false);

    const lc = createStepLifecycle({
      onReset: () => {
        panelDismissed = false;
        submitUnconfirmed = false;
        heldUntil = 0;
        if (statusMain.startsWith("Filled") || statusMain.startsWith("Saved")) statusMain = "";
        resetUploadedFields();
        offer.resetForRoute("https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply");
      },
    });

    const step1Fp = computeStepFingerprint(fakeHeadingDoc(["My Information"]), [fakeRef("First Name", { name: "first" }), fakeRef("Email", { name: "email" })]);
    lc.evaluateScan(step1Fp);

    // Click Next, but validation error keeps Step 1 fields mounted -> NO reset!
    lc.noteAdvanceIntent("save and continue");
    expect(lc.evaluateScan(step1Fp).transitioned).toBe(false);
    expect(panelDismissed).toBe(true);
    expect(submitUnconfirmed).toBe(true);
    expect(statusMain).toBe("Filled 3 fields");
    expect(isTrackedUpload(step1File)).toBe(true);
    expect(uploadWasSent(step1File)).toBe(true);
    expect(offer.offerAfterFill([{ label: "Resume", filled: false, reason: "no_resume" }])).toBe(false);

    // Advance to Step 2 on the SAME URL -> unified reset clears all per-step state!
    const step2Fp = computeStepFingerprint(fakeHeadingDoc(["My Experience"]), [fakeRef("Resume", { kind: "file", name: "resume" }), fakeRef("Work History", { name: "history" })]);
    expect(lc.evaluateScan(step2Fp).transitioned).toBe(true);
    expect(panelDismissed).toBe(false);
    expect(submitUnconfirmed).toBe(false);
    expect(heldUntil).toBe(0);
    expect(statusMain).toBe("");
    expect(isTrackedUpload(step1File)).toBe(false);
    expect(uploadWasSent(step1File)).toBe(false);
    // Resume offer is eligible again on Step 2!
    expect(offer.offerAfterFill([{ label: "Resume", filled: false, reason: "no_resume" }])).toBe(true);
  });
});

describe("step-scoped upload tracking and re-mounted file inputs", () => {
  test("keeps duplicate-upload protection within a step, and allows attachResume on a re-mounted same-id file input after step advance", async () => {
    resetUploadedFields();
    const g0 = getUploadStepGeneration();
    const pdfBytes = new TextEncoder().encode("%PDF-1.4\n%%EOF\n");
    const fetchResume = async () => ({ ok: true as const, name: "Resume.pdf", bytes: pdfBytes, pickedAt: "2026-12-10T00:00:00Z" });

    class FakeFile {
      readonly name: string;
      readonly size: number;
      readonly type: string;
      constructor(parts: BlobPart[], name: string, opts?: FilePropertyBag) {
        this.name = name;
        this.type = opts?.type ?? "";
        this.size = parts.reduce((n, p) => n + (p instanceof Uint8Array ? p.byteLength : String(p).length), 0);
      }
    }
    class FakeDataTransfer {
      private list: FakeFile[] = [];
      items = { add: (f: FakeFile) => { this.list.push(f); } };
      get files(): FakeFile[] { return this.list.slice(); }
    }
    class FakeEvent {
      constructor(public type: string, public init?: EventInit) {}
    }

    const makeFileRef = () => {
      const attrs: Record<string, string> = { "data-automation-id": "file-upload-input-ref" };
      const view = { DataTransfer: FakeDataTransfer, File: FakeFile, Event: FakeEvent, getComputedStyle: () => ({ display: "block", visibility: "visible", opacity: "1" }) };
      const doc = { location: { origin: "https://acme.wd5.myworkdayjobs.com", pathname: "/en-US/Careers/apply" }, defaultView: view };
      const el = {
        nodeType: 1,
        tagName: "INPUT",
        localName: "input",
        type: "file",
        id: "resume-upload",
        name: "resume",
        isConnected: true,
        files: [] as FakeFile[],
        ownerDocument: doc,
        parentElement: null,
        style: {},
        getAttribute: (k: string) => attrs[k] ?? null,
        setAttribute: (k: string, v: string) => { attrs[k] = v; },
        removeAttribute: (k: string) => { delete attrs[k]; },
        hasAttribute: (k: string) => k in attrs,
        closest: () => null,
        dispatchEvent: () => true,
      } as unknown as HTMLInputElement;
      const ref: FieldRef = {
        info: { kind: "file", label: "Resume", name: "resume", autocomplete: "", automationId: "file-upload-input-ref", options: [], required: true, value: [] },
        els: [el],
        widget: "native",
        manual: "",
      };
      return { el, ref };
    };

    try {
      const bank = emptyBank();
      const first = makeFileRef();
      const [out1] = await fillAll([first.ref], bank, "acme.wd5.myworkdayjobs.com", { resume: fetchResume, uploadMs: 30 });
      expect(out1?.filled).toBe(true);
      expect(isTrackedUpload(first.el, first.ref.info)).toBe(true);
      expect(uploadWasSent(first.el)).toBe(true);

      // Simulate an in-flight/unconfirmed upload on the current step (e.g. async Workday or cleared upload):
      // within the SAME step, a re-mounted input with identical name/id/data-automation-id is blocked with has_value.
      noteUploadPending(first.el);
      const sameStep = makeFileRef();
      expect(isTrackedUpload(sameStep.el, sameStep.ref.info)).toBe(true);
      const [outSame] = await fillAll([sameStep.ref], bank, "acme.wd5.myworkdayjobs.com", { resume: fetchResume, uploadMs: 30 });
      expect(outSame?.filled).toBe(false);
      expect(outSame?.reason).toBe("has_value");

      // Advance step generation (same URL, Step 2 mounts a fresh file input with identical name/id/data-automation-id).
      expect(advanceUploadStepGeneration()).toBe(g0 + 1);
      const step2 = makeFileRef();
      expect(isTrackedUpload(step2.el, step2.ref.info)).toBe(false);
      expect(uploadWasSent(step2.el)).toBe(false);

      const [outStep2] = await fillAll([step2.ref], bank, "acme.wd5.myworkdayjobs.com", { resume: fetchResume, uploadMs: 30 });
      expect(outStep2?.filled).toBe(true);
    } finally {
      resetUploadsSent();
    }
  });
});

describe("Safari route fallback without window.navigation", () => {
  test("messages.ts validates tabUrlChanged and frames.ts dispatches it cleanly", () => {
    expect(checkToContent({ type: "tabUrlChanged", url: "https://acme.example/apply/step2" })).toEqual({
      msg: { type: "tabUrlChanged", url: "https://acme.example/apply/step2" },
    });
    expect("error" in checkToContent({ type: "tabUrlChanged", url: "javascript:alert(1)" })).toBe(true);
    expect("error" in checkToContent({ type: "tabUrlChanged", url: "chrome://extensions" })).toBe(true);
    expect("error" in checkToContent({ type: "tabUrlChanged", url: "" })).toBe(true);

    const seen: string[] = [];
    const listener = contentListener({
      scan: async () => ({ fields: 0, matched: 0, host: "acme.example", disabled: false }),
      fill: async () => ({ outcomes: [] }),
      capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
      appliedShow: null,
      tabUrlChanged: url => seen.push(url),
    });
    const replies: unknown[] = [];
    const isAsync = listener({ type: "tabUrlChanged", url: "https://acme.example/step2" }, {}, r => replies.push(r));
    expect(isAsync).toBe(false);
    expect(seen).toEqual(["https://acme.example/step2"]);
    expect(replies).toEqual([{ ok: true }]);
  });

  test("tracker.notifyUrl triggers route change immediately without window.navigation or DOM mutations, and deduplicates repeat notifications", () => {
    const savedMO = (globalThis as Record<string, unknown>).MutationObserver;
    (globalThis as Record<string, unknown>).MutationObserver = class {
      observe() {}
      disconnect() {}
    };
    try {
      const target = () => {
        const l = new Map<string, Array<(e: Event) => void>>();
        return {
          addEventListener(t: string, f: (e: Event) => void) { l.set(t, [...(l.get(t) ?? []), f]); },
          removeEventListener() {},
        };
      };
      // Note: win has NO `navigation` property (simulating Safari).
      const win = Object.assign(target(), { location: { href: "https://jobs.example/apply/step1" } });
      const doc = Object.assign(target(), { nodeType: 9, defaultView: win, visibilityState: "visible" });
      const steps: string[] = [];
      const tracker = createTracker({
        doc: doc as unknown as Document,
        host: "jobs.example",
        getBank: async () => emptyBank(),
        send: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
        onStep: r => steps.push(r),
      });

      // Simulate history.pushState followed by background tabs.onUpdated -> tabUrlChanged -> notifyUrl (no DOM mutation).
      win.location.href = "https://jobs.example/apply/step2";
      tracker.notifyUrl("https://jobs.example/apply/step2");
      expect(steps).toEqual(["route change"]);

      // Duplicate notification for the same URL is a no-op.
      tracker.notifyUrl("https://jobs.example/apply/step2");
      expect(steps).toEqual(["route change"]);

      // Hash-only update triggers hash change.
      win.location.href = "https://jobs.example/apply/step2#resume";
      tracker.notifyUrl("https://jobs.example/apply/step2#resume");
      expect(steps).toEqual(["route change", "hash change"]);

      tracker.dispose();
    } finally {
      (globalThis as Record<string, unknown>).MutationObserver = savedMO;
    }
  });

  test("content.ts wires stepLifecycle evaluation before auditForm and clears frozen status in unified onStep reset", () => {
    const src = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
    const evalIdx = src.indexOf("stepLifecycle.evaluateScan(computeStepFingerprint(document, s.refs, portal))");
    const auditIdx = src.indexOf("const audit = auditForm(s.refs);");
    expect(evalIdx).toBeGreaterThan(0);
    expect(auditIdx).toBeGreaterThan(evalIdx);
    expect(src).toContain('reason === "route change" || reason === "step change"');
    expect(src).toContain('if (statusMain.startsWith("Filled") || statusMain.startsWith("Saved")) setStatus("")');
    expect(src).toContain("onAdvanceIntent: label => { stepLifecycle.noteAdvanceIntent(label); }");
    expect(src).toContain("tabUrlChanged: url =>");
  });
});
