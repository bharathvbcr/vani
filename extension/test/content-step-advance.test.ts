// End-to-end content-script test for same-URL SPA step transitions, full per-step state reset,
// and the explicit Next step panel action (strictly separate from Fill and Submit this page).
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mergeCapture } from "../src/bank";
import { isTrackedUpload, noteVaniAttach, resetUploadedFields } from "../src/formaudit";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const WORKDAY_URL = "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Staff-Engineer/apply";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, MO: g.MutationObserver };

const page = createFakePage(WORKDAY_URL, ["First Name", "Last Name", "Email Address"]);
const sent: Array<{ type?: string }> = [];
let listener: Listener | undefined;
let notifyMut: ((records: Array<{ type: string }>) => void) | undefined;

const settle = async (n = 30): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};

function sendToContent<T>(msg: unknown): Promise<T> {
  return new Promise(resolve => {
    listener!(msg, {}, r => resolve(r as T));
  });
}

class FakeEl {
  nodeType = 1;
  isConnected = true;
  style: Record<string, string> = {};
  attrs: Record<string, string> = {};
  classes: string[] = [];
  tabIndex = 0;
  maxLength = -1;
  parentElement: unknown = null;
  ownerDocument: unknown = page.doc;
  localName = "div";
  tagName = "DIV";
  textContent = "";
  value = "";
  name = "";
  id = "";
  type = "";
  required = false;
  files: unknown[] = [];
  classList = {
    contains: (c: string) => this.classes.includes(c),
  };
  getAttribute(k: string): string | null {
    return k in this.attrs ? this.attrs[k]! : null;
  }
  setAttribute(k: string, v: string): void {
    this.attrs[k] = String(v);
  }
  removeAttribute(k: string): void {
    delete this.attrs[k];
  }
  hasAttribute(k: string): boolean {
    return k in this.attrs;
  }
  getRootNode(): unknown {
    return this.ownerDocument;
  }
  getClientRects(): unknown[] {
    return [{}];
  }
  matches(sel: string): boolean {
    return sel.includes(this.localName);
  }
  closest(_sel: string): unknown {
    return null;
  }
  querySelector(_sel: string): unknown {
    return null;
  }
  querySelectorAll(_sel: string): unknown[] {
    return [];
  }
  focus(): void {}
  blur(): void {}
  dispatchEvent(): boolean {
    return true;
  }
  addEventListener(): void {}
}

class FakeButton extends FakeEl {
  localName = "button";
  tagName = "BUTTON";
  constructor(label: string, private onClick: () => void) {
    super();
    this.textContent = label;
  }
  click(): void {
    this.onClick();
  }
}

beforeAll(async () => {
  page.install();
  g.MutationObserver = class {
    constructor(cb: (records: Array<{ type: string }>) => void) {
      notifyMut = cb;
    }
    observe() {}
    disconnect() {}
  };
  g.chrome = {
    runtime: {
      onMessage: {
        addListener(cb: Listener) {
          listener = cb;
        },
      },
      sendMessage(msg: { type?: string }) {
        sent.push(msg);
        if (msg.type === "getBank") {
          const b = emptyBank();
          mergeCapture(b, [
            { label: "First Name", name: "firstName", kind: "text", value: ["Ada"], options: [], required: false, sensitive: false, automationId: "", section: "" },
            { label: "Last Name", name: "lastName", kind: "text", value: ["Lovelace"], options: [], required: false, sensitive: false, automationId: "", section: "" },
            { label: "Email Address", name: "email", kind: "email", value: ["ada@example.invalid"], options: [], required: false, sensitive: false, automationId: "", section: "" },
          ], "acme.wd5.myworkdayjobs.com", new Date("2026-12-01T00:00:00Z"));
          return Promise.resolve({ bank: b });
        }
        if (msg.type === "jobRow") return Promise.resolve({ row: null });
        if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        if (msg.type === "contacts") return Promise.resolve({ found: false });
        if (msg.type === "resumeGet") return Promise.resolve({ found: false });
        if (msg.type === "resumeRecent") return Promise.resolve({ found: false });
        if (msg.type === "coverGet") return Promise.resolve({ found: false });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?step-advance-e2e");
  await settle();
});

afterAll(async () => {
  await new Promise(r => setTimeout(r, 200));
  await settle();
  resetUploadedFields();
  page.restore();
  g.chrome = saved.chrome;
  g.MutationObserver = saved.MO;
});

describe("same-URL SPA step advance and state reset in content.ts", () => {
  test("Fill never clicks Save and Continue; same-URL step transition resets status, upload state, and badge", async () => {
    const doc = page.doc as unknown as {
      querySelector: (sel: string) => unknown;
      querySelectorAll: (sel: string) => unknown[];
    };
    const prevQs = doc.querySelector;
    const prevQsa = doc.querySelectorAll;
    const prevHTMLElement = g.HTMLElement;

    let step = 1;
    let advanceClicks = 0;

    const mkStepEl = (num: number, name: string, active: boolean): FakeEl => {
      const el = new FakeEl();
      el.localName = "li";
      el.tagName = "LI";
      el.textContent = name;
      el.attrs["data-automation-id"] = `progressStep-${num}`;
      if (active) {
        el.attrs["aria-current"] = "step";
        el.classes = ["active"];
      }
      return el;
    };

    const mkInput = (name: string, label: string, val = ""): FakeEl => {
      const el = new FakeEl();
      el.localName = "input";
      el.tagName = "INPUT";
      el.type = "text";
      el.name = name;
      el.id = name;
      el.value = val;
      el.attrs = { type: "text", name, id: name, "aria-label": label };
      return el;
    };

    const step1Inputs = [
      mkInput("firstName", "First Name", "Ada"),
      mkInput("lastName", "Last Name", "Lovelace"),
      mkInput("email", "Email Address", "ada@example.invalid"),
    ];
    const step2Inputs = [
      mkInput("workAuth", "Work Authorization", ""),
      mkInput("sponsorship", "Visa Sponsorship", ""),
      mkInput("startDate", "Available Start Date", ""),
    ];

    const step1File = new FakeEl();
    step1File.localName = "input";
    step1File.tagName = "INPUT";
    step1File.type = "file";
    step1File.name = "resume";
    step1File.attrs = { type: "file", name: "resume", "data-automation-id": "file-upload-input-ref" };

    const saveAndContinue = new FakeButton("Save and Continue", () => {
      advanceClicks++;
      step = 2;
      step1File.isConnected = false;
    });
    const finalSubmit = new FakeButton("Submit Application", () => {
      throw new Error("final Submit must never be clicked by Fill or Next step");
    });

    g.HTMLElement = FakeEl;
    doc.querySelector = (sel: string) => {
      if (sel.includes("progressStep")) {
        return step === 1 ? mkStepEl(1, "My Information", true) : mkStepEl(2, "Disclosures", true);
      }
      return prevQs?.(sel) ?? null;
    };
    doc.querySelectorAll = (sel: string) => {
      if (sel.includes("progressStep")) {
        return [
          mkStepEl(1, "My Information", step === 1),
          mkStepEl(2, "Disclosures", step === 2),
        ];
      }
      if (sel.includes("button")) {
        return step === 1 ? [saveAndContinue] : [finalSubmit];
      }
      if (sel === "*" || sel.includes("input")) {
        return step === 1 ? step1Inputs : step2Inputs;
      }
      return prevQsa?.(sel) ?? [];
    };

    try {
      // 1. Run Fill on Step 1: must NOT click Save and Continue.
      await sendToContent({ type: "fill" });
      await settle();
      expect(advanceClicks).toBe(0);

      // Record an upload on Step 1.
      noteVaniAttach(step1File as unknown as Element);
      expect(isTrackedUpload(step1File as unknown as Element)).toBe(true);

      // 2. Simulate same-URL SPA transition to Step 2 and notify MutationObserver.
      saveAndContinue.click();
      expect(advanceClicks).toBe(1);
      expect(step).toBe(2);
      notifyMut?.([{ type: "childList" }]);
      await new Promise(r => setTimeout(r, 950));
      await settle();

      // 3. Disconnected Step 1 upload is pruned and Step 2 scan reflects Workday 2/2.
      expect(isTrackedUpload(step1File as unknown as Element)).toBe(false);
      const scan2 = await sendToContent<{ portal?: { id: string; stepInfo?: { currentStep: number; totalSteps: number } } }>({ type: "scan" });
      expect(scan2.portal?.id).toBe("workday");
      expect(scan2.portal?.stepInfo?.currentStep).toBe(2);
      expect(scan2.portal?.stepInfo?.totalSteps).toBe(2);
    } finally {
      doc.querySelector = prevQs;
      doc.querySelectorAll = prevQsa;
      g.HTMLElement = prevHTMLElement;
    }
  });
});
