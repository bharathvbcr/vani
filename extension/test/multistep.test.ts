// Unit tests for multi-step flow state machine (multistep.ts), deterministic step-gate (stepgate.ts),
// dock Fill & Continue / Stop controls (pageui.ts), and Workday tip (portal.ts).
import { describe, expect, test } from "bun:test";
import {
  DEFAULT_MAX_STEPS,
  FLOW_TTL_MS,
  type MultiStepFlowRecord,
  aggregateStepEvaluations,
  computeStepSignature,
  createFlowStore,
} from "../src/multistep";
import {
  buildFieldDigest,
  detectAuthOrChallengeGate,
  detectVisibleValidationError,
  evaluatePageStep,
  hasDeterministicAdvanceControl,
  isAdvanceLabel,
  scanAdvanceControls,
} from "../src/stepgate";
import { auditForm } from "../src/formaudit";
import { detectPortal } from "../src/portal";
import { panel } from "../src/pageui";
import { isFinalSubmit } from "../src/applied";

class MiniEl {
  nodeType = 1;
  tagName: string;
  localName: string;
  attrs = new Map<string, string>();
  children: MiniEl[] = [];
  parentElement: MiniEl | null = null;
  style: Record<string, string> = {};
  listeners = new Map<string, Array<(ev: Event) => void>>();
  ownerDocument: MiniDoc;
  private ownText = "";
  value = "";
  checked = false;
  files: unknown = null;
  isConnected = true;

  constructor(doc: MiniDoc, tag: string, attrs: Record<string, string> = {}, text = "") {
    this.ownerDocument = doc;
    this.tagName = tag.toUpperCase();
    this.localName = tag.toLowerCase();
    for (const [k, v] of Object.entries(attrs)) this.attrs.set(k.toLowerCase(), v);
    this.ownText = text;
  }
  get type(): string { return this.attrs.get("type") ?? ""; }
  get name(): string { return this.attrs.get("name") ?? ""; }
  get id(): string { return this.attrs.get("id") ?? ""; }
  get required(): boolean { return this.attrs.has("required"); }
  get disabled(): boolean { return this.attrs.has("disabled"); }
  get hidden(): boolean { return this.attrs.has("hidden"); }
  get className(): string { return this.attrs.get("class") ?? ""; }
  set className(v: string) { this.attrs.set("class", v); }
  get textContent(): string { return this.ownText + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.ownText = v; this.children = []; }
  get innerText(): string { return this.textContent; }
  get classList() {
    const list = () => (this.attrs.get("class") ?? "").split(/\s+/).filter(Boolean);
    return {
      contains: (c: string) => list().includes(c),
      add: (c: string) => { const s = new Set(list()); s.add(c); this.attrs.set("class", [...s].join(" ")); },
      remove: (c: string) => { this.attrs.set("class", list().filter(x => x !== c).join(" ")); },
    };
  }
  getAttribute(k: string): string | null { return this.attrs.get(k.toLowerCase()) ?? null; }
  setAttribute(k: string, v: string): void { this.attrs.set(k.toLowerCase(), v); }
  removeAttribute(k: string): void { this.attrs.delete(k.toLowerCase()); }
  hasAttribute(k: string): boolean { return this.attrs.has(k.toLowerCase()); }
  appendChild(c: MiniEl): MiniEl { c.parentElement = this; this.children.push(c); return c; }
  append(...nodes: Array<MiniEl | string>): void {
    for (const n of nodes) {
      if (typeof n === "string") this.ownText += n;
      else this.appendChild(n);
    }
  }
  addEventListener(type: string, fn: (ev: Event) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }
  dispatchEvent(ev: Event): boolean {
    for (const fn of this.listeners.get(ev.type) ?? []) fn(ev);
    return true;
  }
  matches(selector: string): boolean {
    return selector.split(",").some(raw => {
      const s = raw.trim();
      if (!s) return false;
      const parts: string[] = [];
      let cur = "";
      let depth = 0;
      for (const ch of s) {
        if (ch === "[") depth++;
        else if (ch === "]") depth = Math.max(0, depth - 1);
        if (depth === 0 && /\s/.test(ch)) {
          if (cur) { parts.push(cur); cur = ""; }
        } else {
          cur += ch;
        }
      }
      if (cur) parts.push(cur);
      if (parts.length > 1) {
        const last = parts[parts.length - 1]!;
        if (!this.matchesSimple(last)) return false;
        let p = this.parentElement;
        const ancestorSel = parts.slice(0, -1).join(" ");
        while (p) {
          if (p.matches(ancestorSel)) return true;
          p = p.parentElement;
        }
        return false;
      }
      return this.matchesSimple(s);
    });
  }
  private matchesSimple(s: string): boolean {
    let rest = s;
    const tagMatch = /^[a-z0-9]+/i.exec(rest);
    if (tagMatch) {
      if (this.localName !== tagMatch[0].toLowerCase()) return false;
      rest = rest.slice(tagMatch[0].length);
    }
    while (rest.length > 0) {
      if (rest.startsWith(".")) {
        const m = /^\.([a-z0-9_-]+)/i.exec(rest);
        if (!m || !this.classList.contains(m[1]!)) return false;
        rest = rest.slice(m[0].length);
      } else if (rest.startsWith("#")) {
        const m = /^#([a-z0-9_-]+)/i.exec(rest);
        if (!m || this.id !== m[1]) return false;
        rest = rest.slice(m[0].length);
      } else if (rest.startsWith("[")) {
        const m = /^\[([a-z0-9_-]+)(?:([*~]?=)(?:"([^"]*)"|'([^']*)'|([^\]]*)))?(?:\s+[iI])?\]/.exec(rest);
        if (!m) return false;
        const attr = m[1]!.toLowerCase();
        const op = m[2];
        const expected = (m[3] ?? m[4] ?? m[5] ?? "").toLowerCase();
        const actual = this.attrs.get(attr);
        if (actual === undefined) return false;
        if (op === "=" && actual.toLowerCase() !== expected) return false;
        if (op === "*=" && !actual.toLowerCase().includes(expected)) return false;
        rest = rest.slice(m[0].length);
      } else {
        return false;
      }
    }
    return true;
  }
  closest(sel: string): MiniEl | null {
    let cur: MiniEl | null = this;
    while (cur) {
      if (cur.matches(sel)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }
  querySelectorAll(sel: string): MiniEl[] {
    const out: MiniEl[] = [];
    const walk = (n: MiniEl): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  querySelector(sel: string): MiniEl | null { return this.querySelectorAll(sel)[0] ?? null; }
}

class MiniDoc {
  nodeType = 9;
  body: MiniEl;
  documentElement: MiniEl;
  defaultView = null;
  constructor() {
    this.documentElement = new MiniEl(this, "html");
    this.body = new MiniEl(this, "body");
    this.documentElement.appendChild(this.body);
  }
  createElement(tag: string): MiniEl { return new MiniEl(this, tag); }
  createElementNS(_ns: string, tag: string): MiniEl { return new MiniEl(this, tag); }
  querySelectorAll(sel: string): MiniEl[] { return this.body.querySelectorAll(sel); }
  querySelector(sel: string): MiniEl | null { return this.body.querySelector(sel); }
  getElementById(id: string): MiniEl | null { return this.body.querySelector(`#${id}`); }
}

function fakeDoc(): MiniDoc { return new MiniDoc(); }
function makeEl(tag: string, attrs: Record<string, string> = {}, text = "", doc?: MiniDoc): MiniEl {
  return new MiniEl(doc ?? fakeDoc(), tag, attrs, text);
}

describe("createFlowStore (session-backed per-tab state machine)", () => {
  test("persists flow state across simulated worker restarts and clears on stop", async () => {
    let persisted: Record<string, MultiStepFlowRecord> = {};
    const backing = {
      load: async () => structuredClone(persisted),
      save: async (entries: Record<string, MultiStepFlowRecord>) => { persisted = structuredClone(entries); },
    };
    let now = 1_000_000;
    const store1 = createFlowStore({ store: backing, now: () => now });

    const started = await store1.start({
      tabId: 7,
      origin: "https://acme.wd5.myworkdayjobs.com",
      portalId: "workday",
    });
    expect(started).not.toBeNull();
    expect(started!.tabId).toBe(7);
    expect(started!.origin).toBe("https://acme.wd5.myworkdayjobs.com");
    expect(started!.portalId).toBe("workday");
    expect(started!.state).toBe("running");
    expect(started!.stepCount).toBe(0);
    expect(started!.maxSteps).toBe(DEFAULT_MAX_STEPS);
    expect(started!.expiresAt).toBe(now + FLOW_TTL_MS);

    const waiting = await store1.markWaiting(7, started!.flowId, "sig-step-1", true);
    expect(waiting?.state).toBe("waiting_transition");
    expect(waiting?.stepCount).toBe(1);
    expect(waiting?.lastStepSignature).toBe("sig-step-1");

    // Simulate MV3 service worker restart with a brand new store instance reading the same session backing.
    const store2 = createFlowStore({ store: backing, now: () => now + 1000 });
    const restored = await store2.get(7);
    expect(restored).not.toBeNull();
    expect(restored!.flowId).toBe(started!.flowId);
    expect(restored!.state).toBe("waiting_transition");
    expect(restored!.stepCount).toBe(1);
    expect(restored!.lastStepSignature).toBe("sig-step-1");

    // User Stop deletes the tab's session store entry.
    expect(await store2.clear(7)).toBe(true);
    expect(await store2.get(7)).toBeNull();
    expect(Object.keys(persisted)).toEqual([]);
  });

  test("expires idle flow records after 5-minute TTL and clears on origin mismatch", async () => {
    let now = 5_000_000;
    const store = createFlowStore({ now: () => now });
    const rec = await store.start({ tabId: 4, origin: "https://acme.wd5.myworkdayjobs.com", portalId: "workday" });
    expect(rec).not.toBeNull();

    // Same origin does not clear.
    expect(await store.clearIfOriginMismatch(4, "https://acme.wd5.myworkdayjobs.com")).toBeNull();
    expect(await store.get(4)).not.toBeNull();

    // Different origin clears and returns cleared record.
    const cleared = await store.clearIfOriginMismatch(4, "https://other.example.com");
    expect(cleared?.flowId).toBe(rec!.flowId);
    expect(await store.get(4)).toBeNull();

    // TTL expiration.
    const rec2 = await store.start({ tabId: 5, origin: "https://acme.wd5.myworkdayjobs.com", portalId: "workday" });
    expect(rec2).not.toBeNull();
    now += FLOW_TTL_MS + 1;
    expect(await store.get(5)).toBeNull();
  });
});

describe("stepgate deterministic button filtering and gate detection", () => {
  test("isAdvanceLabel matches Next / Continue / Save and Continue and strictly excludes isFinalSubmit", () => {
    for (const ok of ["Next", "Continue", "Save and Continue", "Save & Continue", "Save / Continue", "Save and Next", "Next Step", "Proceed"]) {
      expect([ok, isAdvanceLabel(ok)]).toEqual([ok, true]);
      expect([ok, isFinalSubmit(ok)]).toEqual([ok, false]);
    }
    for (const no of ["Submit", "Submit Application", "Send Application", "Back", "Previous", "Cancel", "Save", "Sign In", "Log in", "Review and Submit"]) {
      expect([no, isAdvanceLabel(no)]).toEqual([no, false]);
    }
  });

  test("scanAdvanceControls finds enabled Workday Save and Continue and excludes disabled/hidden/Vani UI/final Submit", () => {
    const doc = fakeDoc();
    const footer = makeEl("div", { "data-automation-id": "bottom-navigation-bar" });
    const saveCont = makeEl("button", { type: "button", "data-automation-id": "bottom-navigation-next-button" }, "Save and Continue");
    const back = makeEl("button", { type: "button" }, "Back");
    const disabledNext = makeEl("button", { type: "button", disabled: "" }, "Next");
    const hiddenCont = makeEl("button", { type: "button", hidden: "" }, "Continue");
    const vaniHost = makeEl("div", { "data-vani-ui": "" });
    const vaniBtn = makeEl("button", { type: "button" }, "Continue");
    vaniHost.appendChild(vaniBtn);

    footer.appendChild(back);
    footer.appendChild(saveCont);
    footer.appendChild(disabledNext);
    footer.appendChild(hiddenCont);
    doc.body.appendChild(footer);
    doc.body.appendChild(vaniHost);

    const scan = scanAdvanceControls(doc as unknown as Document);
    expect(scan.hasFinalSubmit).toBe(false);
    expect(scan.advanceControls.map(c => c.label)).toEqual(["Save and Continue"]);
    expect(hasDeterministicAdvanceControl(doc as unknown as Document)).toBe(true);

    // Adding a visible final Submit button marks hasFinalSubmit = true and disables deterministic advance.
    const submitBtn = makeEl("button", { type: "submit" }, "Submit Application");
    footer.appendChild(submitBtn);
    const scanWithSubmit = scanAdvanceControls(doc as unknown as Document);
    expect(scanWithSubmit.hasFinalSubmit).toBe(true);
    expect(hasDeterministicAdvanceControl(doc as unknown as Document)).toBe(false);
  });

  test("detects visible validation errors, CAPTCHA widgets, and MFA prompts", () => {
    const doc1 = fakeDoc();
    const err = makeEl("div", { role: "alert" }, "Please enter a valid email address.");
    doc1.body.appendChild(err);
    expect(detectVisibleValidationError(doc1 as unknown as Document)).toContain("valid email");

    const doc2 = fakeDoc();
    const captcha = makeEl("iframe", { src: "https://www.google.com/recaptcha/api2/anchor" });
    doc2.body.appendChild(captcha);
    expect(detectAuthOrChallengeGate(doc2 as unknown as Document)).toBe("captcha");

    const doc3 = fakeDoc();
    const otp = makeEl("input", { type: "text", autocomplete: "one-time-code" });
    doc3.body.appendChild(otp);
    expect(detectAuthOrChallengeGate(doc3 as unknown as Document)).toBe("mfa");
  });

  test("evaluatePageStep and aggregateStepEvaluations enforce all halt reasons", () => {
    const baseEval = {
      frameId: 0,
      missedCount: 0,
      fileMissing: false,
      validationError: null,
      authGate: null as "mfa" | "captcha" | null,
      hasFinalSubmit: false,
      advanceCount: 1,
      advanceLabel: "Save and Continue",
      stepSignature: "https://acme.wd5.myworkdayjobs.com/apply|1/3|2:text:first",
      hasFields: true,
    };

    expect(aggregateStepEvaluations([baseEval], { stepCount: 0, maxSteps: 12 }).action).toBe("advance");
    expect(aggregateStepEvaluations([{ ...baseEval, missedCount: 2 }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "missed_fields" });
    expect(aggregateStepEvaluations([{ ...baseEval, fileMissing: true }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "file_missing" });
    expect(aggregateStepEvaluations([{ ...baseEval, validationError: "Invalid phone" }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "validation_error" });
    expect(aggregateStepEvaluations([{ ...baseEval, authGate: "captcha" }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "mfa_or_captcha" });
    expect(aggregateStepEvaluations([{ ...baseEval, hasFinalSubmit: true }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "final_submit" });
    expect(aggregateStepEvaluations([{ ...baseEval, advanceCount: 0 }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "no_advance_button" });
    expect(aggregateStepEvaluations([{ ...baseEval, advanceCount: 2 }], { stepCount: 0, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "ambiguous_advance_buttons" });
    expect(aggregateStepEvaluations([baseEval], { stepCount: 12, maxSteps: 12 })).toMatchObject({ action: "halt", reason: "max_steps" });

    // Step signature changes when URL, stepInfo, or field digest changes.
    const s1 = computeStepSignature({ url: "https://a.example/apply", currentStep: 1, totalSteps: 3, fieldDigest: "1;text:first" });
    const s2 = computeStepSignature({ url: "https://a.example/apply", currentStep: 2, totalSteps: 3, fieldDigest: "1;text:first" });
    const s3 = computeStepSignature({ url: "https://a.example/apply", currentStep: 1, totalSteps: 3, fieldDigest: "1;text:work" });
    expect(s1).not.toBe(s2);
    expect(s1).not.toBe(s3);

    // End-to-end evaluatePageStep with auditForm on a form with a missing required field.
    const doc = fakeDoc();
    const form = makeEl("form", {}, "", doc);
    const reqInput = makeEl("input", { type: "text", name: "firstName", required: "", "aria-label": "First Name" }, "", doc);
    const nextBtn = makeEl("button", { type: "button" }, "Save and Continue", doc);
    form.appendChild(reqInput);
    form.appendChild(nextBtn);
    doc.body.appendChild(form);
    const refs = [{
      info: { label: "First Name", name: "firstName", automationId: "", kind: "text", required: true, options: [], value: [] },
      els: [reqInput as unknown as HTMLElement],
      widget: "input",
    }] as unknown as Parameters<typeof auditForm>[0];
    const audit = auditForm(refs);
    const ev = evaluatePageStep(doc as unknown as Document, refs, audit, "https://acme.wd5.myworkdayjobs.com/apply");
    expect(ev.missedCount).toBe(1);
    expect(ev.advanceCount).toBe(1);
    expect(buildFieldDigest(refs)).toContain("firstName");
  });
});

describe("floating dock Fill & Continue / Stop controls and Workday tip", () => {
  test("panel wires trusted-only Fill & Continue and Stop buttons and keeps Stop enabled while busy", () => {
    const doc = fakeDoc();
    let started = 0;
    let stopped = 0;
    const h = panel(doc as unknown as Document, {
      name: "Vani",
      onFill: () => {},
      onSave: () => {},
      onClear: () => {},
      onSuggest: () => {},
      onReview: () => {},
      onUndo: () => {},
      onClose: () => {},
      onFillContinue: () => { started++; },
      onStopFlow: () => { stopped++; },
    });

    // Hidden by default until multi-step is available.
    expect(h.fillContinue.hasAttribute("hidden")).toBe(true);
    expect(h.stopFlow.hasAttribute("hidden")).toBe(true);

    h.setMultiStep({ available: true, running: false });
    expect(h.fillContinue.hasAttribute("hidden")).toBe(false);
    expect(h.stopFlow.hasAttribute("hidden")).toBe(true);

    // Untrusted clicks are ignored.
    h.fillContinue.dispatchEvent({ type: "click", isTrusted: false } as unknown as Event);
    expect(started).toBe(0);

    // Trusted click triggers onFillContinue.
    h.fillContinue.dispatchEvent({ type: "click", isTrusted: true } as unknown as Event);
    expect(started).toBe(1);

    // Running state shows Stop and keeps it enabled even during setBusy(true).
    h.setMultiStep({ available: true, running: true });
    h.setBusy(true);
    expect(h.fillContinue.hasAttribute("hidden")).toBe(true);
    expect(h.stopFlow.hasAttribute("hidden")).toBe(false);
    expect(h.stopFlow.hasAttribute("disabled")).toBe(false);
    expect(h.fill.hasAttribute("disabled")).toBe(true);

    h.stopFlow.dispatchEvent({ type: "click", isTrusted: false } as unknown as Event);
    expect(stopped).toBe(0);
    h.stopFlow.dispatchEvent({ type: "click", isTrusted: true } as unknown as Event);
    expect(stopped).toBe(1);
  });

  test("Workday tip accurately explains Fill & Continue and manual final submission", () => {
    const info = detectPortal(null, "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Engineer/apply");
    expect(info.id).toBe("workday");
    expect(info.isMultiStep).toBe(true);
    expect(info.tips.join(" ")).toContain("Fill & Continue");
    expect(info.tips.join(" ").toLowerCase()).toContain("submit manually");
  });
});
