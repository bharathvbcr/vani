// Content-script tests for decoupled repeatApply/formNote on multi-step /apply pages without a JD,
// cross-origin iframe jobRow lookup, and async XHR confirmation via MutationObserver.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { byFill } from "../src/extract";
import { noteVaniAttach, resetUploadedFields } from "../src/formaudit";
import { DRAFT_VALUE_ATTR, clearDraftUserEdit } from "../src/readback";
import { toBase64 } from "../src/resume";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const APPLY_STEP = "https://boards.greenhouse.io/acme/apply/step-2";
const COVER_NAME = "Cover_Letter.pdf";
const COVER_PDF = new TextEncoder().encode("%PDF-1.4\n1 0 obj <<>> endobj\n%%EOF\n");

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, top: (globalThis as { window?: { top?: unknown } }).window?.top };

// No JSON-LD JobPosting and no job description: simulates a multi-step /apply page without a JD.
const page = createFakePage(APPLY_STEP, ["First Name", "Last Name", "Email Address"]);
const sent: Array<{ type?: string; url?: string }> = [];
let listener: Listener | undefined;

const settle = async (n = 30): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
const shown = (s: string): boolean => page.texts.some(t => t.includes(s));

function sendToContent<T>(msg: unknown): Promise<T> {
  return new Promise(resolve => { listener!(msg, {}, r => resolve(r as T)); });
}

beforeAll(async () => {
  page.install();
  // Simulate a cross-origin iframe (window.top !== window) to verify subframes still trigger jobRow!
  (page.view as Record<string, unknown>).top = {};
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendMessage(msg: { type?: string; url?: string }) {
        sent.push(msg);
        if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
        if (msg.type === "jobRow") {
          return Promise.resolve({
            row: null,
            repeatApply: {
              count: 2,
              windowDays: 60,
              latestTitle: "Senior Engineer",
              latestAt: "2026-10-01T00:00:00Z",
              text: "You applied to 2 other roles at Acme in the last 60 days.",
            },
            formNote: "Requires security clearance.",
          });
        }
        if (msg.type === "submitBegin") return Promise.resolve({ ok: true, attemptId: "att-ctx" });
        if (msg.type === "submitConfirm") return Promise.resolve({ ok: true });
        if (msg.type === "coverGet") {
          return Promise.resolve({
            found: true,
            name: COVER_NAME,
            body: "Dear Acme team, I am excited to apply.",
            pdf: toBase64(COVER_PDF),
            bytes: COVER_PDF.length,
          });
        }
        if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?submit-context");
  await settle();
});

afterAll(async () => {
  // A trusted input event (the draft user-edit tests) arms content.ts's 300 ms live-input rescan. Let it run against
  // this fake page: restored first, it fires during a later file with that file's document and fails a test there.
  await new Promise(r => setTimeout(r, 450));
  await settle();
  page.restore();
  g.chrome = saved.chrome;
});

describe("decoupled repeatApply and formNote on /apply and iframes", () => {
  test("a multi-step /apply iframe without a job description fetches jobRow, displays repeatApply & formNote, and leaves relevance undefined", async () => {
    expect(listener).toBeDefined();
    expect(sent.some(m => m.type === "jobRow" && m.url === APPLY_STEP)).toBe(true);
    const reply = await sendToContent<{ relevance?: unknown; repeatApply?: { count: number }; formNote?: string }>({ type: "scan" });
    expect(reply.relevance).toBeUndefined();
    expect(reply.repeatApply?.count).toBe(2);
    expect(reply.formNote).toBe("Requires security clearance.");
    expect(shown("You applied to 2 other roles at Acme in the last 60 days.")).toBe(true);
    expect(shown("Requires security clearance.")).toBe(true);
  });

  test("checkConfirm resolves { confirmed: true } when confirmation text appears asynchronously", async () => {
    const body = { innerText: "Loading..." };
    const doc = document as unknown as { body: { innerText: string } | null };
    const prevBody = doc.body;
    const prevMO = g.MutationObserver;
    let notify: (() => void) | undefined;
    g.MutationObserver = class {
      constructor(cb: () => void) { notify = cb; }
      observe() {}
      disconnect() {}
    };
    doc.body = body;
    try {
      const p = sendToContent<{ confirmed: boolean; attemptId?: string }>({ type: "checkConfirm", attemptId: "att-1" });
      setTimeout(() => {
        body.innerText = "Thank you for your application! We have received your application.";
        notify?.();
      }, 20);
      const res = await p;
      expect(res).toEqual({ confirmed: true, attemptId: "att-1" });
    } finally {
      doc.body = prevBody;
      g.MutationObserver = prevMO;
    }
  });

  test("checkConfirm resolves { confirmed: true } when post-redirect confirmation renders inside a same-origin child iframe", async () => {
    const doc = document as unknown as {
      body: { innerText: string } | null;
      querySelectorAll: (sel: string) => unknown[];
    };
    const prevBody = doc.body;
    const prevQsa = doc.querySelectorAll;
    const childDoc = {
      nodeType: 9,
      body: { innerText: "Thank you for your application! Your application has been received." },
      querySelectorAll: () => [],
    };
    doc.body = { innerText: "Careers portal frame" };
    doc.querySelectorAll = (sel: string) => (sel.includes("iframe") ? [{ contentDocument: childDoc }] : []);
    try {
      const res = await sendToContent<{ confirmed: boolean; attemptId?: string }>({ type: "checkConfirm", attemptId: "att-2" });
      expect(res).toEqual({ confirmed: true, attemptId: "att-2" });
    } finally {
      doc.body = prevBody;
      doc.querySelectorAll = prevQsa;
    }
  });
});

describe("armed submitPage readback and cover-letter integration workflows", () => {
  class FakeElement {
    nodeType = 1;
    isConnected = true;
    style: Record<string, string> = {};
    attrs: Record<string, string> = {};
    tabIndex = 0;
    maxLength = -1;
    parentElement: unknown = null;
    ownerDocument: unknown = page.doc;
    localName = "div";
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
    setAttribute(k: string, v: string): void { this.attrs[k] = String(v); }
    removeAttribute(k: string): void { delete this.attrs[k]; }
    hasAttribute(k: string): boolean { return k in this.attrs; }
    getRootNode(): unknown { return this.ownerDocument; }
    getClientRects(): unknown[] { return [{}]; }
    matches(sel: string): boolean { return sel.includes(this.localName); }
    closest(_sel: string): unknown { return null; }
    querySelector(_sel: string): unknown { return null; }
    querySelectorAll(_sel: string): unknown[] { return []; }
    focus(): void {}
    blur(): void {}
    dispatchEvent(): boolean { return true; }
    addEventListener(): void {}
  }

  class FakeButton extends FakeElement {
    localName = "button";
    constructor(public textContent: string, private onClick: () => void) { super(); }
    click(): void { this.onClick(); }
  }

  function withDom<T>(
    elements: unknown[],
    run: (submit: () => Promise<{ sent: boolean; code?: string; detail?: string }>) => Promise<T>,
  ): Promise<T> {
    const doc = page.doc as {
      body: { innerText: string; textContent: string } | null;
      querySelectorAll: (sel: string) => unknown[];
    };
    const prevBody = doc.body;
    const prevQsa = doc.querySelectorAll;
    const prevHTMLElement = g.HTMLElement;
    let bodyText = "Application form";
    const submitBtn = new FakeButton("Submit application", () => {
      bodyText = "Thank you for your application!";
    });
    g.HTMLElement = FakeElement;
    doc.body = {
      get innerText() { return bodyText; },
      get textContent() { return bodyText; },
    };
    doc.querySelectorAll = (sel: string) => {
      if (sel === "*") return elements;
      if (sel.includes("button")) return [submitBtn];
      return [];
    };
    const submit = () => {
      bodyText = "Application form";
      return sendToContent<{ sent: boolean; code?: string; detail?: string }>({ type: "submitPage", armed: true });
    };
    return run(submit).finally(() => {
      doc.body = prevBody;
      doc.querySelectorAll = prevQsa;
      g.HTMLElement = prevHTMLElement;
      resetUploadedFields();
    });
  }

  function makeControl(localName: string, attrs: Record<string, string>, extra: Record<string, unknown> = {}): FakeElement & Record<string, unknown> {
    const el = new FakeElement() as FakeElement & Record<string, unknown>;
    el.localName = localName;
    el.attrs = { ...attrs };
    Object.defineProperties(el, Object.getOwnPropertyDescriptors(extra));
    return el;
  }

  test("Workday required cover-letter upload passes when input.files is cleared with matching data-vani-file and upload item, and blocks when removed", async () => {
    let hasItem = true;
    const wdGroup = makeControl("div", {}, {
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
      querySelector: (sel: string) => (sel.includes("attachments-FileUpload") || sel.includes("select-files") ? makeControl("div", {}) : null),
      querySelectorAll: (sel: string) => (sel.includes("file-upload-item") && hasItem ? [makeControl("div", {})] : []),
    });
    const coverInput = makeControl(
      "input",
      {
        type: "file",
        "aria-label": "Cover Letter",
        "data-vani-file": `${COVER_NAME}\t${COVER_PDF.length}`,
      },
      {
        type: "file",
        required: true,
        files: [],
        parentElement: wdGroup,
        closest: (sel: string) => (sel === "[role=group]" ? wdGroup : null),
      },
    );
    noteVaniAttach(coverInput as unknown as Element);

    await withDom([coverInput], async submit => {
      expect(await submit()).toEqual({ sent: true });

      // User removes the uploaded item -> blocks submission (readback/cover)
      hasItem = false;
      const afterRemove = await submit();
      expect(afterRemove.sent).toBe(false);
      expect(["readback", "cover"]).toContain(afterRemove.code);
    });
  });

  test("drafted select choice passes submitPage while selected and blocks when silently reverted by the page", async () => {
    let selectedIndex = 1;
    const select = makeControl(
      "select",
      {
        "aria-label": "Work Authorization",
        "data-vani-draft": "1",
        [DRAFT_VALUE_ATTR]: JSON.stringify(["Yes"]),
      },
      {
        multiple: false,
        required: true,
        options: [{ value: "", text: "Select..." }, { value: "yes", text: "Yes" }, { value: "no", text: "No" }],
        get selectedIndex() { return selectedIndex; },
        get value() { return selectedIndex === 1 ? "yes" : selectedIndex === 2 ? "no" : ""; },
      },
    );

    await withDom([select], async submit => {
      expect(await submit()).toEqual({ sent: true });

      // Page silently reverts choice without user input -> blocks with readback
      selectedIndex = 2;
      const reverted = await submit();
      expect(reverted.sent).toBe(false);
      expect(reverted.code).toBe("readback");
    });
  });

  test("user-edited drafted textarea passes submitPage on trusted input while ignoring synthetic or in-fill events", async () => {
    let text = "Initial drafted answer.";
    const textarea = makeControl(
      "textarea",
      {
        "aria-label": "Why do you want to work here?",
        "data-vani-draft": "1",
        "data-vani-draft-text": "Initial drafted answer.",
      },
      {
        required: true,
        get value() { return text; },
        set value(v: string) { text = v; },
      },
    );

    await withDom([textarea], async submit => {
      // Synthetic event or event during byFill must NOT mark field user-edited
      text = "Silently overwritten by ATS";
      for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: false, target: textarea, composedPath: () => [textarea] });
      byFill(() => {
        for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: true, target: textarea, composedPath: () => [textarea] });
      });
      const blocked = await submit();
      expect(blocked.sent).toBe(false);
      expect(blocked.code).toBe("readback");

      // Trusted user edit marks field user-edited without removing data-vani-draft
      text = "My personalized answer after editing the draft.";
      for (const fn of page.docListeners.input ?? []) fn({ type: "input", isTrusted: true, target: textarea, composedPath: () => [textarea] });
      expect((textarea.attrs as Record<string, string>)["data-vani-draft"]).toBe("1");
      expect((textarea.attrs as Record<string, string>)["data-vani-draft-text"]).toBe("Initial drafted answer.");
      expect(await submit()).toEqual({ sent: true });

      clearDraftUserEdit(textarea as unknown as Element);
    });
  });
});
