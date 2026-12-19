import { describe, expect, test } from "bun:test";
import { decideAdvance, isSafeAdvanceControl } from "../src/submit";
import {
  collectAdvanceLabels,
  computeStepSignature,
  detectAuthOrCaptcha,
  detectValidationErrors,
  findAdvanceTarget,
  isStepTransition,
} from "../src/progression";
import {
  DEFAULT_STEP_BUDGET,
  MAX_STEP_BUDGET,
  PROGRESSION_TTL_MS,
  createProgressionTracker,
} from "../src/progression-state";

interface TestNode {
  nodeType: number;
  tagName: string;
  localName: string;
  attrs: Record<string, string>;
  children: TestNode[];
  parentElement: TestNode | null;
  ownerDocument: TestDoc;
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
  querySelectorAll(sel: string): TestNode[];
  querySelector(sel: string): TestNode | null;
  closest(sel: string): TestNode | null;
  matches(sel: string): boolean;
  getClientRects(): unknown[];
  getBoundingClientRect(): { width: number; height: number };
  getRootNode(): TestDoc;
  appendChild(c: TestNode): TestNode;
  addEventListener(type: string, fn: () => void): void;
  click(): void;
}

interface TestDoc {
  nodeType: number;
  location: { href: string };
  body: TestNode;
  defaultView: null;
  querySelectorAll(sel: string): TestNode[];
  querySelector(sel: string): TestNode | null;
  getElementById(id: string): TestNode | null;
  createElement(tag: string): TestNode;
}

function matchSimple(el: TestNode, raw: string): boolean {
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

function matchSelector(el: TestNode, sel: string): boolean {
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

function createTestDoc(url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply"): TestDoc {
  const doc: TestDoc = {
    nodeType: 9,
    location: { href: url },
    body: null as unknown as TestNode,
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

function makeNode(doc: TestDoc, tag: string, attrs: Record<string, string> = {}, text = ""): TestNode {
  const listeners = new Map<string, Array<() => void>>();
  const node: TestNode = {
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
      const out: TestNode[] = [];
      const walk = (p: TestNode) => {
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
      for (let p: TestNode | null = node; p; p = p.parentElement) if (matchSelector(p, sel)) return p;
      return null;
    },
    matches(sel: string) { return matchSelector(node, sel); },
    getClientRects() { return [{}]; },
    getBoundingClientRect() { return { width: 100, height: 24 }; },
    getRootNode() { return doc; },
    appendChild(c: TestNode) { c.parentElement = node; node.children.push(c); return c; },
    addEventListener(t: string, fn: () => void) {
      listeners.set(t, [...(listeners.get(t) ?? []), fn]);
    },
    click() {
      for (const fn of listeners.get("click") ?? []) fn();
    },
  };
  return node;
}

describe("non-submit advance gate (submit.ts)", () => {
  test("isSafeAdvanceControl accepts unambiguous non-submit advance controls and rejects all submit or ambiguous labels", () => {
    for (const safe of ["Next", "Continue", "Save and Continue", "Save & Continue", "Continue to Review"]) {
      expect(isSafeAdvanceControl(safe)).toBe(true);
    }
    for (const unsafe of [
      "Submit",
      "Submit Application",
      "Apply",
      "Apply Now",
      "Easy Apply",
      "Send Application",
      "Review and Submit",
      "Review & Submit",
      "Confirm and Submit",
      "Complete Application",
      "Finish",
      "Save",
      "Save Draft",
      "Save and Exit",
      "Back",
      "Cancel",
      "",
    ]) {
      expect(isSafeAdvanceControl(unsafe)).toBe(false);
    }
  });

  test("decideAdvance allows advance only when all safety invariants hold and exactly one safe advance control exists", () => {
    const ok = decideAdvance({
      active: true,
      stepsRemaining: 5,
      missed: 0,
      fileMissing: false,
      reviewCount: 0,
      finals: [],
      advances: ["Save and Continue"],
      writes: [{ label: "Email", held: true }],
      authOrCaptcha: false,
      hasValidationError: false,
    });
    expect(ok).toEqual({
      advance: true,
      label: "Save and Continue",
    });
  });

  test("decideAdvance halts with deterministic reason at every mandatory checkpoint", () => {
    const base = {
      active: true,
      stepsRemaining: 5,
      missed: 0,
      fileMissing: false,
      reviewCount: 0,
      finals: [] as string[],
      advances: ["Next"],
      writes: [{ label: "Email", held: true }],
      authOrCaptcha: false,
      hasValidationError: false,
    };

    const stopReason = (d: ReturnType<typeof decideAdvance>) => (d.advance ? null : d.reason);

    expect(stopReason(decideAdvance({ ...base, active: false }))).toBe("inactive");
    expect(stopReason(decideAdvance({ ...base, authOrCaptcha: true }))).toBe("auth_or_captcha");
    expect(stopReason(decideAdvance({ ...base, finals: ["Submit Application"] }))).toBe("final_submit_reached");
    expect(stopReason(decideAdvance({ ...base, stepsRemaining: 0 }))).toBe("step_cap");
    expect(stopReason(decideAdvance({ ...base, hasValidationError: true }))).toBe("validation_error");
    expect(stopReason(decideAdvance({ ...base, missed: null }))).toBe("missed_required");
    expect(stopReason(decideAdvance({ ...base, missed: 2 }))).toBe("missed_required");
    expect(stopReason(decideAdvance({ ...base, fileMissing: true }))).toBe("file_missing");
    expect(stopReason(decideAdvance({ ...base, reviewCount: 1 }))).toBe("needs_review");
    expect(stopReason(decideAdvance({ ...base, writes: [{ label: "Email", held: false }] }))).toBe("readback_failed");
    expect(stopReason(decideAdvance({ ...base, advances: [] }))).toBe("no_advance_control");
    expect(stopReason(decideAdvance({ ...base, advances: ["Apply", "Review and Submit"] }))).toBe("no_advance_control");
    expect(stopReason(decideAdvance({ ...base, advances: ["Next", "Continue"] }))).toBe("ambiguous_advance");
  });
});

describe("structural step signature & checkpoint detectors (progression.ts)", () => {
  test("computeStepSignature ignores user-entered values (non-PII) and changes on same-URL step transition", () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Eng/apply";
    const doc = createTestDoc(url);
    doc.body.appendChild(makeNode(doc, "h1", {}, "My Information"));
    const form = doc.body.appendChild(makeNode(doc, "form"));
    const fn = form.appendChild(makeNode(doc, "input", { id: "fn", name: "firstName", type: "text", "aria-label": "First Name" }));
    const em = form.appendChild(makeNode(doc, "input", { id: "em", name: "email", type: "email", "aria-label": "Email" }));
    form.appendChild(makeNode(doc, "button", { type: "button" }, "Save and Continue"));

    const sigEmpty = computeStepSignature(doc as unknown as Document, url);

    fn.value = "Synthetic Applicant";
    em.value = "applicant@example.test";
    const sigFilled = computeStepSignature(doc as unknown as Document, url);

    expect(sigFilled.signature).toBe(sigEmpty.signature);
    expect(sigFilled.signature).not.toContain("Synthetic");
    expect(sigFilled.signature).not.toContain("example.test");
    expect(isStepTransition(sigEmpty, sigFilled)).toBe(false);

    // Same URL, DOM swapped to Step 2
    doc.body.children = [];
    doc.body.appendChild(makeNode(doc, "h1", {}, "My Experience"));
    const form2 = doc.body.appendChild(makeNode(doc, "form"));
    form2.appendChild(makeNode(doc, "input", { id: "co", name: "company", type: "text", "aria-label": "Company" }));
    form2.appendChild(makeNode(doc, "input", { id: "ti", name: "title", type: "text", "aria-label": "Job Title" }));
    form2.appendChild(makeNode(doc, "button", { type: "button" }, "Save and Continue"));

    const sigStep2 = computeStepSignature(doc as unknown as Document, url);
    expect(sigStep2.signature).not.toBe(sigFilled.signature);
    expect(isStepTransition(sigFilled, sigStep2)).toBe(true);
  });

  test("detectAuthOrCaptcha detects sign-in URLs, password/OTP inputs, CAPTCHA frames, and auth headings", () => {
    const loginDoc = createTestDoc("https://acme.example/login");
    expect(detectAuthOrCaptcha(loginDoc as unknown as Document, "https://acme.example/login")).toBe(true);

    const pwDoc = createTestDoc();
    pwDoc.body.appendChild(makeNode(pwDoc, "input", { type: "password", name: "pw" }));
    expect(detectAuthOrCaptcha(pwDoc as unknown as Document)).toBe(true);

    const capDoc = createTestDoc();
    capDoc.body.appendChild(makeNode(capDoc, "iframe", { src: "https://www.google.com/recaptcha/api2/anchor" }));
    expect(detectAuthOrCaptcha(capDoc as unknown as Document)).toBe(true);

    const mfaDoc = createTestDoc();
    mfaDoc.body.appendChild(makeNode(mfaDoc, "h2", {}, "Two-Factor Verification"));
    expect(detectAuthOrCaptcha(mfaDoc as unknown as Document)).toBe(true);

    const normalDoc = createTestDoc();
    normalDoc.body.appendChild(makeNode(normalDoc, "h1", {}, "My Information"));
    normalDoc.body.appendChild(makeNode(normalDoc, "input", { type: "text", name: "first" }));
    expect(detectAuthOrCaptcha(normalDoc as unknown as Document)).toBe(false);
  });

  test("detectValidationErrors detects aria-invalid and visible alert banners", () => {
    const d1 = createTestDoc();
    d1.body.appendChild(makeNode(d1, "input", { "aria-invalid": "true", name: "email" }));
    expect(detectValidationErrors([d1 as unknown as Document])).toBe(true);

    const d2 = createTestDoc();
    d2.body.appendChild(makeNode(d2, "div", { role: "alert" }, "This field is required."));
    expect(detectValidationErrors([d2 as unknown as Document])).toBe(true);

    const d3 = createTestDoc();
    d3.body.appendChild(makeNode(d3, "div", { role: "status" }, "Saved"));
    expect(detectValidationErrors([d3 as unknown as Document])).toBe(false);
  });

  test("collectAdvanceLabels and findAdvanceTarget ignore final submit and disabled controls", () => {
    const doc = createTestDoc();
    doc.body.appendChild(makeNode(doc, "button", { type: "button", disabled: "" }, "Next"));
    doc.body.appendChild(makeNode(doc, "button", { type: "button" }, "Save and Continue"));
    doc.body.appendChild(makeNode(doc, "button", { type: "submit" }, "Submit Application"));
    doc.body.appendChild(makeNode(doc, "button", { type: "button" }, "Review and Submit"));

    const d = doc as unknown as Document;
    expect(collectAdvanceLabels([d])).toEqual(["Save and Continue"]);
    expect(findAdvanceTarget([d], "Save and Continue")?.textContent?.trim()).toBe("Save and Continue");
    expect(findAdvanceTarget([d], "Submit Application")).toBeNull();
    expect(findAdvanceTarget([d], "Review and Submit")).toBeNull();
  });
});

describe("ephemeral tab-scoped progression state machine (progression-state.ts)", () => {
  test("bounds step budget, tracks transitions without PII, expires on TTL, and halts on origin change", async () => {
    let clock = 1_000_000;
    const tracker = createProgressionTracker({ now: () => clock });

    const started = await tracker.start(42, { maxSteps: 999, origin: "https://acme.wd5.myworkdayjobs.com/en-US/apply" });
    expect(started.active).toBe(true);
    expect(started.stepsRemaining).toBe(MAX_STEP_BUDGET);
    expect(started.stepsCompleted).toBe(0);
    expect(started.origin).toBe("https://acme.wd5.myworkdayjobs.com");

    const after1 = await tracker.recordAdvance(42, "step_1111222233334444");
    expect(after1?.stepsCompleted).toBe(1);
    expect(after1?.stepsRemaining).toBe(MAX_STEP_BUDGET - 1);
    expect(after1?.lastSignature).toBe("step_1111222233334444");

    // Same origin does not stop progression
    expect(await tracker.onOriginChange(42, "https://acme.wd5.myworkdayjobs.com/en-US/step2")).toBeNull();

    // Unrelated origin stops progression immediately
    const stopped = await tracker.onOriginChange(42, "https://idp.okta.com/login");
    expect(stopped?.active).toBe(false);
    expect(stopped?.stopReason).toBe("origin_changed");

    // Default budget and TTL expiry
    const s2 = await tracker.start(43, { origin: "https://boards.greenhouse.io/acme/jobs/1" });
    expect(s2.stepsRemaining).toBe(DEFAULT_STEP_BUDGET);
    clock += PROGRESSION_TTL_MS + 1;
    expect(await tracker.get(43)).toBeNull();
  });

  test("clear removes tab state on tab close", async () => {
    const tracker = createProgressionTracker();
    await tracker.start(7, { origin: "https://jobs.lever.co/acme/1" });
    expect((await tracker.get(7))?.active).toBe(true);
    await tracker.clear(7);
    expect(await tracker.get(7)).toBeNull();
  });
});
