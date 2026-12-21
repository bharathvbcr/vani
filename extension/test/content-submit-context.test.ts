// Content-script tests for decoupled repeatApply/formNote on multi-step /apply pages without a JD,
// cross-origin iframe jobRow lookup, and async XHR confirmation via MutationObserver.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { byFill } from "../src/extract";
import { validateFillReport, type FillReport } from "../src/fillreportwire";
import { noteVaniAttach, resetUploadedFields } from "../src/formaudit";
import { getScanCoordinator } from "../src/scancache";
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
const sent: Array<{ type?: string; url?: string; attemptId?: string; abort?: boolean; report?: FillReport }> = [];
let listener: Listener | undefined;
let submitBeginReply: () => Record<string, unknown> = () => ({ ok: true, attemptId: "attempt-default" });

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
        if (msg.type === "submitBegin") return Promise.resolve(submitBeginReply());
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
        if (msg.type === "contacts") return Promise.resolve({ found: false });
        if (msg.type === "jobStart") return Promise.resolve({ error: "down" });
        if (msg.type === "draft") return Promise.resolve({ ok: true, text: "Excited to build Go systems at Acme." });
        // The background injects the on-demand crawler.js (#454); here its entry module registers the same bridge.
        if (msg.type === "bootCrawler") return import("../src/crawler-entry").then(() => ({ ok: true }));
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
      const p = sendToContent<{ confirmed: boolean }>({ type: "checkConfirm" });
      setTimeout(() => {
        body.innerText = "Thank you for your application! We have received your application.";
        notify?.();
      }, 20);
      const res = await p;
      expect(res).toEqual({ confirmed: true });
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
      const res = await sendToContent<{ confirmed: boolean }>({ type: "checkConfirm" });
      expect(res).toEqual({ confirmed: true });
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
    run: (submit: () => Promise<{ sent: boolean; code?: string; detail?: string; empty?: boolean; noAttempt?: boolean }>) => Promise<T>,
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
      if (sel === "*" || sel.includes("contenteditable")) return elements;
      if (sel.includes("button")) return [submitBtn];
      if (sel.includes("ld+json")) return prevQsa(sel);
      return [];
    };
    const submit = () => {
      bodyText = "Application form";
      getScanCoordinator(doc).invalidate();
      return sendToContent<{ sent: boolean; code?: string; detail?: string; empty?: boolean }>({ type: "submitPage", armed: true });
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

  test("Draft textarea and Scraped Jobs checkbox input/change events do not bubble to host listeners, clear submitUnconfirmed, or trigger scheduleScan", async () => {
    const prevBegin = submitBeginReply;
    const prevPosting = page.posting.current;
    const prevAnchor = g.HTMLAnchorElement;
    const prevCreate = page.doc.createElement;
    g.HTMLAnchorElement = FakeElement;
    page.doc.createElement = (tag: string) => {
      const el = prevCreate(tag);
      if (tag === "textarea") el.value = "";
      return el;
    };
    try {
      page.posting.current = {
        "@type": "JobPosting",
        title: "Staff Engineer",
        hiringOrganization: { name: "Acme" },
        description: "Build distributed Go services and reliable browser extensions for enterprise hiring workflows.",
      };
      // Put the frame into submitUnconfirmed state (as after an unconfirmed submit or reloaded unconfirmed lock).
      submitBeginReply = () => ({
        ok: false,
        code: "unconfirmed",
        detail: "The last submit was not confirmed, so it will not be clicked again.",
        expires: Date.now() + 15_000,
      });
      const essayField = makeControl("textarea", { "aria-label": "Why do you want to work here?" }, { value: "" });
      await withDom([essayField], async submit => {
        // Run a scan so the panel and its question list include the draftable essay field.
        await sendToContent({ type: "scan" });

        const blocked = await submit();
        expect(blocked.sent).toBe(false);
        expect(blocked.code).toBe("unconfirmed");

        // Open the Draft textarea via draftField (creates the textarea in extraEl).
        const draftRes = await sendToContent<{ ok?: boolean }>({ type: "draftField", label: "Why do you want to work here?" });
        expect(draftRes.ok).toBe(true);
        const draftTa = page.made.find(e => e.localName === "textarea" && e.attrs?.["aria-label"]?.includes("Draft answer"));
        expect(draftTa).toBeDefined();
        draftTa.value = "";

        // Trigger the panel's Scrape button to build the Scraped Jobs drawer in extraEl (without an on-page save-search checkbox).
        const scrapeBtn = page.made.find(e => e.localName === "button" && e.textContent === "Scrape");
        expect(scrapeBtn).toBeDefined();
        for (const fn of scrapeBtn.listeners?.click ?? []) fn({});
        // The drawer is built once crawler.js has loaded (bootCrawler), not synchronously in the click.
        await settle();
        const saveToVaniBtn = page.made.find(e => e.localName === "button" && e.textContent === "Save to Vani");
        expect(saveToVaniBtn).toBeDefined();
        expect(page.made.find(e => e.localName === "input" && e.type === "checkbox")).toBeUndefined();

        // Wait for any pending live-input timer from earlier tests to drain before measuring.
        await new Promise(r => setTimeout(r, 350));
        sent.length = 0;

        const host = page.mounted[0];
        const shadowRoot = page.made.find(e => e.localName === "shadow");
        expect(host).toBeDefined();
        expect(shadowRoot).toBeDefined();

        // Simulate real closed-shadow event dispatch for controls inside the closed shadow root:
        // 1. Capture phase on document sees target retargeted to ui.host (onLiveInput).
        // 2. Bubble phase on closed shadow root runs root's stopPropagation listeners before any host bubble listener.
        let hostBubbleCount = 0;
        const dispatchShadowEvent = (evType: "input" | "change", control: unknown): void => {
          // Capture phase on document (retargeted to ui.host)
          for (const fn of page.docListeners[evType] ?? []) {
            fn({ type: evType, isTrusted: true, target: host, composedPath: () => [host] });
          }
          // Bubble phase at shadow root boundary
          let stopped = false;
          for (const fn of shadowRoot.listeners?.[evType] ?? []) {
            fn({ type: evType, isTrusted: true, target: control, stopPropagation() { stopped = true; } });
          }
          if (!stopped) hostBubbleCount++;
        };

        dispatchShadowEvent("input", draftTa);
        dispatchShadowEvent("change", draftTa);
        dispatchShadowEvent("input", saveToVaniBtn);
        dispatchShadowEvent("change", saveToVaniBtn);

        // Wait past the 300ms onLiveInput debounce window.
        await new Promise(r => setTimeout(r, 380));

        // 1. Neither input nor change bubbled past the closed shadow root to host listeners.
        expect(hostBubbleCount).toBe(0);
        // 2. Neither submitClear nor a live-input scheduleScan (which calls getBank) was triggered.
        expect(sent.some(m => m.type === "submitClear")).toBe(false);
        expect(sent.some(m => m.type === "getBank")).toBe(false);

        // 3. submitUnconfirmed is still active (a second submit is still blocked locally without sending submitBegin).
        const stillBlocked = await submit();
        expect(stillBlocked.sent).toBe(false);
        expect(stillBlocked.code).toBe("unconfirmed");
        expect(sent.some(m => m.type === "submitBegin")).toBe(false);

        // Clean up the unconfirmed lock with a trusted host-page edit so later tests start clean.
        const hostInput = makeControl("input", { type: "text", "aria-label": "City" });
        for (const fn of page.docListeners.input ?? []) {
          fn({ type: "input", isTrusted: true, target: hostInput, composedPath: () => [hostInput] });
        }
        expect(sent.some(m => m.type === "submitClear")).toBe(true);
      });
    } finally {
      submitBeginReply = prevBegin;
      page.posting.current = prevPosting;
      g.HTMLAnchorElement = prevAnchor;
      page.doc.createElement = prevCreate;
    }
  });

  test("submitThisPage emits validated FillReport with submit block on confirmed, blocked (audit/controls/pending), and aborted paths without PII or duplicate manual reports", async () => {
    const prevBegin = submitBeginReply;
    const fillReports = () => sent.filter(m => m.type === "fillReport" && m.report?.trigger === "submit");
    try {
      // 1. Confirmed submit emits one FillReport with submit.outcome="confirmed" and suppresses duplicate manual onSubmit.
      submitBeginReply = () => ({ ok: true, attemptId: "att-confirm-1" });
      sent.length = 0;
      let suppressedDuringClick = false;
      const doc = page.doc as {
        body: { innerText: string; textContent: string } | null;
        querySelectorAll: (sel: string) => unknown[];
      };
      await withDom([], async submit => {
        const origQsa = doc.querySelectorAll;
        const submitBtn = new FakeButton("Submit application", () => {
          suppressedDuringClick = submitBtn.getAttribute("data-vani-suppress-applied") === "1";
          // Triggering body text change confirms synchronously.
          if (doc.body) {
            Object.defineProperty(doc.body, "innerText", { value: "Thank you for your application!", configurable: true });
            Object.defineProperty(doc.body, "textContent", { value: "Thank you for your application!", configurable: true });
          }
          // Dispatching a manual submit event during the programmatic click must not double-report.
          for (const fn of page.docListeners.submit ?? []) fn({ target: page.doc.body });
        });
        doc.querySelectorAll = (sel: string) => (sel.includes("button") ? [submitBtn] : origQsa(sel));
        const res = await submit();
        expect(res).toEqual({ sent: true });
        expect(submitBtn.getAttribute("data-vani-suppress-applied")).toBeNull();
      });
      await settle();
      expect(suppressedDuringClick).toBe(true);
      expect(fillReports()).toHaveLength(1);
      const confirmedRep = fillReports()[0]!.report!;
      expect(validateFillReport(confirmedRep)).toEqual(confirmedRep);
      expect(confirmedRep.submit?.outcome).toBe("confirmed");
      expect(confirmedRep.submit?.controls).toBe(1);
      expect(["mutation", "poll", "url"]).toContain(confirmedRep.submit?.confirmVia);
      expect(confirmedRep.submit?.confirmMs).toBeGreaterThanOrEqual(0);
      expect(JSON.stringify(confirmedRep)).not.toContain(APPLY_STEP);

      // 2. Blocked by audit: missing required field with sensitive value & email in label -> scrubbed rows, no PII.
      sent.length = 0;
      const secretInput = makeControl(
        "input",
        { type: "password", "aria-label": "SSN for alice@example.com" },
        { type: "password", required: true, value: "" },
      );
      const emailInput = makeControl(
        "input",
        { type: "text", "aria-label": "Contact email alice@example.com" },
        { type: "text", required: true, value: "" },
      );
      await withDom([secretInput, emailInput], async submit => {
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("audit");
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const auditRep = fillReports()[0]!.report!;
      expect(validateFillReport(auditRep)).toEqual(auditRep);
      expect(auditRep.submit).toEqual({ outcome: "blocked", gate: "audit", controls: 1 });
      expect(auditRep.rows.length).toBeGreaterThan(0);
      const serializedAudit = JSON.stringify(auditRep);
      expect(serializedAudit).not.toContain("alice@example.com");
      expect(serializedAudit).not.toContain("SSN");

      // 3. Blocked by controls (0 submit buttons) on a form-bearing frame still logs locally.
      sent.length = 0;
      const filledNameInput = makeControl(
        "input",
        { type: "text", "aria-label": "First name" },
        { type: "text", required: false, value: "Ada" },
      );
      await withDom([filledNameInput], async submit => {
        const origQsa = doc.querySelectorAll;
        doc.querySelectorAll = (sel: string) => (sel.includes("button") && !sel.includes("contenteditable") ? [] : origQsa(sel));
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("controls");
        expect(res.empty).toBeUndefined();
        // No attempt began: the background may read this as a stale form flag.
        expect(res.noAttempt).toBe(true);
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const controlsRep = fillReports()[0]!.report!;
      expect(validateFillReport(controlsRep)).toEqual(controlsRep);
      expect(controlsRep.submit).toEqual({ outcome: "blocked", gate: "controls", controls: 0 });

      // 3b. Empty non-form frame (0 fields and 0 submit buttons) skips local FillReport and returns empty: true.
      sent.length = 0;
      await withDom([], async submit => {
        const origQsa = doc.querySelectorAll;
        doc.querySelectorAll = (sel: string) => (sel.includes("button") ? [] : origQsa(sel));
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("controls");
        expect(res.empty).toBe(true);
        expect(res.noAttempt).toBe(true);
      });
      await settle();
      expect(fillReports()).toHaveLength(0);

      // 4. Blocked by submitBegin returning pending.
      sent.length = 0;
      submitBeginReply = () => ({ ok: false, code: "pending", detail: "A submit is already in progress." });
      await withDom([], async submit => {
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("pending");
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const pendingRep = fillReports()[0]!.report!;
      expect(validateFillReport(pendingRep)).toEqual(pendingRep);
      expect(pendingRep.submit).toEqual({ outcome: "blocked", gate: "pending", controls: 1 });

      // 5. Aborted before click when submit button detaches during submitBegin.
      sent.length = 0;
      let detachBtn: FakeButton | undefined;
      submitBeginReply = () => {
        if (detachBtn) detachBtn.isConnected = false;
        return { ok: true, attemptId: "att-abort-1" };
      };
      await withDom([], async submit => {
        const origQsa = doc.querySelectorAll;
        detachBtn = new FakeButton("Submit application", () => {});
        doc.querySelectorAll = (sel: string) => (sel.includes("button") ? [detachBtn!] : origQsa(sel));
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("controls");
        // The attempt began (submitBegin answered ok): an abort is never a stale-flag reply.
        expect(res.noAttempt).toBeUndefined();
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const abortRep = fillReports()[0]!.report!;
      expect(validateFillReport(abortRep)).toEqual(abortRep);
      expect(abortRep.submit).toEqual({ outcome: "aborted", gate: "controls", controls: 0 });
    } finally {
      submitBeginReply = prevBegin;
    }
  });

  test("blocks pre-click on visible error banner and detects post-click validation_stall without leaking banner PII", async () => {
    const prevBegin = submitBeginReply;
    const doc = page.doc as {
      body: { innerText: string; textContent: string } | null;
      querySelectorAll: (sel: string) => unknown[];
    };
    const makeBanner = (text: string, role = "alert") => {
      const attrs: Record<string, string> = { role };
      return {
        nodeType: 1,
        tagName: "DIV",
        localName: "div",
        isConnected: true,
        textContent: text,
        innerText: text,
        parentElement: null,
        ownerDocument: doc,
        style: {},
        classList: { contains: () => false },
        getAttribute: (k: string) => attrs[k] ?? null,
        hasAttribute: (k: string) => k in attrs,
        getBoundingClientRect: () => ({ width: 320, height: 36 }),
        closest: () => null,
        querySelectorAll: () => [],
      };
    };
    const fillReports = () => sent.filter(m => m.type === "fillReport") as Array<{ type: string; report?: FillReport }>;

    try {
      // 1. Pre-click visible error banner blocks submit with code: "audit" and zero banner PII in FillReport.
      sent.length = 0;
      const preBanner = makeBanner("Invalid phone 555-0199 for alice@example.com");
      await withDom([], async submit => {
        const origQsa = doc.querySelectorAll;
        const submitBtn = new FakeButton("Submit application", () => {
          throw new Error("must not click when error banner is visible");
        });
        doc.querySelectorAll = (sel: string) => {
          if (sel.includes("button")) return [submitBtn];
          if (sel.includes('[role="alert"]')) return [preBanner];
          return origQsa(sel);
        };
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("audit");
        expect(res.detail).not.toContain("555-0199");
        expect(res.detail).not.toContain("alice@example.com");
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const preRep = fillReports()[0]!.report!;
      expect(validateFillReport(preRep)).toEqual(preRep);
      expect(preRep.submit).toEqual({ outcome: "blocked", gate: "audit", controls: 1 });
      const preJson = JSON.stringify(preRep);
      expect(preJson).not.toContain("555-0199");
      expect(preJson).not.toContain("alice@example.com");

      // 2. Post-click validation banner appears with no confirmation -> code: "validation_stall", FillReport stays PII-free.
      sent.length = 0;
      submitBeginReply = () => ({ ok: true, attemptId: "att-stall-1" });
      let postBanners: unknown[] = [];
      await withDom([], async submit => {
        const origQsa = doc.querySelectorAll;
        const submitBtn = new FakeButton("Submit application", () => {
          postBanners = [makeBanner("Server rejected SSN 123-45-6789 for bob@example.com")];
        });
        doc.querySelectorAll = (sel: string) => {
          if (sel.includes("button")) return [submitBtn];
          if (sel.includes('[role="alert"]')) return postBanners;
          return origQsa(sel);
        };
        const res = await submit();
        expect(res.sent).toBe(false);
        expect(res.code).toBe("validation_stall");
        expect(res.detail).toContain("validation error banner");
        expect(res.detail).not.toContain("123-45-6789");
        expect(res.detail).not.toContain("bob@example.com");
      });
      await settle();
      expect(fillReports()).toHaveLength(1);
      const stallRep = fillReports()[0]!.report!;
      expect(validateFillReport(stallRep)).toEqual(stallRep);
      expect(stallRep.submit?.outcome).toBe("unconfirmed");
      const stallJson = JSON.stringify(stallRep);
      expect(stallJson).not.toContain("123-45-6789");
      expect(stallJson).not.toContain("bob@example.com");
    } finally {
      submitBeginReply = prevBegin;
    }
  });
});
