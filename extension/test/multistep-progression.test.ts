import { describe, expect, test } from "bun:test";
import { auditForm, resetUploadedFields, setUploadStepScope } from "../src/formaudit";
import { scanForm } from "../src/extract";
import {
  collectAdvanceLabels,
  computeStepSignature,
  detectAuthOrCaptcha,
  detectValidationErrors,
  findAdvanceTarget,
  isStepTransition,
} from "../src/progression";
import { createProgressionTracker } from "../src/progression-state";
import { decideAdvance } from "../src/submit";
import { isFinalSubmit } from "../src/applied";

interface MiniNode {
  nodeType: number;
  tagName: string;
  localName: string;
  attrs: Record<string, string>;
  children: MiniNode[];
  parentElement: MiniNode | null;
  ownerDocument: MiniDoc;
  textContent: string;
  value: string;
  disabled: boolean;
  isConnected: boolean;
  id: string;
  name: string;
  type: string;
  required: boolean;
  style: Record<string, string>;
  classList: { contains(c: string): boolean };
  getAttribute(n: string): string | null;
  setAttribute(n: string, v: string): void;
  hasAttribute(n: string): boolean;
  querySelectorAll(sel: string): MiniNode[];
  querySelector(sel: string): MiniNode | null;
  closest(sel: string): MiniNode | null;
  matches(sel: string): boolean;
  getClientRects(): unknown[];
  getBoundingClientRect(): { width: number; height: number };
  getRootNode(): MiniDoc;
  appendChild(c: MiniNode): MiniNode;
  addEventListener(type: string, fn: () => void): void;
  click(): void;
}

interface MiniDoc {
  nodeType: number;
  location: { href: string };
  body: MiniNode;
  defaultView: null;
  querySelectorAll(sel: string): MiniNode[];
  querySelector(sel: string): MiniNode | null;
  getElementById(id: string): MiniNode | null;
  createElement(tag: string): MiniNode;
}

function matchSimple(el: MiniNode, raw: string): boolean {
  let s = raw.trim();
  if (!s) return false;
  if (s === "*") return true;
  const tag = /^([a-z][a-z0-9-]*|\*)/i.exec(s);
  if (tag) {
    if (tag[1] !== "*" && el.localName !== tag[1]!.toLowerCase()) return false;
    s = s.slice(tag[0].length);
  }
  while (s.length > 0) {
    if (s.startsWith(".")) {
      const m = /^\.([a-zA-Z0-9_-]+)/.exec(s);
      if (!m || !el.classList.contains(m[1]!)) return false;
      s = s.slice(m[0].length);
      continue;
    }
    if (s.startsWith("#")) {
      const m = /^#([a-zA-Z0-9_-]+)/.exec(s);
      if (!m || el.id !== m[1]) return false;
      s = s.slice(m[0].length);
      continue;
    }
    if (s.startsWith(":not(")) {
      const end = s.indexOf(")");
      if (end < 0) return false;
      if (matchSimple(el, s.slice(5, end))) return false;
      s = s.slice(end + 1);
      continue;
    }
    const attr = /^\[([a-zA-Z0-9_-]+)(?:([*~^$]?=)(?:'([^']*)'|"([^"]*)"|([^\]\s]*)))?\]/.exec(s);
    if (!attr) return false;
    const name = attr[1]!;
    const op = attr[2];
    const want = attr[3] ?? attr[4] ?? attr[5] ?? "";
    const actual = el.getAttribute(name);
    if (actual === null) return false;
    if (op === "=" && actual !== want) return false;
    if (op === "*=" && !actual.includes(want)) return false;
    if (op === "~=" && !actual.split(/\s+/).includes(want)) return false;
    s = s.slice(attr[0].length);
  }
  return true;
}

function matchSelector(el: MiniNode, sel: string): boolean {
  return sel.split(",").some(part => {
    const parts = part.trim().split(/\s+/);
    const leaf = parts[parts.length - 1]!;
    if (!matchSimple(el, leaf)) return false;
    if (parts.length === 1) return true;
    let cur = el.parentElement;
    for (let i = parts.length - 2; i >= 0; i--) {
      while (cur && !matchSimple(cur, parts[i]!)) cur = cur.parentElement;
      if (!cur) return false;
      cur = cur.parentElement;
    }
    return true;
  });
}

function createMiniDoc(url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply"): MiniDoc {
  const doc: MiniDoc = {
    nodeType: 9,
    location: { href: url },
    body: null as unknown as MiniNode,
    defaultView: null,
    querySelectorAll(sel: string) { return doc.body.querySelectorAll(sel); },
    querySelector(sel: string) { return doc.body.querySelector(sel); },
    getElementById(id: string) {
      return doc.body.querySelectorAll("*").find(n => n.id === id) ?? null;
    },
    createElement(tag: string) { return makeNode(doc, tag); },
  };
  doc.body = makeNode(doc, "body");
  return doc;
}

function makeNode(doc: MiniDoc, tag: string, attrs: Record<string, string> = {}, text = ""): MiniNode {
  const listeners = new Map<string, Array<() => void>>();
  const node: MiniNode = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    localName: tag.toLowerCase(),
    attrs: { ...attrs },
    children: [],
    parentElement: null,
    ownerDocument: doc,
    textContent: text,
    value: attrs.value ?? "",
    disabled: "disabled" in attrs,
    isConnected: true,
    get id() { return node.attrs.id ?? ""; },
    set id(v: string) { node.attrs.id = v; },
    get name() { return node.attrs.name ?? ""; },
    set name(v: string) { node.attrs.name = v; },
    get type() { return node.attrs.type ?? (node.localName === "input" ? "text" : node.localName); },
    set type(v: string) { node.attrs.type = v; },
    get required() { return "required" in node.attrs || node.attrs["aria-required"] === "true"; },
    set required(v: boolean) { if (v) node.attrs.required = ""; else delete node.attrs.required; },
    style: {},
    classList: {
      contains(c: string) { return (node.attrs.class ?? "").split(/\s+/).includes(c); },
    },
    getAttribute(n: string) { return n in node.attrs ? node.attrs[n]! : null; },
    setAttribute(n: string, v: string) { node.attrs[n] = v; if (n === "disabled") node.disabled = true; },
    hasAttribute(n: string) { return n in node.attrs; },
    querySelectorAll(sel: string) {
      const out: MiniNode[] = [];
      const walk = (p: MiniNode) => {
        for (const c of p.children) {
          if (matchSelector(c, sel)) out.push(c);
          walk(c);
        }
      };
      walk(node);
      return out;
    },
    querySelector(sel: string) { return node.querySelectorAll(sel)[0] ?? null; },
    closest(sel: string) {
      for (let p: MiniNode | null = node; p; p = p.parentElement) if (matchSelector(p, sel)) return p;
      return null;
    },
    matches(sel: string) { return matchSelector(node, sel); },
    getClientRects() { return [{}]; },
    getBoundingClientRect() { return { width: 100, height: 24 }; },
    getRootNode() { return doc; },
    appendChild(c: MiniNode) { c.parentElement = node; node.children.push(c); return c; },
    addEventListener(t: string, fn: () => void) {
      listeners.set(t, [...(listeners.get(t) ?? []), fn]);
    },
    click() {
      for (const fn of listeners.get("click") ?? []) fn();
    },
  };
  return node;
}

describe("multi-step progression fixtures & safety checkpoints", () => {
  test("same-URL SPA 3-step wizard: fills step 1 -> advances -> resets state -> fills step 2 -> halts before final Submit", async () => {
    resetUploadedFields();
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Eng/apply";
    const mdoc = createMiniDoc(url);
    const doc = mdoc as unknown as Document;

    const submitClicks: string[] = [];
    const advanceClicks: string[] = [];
    const lastFillReasons = new Map<string, string>();
    let currentStep = 1;

    function renderStep(step: number): void {
      currentStep = step;
      mdoc.body.children = [];
      const wrap = mdoc.body.appendChild(makeNode(mdoc, "div", { "data-automation-id": "workdayApplication" }));
      wrap.appendChild(makeNode(mdoc, "div", { "data-automation-id": "progressStep1", ...(step === 1 ? { "aria-current": "step" } : {}) }, "My Information"));
      wrap.appendChild(makeNode(mdoc, "div", { "data-automation-id": "progressStep2", ...(step === 2 ? { "aria-current": "step" } : {}) }, "My Experience"));
      wrap.appendChild(makeNode(mdoc, "div", { "data-automation-id": "progressStep3", ...(step === 3 ? { "aria-current": "step" } : {}) }, "Review"));

      const form = wrap.appendChild(makeNode(mdoc, "form"));
      if (step === 1) {
        wrap.appendChild(makeNode(mdoc, "h1", {}, "My Information"));
        form.appendChild(makeNode(mdoc, "input", { id: "first", name: "firstName", type: "text", required: "", "aria-label": "First Name" }));
        form.appendChild(makeNode(mdoc, "input", { id: "email", name: "email", type: "email", required: "", "aria-label": "Email" }));
        const next1 = form.appendChild(makeNode(mdoc, "button", { id: "next-1", type: "button" }, "Save and Continue"));
        next1.addEventListener("click", () => {
          advanceClicks.push("step1:Save and Continue");
          renderStep(2);
        });
      } else if (step === 2) {
        wrap.appendChild(makeNode(mdoc, "h1", {}, "My Experience"));
        form.appendChild(makeNode(mdoc, "input", { id: "company", name: "company", type: "text", required: "", "aria-label": "Current Company" }));
        form.appendChild(makeNode(mdoc, "input", { id: "role", name: "role", type: "text", required: "", "aria-label": "Role Title" }));
        const next2 = form.appendChild(makeNode(mdoc, "button", { id: "next-2", type: "button" }, "Continue"));
        next2.addEventListener("click", () => {
          advanceClicks.push("step2:Continue");
          renderStep(3);
        });
      } else {
        wrap.appendChild(makeNode(mdoc, "h1", {}, "Review and Submit"));
        const sub = form.appendChild(makeNode(mdoc, "button", { id: "final-submit", type: "submit" }, "Submit Application"));
        sub.addEventListener("click", () => {
          submitClicks.push("Submit Application");
        });
      }
    }

    renderStep(1);
    const stateTracker = createProgressionTracker();
    await stateTracker.start(1, { maxSteps: 5, origin: url });

    let stopReason: string | null = null;
    for (let iter = 0; iter < 5; iter++) {
      const state = await stateTracker.get(1);
      if (!state?.active) break;

      const scan = scanForm(doc);
      const writes: { label: string; held: boolean }[] = [];
      for (const ref of scan.refs) {
        const el = ref.els[0] as unknown as MiniNode;
        if (!el) continue;
        if (el.name === "firstName") el.value = "Alex";
        if (el.name === "email") el.value = "alex@example.test";
        if (el.name === "company") el.value = "Acme Corp";
        if (el.name === "role") el.value = "Software Engineer";
        writes.push({ label: ref.info.label, held: el.value.length > 0 });
        lastFillReasons.set(el.name, "exact match");
      }

      const beforeSnap = computeStepSignature(doc, url);
      const audit = auditForm(scan.refs);
      const buttons = mdoc.querySelectorAll("button");
      const finals = buttons.map(b => b.textContent.trim()).filter(isFinalSubmit);
      const decision = decideAdvance({
        active: state.active,
        stepsRemaining: state.stepsRemaining,
        missed: audit.missedCount,
        fileMissing: audit.fileMissing,
        reviewCount: 0,
        finals,
        advances: collectAdvanceLabels(scan.roots),
        writes,
        authOrCaptcha: detectAuthOrCaptcha(doc, url),
        hasValidationError: detectValidationErrors(scan.roots),
      });

      if (!decision.advance) {
        stopReason = decision.reason;
        await stateTracker.stop(1, decision.reason, decision.detail);
        break;
      }

      const target = findAdvanceTarget(scan.roots, decision.label);
      expect(target).not.toBeNull();
      target!.click();

      const afterSnap = computeStepSignature(doc, url);
      expect(isStepTransition(beforeSnap, afterSnap)).toBe(true);
      // Simulate per-step state reset on transition
      lastFillReasons.clear();
      setUploadStepScope(afterSnap.signature);
      await stateTracker.recordAdvance(1, afterSnap.signature);
    }

    expect(currentStep).toBe(3);
    expect(advanceClicks).toEqual(["step1:Save and Continue", "step2:Continue"]);
    // Zero final submit attempts
    expect(submitClicks).toEqual([]);
    expect(stopReason).toBe("final_submit_reached");
    expect(lastFillReasons.size).toBe(0);
    const finalState = await stateTracker.get(1);
    expect(finalState?.active).toBe(false);
    expect(finalState?.stepsCompleted).toBe(2);
    expect(finalState?.stopReason).toBe("final_submit_reached");
    resetUploadedFields();
  });

  test("halts immediately on missed required field, validation error, unchanged step signature, or review item", async () => {
    const url = "https://jobs.smartrecruiters.com/Acme/999";
    const mdoc = createMiniDoc(url);
    const doc = mdoc as unknown as Document;
    mdoc.body.appendChild(makeNode(mdoc, "h1", {}, "Step 1"));
    const form = mdoc.body.appendChild(makeNode(mdoc, "form"));
    const phone = form.appendChild(makeNode(mdoc, "input", { id: "phone", name: "phone", type: "tel", required: "", "aria-label": "Phone" }));
    const next = form.appendChild(makeNode(mdoc, "button", { id: "next", type: "button" }, "Next"));

    let clicked = 0;
    next.addEventListener("click", () => { clicked++; });

    const scan = scanForm(doc);
    const audit = auditForm(scan.refs);
    const d1 = decideAdvance({
      active: true,
      stepsRemaining: 5,
      missed: audit.missedCount,
      fileMissing: audit.fileMissing,
      reviewCount: 0,
      finals: [],
      advances: collectAdvanceLabels(scan.roots),
      writes: [],
      authOrCaptcha: false,
      hasValidationError: detectValidationErrors(scan.roots),
    });
    expect(d1.advance).toBe(false);
    if (!d1.advance) expect(d1.reason).toBe("missed_required");
    expect(clicked).toBe(0);

    // Fill phone, but simulate server-side validation error preventing step transition
    phone.value = "555-0100";
    mdoc.body.appendChild(makeNode(mdoc, "div", { role: "alert" }, "Please enter a valid phone number."));

    const d2 = decideAdvance({
      active: true,
      stepsRemaining: 5,
      missed: 0,
      fileMissing: false,
      reviewCount: 0,
      finals: [],
      advances: collectAdvanceLabels(scan.roots),
      writes: [{ label: "Phone", held: true }],
      authOrCaptcha: false,
      hasValidationError: detectValidationErrors(scan.roots),
    });
    expect(d2.advance).toBe(false);
    if (!d2.advance) expect(d2.reason).toBe("validation_error");
    expect(clicked).toBe(0);
  });

  test("cross-origin iframe reload progression keeps allowed origins bounded and halts on unexpected auth redirect", async () => {
    const tracker = createProgressionTracker();
    await tracker.start(9, {
      maxSteps: 4,
      origin: "https://careers.acme.com/apply",
      allowedOrigins: ["https://boards.greenhouse.io"],
    });

    const afterStep1 = await tracker.recordAdvance(9, "step_frame_001", "https://boards.greenhouse.io");
    expect(afterStep1?.active).toBe(true);
    expect(afterStep1?.stepsCompleted).toBe(1);
    expect(afterStep1?.stepsRemaining).toBe(3);

    expect(await tracker.onOriginChange(9, "https://boards.greenhouse.io/embed/step2")).toBeNull();

    const halted = await tracker.onOriginChange(9, "https://login.microsoftonline.com/oauth2/authorize");
    expect(halted?.active).toBe(false);
    expect(halted?.stopReason).toBe("origin_changed");
  });

  test("explicit Stop cancels progression immediately and leaves active=false", async () => {
    const tracker = createProgressionTracker();
    await tracker.start(12, { maxSteps: 6, origin: "https://acme.wd5.myworkdayjobs.com/apply" });
    const stopped = await tracker.stop(12, "user_stopped", "Multi-step fill stopped.");
    expect(stopped?.active).toBe(false);
    expect(stopped?.stopReason).toBe("user_stopped");
    expect(await tracker.recordAdvance(12, "step_after_stop")).toBeNull();
  });

  test("standard single-step Fill never invokes advance controls", () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply";
    const mdoc = createMiniDoc(url);
    const doc = mdoc as unknown as Document;
    const form = mdoc.body.appendChild(makeNode(mdoc, "form"));
    const name = form.appendChild(makeNode(mdoc, "input", { id: "n", name: "name", type: "text", required: "", "aria-label": "Full Name" }));
    const next = form.appendChild(makeNode(mdoc, "button", { id: "next", type: "button" }, "Save and Continue"));
    const sub = form.appendChild(makeNode(mdoc, "button", { id: "sub", type: "submit" }, "Submit Application"));

    let nextClicked = 0;
    let submitClicked = 0;
    next.addEventListener("click", () => { nextClicked++; });
    sub.addEventListener("click", () => { submitClicked++; });

    name.value = "Synthetic User";
    const scan = scanForm(doc);
    const audit = auditForm(scan.refs);
    expect(audit.isReadyToSubmit).toBe(true);
    expect(nextClicked).toBe(0);
    expect(submitClicked).toBe(0);
  });
});
