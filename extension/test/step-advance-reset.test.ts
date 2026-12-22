// Multi-step progression, unified SPA step reset, cross-portal stepInfo, and decideAdvance tests.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { isTrackedUpload, noteVaniAttach, onStepUploadTransition, resetUploadedFields, setUploadStep } from "../src/formaudit";
import { detectPortal } from "../src/portal";
import { decideAdvance, hasAuthOrCaptchaGate, isNotASubmit } from "../src/submit";
import { captureStepSnapshot, computeStepSignature, createTracker, isStepTransition } from "../src/tracker";
import { emptyBank } from "../src/types";

const FIXTURES_DIR = join(import.meta.dir, "fixtures");

interface MockNode {
  tag: string;
  localName: string;
  tagName: string;
  attrs: Record<string, string>;
  classes: string[];
  textContent: string;
  value?: string;
  name?: string;
  id?: string;
  type?: string;
  src?: string;
  href?: string;
  isConnected: boolean;
  getAttribute(name: string): string | null;
  hasAttribute(name: string): boolean;
  classList: { contains(c: string): boolean };
}

function makeHtmlDoc(html: string) {
  const nodes: MockNode[] = [];
  const tagRegex = /<([a-zA-Z0-9]+)([^>]*)>/g;
  let match: RegExpExecArray | null;
  while ((match = tagRegex.exec(html)) !== null) {
    const tag = match[1]!.toLowerCase();
    const attrString = match[2]!;
    const start = match.index + match[0].length;
    const closing = `</${tag}>`;
    const end = html.indexOf(closing, start);
    const textContent = end !== -1 ? html.slice(start, end).replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim() : "";
    const attrs: Record<string, string> = {};
    const attrRegex = /([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
    let attrMatch: RegExpExecArray | null;
    while ((attrMatch = attrRegex.exec(attrString)) !== null) {
      const key = attrMatch[1]!.toLowerCase();
      const val = attrMatch[2] ?? attrMatch[3] ?? attrMatch[4] ?? "";
      attrs[key] = val;
    }
    const classList = (attrs["class"] || "").split(/\s+/).filter(Boolean);
    nodes.push({
      tag,
      localName: tag,
      tagName: tag.toUpperCase(),
      attrs,
      classes: classList,
      textContent,
      value: attrs["value"] ?? "",
      name: attrs["name"] ?? "",
      id: attrs["id"] ?? "",
      type: attrs["type"] ?? "",
      src: attrs["src"] ?? "",
      href: attrs["href"] ?? "",
      isConnected: true,
      getAttribute(name: string) {
        const k = name.toLowerCase();
        return k in attrs ? attrs[k]! : null;
      },
      hasAttribute(name: string) {
        return name.toLowerCase() in attrs;
      },
      classList: {
        contains(c: string) {
          return classList.includes(c);
        },
      },
    });
  }

  function matchesSimple(node: MockNode, rawSel: string): boolean {
    const s = rawSel.trim();
    if (!s) return false;
    if (s.includes(",")) return s.split(",").some(p => matchesSimple(node, p));
    // Handle :not([type='hidden'])
    let rest = s;
    const notHidden = rest.match(/:not\(\[type=['"]?hidden['"]?\]\)/);
    if (notHidden) {
      if (node.getAttribute("type")?.toLowerCase() === "hidden") return false;
      rest = rest.replace(notHidden[0], "").trim();
    }
    // Handle descendant combinator (last token)
    if (rest.includes(" ")) {
      const parts = rest.split(/\s+/);
      rest = parts[parts.length - 1]!;
    }
    // Split tag + attribute/class/id
    const tagMatch = rest.match(/^([a-zA-Z0-9]+)/);
    if (tagMatch) {
      if (node.tag !== tagMatch[1]!.toLowerCase()) return false;
      rest = rest.slice(tagMatch[1]!.length);
    }
    if (!rest) return true;
    if (rest.startsWith("#")) return node.attrs["id"] === rest.slice(1);
    if (rest.startsWith(".")) return node.classList.contains(rest.slice(1));
    const attrMatches = [...rest.matchAll(/\[([a-zA-Z0-9_-]+)(?:(\*?=)['"]?([^'"\]]*)['"]?)?\]/g)];
    if (attrMatches.length > 0) {
      return attrMatches.every(m => {
        const [, attrName, op, expectedVal] = m;
        const actualVal = node.getAttribute(attrName!);
        if (actualVal === null) return false;
        if (!op) return true;
        if (op === "=") return actualVal === expectedVal;
        if (op === "*=") return actualVal.includes(expectedVal ?? "");
        return false;
      });
    }
    return false;
  }

  return {
    nodeType: 9,
    querySelector(sel: string) {
      return nodes.find(n => matchesSimple(n, sel)) ?? null;
    },
    querySelectorAll(sel: string) {
      return nodes.filter(n => matchesSimple(n, sel));
    },
  } as unknown as Document;
}

describe("decideAdvance non-submit step gate", () => {
  test("clicks when exactly one non-submit control matches isNotASubmit, zero missed, and all writes held", () => {
    expect(isNotASubmit("Save and Continue")).toBe(true);
    expect(isNotASubmit("Next")).toBe(true);
    expect(isNotASubmit("Continue")).toBe(true);
    expect(isNotASubmit("Review")).toBe(true);
    expect(isNotASubmit("Submit Application")).toBe(false);
    expect(isNotASubmit("Apply")).toBe(false);

    const res = decideAdvance({
      missed: 0,
      advances: ["Save and Continue"],
      finals: [],
      writes: [{ label: "First Name", held: true }, { label: "Email", held: true }],
    });
    expect(res).toEqual({ click: true, label: "Save and Continue" });
  });

  test("refuses when any final Submit control is present", () => {
    const res = decideAdvance({
      missed: 0,
      advances: ["Save and Continue"],
      finals: ["Submit Application"],
      writes: [],
    });
    expect(res.click).toBe(false);
    if (!res.click) expect(res.code).toBe("final_present");
  });

  test("refuses when multiple advance controls create ambiguity or none exist", () => {
    const multi = decideAdvance({
      missed: 0,
      advances: ["Save and Continue", "Next"],
      finals: [],
      writes: [],
    });
    expect(multi.click).toBe(false);
    if (!multi.click) expect(multi.code).toBe("controls");

    const none = decideAdvance({
      missed: 0,
      advances: [],
      finals: [],
      writes: [],
    });
    expect(none.click).toBe(false);
    if (!none.click) expect(none.code).toBe("controls");

    const applyOnly = decideAdvance({
      missed: 0,
      advances: ["Apply"],
      finals: [],
      writes: [],
    });
    expect(applyOnly.click).toBe(false);
    if (!applyOnly.click) expect(applyOnly.code).toBe("controls");
  });

  test("refuses when required fields are missed or audit did not run", () => {
    const missed = decideAdvance({
      missed: 2,
      advances: ["Next"],
      finals: [],
      writes: [],
    });
    expect(missed.click).toBe(false);
    if (!missed.click) expect(missed.code).toBe("audit");

    const noAudit = decideAdvance({
      missed: null,
      advances: ["Next"],
      finals: [],
      writes: [],
    });
    expect(noAudit.click).toBe(false);
    if (!noAudit.click) expect(noAudit.code).toBe("audit");
  });

  test("refuses when any written field failed readback", () => {
    const res = decideAdvance({
      missed: 0,
      advances: ["Continue"],
      finals: [],
      writes: [{ label: "Phone", held: false }],
    });
    expect(res.click).toBe(false);
    if (!res.click) {
      expect(res.code).toBe("readback");
      expect(res.detail).toContain("Phone");
    }
  });

  test("refuses when auth, MFA, or CAPTCHA gate is present", () => {
    const res = decideAdvance({
      missed: 0,
      advances: ["Continue"],
      finals: [],
      writes: [],
      authOrCaptcha: true,
    });
    expect(res.click).toBe(false);
    if (!res.click) expect(res.code).toBe("manual_gate");

    const pwDoc = makeHtmlDoc(`<form><input type="password" name="pw"></form>`);
    const captchaDoc = makeHtmlDoc(`<form><div class="g-recaptcha" data-sitekey="abc"></div></form>`);
    const cleanDoc = makeHtmlDoc(`<form><input type="text" name="firstName"></form>`);
    expect(hasAuthOrCaptchaGate([pwDoc])).toBe(true);
    expect(hasAuthOrCaptchaGate([captchaDoc])).toBe(true);
    expect(hasAuthOrCaptchaGate([cleanDoc])).toBe(false);
  });
});

describe("cross-portal stepInfo extraction", () => {
  test("extracts stepInfo from committed Step-2 HTML fixtures across Workday, SuccessFactors, iCIMS, SmartRecruiters, Taleo, and LinkedIn", () => {
    const cases: Array<{ file: string; url: string; portalId: string; expectedStep: number }> = [
      { file: "workday-acme-2026-12-step2.html", url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Engineer/apply", portalId: "workday", expectedStep: 2 },
      { file: "successfactors-acme-2026-12-step2.html", url: "https://career4.successfactors.com/career?career_ns=job_application", portalId: "successfactors", expectedStep: 2 },
      { file: "icims-acme-2026-12-step2.html", url: "https://careers-acme.icims.com/jobs/1234/apply", portalId: "icims", expectedStep: 2 },
      { file: "smartrecruiters-acme-2026-12-step2.html", url: "https://jobs.smartrecruiters.com/Acme/1234", portalId: "smartrecruiters", expectedStep: 2 },
      { file: "taleo-acme-2026-12-step2.html", url: "https://acme.taleo.net/careersection/ex/jobapply.ftl", portalId: "taleo", expectedStep: 2 },
      { file: "linkedin-acme-2026-12-step2.html", url: "https://www.linkedin.com/jobs/view/123456/", portalId: "linkedin", expectedStep: 2 },
    ];

    for (const c of cases) {
      const html = readFileSync(join(FIXTURES_DIR, c.file), "utf8");
      const doc = makeHtmlDoc(html);
      const info = detectPortal(doc, c.url);
      expect(info.id).toBe(c.portalId);
      expect(info.isMultiStep).toBe(true);
      expect(info.stepInfo).toBeDefined();
      expect(info.stepInfo?.currentStep).toBe(c.expectedStep);
      expect(info.stepInfo!.totalSteps).toBeGreaterThanOrEqual(c.expectedStep);
    }
  });

  test("extracts stepInfo from portal-specific steppers and standard ARIA steppers on generic_ats", () => {
    const srDoc = makeHtmlDoc(`
      <div data-smartrecruiters="1">
        <div data-test="step-1">Personal Info</div>
        <div data-test="step-2" aria-current="step">Experience</div>
        <div data-test="step-3">Review</div>
      </div>
    `);
    const sr = detectPortal(srDoc, "https://jobs.smartrecruiters.com/Acme/apply");
    expect(sr.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Experience" });

    const sfDoc = makeHtmlDoc(`
      <div class="rcmApplication">
        <span class="sapMWizardStepTitle">Profile</span>
        <span class="sapMWizardStepTitle active">Qualifications</span>
        <span class="sapMWizardStepTitle">Review</span>
      </div>
    `);
    const sf = detectPortal(sfDoc, "https://career4.successfactors.com/career?career_ns=job_application");
    expect(sf.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Qualifications" });

    const icimsDoc = makeHtmlDoc(`
      <div class="iCIMS_Progress">
        <div class="iCIMS_Step">Profile</div>
        <div class="iCIMS_Step current">Questions</div>
      </div>
    `);
    const icims = detectPortal(icimsDoc, "https://careers-acme.icims.com/jobs/1/apply");
    expect(icims.stepInfo).toEqual({ currentStep: 2, totalSteps: 2, stepName: "Questions" });

    const taleoDoc = makeHtmlDoc(`
      <div id="taleoContent">
        <div class="train-stop">Resume</div>
        <div class="train-stop">Experience</div>
        <div class="train-stop active">Disclosures</div>
      </div>
    `);
    const taleo = detectPortal(taleoDoc, "https://acme.taleo.net/careersection/ex/jobapply.ftl");
    expect(taleo.stepInfo).toEqual({ currentStep: 3, totalSteps: 3, stepName: "Disclosures" });

    const liDoc = makeHtmlDoc(`
      <div class="jobs-easy-apply-modal">
        <progress value="2" max="4" aria-valuetext="Step 2 of 4: Resume"></progress>
        <form class="jobs-apply-form"><input name="phone"></form>
      </div>
    `);
    const li = detectPortal(liDoc, "https://www.linkedin.com/jobs/view/99/");
    expect(li.id).toBe("linkedin");
    expect(li.isMultiStep).toBe(true);
    expect(li.stepInfo).toEqual({ currentStep: 2, totalSteps: 4, stepName: "Step 2 of 4: Resume" });

    const genericAria = makeHtmlDoc(`
      <nav aria-label="Application steps">
        <div class="wizard-step">Contact</div>
        <div class="wizard-step" aria-current="step">Background</div>
        <div class="wizard-step">Review</div>
      </nav>
      <form><input name="a"><input name="b"><input name="c"></form>
    `);
    const gen = detectPortal(genericAria, "https://careers.custom-ats.example/apply");
    expect(gen.id).toBe("generic_ats");
    expect(gen.isMultiStep).toBe(true);
    expect(gen.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Background" });
  });
});

describe("formaudit step-scoped upload pruning across same-URL transitions", () => {
  test("prunes disconnected uploads and isolates same-name file inputs across same-URL steps", () => {
    resetUploadedFields();
    const loc = { origin: "https://acme.wd5.myworkdayjobs.com", pathname: "/en-US/Careers/job/Eng/apply" };
    const makeFileInput = (connected: boolean) => ({
      tagName: "INPUT",
      type: "file",
      name: "resume",
      id: "resume-upload",
      isConnected: connected,
      ownerDocument: { location: loc },
      getAttribute: (k: string) => (k === "data-automation-id" ? "file-upload-input-ref" : null),
    }) as unknown as Element & { isConnected: boolean };

    setUploadStep("workday|1/2:My Information|aaa11111");
    const step1Input = makeFileInput(true);
    noteVaniAttach(step1Input);
    expect(isTrackedUpload(step1Input)).toBe(true);

    // Same-URL SPA transition to Step 2: Step 1 input detaches, Step 2 mounts a new file input with the same name/automation-id.
    step1Input.isConnected = false;
    onStepUploadTransition("workday|2/2:Legal Disclosures|bbb22222");

    const step2Input = makeFileInput(true);
    expect(isTrackedUpload(step1Input)).toBe(false);
    expect(isTrackedUpload(step2Input)).toBe(false);

    // Uploading on Step 2 tracks Step 2 cleanly.
    noteVaniAttach(step2Input);
    expect(isTrackedUpload(step2Input)).toBe(true);
    resetUploadedFields();
  });
});

describe("tracker unified same-URL SPA step-change detection", () => {
  test("detects same-URL step transitions via stepInfo or form-field swap without false-triggering on repeater additions", () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Eng/apply";
    const step1Doc = makeHtmlDoc(`
      <ol>
        <li data-automation-id="progressStep-1" aria-current="step">My Information</li>
        <li data-automation-id="progressStep-2">Experience</li>
      </ol>
      <form>
        <input type="text" name="firstName" value="SECRET_PII_NAME">
        <input type="text" name="lastName" value="SECRET_PII_LAST">
        <input type="email" name="email" value="secret@example.com">
      </form>
    `);
    const step1WithRepeaterDoc = makeHtmlDoc(`
      <ol>
        <li data-automation-id="progressStep-1" aria-current="step">My Information</li>
        <li data-automation-id="progressStep-2">Experience</li>
      </ol>
      <form>
        <input type="text" name="firstName">
        <input type="text" name="lastName">
        <input type="email" name="email">
        <input type="text" name="middleName">
      </form>
    `);
    const step2Doc = makeHtmlDoc(`
      <ol>
        <li data-automation-id="progressStep-1">My Information</li>
        <li data-automation-id="progressStep-2" aria-current="step">Experience</li>
      </ol>
      <form>
        <input type="text" name="jobTitle">
        <input type="text" name="company">
        <textarea name="summary"></textarea>
      </form>
    `);

    const s1 = captureStepSnapshot(step1Doc, url);
    const s1Rep = captureStepSnapshot(step1WithRepeaterDoc, url);
    const s2 = captureStepSnapshot(step2Doc, url);

    // Signature must never contain user input values (PII-free).
    expect(s1.signature).not.toContain("SECRET_PII");
    expect(s1.signature).not.toContain("secret@example.com");

    // Adding a field on the same step does NOT trigger a step transition.
    expect(isStepTransition(s1, s1Rep)).toBe(false);
    // Advancing to Step 2 DOES trigger a step transition.
    expect(isStepTransition(s1, s2)).toBe(true);

    // Without stepper markup, swapping out the entire form still triggers a step transition.
    const noStepper1 = captureStepSnapshot(
      makeHtmlDoc(`<form><input name="a"><input name="b"><input name="c"></form>`),
      "https://careers.example.com/apply",
    );
    const noStepper1Plus1 = captureStepSnapshot(
      makeHtmlDoc(`<form><input name="a"><input name="b"><input name="c"><input name="d"></form>`),
      "https://careers.example.com/apply",
    );
    const noStepper2 = captureStepSnapshot(
      makeHtmlDoc(`<form><input name="x"><input name="y"><input name="z"></form>`),
      "https://careers.example.com/apply",
    );
    expect(isStepTransition(noStepper1, noStepper1Plus1)).toBe(false);
    expect(isStepTransition(noStepper1, noStepper2)).toBe(true);
    expect(computeStepSignature(step1Doc, url)).toBe(s1.signature);
  });

  test("createTracker emits 'step change' when same-URL DOM swaps from Step 1 to Step 2", () => {
    const url = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Eng/apply";
    let currentDoc = makeHtmlDoc(`
      <li data-automation-id="progressStep-1" aria-current="step">My Information</li>
      <li data-automation-id="progressStep-2">Disclosures</li>
      <form><input name="firstName"><input name="lastName"><input name="email"></form>
    `);
    const fakeWin = {
      location: { href: url },
      addEventListener() {},
      removeEventListener() {},
    };
    const proxyDoc = {
      nodeType: 9,
      defaultView: fakeWin,
      visibilityState: "visible",
      addEventListener() {},
      removeEventListener() {},
      querySelector: (sel: string) => currentDoc.querySelector(sel),
      querySelectorAll: (sel: string) => currentDoc.querySelectorAll(sel),
    } as unknown as Document;

    const g = globalThis as Record<string, unknown>;
    const prevMO = g.MutationObserver;
    let notifyMut: ((records: Array<{ type: string }>) => void) | undefined;
    g.MutationObserver = class {
      constructor(cb: (records: Array<{ type: string }>) => void) { notifyMut = cb; }
      observe() {}
      disconnect() {}
    };

    const steps: string[] = [];
    let domCount = 0;
    let timerFn: (() => void) | null = null;
    let nowMs = 0;
    try {
      const tracker = createTracker({
        doc: proxyDoc,
        host: "acme.wd5.myworkdayjobs.com",
        getBank: async () => emptyBank(),
        send: async () => ({ added: 0, updated: 0 }),
        onStep: reason => { steps.push(reason); },
        onDom: () => { domCount++; },
        clock: {
          now: () => nowMs,
          setTimer: fn => { timerFn = fn; return 1; },
          clearTimer: () => { timerFn = null; },
        },
      });

      const sig1 = tracker.stepSignature();
      expect(tracker.checkStep()).toBe(false);
      expect(steps).toEqual([]);

      // Swap DOM to Step 2 on the exact same URL and fire MutationObserver.
      currentDoc = makeHtmlDoc(`
        <li data-automation-id="progressStep-1">My Information</li>
        <li data-automation-id="progressStep-2" aria-current="step">Disclosures</li>
        <form><input name="workAuth"><input name="sponsorship"><input name="startDate"></form>
      `);
      notifyMut?.([{ type: "childList" }]);
      nowMs += 900;
      timerFn?.();

      expect(steps).toEqual(["step change"]);
      expect(domCount).toBe(1);
      expect(tracker.stepSignature()).not.toBe(sig1);
      tracker.dispose();
    } finally {
      g.MutationObserver = prevMO;
    }
  });
});
