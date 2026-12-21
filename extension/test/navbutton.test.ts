import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { classifyNavButton, type NavButtonClass } from "../src/navbutton";
import { detectPortal } from "../src/portal";
import { createTracker } from "../src/tracker";
import { emptyBank, type FieldInfo } from "../src/types";
import { createFakePage } from "./fakepage";

describe("classifyNavButton: 18-label verification matrix and four-class contract", () => {
  const matrix: ReadonlyArray<readonly [string, NavButtonClass]> = [
    // 8 final_submit labels
    ["Submit", "final_submit"],
    ["Submit application", "final_submit"],
    ["Send application", "final_submit"],
    ["Apply", "final_submit"],
    ["Apply Now", "final_submit"],
    ["Complete Application", "final_submit"],
    ["Finish & Submit", "final_submit"],
    ["Confirm & Submit", "final_submit"],
    // 3 non-application submit labels -> other
    ["Submit code", "other"],
    ["Submit feedback", "other"],
    ["Submit verification code", "other"],
    // 3 exit/draft labels from matrix + Exit -> save_exit
    ["Save & Exit", "save_exit"],
    ["Save Draft", "save_exit"],
    ["Save for Later", "save_exit"],
    ["Exit", "save_exit"],
    // Strict next_step allowlist
    ["Next", "next_step"],
    ["Continue", "next_step"],
    ["Save and Continue", "next_step"],
    ["Save & Continue", "next_step"],
    ["Review", "next_step"],
  ];

  test("maps every verification matrix label to its exact expected class", () => {
    for (const [label, expected] of matrix) {
      expect({ label, got: classifyNavButton(label) }).toEqual({ label, got: expected });
    }
  });

  test("never classifies exit, draft, later, or submit terms as next_step", () => {
    for (const label of [
      "Review and submit",
      "Save & Exit",
      "Save and Exit",
      "Save Draft",
      "Save as Draft",
      "Save for Later",
      "Exit",
      "Exit Application",
      "Next & Submit",
      "Continue to Submit",
      "Continue later",
      "Save",
    ]) {
      expect({ label, got: classifyNavButton(label) }).not.toEqual({ label, got: "next_step" });
    }
  });

  test("gates Apply and Apply Now on isATS and hasForm so job-board clicks stay safe", () => {
    for (const label of ["Apply", "Apply Now"]) {
      expect(classifyNavButton(label, { isATS: false, hasForm: false })).toBe("other");
      expect(classifyNavButton(label, { isATS: false, hasForm: true })).toBe("other");
      expect(classifyNavButton(label, { isATS: true, hasForm: false })).toBe("other");
      expect(classifyNavButton(label, { isATS: true, hasForm: true })).toBe("final_submit");
    }
    expect(classifyNavButton("Apply for this job", { isATS: true, hasForm: true })).toBe("other");
  });
});

describe("portal-step context on Workday fixtures and dom.html", () => {
  test("workday-acme-2026-12.html:L129 bottom-navigation-next-button with text Submit is final_submit and never next_step", () => {
    const html = readFileSync(join(import.meta.dir, "fixtures/workday-acme-2026-12.html"), "utf8");
    const match = html.match(/<button[^>]*data-automation-id="([^"]+)"[^>]*id="wd-submit"[^>]*>([^<]+)<\/button>/i);
    expect(match).not.toBeNull();
    const automationId = match![1]!;
    const label = match![2]!.trim();
    expect(automationId).toBe("bottom-navigation-next-button");
    expect(label).toBe("Save and Continue");

    expect(classifyNavButton("Submit", { automationId, isMultiStep: true })).toBe("final_submit");
    expect(classifyNavButton("Submit", {
      automationId,
      isMultiStep: true,
      stepInfo: { currentStep: 1, totalSteps: 4, stepName: "My Information" },
    })).toBe("final_submit");
    expect(classifyNavButton("Submit", {
      automationId,
      isMultiStep: true,
      stepInfo: { currentStep: 4, totalSteps: 4, stepName: "Review" },
    })).toBe("final_submit");
  });

  test("dom.html:L291 bottom-navigation-next-button with Save and Continue is next_step only when currentStep < totalSteps", () => {
    const html = readFileSync(join(import.meta.dir, "dom.html"), "utf8");
    const match = html.match(/<button[^>]*id="wd-next"[^>]*data-automation-id="([^"]+)"[^>]*>([^<]+)<\/button>/i);
    expect(match).not.toBeNull();
    const automationId = match![1]!;
    const label = match![2]!.trim();
    expect(automationId).toBe("bottom-navigation-next-button");
    expect(label).toBe("Save and Continue");

    // Intermediate Workday step detected by detectPortal -> next_step
    const stepDoc = {
      querySelector: () => null,
      querySelectorAll: (sel: string) => {
        if (!sel.includes("progressStep")) return [];
        return [
          { getAttribute: (k: string) => (k === "aria-current" ? "step" : null), textContent: "My Information" },
          { getAttribute: () => null, textContent: "My Experience" },
          { getAttribute: () => null, textContent: "Review" },
        ];
      },
    };
    const portal = detectPortal(stepDoc, "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Engineer/apply");
    expect(portal.id).toBe("workday");
    expect(portal.stepInfo).toEqual({ currentStep: 1, totalSteps: 3, stepName: "My Information" });
    expect(classifyNavButton(label, {
      automationId,
      isMultiStep: portal.isMultiStep,
      stepInfo: portal.stepInfo,
    })).toBe("next_step");

    // Fail closed on missing, unparseable, or final step indicators
    expect(classifyNavButton(label, { automationId, isMultiStep: true })).toBe("other");
    expect(classifyNavButton(label, { automationId })).toBe("other");
    expect(classifyNavButton(label, {
      automationId,
      isMultiStep: true,
      stepInfo: { currentStep: Number.NaN, totalSteps: 3 },
    })).toBe("other");
    expect(classifyNavButton(label, {
      automationId,
      isMultiStep: true,
      stepInfo: { currentStep: 3, totalSteps: 3, stepName: "Review" },
    })).toBe("other");
  });
});

describe("tracker click routing through shared four-class classifier", () => {
  function runClickHarness(href: string, inForm: boolean) {
    const page = createFakePage(href, ["First Name", "Last Name", "City"]);
    page.install();
    const prevQs = page.doc.querySelector;
    page.doc.querySelector = (sel: string) => (inForm && sel === "form" ? {} : prevQs?.(sel) ?? null);

    const sent: Array<{ fields: FieldInfo[]; final: boolean }> = [];
    let submits = 0;
    const steps: string[] = [];

    const tracker = createTracker({
      doc: page.doc as unknown as Document,
      host: new URL(href).hostname,
      getBank: async () => emptyBank(),
      send: async (fields, ctx) => {
        sent.push({ fields, final: ctx?.final === true });
        return { added: fields.length, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 };
      },
      onSubmit: () => { submits++; },
      onStep: reason => { steps.push(reason); },
      isTrusted: () => true,
    });

    const seedPending = (suffix = "1") => {
      for (const n of ["First Name", "Last Name", "City"]) {
        tracker.commit({
          label: n,
          kind: "text",
          value: [`v-${n}-${suffix}`],
          secret: false,
          selfId: false,
          options: [],
          required: false,
          autocomplete: "",
          name: n.toLowerCase().replace(/\s+/g, "_"),
          placeholder: "",
          section: "",
          type: "text",
        });
      }
    };

    const clickButton = (text: string, attrs: Record<string, string> = {}) => {
      const btn = {
        textContent: text,
        getAttribute: (k: string) => attrs[k] ?? null,
        closest: (sel: string) => {
          if (sel === "form") return inForm ? {} : null;
          if (sel.includes("button")) return btn;
          return null;
        },
      };
      const ev = {
        type: "click",
        isTrusted: true,
        composedPath: () => [btn],
      } as unknown as Event;
      for (const fn of page.docListeners.click ?? []) fn(ev);
    };

    const dispose = () => {
      tracker.dispose();
      page.restore();
    };

    return { tracker, dispose, seedPending, clickButton, sent, getSubmits: () => submits, steps };
  }

  test("clicking Save & Exit, Save Draft, or Save for Later flushes answers without firing onSubmit or onStep", async () => {
    for (const label of ["Save & Exit", "Save Draft", "Save for Later"]) {
      const h = runClickHarness("https://boards.greenhouse.io/acme/jobs/123", true);
      try {
        h.seedPending();
        h.clickButton(label);
        await new Promise(r => setTimeout(r, 20));
        expect(h.sent.length).toBe(1);
        expect(h.sent[0]!.final).toBe(false);
        expect(h.getSubmits()).toBe(0);
        expect(h.steps).toEqual([]);
      } finally {
        h.dispose();
      }
    }
  });

  test("final_submit triggers onSubmit, next_step triggers onStep, and non-application submit triggers neither", async () => {
    const h = runClickHarness("https://boards.greenhouse.io/acme/jobs/123", true);
    try {
      h.seedPending();
      h.clickButton("Submit code");
      h.clickButton("Submit feedback");
      h.clickButton("Submit verification code");
      await new Promise(r => setTimeout(r, 20));
      expect(h.sent.length).toBe(0);
      expect(h.getSubmits()).toBe(0);
      expect(h.steps).toEqual([]);

      h.clickButton("Next");
      await new Promise(r => setTimeout(r, 20));
      expect(h.sent.length).toBe(1);
      expect(h.sent[0]!.final).toBe(false);
      expect(h.getSubmits()).toBe(0);
      expect(h.steps).toEqual(["next"]);

      h.seedPending("2");
      h.clickButton("Confirm & Submit");
      await new Promise(r => setTimeout(r, 20));
      expect(h.sent.length).toBe(2);
      expect(h.sent[1]!.final).toBe(true);
      expect(h.getSubmits()).toBe(1);
      expect(h.steps).toEqual(["next"]);
    } finally {
      h.dispose();
    }
  });

  test("Apply on a job-board listing page does not fire onSubmit", async () => {
    const h = runClickHarness("https://www.linkedin.com/jobs/search/?keywords=engineer", false);
    try {
      h.seedPending();
      h.clickButton("Apply");
      h.clickButton("Apply Now");
      await new Promise(r => setTimeout(r, 20));
      expect(h.getSubmits()).toBe(0);
      expect(h.steps).toEqual([]);
    } finally {
      h.dispose();
    }
  });
});
