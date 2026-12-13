// Unit tests for content.ts writesOf, coverGate, and SPA route-change uploadedFields reset.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { emptyBank } from "../src/types";
import { noteVaniAttach, resetUploadedFields } from "../src/formaudit";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const PDF = new TextEncoder().encode("%PDF-1.4\n%cover\n%%EOF\n");
const COVER_B64 = Buffer.from(PDF).toString("base64");
const COVER_NAME = "Cover_Letter.pdf";
const RESUME_NAME = "Resume_Test.pdf";

class FakeEvent {
  constructor(public type: string, public init?: unknown) {}
}

class FakeFileInput {
  nodeType = 1;
  tagName = "INPUT";
  localName = "input";
  type = "file";
  isConnected = true;
  style: Record<string, string> = {};
  attrs: Record<string, string> = {};
  files: Array<{ name: string; size: number }> = [];
  parentElement: any = null;
  closestFn: (sel: string) => any = () => null;

  constructor(
    public ownerDocument: any,
    label: string,
    public name: string,
    required = true,
  ) {
    this.attrs = { type: "file", "aria-label": label, name };
    if (required) this.attrs.required = "";
  }

  get required(): boolean { return "required" in this.attrs; }
  get id(): string { return this.name; }
  get value(): string { return ""; }
  get tabIndex(): number { return 0; }
  get textContent(): string { return ""; }
  getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; }
  hasAttribute(k: string): boolean { return k in this.attrs; }
  removeAttribute(k: string): void { delete this.attrs[k]; }
  getRootNode(): unknown { return this.ownerDocument; }
  getClientRects(): unknown[] { return [{}]; }
  matches(sel: string): boolean { return sel.includes("input"); }
  closest(sel: string): any { return this.closestFn(sel); }
  focus(): void {}
  blur(): void {}
  dispatchEvent(): boolean { return true; }
  addEventListener(): void {}
}

class FakeSubmitButton {
  nodeType = 1;
  tagName = "BUTTON";
  localName = "button";
  isConnected = true;
  attrs: Record<string, string> = {};
  constructor(public textContent: string, private onClick: () => void) {}
  getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; }
  removeAttribute(k: string): void { delete this.attrs[k]; }
  click(): void { this.onClick(); }
}

function attachNonWorkdayContainer(
  input: FakeFileInput,
  hasPreview: boolean,
  opts: { previewText?: string; previewAttrs?: Record<string, string> } = {},
) {
  let visible = hasPreview;
  const previewAttrs = opts.previewAttrs ?? {};
  const container: any = {
    nodeType: 1,
    localName: "div",
    isConnected: true,
    ownerDocument: input.ownerDocument,
    parentElement: null,
    style: {},
    getAttribute: () => null,
    hasAttribute: () => false,
    matches: () => false,
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
    setPreview(v: boolean) { visible = v; },
  };
  const previewNode: any = {
    nodeType: 1,
    localName: "span",
    className: "file-name",
    isConnected: true,
    ownerDocument: input.ownerDocument,
    parentElement: container,
    textContent: opts.previewText ?? "Resume_Test.pdf",
    getAttribute: (k: string) => previewAttrs[k] ?? null,
    hasAttribute: (k: string) => k in previewAttrs,
    contains: () => false,
  };
  container.querySelectorAll = (sel: string) => {
    if (sel === "input[type='file']") return [input];
    if (visible && sel.includes(".file-name")) return [previewNode];
    return [];
  };
  container.querySelector = (sel: string) => (visible && sel.includes(".file-name") ? previewNode : null);
  input.parentElement = container;
  input.closestFn = (sel: string) => (sel.includes(".file-upload") ? container : null);
  return container;
}

function attachWorkdayWidget(
  input: FakeFileInput,
  hasItem: boolean,
  opts: { itemText?: string; itemAttrs?: Record<string, string> } = {},
) {
  let visible = hasItem;
  const itemAttrs = opts.itemAttrs ?? {};
  const group: any = {
    nodeType: 1,
    localName: "div",
    isConnected: true,
    ownerDocument: input.ownerDocument,
    parentElement: null,
    style: {},
    hasAttribute: () => false,
    matches: () => false,
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
    setItem(v: boolean) { visible = v; },
    querySelector(sel: string) {
      if (sel.includes("attachments-FileUpload") || sel.includes("select-files")) return { localName: "div" };
      if (sel.includes("legend") || sel.includes("h4")) return { textContent: input.getAttribute("aria-label") };
      return null;
    },
    getAttribute: () => null,
  };
  const itemNode: any = {
    nodeType: 1,
    localName: "div",
    isConnected: true,
    ownerDocument: input.ownerDocument,
    parentElement: group,
    textContent: opts.itemText ?? "Cover_Letter.pdf",
    getAttribute: (k: string) => itemAttrs[k] ?? null,
    hasAttribute: (k: string) => k in itemAttrs,
    contains: () => false,
  };
  const selectBtn: any = {
    nodeType: 1,
    localName: "button",
    isConnected: true,
    ownerDocument: input.ownerDocument,
    parentElement: group,
    style: {},
    textContent: "Select files",
    getAttribute: (k: string) => (k === "data-automation-id" ? "select-files" : null),
    hasAttribute: (k: string) => k === "data-automation-id",
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
  };
  group.querySelectorAll = (sel: string) => {
    if (sel.includes("file-upload-item")) return visible ? [itemNode] : [];
    if (sel.includes("select-files") || sel.includes("attachments-FileUpload")) return [selectBtn];
    return [];
  };
  group.getAttribute = (k: string) => (k === "aria-label" ? input.getAttribute("aria-label") : null);
  input.parentElement = group;
  input.closestFn = (sel: string) => (sel.includes("[role=group]") ? group : null);
  return group;
}

describe("content.ts upload submit gates and route-change audit reset", () => {
  const g = globalThis as Record<string, unknown>;
  const saved = {
    window: g.window,
    document: g.document,
    location: g.location,
    chrome: g.chrome,
    HTMLElement: g.HTMLElement,
    MutationObserver: g.MutationObserver,
  };

  let listener: Listener | undefined;
  let currentHref = "https://boards.greenhouse.io/acme/jobs/101";
  let currentElements: any[] = [];
  let bodyText = "Application form";
  const winListeners = new Map<string, Set<() => void>>();
  const moCallbacks = new Set<() => void>();

  const submitBtn = new FakeSubmitButton("Submit application", () => {
    bodyText = "Thank you for your application! We have received your application.";
    // A real DOM change queues a MutationObserver record; the submit observer counts only post-click deltas.
    for (const cb of [...moCallbacks]) cb();
  });

  const loc = {
    get href() { return currentHref; },
    get origin() { return new URL(currentHref).origin; },
    get pathname() { return new URL(currentHref).pathname; },
    get hostname() { return new URL(currentHref).hostname; },
  };

  const doc: any = {
    nodeType: 9,
    hidden: false,
    visibilityState: "visible",
    title: "Apply",
    activeElement: null,
    location: loc,
    body: { get innerText() { return bodyText; } },
    documentElement: { append() {}, appendChild() {}, clientWidth: 1200, clientHeight: 800 },
    addEventListener() {},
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
      if (sel === "*") return currentElements;
      if (sel.includes("button")) return [submitBtn];
      return [];
    },
  };

  const view: any = {
    Event: FakeEvent,
    InputEvent: FakeEvent,
    KeyboardEvent: FakeEvent,
    MouseEvent: FakeEvent,
    PointerEvent: FakeEvent,
    HTMLInputElement: FakeFileInput,
    HTMLTextAreaElement: FakeFileInput,
    innerWidth: 1200,
    innerHeight: 800,
    location: loc,
    document: doc,
    requestAnimationFrame: (fn: () => void) => { fn(); return 1; },
    addEventListener(ev: string, fn: () => void) {
      if (!winListeners.has(ev)) winListeners.set(ev, new Set());
      winListeners.get(ev)!.add(fn);
    },
    removeEventListener(ev: string, fn: () => void) {
      winListeners.get(ev)?.delete(fn);
    },
    getComputedStyle: () => ({ visibility: "visible", display: "block", opacity: "1" }),
  };
  view.top = view;
  view.self = view;
  view.window = view;
  doc.defaultView = view;

  const submitPage = (): Promise<{ sent: boolean; code?: string; detail?: string }> =>
    new Promise(resolve => {
      listener!({ type: "submitPage", armed: true }, {}, r => resolve(r as { sent: boolean; code?: string; detail?: string }));
    });

  const settle = async (n = 10) => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };

  beforeAll(async () => {
    g.window = view;
    g.document = doc;
    g.location = loc;
    g.HTMLElement = FakeSubmitButton;
    g.MutationObserver = class {
      private cb: () => void;
      constructor(cb: () => void) { this.cb = cb; }
      // Only the submit observer (it observes doc.body) is woken by a click: content.ts's own DOM watcher would
      // schedule a rescan that outlives this file and runs against the restored globals.
      observe(target: unknown) { if (target === doc.body) moCallbacks.add(this.cb); }
      disconnect() { moCallbacks.delete(this.cb); }
    };
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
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
    await import("../src/content.ts?upload-gates");
    await settle();
  });

  afterAll(() => {
    resetUploadedFields();
    g.window = saved.window;
    g.document = saved.document;
    g.location = saved.location;
    g.chrome = saved.chrome;
    g.HTMLElement = saved.HTMLElement;
    g.MutationObserver = saved.MutationObserver;
  });

  test("cleared non-Workday resume input with data-vani-file and uploaded preview passes writesOf and decideSubmit", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const resume = new FakeFileInput(doc, "Resume", "resume", true);
    resume.setAttribute("data-vani-file", `${RESUME_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(resume, true);
    currentElements = [resume];

    const res = await submitPage();
    expect(res).toEqual({ sent: true });
  });

  test("cleared non-Workday resume input with data-vani-file but no preview and no tracked attach fails readback", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const resume = new FakeFileInput(doc, "Resume", "resume", false);
    resume.setAttribute("data-vani-file", `${RESUME_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(resume, false);
    currentElements = [resume];

    const res = await submitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("readback");
  });

  test("cleared non-Workday resume input Vani attached earlier, with no preview now, fails readback: history is not proof", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const resume = new FakeFileInput(doc, "Resume", "resume", false);
    resume.setAttribute("data-vani-file", `${RESUME_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(resume, false);
    noteVaniAttach(resume); // Vani attached it; the page's Remove button then cleared the input and the preview, untrusted
    currentElements = [resume];

    const res = await submitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("readback");
  });

  test("cleared non-Workday cover letter input stamped with matching data-vani-file and preview passes coverGate", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const cover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(cover, true);
    currentElements = [cover];

    const res = await submitPage();
    expect(res).toEqual({ sent: true });
  });

  test("cleared Workday cover letter input stamped with matching data-vani-file and file-upload-item passes coverGate", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const cover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    attachWorkdayWidget(cover, true);
    noteVaniAttach(cover);
    currentElements = [cover];

    const res = await submitPage();
    expect(res).toEqual({ sent: true });
  });

  test("cleared cover letter input stamped with wrong filename or size fails coverGate with code cover", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const cover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${RESUME_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(cover, true);
    currentElements = [cover];

    const res = await submitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("cover");

    // Same filename, wrong byte size
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length + 1}`);
    const resSize = await submitPage();
    expect(resSize.sent).toBe(false);
    expect(resSize.code).toBe("cover");
  });

  test("cleared cover letter input stamped with matching data-vani-file but no preview or Workday item fails coverGate", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const cover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(cover, false);
    noteVaniAttach(cover); // a tracked attach satisfies the audit, but neither readback (writesOf) nor coverGate takes history as proof
    currentElements = [cover];

    const res = await submitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("readback"); // writesOf refuses first; coverGate would refuse too (no preview, no Workday item)
  });

  test("SPA route change through tracker clears uploadedFields so empty required file input on next page fails audit", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    currentHref = "https://boards.greenhouse.io/acme/jobs/101";

    const resume1 = new FakeFileInput(doc, "Resume", "resume", true);
    noteVaniAttach(resume1);
    currentElements = [resume1];
    // Before route change, tracked upload satisfies audit
    const first = await submitPage();
    expect(first).toEqual({ sent: true });

    // Navigate to a second posting in the same tab with a new empty file input sharing name="resume"
    bodyText = "Application form";
    currentHref = "https://boards.greenhouse.io/acme/jobs/202";
    for (const fn of winListeners.get("popstate") ?? []) fn();
    await settle();

    const resume2 = new FakeFileInput(doc, "Resume", "resume", true);
    currentElements = [resume2];
    const second = await submitPage();
    expect(second.sent).toBe(false);
    expect(second.code).toBe("audit");
  });

  test("hidden or empty preview fails audit and blocks submitThisPage on non-Workday and Workday widgets", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const hiddenResume = new FakeFileInput(doc, "Resume", "resume", true);
    hiddenResume.setAttribute("data-vani-file", `${RESUME_NAME}\t${PDF.length}`);
    attachNonWorkdayContainer(hiddenResume, true, { previewAttrs: { hidden: "" } });
    currentElements = [hiddenResume];
    const resHidden = await submitPage();
    expect(resHidden.sent).toBe(false);
    expect(resHidden.code).toBe("audit");

    resetUploadedFields();
    bodyText = "Application form";
    const emptyWdCover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    emptyWdCover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    attachWorkdayWidget(emptyWdCover, true, { itemText: "   " });
    currentElements = [emptyWdCover];
    const resWd = await submitPage();
    expect(resWd.sent).toBe(false);
    expect(resWd.code).toBe("audit");
  });

  test("removing a visible cover-letter preview after upload clears tracked state and blocks submitThisPage", async () => {
    resetUploadedFields();
    bodyText = "Application form";
    const cover = new FakeFileInput(doc, "Cover Letter", "cover_letter", true);
    cover.setAttribute("data-vani-file", `${COVER_NAME}\t${PDF.length}`);
    const container = attachNonWorkdayContainer(cover, true, { previewText: COVER_NAME });
    noteVaniAttach(cover);
    currentElements = [cover];

    // User removes the attached cover letter in the portal UI before clicking submit
    container.setPreview(false);

    const res = await submitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("audit");
  });
});
