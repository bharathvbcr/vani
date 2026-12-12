// Content-script tests for decoupled repeatApply/formNote on multi-step /apply pages without a JD,
// cross-origin iframe jobRow lookup, and async XHR confirmation via MutationObserver.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const APPLY_STEP = "https://boards.greenhouse.io/acme/apply/step-2";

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
        if (msg.type === "submitBegin") return Promise.resolve({ ok: true });
        if (msg.type === "submitConfirm") return Promise.resolve({ ok: true });
        if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
        if (msg.type === "similar") return Promise.resolve({ error: "down" });
        return Promise.resolve({ ok: true });
      },
    },
  };
  await import("../src/content.ts?submit-context");
  await settle();
});

afterAll(() => {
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

describe("coverGate, fillChoice/writesOf, and onLiveInput draft-attribute regression suite", () => {
  const PDF = new TextEncoder().encode("%PDF-1.4\n%workday-cover\n%%EOF\n");
  const COVER_B64 = Buffer.from(PDF).toString("base64");
  const COVER_NAME = "Cover_Letter.pdf";

  let submitListener: Listener | undefined;
  let currentEls: any[] = [];
  let bodyText = "Application form";
  const docListeners: Record<string, Array<(e: unknown) => void>> = {};

  class SubmitBtn {
    nodeType = 1;
    localName = "button";
    tagName = "BUTTON";
    isConnected = true;
    attrs: Record<string, string> = {};
    constructor(public textContent: string) {}
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
    setAttribute(k: string, v: string): void { this.attrs[k] = v; }
    removeAttribute(k: string): void { delete this.attrs[k]; }
    click(): void { bodyText = "Thank you for your application! Your application has been submitted."; }
  }
  const submitBtn = new SubmitBtn("Submit application");

  class FakeControl {
    nodeType = 1;
    isConnected = true;
    style: Record<string, string> = {};
    attrs: Record<string, string> = {};
    files: Array<{ name: string; size: number }> = [];
    options: Array<{ text: string; value: string; selected?: boolean }> = [];
    selectedIndex = -1;
    multiple = false;
    checked = false;
    form: any = null;
    parentElement: any = null;
    closestFn: (sel: string) => any = () => null;
    private _val = "";
    private _text = "";

    constructor(
      public ownerDocument: any,
      public localName: string,
      public type: string,
      label: string,
      public name = "",
      required = false,
    ) {
      this.tagName = localName.toUpperCase();
      this.attrs = { "aria-label": label };
      if (type) this.attrs.type = type;
      if (name) this.attrs.name = name;
      if (required) this.attrs.required = "";
    }
    tagName: string;
    get required(): boolean { return "required" in this.attrs; }
    get id(): string { return this.name; }
    get tabIndex(): number { return 0; }
    get value(): string {
      if (this.localName === "select") {
        return this.selectedIndex >= 0 ? (this.options[this.selectedIndex]?.value ?? "") : "";
      }
      return this._val;
    }
    set value(v: string) { this._val = v; }
    get textContent(): string { return this._text; }
    set textContent(v: string) { this._text = v; }
    get innerText(): string { return this._text; }
    set innerText(v: string) { this._text = v; }
    get selectedOptions(): Array<{ text: string; value: string }> {
      return this.options.filter(o => o.selected);
    }
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
    setAttribute(k: string, v: string): void { this.attrs[k] = v; }
    hasAttribute(k: string): boolean { return k in this.attrs; }
    removeAttribute(k: string): void { delete this.attrs[k]; }
    getRootNode(): unknown { return this.ownerDocument; }
    getClientRects(): unknown[] { return [{}]; }
    matches(sel: string): boolean {
      if (sel === "[data-vani-draft]") return this.hasAttribute("data-vani-draft");
      return sel.includes(this.localName);
    }
    closest(sel: string): any {
      if (sel === "[data-vani-draft]" && this.hasAttribute("data-vani-draft")) return this;
      return this.closestFn(sel);
    }
    focus(): void {}
    blur(): void {}
    dispatchEvent(): boolean { return true; }
    addEventListener(): void {}
  }

  function attachWorkdayCoverWidget(input: FakeControl, itemCount: () => number, alsoHasPreview = false) {
    const group: any = {
      nodeType: 1,
      localName: "div",
      isConnected: true,
      ownerDocument: input.ownerDocument,
      parentElement: null,
      style: {},
      hasAttribute: () => false,
      getAttribute: (k: string) => (k === "aria-label" ? "Cover Letter" : null),
      matches: () => false,
      closest: () => null,
      children: [],
      contains: () => false,
      getClientRects: () => [{}],
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
      querySelector(sel: string) {
        if (sel.includes("attachments-FileUpload") || sel.includes("select-files")) return { localName: "div" };
        if (alsoHasPreview && sel.includes(".file-name")) return { className: "file-name" };
        return null;
      },
      querySelectorAll(sel: string) {
        if (sel.includes("file-upload-item")) return Array.from({ length: itemCount() }, () => ({ localName: "div" }));
        if (sel === "input[type='file']") return [input];
        return [];
      },
    };
    input.parentElement = group;
    input.closestFn = (sel: string) => (sel.includes("[role=group]") ? group : null);
    return group;
  }

  const savedEnv = {
    window: g.window,
    document: g.document,
    location: g.location,
    chrome: g.chrome,
    HTMLElement: g.HTMLElement,
    MutationObserver: g.MutationObserver,
  };

  const loc = {
    href: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Engineer/apply",
    origin: "https://acme.wd5.myworkdayjobs.com",
    pathname: "/en-US/Careers/job/Engineer/apply",
    hostname: "acme.wd5.myworkdayjobs.com",
  };

  const doc: any = {
    nodeType: 9,
    hidden: false,
    visibilityState: "visible",
    title: "Apply",
    activeElement: null,
    location: loc,
    body: { get innerText() { return bodyText; }, get textContent() { return bodyText; } },
    documentElement: { append() {}, appendChild() {}, clientWidth: 1200, clientHeight: 800 },
    addEventListener(type: string, fn: (e: unknown) => void) { (docListeners[type] ??= []).push(fn); },
    removeEventListener() {},
    createElement: (tag: string) => ({
      nodeType: 1, localName: tag, isConnected: true, style: {}, dataset: {},
      classList: { add() {}, remove() {}, toggle: () => false, contains: () => false },
      setAttribute() {}, getAttribute: () => null, hasAttribute: () => false, removeAttribute() {},
      addEventListener() {}, removeEventListener() {}, append() {}, prepend() {}, appendChild(c: any) { return c; },
      replaceChildren() {}, remove() {}, attachShadow: () => ({ append() {}, querySelector: () => null, querySelectorAll: () => [] }),
      querySelector: () => null, querySelectorAll: () => [],
      getBoundingClientRect: () => ({ left: 0, top: 0, right: 100, bottom: 100, width: 100, height: 100 }),
      contains: () => false,
    }),
    createElementNS: (_ns: string, tag: string) => doc.createElement(tag),
    createTextNode: (s: string) => ({ textContent: s }),
    querySelector: () => null,
    querySelectorAll(sel: string) {
      if (sel === "*") return currentEls;
      if (sel.includes("button")) return [submitBtn];
      if (sel === 'input[type="radio"]') return currentEls.filter(e => e.localName === "input" && e.type === "radio");
      return [];
    },
  };

  const view: any = {
    Event: class { constructor(public type: string, public init?: unknown) {} },
    InputEvent: class { constructor(public type: string, public init?: unknown) {} },
    KeyboardEvent: class { constructor(public type: string, public init?: unknown) {} },
    MouseEvent: class { constructor(public type: string, public init?: unknown) {} },
    PointerEvent: class { constructor(public type: string, public init?: unknown) {} },
    HTMLInputElement: FakeControl,
    HTMLTextAreaElement: FakeControl,
    innerWidth: 1200,
    innerHeight: 800,
    location: loc,
    document: doc,
    requestAnimationFrame: (fn: () => void) => { fn(); return 1; },
    addEventListener() {},
    removeEventListener() {},
    getComputedStyle: () => ({ visibility: "visible", display: "block", opacity: "1" }),
  };
  view.top = view;
  view.self = view;
  view.window = view;
  doc.defaultView = view;

  function submitPage(): Promise<{ sent: boolean; code?: string; detail?: string }> {
    return new Promise(resolve => {
      submitListener!({ type: "submitPage", armed: true }, {}, r => resolve(r as { sent: boolean; code?: string; detail?: string }));
    });
  }

  let initialized = false;
  async function withWorkdayEnv<T>(fn: () => Promise<T>): Promise<T> {
    const prev = {
      window: g.window,
      document: g.document,
      location: g.location,
      chrome: g.chrome,
      HTMLElement: g.HTMLElement,
      MutationObserver: g.MutationObserver,
    };
    g.window = view;
    g.document = doc;
    g.location = loc;
    g.HTMLElement = SubmitBtn;
    g.MutationObserver = class { observe() {} disconnect() {} };
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { submitListener = cb; } },
        sendMessage(msg: { type?: string }) {
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "coverGet") return Promise.resolve({ found: true, name: COVER_NAME, pdf: COVER_B64, body: "Dear hiring team" });
          if (msg.type === "submitBegin") return Promise.resolve({ ok: true });
          if (msg.type === "submitConfirm") return Promise.resolve({ ok: true });
          if (msg.type === "appliedPending") return Promise.resolve({ offer: null });
          if (msg.type === "jobRow") return Promise.resolve({ row: null });
          if (msg.type === "similar") return Promise.resolve({ error: "down" });
          return Promise.resolve({ ok: true });
        },
      },
    };
    try {
      if (!initialized) {
        await import("../src/content.ts?cover-draft-regression");
        await settle();
        initialized = true;
      }
      return await fn();
    } finally {
      g.window = prev.window;
      g.document = prev.document;
      g.location = prev.location;
      g.chrome = prev.chrome;
      g.HTMLElement = prev.HTMLElement;
      g.MutationObserver = prev.MutationObserver;
    }
  }

  test("Workday coverGate passes when uploadRoot has uploadItems > 0 and matching data-vani-file, and blocks when item is deleted or mark mismatches", () => withWorkdayEnv(async () => {
    bodyText = "Application form";
    let items = 1;
    const cover = new FakeControl(doc, "input", "file", "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    attachWorkdayCoverWidget(cover, () => items, true);
    currentEls = [cover];

    expect(await submitPage()).toEqual({ sent: true });

    // User deletes the upload item from Workday widget: must block even if a stray preview selector exists.
    bodyText = "Application form";
    items = 0;
    const deleted = await submitPage();
    expect(deleted.sent).toBe(false);
    expect(["audit", "readback", "cover"]).toContain(deleted.code);

    // Restoring the item with a mismatched data-vani-file blocks with code "cover".
    bodyText = "Application form";
    items = 1;
    cover.setAttribute("data-vani-file", `Other_Letter.pdf\t${PDF.length}`);
    const wrongMark = await submitPage();
    expect(wrongMark.sent).toBe(false);
    expect(wrongMark.code).toBe("cover");
  }));

  test("writesOf compares readRefValue against data-vani-draft-text for drafted select and radio controls", () => withWorkdayEnv(async () => {
    bodyText = "Application form";
    const select = new FakeControl(doc, "select", "", "Work authorization", "work_auth", true);
    select.options = [
      { text: "Select one", value: "" },
      { text: "Yes", value: "opt_yes" },
      { text: "No", value: "opt_no" },
    ];
    select.selectedIndex = 1; // value is "opt_yes", readRefValue(ref) is ["Yes"]
    select.setAttribute("data-vani-draft", "1");
    select.setAttribute("data-vani-draft-text", "Yes");
    currentEls = [select];

    expect(await submitPage()).toEqual({ sent: true });

    // If the page clears the select, writesOf fails readback.
    bodyText = "Application form";
    select.selectedIndex = 0;
    select.removeAttribute("required");
    const clearedSelect = await submitPage();
    expect(clearedSelect.sent).toBe(false);
    expect(clearedSelect.code).toBe("readback");

    // Drafted radio group: data-vani-draft & data-vani-draft-text live on ref.els[0].
    bodyText = "Application form";
    const rYes = new FakeControl(doc, "input", "radio", "Sponsorship", "sponsor", false);
    rYes.value = "yes";
    rYes.attrs["aria-label"] = "Yes";
    rYes.checked = true;
    rYes.setAttribute("data-vani-draft", "1");
    rYes.setAttribute("data-vani-draft-text", "Yes");
    const rNo = new FakeControl(doc, "input", "radio", "Sponsorship", "sponsor", false);
    rNo.value = "no";
    rNo.attrs["aria-label"] = "No";
    rNo.checked = false;
    currentEls = [rYes, rNo];

    expect(await submitPage()).toEqual({ sent: true });

    // Page clears the radio selection without a trusted user edit -> readback blocks.
    bodyText = "Application form";
    rYes.checked = false;
    const clearedRadio = await submitPage();
    expect(clearedRadio.sent).toBe(false);
    expect(clearedRadio.code).toBe("readback");

    // User clicks sibling radio rNo -> onLiveInput clears draft attrs on BOTH rNo and rYes, unblocking submit.
    bodyText = "Application form";
    rNo.checked = true;
    for (const fn of docListeners.change ?? []) fn({ type: "change", isTrusted: true, target: rNo, composedPath: () => [rNo] });
    expect(rYes.getAttribute("data-vani-draft")).toBeNull();
    expect(rYes.getAttribute("data-vani-draft-text")).toBeNull();
    expect(await submitPage()).toEqual({ sent: true });
  }));

  test("editing a drafted textarea or contenteditable field removes draft attributes and unblocks submit", () => withWorkdayEnv(async () => {
    bodyText = "Application form";
    const ta = new FakeControl(doc, "textarea", "", "Cover letter body", "cover_body", false);
    ta.value = "Original draft";
    ta.setAttribute("data-vani-draft", "1");
    ta.setAttribute("data-vani-draft-text", "Original draft");

    const ce = new FakeControl(doc, "div", "", "Why this role?", "why_role", false);
    ce.attrs.contenteditable = "true";
    ce.attrs.role = "textbox";
    ce.textContent = "Original editable draft";
    ce.setAttribute("data-vani-draft", "1");
    ce.setAttribute("data-vani-draft-text", "Original editable draft");
    currentEls = [ta, ce];

    // User edits both fields via trusted input events.
    ta.value = "My personalized cover letter";
    for (const fn of docListeners.input ?? []) fn({ type: "input", isTrusted: true, target: ta, composedPath: () => [ta] });
    expect(ta.getAttribute("data-vani-draft")).toBeNull();
    expect(ta.getAttribute("data-vani-draft-text")).toBeNull();

    // Simulate trusted input on a child text node inside contenteditable.
    ce.textContent = "My personalized answer";
    const textNode = { nodeType: 3, parentElement: ce };
    for (const fn of docListeners.input ?? []) fn({ type: "input", isTrusted: true, target: textNode, composedPath: () => [textNode, ce] });
    expect(ce.getAttribute("data-vani-draft")).toBeNull();
    expect(ce.getAttribute("data-vani-draft-text")).toBeNull();

    expect(await submitPage()).toEqual({ sent: true });
  }));
});
