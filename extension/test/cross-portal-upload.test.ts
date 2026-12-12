// Cross-portal upload confirmation, submit-gate readback (writesOf + coverGate + decideSubmit),
// and SPA route-change reset integration tests covering Workday and non-Workday portals.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, fillAll } from "../src/fill";
import { auditForm, hasValue as auditHasValue, noteVaniAttach, resetUploadedFields } from "../src/formaudit";
import { UPLOAD_CONFIRM_MS, noteUploadVerified, resetUploadsSent, uploadItems, verifyUploadReadback } from "../src/wdupload";
import { scanForm, type FieldRef } from "../src/extract";
import type { CoverFetch } from "../src/cover";
import type { ResumeFetch } from "../src/resume";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

const PDF = new TextEncoder().encode("%PDF-1.4\n%cross-portal test\n%%EOF\n");
const COVER_PDF = new TextEncoder().encode("%PDF-1.4\n%cover letter test\n%%EOF\n");

class FakeFile {
  name: string;
  size: number;
  type: string;
  constructor(parts: Uint8Array[], name: string, opts?: { type?: string }) {
    this.name = name;
    this.size = parts.reduce((sum, p) => sum + p.byteLength, 0);
    this.type = opts?.type ?? "";
  }
}

class FakeDataTransfer {
  private list: FakeFile[] = [];
  items = {
    add: (f: FakeFile) => { this.list.push(f); },
  };
  get files(): FakeFile[] {
    return [...this.list];
  }
}

class DomNode {
  nodeType = 1;
  parentElement: DomNode | null = null;
  children: DomNode[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  isConnected = true;
  rendered = true;
  rect = { width: 120, height: 32 };
  disabled = false;
  inert = false;
  files: FakeFile[] = [];
  listeners = new Map<string, ((e: Event) => void)[]>();

  constructor(public ownerDocument: DomDoc, public localName: string, public text = "") {}
  get tagName(): string { return this.localName.toUpperCase(); }
  get id(): string { return this.attrs["id"] ?? ""; }
  set id(v: string) { this.attrs["id"] = v; }
  get name(): string { return this.attrs["name"] ?? ""; }
  set name(v: string) { this.attrs["name"] = v; }
  get type(): string { return this.attrs["type"] ?? (this.localName === "input" ? "text" : ""); }
  get value(): string { return this.files[0]?.name ?? ""; }
  set value(v: string) { if (v === "") this.files = []; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.text = v; this.children = []; }

  append(...kids: DomNode[]): this {
    for (const c of kids) {
      c.parentElement = this;
      c.isConnected = true;
      this.children.push(c);
    }
    this.ownerDocument.notifyMutation();
    return this;
  }
  remove(): void {
    if (!this.parentElement) return;
    this.parentElement.children = this.parentElement.children.filter(c => c !== this);
    this.parentElement = null;
    this.isConnected = false;
    this.ownerDocument.notifyMutation();
  }
  getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; this.ownerDocument.notifyMutation(); }
  removeAttribute(k: string): void { delete this.attrs[k]; this.ownerDocument.notifyMutation(); }
  hasAttribute(k: string): boolean { return k in this.attrs; }
  contains(other: DomNode): boolean {
    for (let n: DomNode | null = other; n; n = n.parentElement) if (n === this) return true;
    return false;
  }
  getRootNode(): DomDoc { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [this.rect] : []; }
  getBoundingClientRect(): { width: number; height: number } { return this.rendered ? this.rect : { width: 0, height: 0 }; }
  addEventListener(type: string, fn: (e: Event) => void): void {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }
  dispatchEvent(ev: Event): boolean {
    for (const fn of this.listeners.get(ev.type) ?? []) fn(ev);
    return true;
  }
  matches(sel: string): boolean {
    return sel.split(",").map(s => s.trim()).filter(Boolean).some(part => matchNode(this, part));
  }
  closest(sel: string): DomNode | null {
    for (let n: DomNode | null = this; n; n = n.parentElement) if (n.matches(sel)) return n;
    return null;
  }
  querySelector(sel: string): DomNode | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): DomNode[] {
    const out: DomNode[] = [];
    const walk = (n: DomNode): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

function matchNode(n: DomNode, part: string): boolean {
  if (part === "[tabindex]:not([tabindex='-1'])") {
    return n.hasAttribute("tabindex") && n.getAttribute("tabindex") !== "-1";
  }
  const tagMatch = /^([a-z]+)/i.exec(part);
  if (tagMatch && n.localName !== tagMatch[1]!.toLowerCase()) return false;
  const classMatches = part.match(/\.[a-z0-9_-]+/gi);
  if (classMatches) {
    const classes = (n.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
    for (const cm of classMatches) if (!classes.includes(cm.slice(1))) return false;
  }
  const attrRe = /\[([a-z-]+)(\*?=)?(?:(['"]?)([^'"\]]*)\3)?\]/gi;
  let m: RegExpExecArray | null;
  while ((m = attrRe.exec(part)) !== null) {
    const [, key, op, , val] = m;
    if (!op) {
      if (!n.hasAttribute(key!)) return false;
    } else if (op === "=") {
      if (n.getAttribute(key!) !== val) return false;
    } else if (op === "*=") {
      const got = n.getAttribute(key!);
      if (got === null || !got.includes(val ?? "")) return false;
    }
  }
  return true;
}

class DomDoc {
  nodeType = 9;
  body: DomNode;
  location = { origin: "https://jobs.ashbyhq.com", pathname: "/acme/job-1" };
  observers = new Set<() => void>();
  defaultView: Record<string, unknown>;

  constructor() {
    this.body = new DomNode(this, "body");
    const doc = this;
    this.defaultView = {
      DataTransfer: FakeDataTransfer,
      File: FakeFile,
      Event,
      MutationObserver: class {
        private cb: () => void;
        constructor(cb: () => void) { this.cb = cb; }
        observe(): void { doc.observers.add(this.cb); }
        disconnect(): void { doc.observers.delete(this.cb); }
      },
      getComputedStyle: (n: DomNode) => ({
        display: n.style.display ?? (n.hasAttribute("hidden") ? "none" : "block"),
        visibility: n.style.visibility ?? "visible",
        opacity: n.style.opacity ?? "1",
        clip: n.style.clip ?? "auto",
        clipPath: n.style.clipPath ?? "none",
        overflow: n.style.overflow ?? "visible",
      }),
    };
  }
  notifyMutation(): void {
    for (const cb of [...this.observers]) cb();
  }
  el(tag: string, attrs: Record<string, string> = {}, text = ""): DomNode {
    const n = new DomNode(this, tag, text);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  }
  querySelectorAll(sel: string): DomNode[] { return this.body.querySelectorAll(sel); }
}

function fileRef(el: DomNode, label: string, name: string, required = true): FieldRef {
  return {
    info: {
      kind: "file",
      label,
      name,
      autocomplete: "",
      automationId: el.getAttribute("data-automation-id") ?? "",
      options: [],
      required,
      value: [],
    },
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
  };
}

function buildNonWorkdayWidget(doc: DomDoc, id: string, label: string): { box: DomNode; inp: DomNode; ref: FieldRef } {
  const box = doc.el("div", { class: "ashby-upload-box", id: `${id}-box` });
  const btn = doc.el("button", { type: "button" }, "Upload File");
  const inp = doc.el("input", { type: "file", id, name: id });
  inp.rendered = false;
  inp.style.display = "none";
  box.append(btn, inp);
  doc.body.append(box);
  return { box, inp, ref: fileRef(inp, label, id) };
}

afterEach(() => {
  resetUploadsSent();
  resetUploadedFields();
});

describe("cross-portal putFile & fillAll verification", () => {
  const resume: ResumeFetch = { ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-04T12:00:00Z" };
  const cover: CoverFetch = { ok: true, name: "Cover_Test.pdf", bytes: COVER_PDF, body: "", pickedAt: "2026-12-04T12:00:00Z", hasPDF: true };

  test("non-Workday portal that clears el.files without rendering an uploaded item returns refused, leaves data-vani-file unset, and does not record in formaudit", async () => {
    const doc = new DomDoc();
    const { inp, ref } = buildNonWorkdayWidget(doc, "resume", "Resume");
    inp.addEventListener("change", () => {
      inp.files = []; // server/client rejected the file and cleared input, rendering no item
    });

    const [out] = await fillAll([ref], emptyBank(), "jobs.ashbyhq.com", {
      resume: async () => resume,
      uploadMs: 120,
    });

    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_FILE);
    expect(inp.hasAttribute("data-vani-file")).toBe(false);
    expect(auditHasValue(ref)).toBe(false);
    expect(auditForm([ref]).missed.map(m => m.reason)).toEqual(["unattached_file"]);
  });

  test("non-Workday cover letter rejection returns refused with PAGE_REFUSED_COVER and leaves data-vani-file unset", async () => {
    const doc = new DomDoc();
    const { inp, ref } = buildNonWorkdayWidget(doc, "cover_letter", "Cover Letter");
    inp.addEventListener("change", () => {
      inp.files = [];
    });

    const [out] = await fillAll([ref], emptyBank(), "job-boards.greenhouse.io", {
      cover: async () => cover,
      uploadMs: 120,
    });

    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_COVER);
    expect(inp.hasAttribute("data-vani-file")).toBe(false);
    expect(auditHasValue(ref)).toBe(false);
  });

  test("non-Workday synchronous native input keeping el.files[0] confirms taken promptly without waiting for UPLOAD_CONFIRM_MS", async () => {
    const doc = new DomDoc();
    const { inp, ref } = buildNonWorkdayWidget(doc, "resume", "Resume");

    const t0 = Date.now();
    const [out] = await fillAll([ref], emptyBank(), "jobs.lever.co", {
      resume: async () => resume,
      uploadMs: UPLOAD_CONFIRM_MS,
    });
    const elapsed = Date.now() - t0;

    expect(out?.filled).toBe(true);
    expect(out?.review).toBe(true);
    expect(out?.check).toBeUndefined();
    expect(elapsed).toBeLessThan(1_000);
    expect(inp.getAttribute("data-vani-file")).toBe(`${resume.name}\t${resume.bytes.length}`);
    expect(verifyUploadReadback(inp as unknown as Element, { name: resume.name, size: resume.bytes.length })).toBe(true);
  });

  test("non-Workday async widget that clears el.files and renders an uploaded pill confirms taken, prevents duplicate uploads, and passes readback", async () => {
    const doc = new DomDoc();
    const { box, inp, ref } = buildNonWorkdayWidget(doc, "resume", "Resume");
    let changes = 0;
    inp.addEventListener("change", () => {
      changes++;
      const spinner = doc.el("div", { role: "progressbar" }, "Uploading...");
      box.append(spinner);
      setTimeout(() => {
        spinner.remove();
        inp.files = [];
        const pill = doc.el("div", { class: "file-preview" }, "Resume_Test.pdf");
        pill.append(doc.el("button", { type: "button", "aria-label": "Remove" }, "Remove"));
        box.append(pill);
      }, 40);
    });

    const [out] = await fillAll([ref], emptyBank(), "jobs.ashbyhq.com", {
      resume: async () => resume,
      uploadMs: 1_000,
    });

    expect(out?.filled).toBe(true);
    expect(out?.check).toBeUndefined();
    expect(inp.files.length).toBe(0);
    expect(uploadItems(inp as unknown as Element)).toBeGreaterThan(0);
    expect(verifyUploadReadback(inp as unknown as Element, { name: resume.name, size: resume.bytes.length })).toBe(true);
    expect(auditHasValue(ref)).toBe(true);

    // Repeated fill (even with overwrite: true) must NOT upload twice
    const [again] = await fillAll([ref], emptyBank(), "jobs.ashbyhq.com", {
      resume: async () => resume,
      overwrite: true,
      uploadMs: 500,
    });
    expect(again?.filled).toBe(false);
    expect(again?.reason).toBe("has_value");
    expect(changes).toBe(1);
  });

  test("non-Workday widget that shows pending activity then fails and clears el.files returns refused", async () => {
    const doc = new DomDoc();
    const { box, inp, ref } = buildNonWorkdayWidget(doc, "resume", "Resume");
    inp.addEventListener("change", () => {
      const spinner = doc.el("div", { role: "progressbar" }, "Uploading...");
      box.append(spinner);
      setTimeout(() => {
        spinner.remove();
        inp.files = [];
      }, 30);
    });

    const [out] = await fillAll([ref], emptyBank(), "jobs.ashbyhq.com", {
      resume: async () => resume,
      uploadMs: 150,
    });

    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(inp.hasAttribute("data-vani-file")).toBe(false);
    expect(auditHasValue(ref)).toBe(false);
  });
});

describe("content.ts submit gates (writesOf, coverGate, decideSubmit) and SPA route-change reset", () => {
  type Listener = (msg: unknown, sender: unknown, reply: (v: unknown) => void) => boolean | void;
  const g = globalThis as Record<string, unknown>;
  let saved: Record<string, unknown> = {};
  let page: ReturnType<typeof createFakePage>;
  const winListeners: Record<string, Array<(e: unknown) => void>> = {};
  let listener: Listener | undefined;
  let bodyText = "Application form";
  let clickCount = 0;
  let coverBytes = COVER_PDF;
  let coverName = "Cover_Test.pdf";
  const moCallbacks = new Set<() => void>();

  class SubmitEl {
    nodeType = 1;
    parentElement: SubmitEl | null = null;
    children: SubmitEl[] = [];
    attrs: Record<string, string> = {};
    style: Record<string, string> = {};
    isConnected = true;
    rendered = true;
    rect = { width: 120, height: 32 };
    disabled = false;
    inert = false;
    required = false;
    placeholder = "";
    autocomplete = "";
    files: FakeFile[] = [];
    labels?: SubmitEl[];
    get ownerDocument() { return page.doc; }

    constructor(public localName: string, public text = "") {}
    get tagName(): string { return this.localName.toUpperCase(); }
    get id(): string { return this.attrs["id"] ?? ""; }
    set id(v: string) { this.attrs["id"] = v; }
    get name(): string { return this.attrs["name"] ?? ""; }
    set name(v: string) { this.attrs["name"] = v; }
    get type(): string { return this.attrs["type"] ?? (this.localName === "input" ? "text" : ""); }
    get value(): string { return ""; }
    get childNodes(): unknown[] {
      const out: unknown[] = [];
      if (this.text) out.push({ nodeType: 3, textContent: this.text, nodeValue: this.text });
      for (const c of this.children) out.push(c);
      return out;
    }
    get classList() {
      const self = this;
      return {
        contains: (c: string) => (self.attrs["class"] ?? "").split(/\s+/).includes(c),
        add: (c: string) => { self.attrs["class"] = `${self.attrs["class"] ?? ""} ${c}`.trim(); },
        remove: (c: string) => { self.attrs["class"] = (self.attrs["class"] ?? "").split(/\s+/).filter(x => x !== c).join(" "); },
      };
    }
    get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
    get innerText(): string { return this.textContent; }
    append(...kids: SubmitEl[]): this {
      for (const c of kids) {
        c.parentElement = this;
        c.isConnected = true;
        this.children.push(c);
      }
      return this;
    }
    remove(): void {
      if (!this.parentElement) return;
      this.parentElement.children = this.parentElement.children.filter(c => c !== this);
      this.parentElement = null;
      this.isConnected = false;
    }
    getAttribute(k: string): string | null { return this.attrs[k] ?? null; }
    setAttribute(k: string, v: string): void { this.attrs[k] = v; }
    removeAttribute(k: string): void { delete this.attrs[k]; }
    hasAttribute(k: string): boolean { return k in this.attrs; }
    contains(other: SubmitEl): boolean {
      for (let n: SubmitEl | null = other; n; n = n.parentElement) if (n === this) return true;
      return false;
    }
    getRootNode(): unknown { return page.doc; }
    getClientRects(): unknown[] { return this.rendered ? [this.rect] : []; }
    getBoundingClientRect(): { width: number; height: number; left: number; top: number; right: number; bottom: number } {
      return this.rendered
        ? { width: this.rect.width, height: this.rect.height, left: 0, top: 0, right: this.rect.width, bottom: this.rect.height }
        : { width: 0, height: 0, left: 0, top: 0, right: 0, bottom: 0 };
    }
    click(): void {
      clickCount++;
      bodyText = "Thank you for your application!";
      for (const cb of [...moCallbacks]) cb();
    }
    matches(sel: string): boolean {
      return sel.split(",").map(s => s.trim()).filter(Boolean).some(part => matchSubmitEl(this, part));
    }
    closest(sel: string): SubmitEl | null {
      for (let n: SubmitEl | null = this; n; n = n.parentElement) if (n.matches(sel)) return n;
      return null;
    }
    querySelector(sel: string): SubmitEl | null { return this.querySelectorAll(sel)[0] ?? null; }
    querySelectorAll(sel: string): SubmitEl[] {
      const out: SubmitEl[] = [];
      const walk = (n: SubmitEl): void => {
        for (const c of n.children) {
          if (c.matches(sel)) out.push(c);
          walk(c);
        }
      };
      walk(this);
      return out;
    }
  }

  function matchSubmitEl(n: SubmitEl, part: string): boolean {
    if (part === "*") return true;
    const notMatches = [...part.matchAll(/:not\(([^)]+)\)/g)];
    let clean = part.replace(/:not\([^)]+\)/g, "");
    for (const nm of notMatches) {
      if (matchSubmitEl(n, nm[1]!.trim())) return false;
    }
    const tagMatch = /^([a-z]+)/i.exec(clean);
    if (tagMatch && n.localName !== tagMatch[1]!.toLowerCase()) return false;
    const classMatches = clean.match(/\.[a-z0-9_-]+/gi);
    if (classMatches) {
      const classes = (n.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
      for (const cm of classMatches) if (!classes.includes(cm.slice(1))) return false;
    }
    const attrRe = /\[([a-z-]+)(\*?=)?(?:(['"]?)([^'"\]]*)\3)?\]/gi;
    let m: RegExpExecArray | null;
    while ((m = attrRe.exec(clean)) !== null) {
      const [, key, op, , val] = m;
      if (!op) {
        if (!n.hasAttribute(key!)) return false;
      } else if (op === "=") {
        if (n.getAttribute(key!) !== val) return false;
      } else if (op === "*=") {
        const got = n.getAttribute(key!);
        if (got === null || !got.includes(val ?? "")) return false;
      }
    }
    return true;
  }

  let rootBody: SubmitEl;
  const settle = async (n = 10): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };

  function callSubmitPage(): Promise<{ sent: boolean; code?: string; detail?: string }> {
    return new Promise(resolve => {
      listener!({ type: "submitPage", armed: true }, {}, r => resolve(r as { sent: boolean; code?: string; detail?: string }));
    });
  }

  function toBase64(bytes: Uint8Array): string {
    return Buffer.from(bytes).toString("base64");
  }

  const realSetTimeout = globalThis.setTimeout;
  const realClearTimeout = globalThis.clearTimeout;
  const realSetInterval = globalThis.setInterval;
  const realClearInterval = globalThis.clearInterval;
  const pendingTimers = new Set<ReturnType<typeof setTimeout>>();
  const pendingIntervals = new Set<ReturnType<typeof setInterval>>();

  beforeAll(async () => {
    saved = {
      chrome: g.chrome,
      HTMLElement: g.HTMLElement,
      HTMLInputElement: g.HTMLInputElement,
      HTMLSelectElement: g.HTMLSelectElement,
      HTMLTextAreaElement: g.HTMLTextAreaElement,
      Node: g.Node,
      NodeFilter: g.NodeFilter,
    };
    globalThis.setTimeout = ((fn: (...a: unknown[]) => void, ms?: number, ...args: unknown[]) => {
      const id = realSetTimeout((...a: unknown[]) => {
        pendingTimers.delete(id);
        fn(...a);
      }, ms, ...args);
      pendingTimers.add(id);
      return id;
    }) as typeof setTimeout;
    globalThis.clearTimeout = ((id?: ReturnType<typeof setTimeout>) => {
      if (id !== undefined) pendingTimers.delete(id);
      realClearTimeout(id);
    }) as typeof clearTimeout;
    globalThis.setInterval = ((fn: (...a: unknown[]) => void, ms?: number, ...args: unknown[]) => {
      const id = realSetInterval(fn, ms, ...args);
      pendingIntervals.add(id);
      return id;
    }) as typeof setInterval;
    globalThis.clearInterval = ((id?: ReturnType<typeof setInterval>) => {
      if (id !== undefined) pendingIntervals.delete(id);
      realClearInterval(id);
    }) as typeof clearInterval;
    page = createFakePage("https://jobs.ashbyhq.com/acme/apply/job-1", [], null);
    page.install();
    page.view.location.pathname = "/acme/apply/job-1";
    page.doc.location = page.view.location;
    page.view.addEventListener = (type: string, fn: (e: unknown) => void) => {
      (winListeners[type] ??= []).push(fn);
    };
    g.HTMLElement = SubmitEl;
    g.HTMLInputElement = SubmitEl;
    g.HTMLSelectElement = SubmitEl;
    g.HTMLTextAreaElement = SubmitEl;
    g.Node = { ELEMENT_NODE: 1, TEXT_NODE: 3 };
    g.NodeFilter = { SHOW_ELEMENT: 1, SHOW_TEXT: 4, SHOW_CDATA_SECTION: 8, FILTER_ACCEPT: 1, FILTER_REJECT: 2, FILTER_SKIP: 3 };
    rootBody = new SubmitEl("body");
    Object.defineProperty(rootBody, "innerText", { get: () => bodyText, configurable: true });
    page.doc.body = rootBody;
    page.doc.documentElement = rootBody;
    page.doc.querySelectorAll = (sel: string) => rootBody.querySelectorAll(sel);
    page.doc.querySelector = (sel: string) => rootBody.querySelector(sel);
    page.doc.getElementById = (id: string) => rootBody.querySelector(`[id='${id}']`);
    page.doc.createTreeWalker = (root: SubmitEl, _what: number, filter?: { acceptNode: (n: unknown) => number }) => {
      const list: unknown[] = [];
      const walk = (n: SubmitEl): void => {
        if (n.text) list.push({ nodeType: 3, data: n.text });
        for (const c of n.children) {
          const decision = filter ? filter.acceptNode(c) : 1;
          if (decision === 2) continue;
          if (decision === 1) list.push(c);
          walk(c);
        }
      };
      walk(root);
      let idx = 0;
      return { nextNode: () => (idx < list.length ? list[idx++] : null) };
    };
    page.view.getComputedStyle = (n: SubmitEl) => ({
      display: n.style.display ?? (n.hasAttribute("hidden") ? "none" : "block"),
      visibility: n.style.visibility ?? "visible",
      opacity: n.style.opacity ?? "1",
      clip: n.style.clip ?? "auto",
      clipPath: n.style.clipPath ?? "none",
      overflow: n.style.overflow ?? "visible",
      position: "static",
    });
    class ObservableMO {
      private cb: () => void;
      constructor(cb: () => void) { this.cb = cb; }
      observe(): void { moCallbacks.add(this.cb); }
      disconnect(): void { moCallbacks.delete(this.cb); }
    }
    page.view.MutationObserver = ObservableMO;
    g.MutationObserver = ObservableMO;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendMessage(msg: { type?: string }) {
          if (msg.type === "getBank") return Promise.resolve({ bank: emptyBank() });
          if (msg.type === "coverGet") {
            return Promise.resolve({
              found: true,
              name: coverName,
              pdf: toBase64(coverBytes),
              body: "Dear Hiring Team, please find my cover letter attached.",
              pickedAt: "2026-12-04T12:00:00Z",
            });
          }
          if (msg.type === "jobRow") return Promise.resolve({ row: null });
          return Promise.resolve({ ok: true });
        },
      },
    };
    await import("../src/content.ts?cross-portal-submit");
    await settle();
  });

  afterAll(() => {
    for (const id of pendingTimers) realClearTimeout(id);
    pendingTimers.clear();
    for (const id of pendingIntervals) realClearInterval(id);
    pendingIntervals.clear();
    globalThis.setTimeout = realSetTimeout;
    globalThis.clearTimeout = realClearTimeout;
    globalThis.setInterval = realSetInterval;
    globalThis.clearInterval = realClearInterval;
    page.restore();
    g.chrome = saved.chrome;
    g.HTMLElement = saved.HTMLElement;
    g.HTMLInputElement = saved.HTMLInputElement;
    g.HTMLSelectElement = saved.HTMLSelectElement;
    g.HTMLTextAreaElement = saved.HTMLTextAreaElement;
    g.Node = saved.Node;
    g.NodeFilter = saved.NodeFilter;
  });

  function mountPortalForm(kind: "workday" | "non-workday"): { resumeInput: SubmitEl; coverInput: SubmitEl; coverBox: SubmitEl } {
    rootBody.children = [];
    bodyText = "Application form";
    clickCount = 0;

    let resumeInput: SubmitEl;
    let coverInput: SubmitEl;
    let coverBox: SubmitEl;

    if (kind === "workday") {
      const rGroup = new SubmitEl("div");
      rGroup.setAttribute("role", "group");
      rGroup.setAttribute("aria-labelledby", "Resume/CV-section");
      const rHeading = new SubmitEl("h4", "Resume/CV");
      rHeading.setAttribute("id", "Resume/CV-section");
      const rWd = new SubmitEl("div");
      rWd.setAttribute("data-automation-id", "attachments-FileUpload");
      const rBtn = new SubmitEl("button", "Select files");
      rBtn.setAttribute("type", "button");
      rBtn.setAttribute("data-automation-id", "select-files");
      resumeInput = new SubmitEl("input");
      resumeInput.setAttribute("type", "file");
      resumeInput.setAttribute("id", "wd-resume");
      resumeInput.setAttribute("name", "resume");
      resumeInput.setAttribute("required", "");
      resumeInput.setAttribute("data-automation-id", "file-upload-input-ref");
      resumeInput.required = true;
      resumeInput.rendered = false;
      resumeInput.style.display = "none";
      const rItem = new SubmitEl("div", "Resume_Test.pdf");
      rItem.setAttribute("data-automation-id", "file-upload-item");
      rWd.append(rBtn, resumeInput, rItem);
      rGroup.append(rHeading, rWd);

      const cGroup = new SubmitEl("div");
      cGroup.setAttribute("role", "group");
      cGroup.setAttribute("aria-labelledby", "Cover-Letter-section");
      const cHeading = new SubmitEl("h4", "Cover Letter");
      cHeading.setAttribute("id", "Cover-Letter-section");
      const cWd = new SubmitEl("div");
      cWd.setAttribute("data-automation-id", "attachments-FileUpload");
      const cBtn = new SubmitEl("button", "Select files");
      cBtn.setAttribute("type", "button");
      cBtn.setAttribute("data-automation-id", "select-files");
      coverInput = new SubmitEl("input");
      coverInput.setAttribute("type", "file");
      coverInput.setAttribute("id", "wd-cover");
      coverInput.setAttribute("name", "cover_letter");
      coverInput.setAttribute("required", "");
      coverInput.setAttribute("data-automation-id", "file-upload-input-ref");
      coverInput.required = true;
      coverInput.rendered = false;
      coverInput.style.display = "none";
      const cItem = new SubmitEl("div", "Cover_Test.pdf");
      cItem.setAttribute("data-automation-id", "file-upload-item");
      cWd.append(cBtn, coverInput, cItem);
      cGroup.append(cHeading, cWd);
      coverBox = cWd;

      const submitBtn = new SubmitEl("button", "Submit application");
      submitBtn.setAttribute("type", "submit");
      rootBody.append(rGroup, cGroup, submitBtn);
    } else {
      const rBox = new SubmitEl("div");
      rBox.setAttribute("class", "ashby-upload-widget");
      const rLabel = new SubmitEl("label", "Resume");
      rLabel.setAttribute("for", "ashby-resume");
      const rBtn = new SubmitEl("button", "Upload File");
      rBtn.setAttribute("type", "button");
      resumeInput = new SubmitEl("input");
      resumeInput.setAttribute("type", "file");
      resumeInput.setAttribute("id", "ashby-resume");
      resumeInput.setAttribute("name", "resume");
      resumeInput.setAttribute("required", "");
      resumeInput.required = true;
      resumeInput.rendered = false;
      resumeInput.style.display = "none";
      resumeInput.labels = [rLabel];
      const rPill = new SubmitEl("div", "Resume_Test.pdf");
      rPill.setAttribute("class", "file-preview");
      rBox.append(rLabel, rBtn, resumeInput, rPill);

      coverBox = new SubmitEl("div");
      coverBox.setAttribute("class", "ashby-upload-widget");
      const cLabel = new SubmitEl("label", "Cover Letter");
      cLabel.setAttribute("for", "ashby-cover");
      const cBtn = new SubmitEl("button", "Upload File");
      cBtn.setAttribute("type", "button");
      coverInput = new SubmitEl("input");
      coverInput.setAttribute("type", "file");
      coverInput.setAttribute("id", "ashby-cover");
      coverInput.setAttribute("name", "cover_letter");
      coverInput.setAttribute("required", "");
      coverInput.required = true;
      coverInput.rendered = false;
      coverInput.style.display = "none";
      coverInput.labels = [cLabel];
      const cPill = new SubmitEl("div", "Cover_Test.pdf");
      cPill.setAttribute("class", "file-preview");
      coverBox.append(cLabel, cBtn, coverInput, cPill);

      const submitBtn = new SubmitEl("button", "Submit application");
      submitBtn.setAttribute("type", "submit");
      rootBody.append(rBox, coverBox, submitBtn);
    }

    return { resumeInput, coverInput, coverBox };
  }

  test("Workday and non-Workday cleared async resume and required cover letter inputs pass writesOf, coverGate, and decideSubmit", async () => {
    for (const kind of ["workday", "non-workday"] as const) {
      resetUploadsSent();
      resetUploadedFields();
      coverName = "Cover_Test.pdf";
      coverBytes = COVER_PDF;

      const { resumeInput, coverInput } = mountPortalForm(kind);
      // Simulate Vani having attached and confirmed both files, and the widgets clearing el.files
      resumeInput.setAttribute("data-vani-file", `Resume_Test.pdf\t${PDF.length}`);
      coverInput.setAttribute("data-vani-file", `${coverName}\t${coverBytes.length}`);
      noteUploadVerified(resumeInput as unknown as Element, { name: "Resume_Test.pdf", size: PDF.length }, { async: true, saw: true });
      noteUploadVerified(coverInput as unknown as Element, { name: coverName, size: coverBytes.length }, { async: true, saw: true });
      noteVaniAttach(resumeInput as unknown as Element);
      noteVaniAttach(coverInput as unknown as Element);

      expect(resumeInput.files.length).toBe(0);
      expect(coverInput.files.length).toBe(0);

      const res = await callSubmitPage();
      expect(res).toEqual({ sent: true });
      expect(clickCount).toBe(1);
    }
  });

  test("cover letter widget holding a different file name or byte size fails coverGate with code: 'cover'", async () => {
    resetUploadsSent();
    resetUploadedFields();
    coverName = "Cover_Job_Current.pdf";
    coverBytes = COVER_PDF;

    const { resumeInput, coverInput } = mountPortalForm("non-workday");
    const scanned = scanForm(page.doc as unknown as Document).refs;
    expect(scanned.map(r => r.info.label)).toEqual(["Resume", "Cover Letter"]);
    resumeInput.setAttribute("data-vani-file", `Resume_Test.pdf\t${PDF.length}`);
    noteUploadVerified(resumeInput as unknown as Element, { name: "Resume_Test.pdf", size: PDF.length }, { async: true, saw: true });
    noteVaniAttach(resumeInput as unknown as Element);

    // Different file name on cover letter widget (still passes writesOf for its own stamp, fails coverGate for current job's cover)
    coverInput.setAttribute("data-vani-file", `Cover_Other_Job.pdf\t${COVER_PDF.length}`);
    noteUploadVerified(coverInput as unknown as Element, { name: "Cover_Other_Job.pdf", size: COVER_PDF.length }, { async: true, saw: true });
    noteVaniAttach(coverInput as unknown as Element);

    const wrongName = await callSubmitPage();
    expect(wrongName.sent).toBe(false);
    expect(wrongName.code).toBe("cover");
    expect(clickCount).toBe(0);

    // Different byte size on cover letter widget
    coverInput.setAttribute("data-vani-file", `${coverName}\t${COVER_PDF.length + 10}`);
    noteUploadVerified(coverInput as unknown as Element, { name: coverName, size: COVER_PDF.length + 10 }, { async: true, saw: true });

    const wrongSize = await callSubmitPage();
    expect(wrongSize.sent).toBe(false);
    expect(wrongSize.code).toBe("cover");
    expect(clickCount).toBe(0);
  });

  test("SPA route change through tracker clears uploadedFields and upload state so empty required file input on next route reports unattached_file", async () => {
    resetUploadsSent();
    resetUploadedFields();

    // Job 1: attach resume
    const { resumeInput } = mountPortalForm("non-workday");
    noteUploadVerified(resumeInput as unknown as Element, { name: "Resume_Test.pdf", size: PDF.length }, { async: true, saw: true });
    noteVaniAttach(resumeInput as unknown as Element);
    expect(verifyUploadReadback(resumeInput as unknown as Element, { name: "Resume_Test.pdf", size: PDF.length })).toBe(true);

    // Trigger SPA route change via popstate listener installed by tracker.ts
    page.view.location.href = "https://jobs.ashbyhq.com/acme/apply/job-2";
    page.view.location.pathname = "/acme/apply/job-2";
    for (const fn of winListeners.popstate ?? []) fn(new Event("popstate"));
    await settle();

    // Mount next route's form with an empty required resume input (same name/id, no uploaded pill)
    rootBody.children = [];
    bodyText = "Application form";
    const rBox2 = new SubmitEl("div");
    rBox2.setAttribute("class", "ashby-upload-widget");
    const rLabel2 = new SubmitEl("label", "Resume");
    rLabel2.setAttribute("for", "ashby-resume");
    const rBtn2 = new SubmitEl("button", "Upload File");
    rBtn2.setAttribute("type", "button");
    const resume2 = new SubmitEl("input");
    resume2.setAttribute("type", "file");
    resume2.setAttribute("id", "ashby-resume");
    resume2.setAttribute("name", "resume");
    resume2.setAttribute("required", "");
    resume2.required = true;
    resume2.rendered = false;
    resume2.style.display = "none";
    resume2.labels = [rLabel2];
    rBox2.append(rLabel2, rBtn2, resume2);
    const submitBtn2 = new SubmitEl("button", "Submit application");
    submitBtn2.setAttribute("type", "submit");
    rootBody.append(rBox2, submitBtn2);

    const ref2: FieldRef = {
      info: { kind: "file", label: "Resume", name: "resume", autocomplete: "", automationId: "", options: [], required: true, value: [] },
      els: [resume2 as unknown as HTMLElement],
      widget: "native",
      manual: "",
    };

    expect(verifyUploadReadback(resume2 as unknown as Element, { name: "Resume_Test.pdf", size: PDF.length })).toBe(false);
    const audit = auditForm([ref2]);
    expect(audit.missed.map(m => m.reason)).toEqual(["unattached_file"]);

    // Submit gate blocks with code: "audit" because required file is unattached on the new route
    const res = await callSubmitPage();
    expect(res.sent).toBe(false);
    expect(res.code).toBe("audit");
  });
});
