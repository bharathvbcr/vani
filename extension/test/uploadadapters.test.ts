// Per-portal ATS upload adapter registry, submit-gate verification, and SPA lifecycle reset tests.
// Every fixture, filename, and value here is synthetic.
import { afterEach, describe, expect, test } from "bun:test";
import { fillAll, PAGE_REFUSED_COVER, PAGE_REFUSED_FILE } from "../src/fill";
import { auditForm, hasValue as auditHasValue, noteFileChange, noteVaniAttach } from "../src/formaudit";
import { decideSubmit } from "../src/submit";
import { createTracker } from "../src/tracker";
import { emptyBank, type FieldInfo } from "../src/types";
import type { FieldRef } from "../src/extract";
import {
  UPLOAD_ADAPTERS,
  genericUploadAdapter,
  getUploadAdapter,
  getUploadAdapterByPortal,
  parseVaniFileMark,
  resetUploadAdapters,
  type UploadPortalId,
} from "../src/uploadadapters";
import { createUploadLifecycleManager, resetPageUploadState } from "../src/uploadlifecycle";
import type { ResumeFetch } from "../src/resume";
import type { CoverFetch } from "../src/cover";

// --- Minimal interactive DOM harness supporting DataTransfer, File, Events, selectors, and timers ---

class MockFile {
  constructor(public parts: unknown[], public name: string, public opts?: { type?: string }) {}
  get size(): number {
    let total = 0;
    for (const p of this.parts) {
      if (p instanceof Uint8Array) total += p.byteLength;
      else if (typeof p === "string") total += p.length;
    }
    return total;
  }
}

class MockDataTransfer {
  private list: MockFile[] = [];
  items = {
    add: (f: MockFile) => {
      this.list.push(f);
    },
  };
  get files(): FileList {
    const arr = [...this.list];
    return Object.assign(arr, {
      item: (i: number) => arr[i] ?? null,
    }) as unknown as FileList;
  }
}

class MockEvent {
  type: string;
  bubbles: boolean;
  target: unknown = null;
  isTrusted: boolean;
  constructor(type: string, init?: { bubbles?: boolean; isTrusted?: boolean }) {
    this.type = type;
    this.bubbles = init?.bubbles ?? false;
    this.isTrusted = init?.isTrusted ?? false;
  }
}

type Listener = (ev: MockEvent) => void;

class MockElement {
  nodeType = 1;
  parentElement: MockElement | null = null;
  children: MockElement[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  isConnected = true;
  rendered = true;
  rect = { width: 140, height: 36 };
  disabled = false;
  inert = false;
  files: FileList | null = null;
  value = "";
  private listeners = new Map<string, Listener[]>();

  constructor(public ownerDocument: MockDocument, public localName: string, public text = "") {}

  get tagName(): string { return this.localName.toUpperCase(); }
  get id(): string { return this.attrs["id"] ?? ""; }
  set id(v: string) { this.attrs["id"] = v; }
  get name(): string { return this.attrs["name"] ?? ""; }
  set name(v: string) { this.attrs["name"] = v; }
  get type(): string { return this.attrs["type"] ?? (this.localName === "input" ? "text" : ""); }
  set type(v: string) { this.attrs["type"] = v; }
  get className(): string { return this.attrs["class"] ?? ""; }
  set className(v: string) { this.attrs["class"] = v; }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.text = v; this.children = []; }

  append(...kids: MockElement[]): this {
    for (const c of kids) {
      if (c.parentElement) c.remove();
      c.parentElement = this;
      c.isConnected = this.isConnected;
      this.children.push(c);
    }
    return this;
  }

  remove(): void {
    if (this.parentElement) {
      const idx = this.parentElement.children.indexOf(this);
      if (idx >= 0) this.parentElement.children.splice(idx, 1);
      this.parentElement = null;
    }
    const markDisconnected = (n: MockElement): void => {
      n.isConnected = false;
      for (const ch of n.children) markDisconnected(ch);
    };
    markDisconnected(this);
  }

  replaceWith(next: MockElement): void {
    if (!this.parentElement) return;
    const parent = this.parentElement;
    const idx = parent.children.indexOf(this);
    if (idx < 0) return;
    next.parentElement = parent;
    next.isConnected = parent.isConnected;
    parent.children[idx] = next;
    this.parentElement = null;
    this.isConnected = false;
  }

  getAttribute(k: string): string | null { return k in this.attrs ? this.attrs[k]! : null; }
  setAttribute(k: string, v: string): void { this.attrs[k] = v; }
  removeAttribute(k: string): void { delete this.attrs[k]; }
  hasAttribute(k: string): boolean { return k in this.attrs; }

  contains(other: MockElement): boolean {
    for (let n: MockElement | null = other; n; n = n.parentElement) if (n === this) return true;
    return false;
  }

  getRootNode(): MockDocument { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [this.rect] : []; }
  getBoundingClientRect(): { width: number; height: number } { return this.rendered ? this.rect : { width: 0, height: 0 }; }

  addEventListener(type: string, fn: Listener): void {
    const arr = this.listeners.get(type) ?? [];
    arr.push(fn);
    this.listeners.set(type, arr);
  }

  dispatchEvent(ev: MockEvent): boolean {
    ev.target = this;
    for (const fn of this.listeners.get(ev.type) ?? []) fn(ev);
    return true;
  }

  matches(sel: string): boolean {
    return sel.split(",").map(s => s.trim()).filter(Boolean).some(part => matchCompound(this, part));
  }

  closest(sel: string): MockElement | null {
    for (let n: MockElement | null = this; n; n = n.parentElement) if (n.matches(sel)) return n;
    return null;
  }

  querySelector(sel: string): MockElement | null {
    return this.querySelectorAll(sel)[0] ?? null;
  }

  querySelectorAll(sel: string): MockElement[] {
    const out: MockElement[] = [];
    const walk = (n: MockElement): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

function matchCompound(n: MockElement, sel: string): boolean {
  if (sel === "[tabindex]:not([tabindex='-1'])") {
    return n.hasAttribute("tabindex") && n.getAttribute("tabindex") !== "-1";
  }
  let rest = sel.trim();
  const tagMatch = /^([a-z][a-z0-9-]*)/i.exec(rest);
  if (tagMatch) {
    if (n.localName !== tagMatch[1]!.toLowerCase()) return false;
    rest = rest.slice(tagMatch[0].length);
  }
  const classes = (n.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
  const idRe = /#([a-zA-Z0-9_-]+)/g;
  let m: RegExpExecArray | null;
  while ((m = idRe.exec(rest)) !== null) {
    if (n.id !== m[1]) return false;
  }
  rest = rest.replace(idRe, "");

  const attrRe = /\[([a-zA-Z0-9_-]+)(?:(\*?=)(['"]?)([^'"\]]*)\3)?\]/g;
  while ((m = attrRe.exec(rest)) !== null) {
    const [, key, op, , val] = m;
    if (!op) {
      if (!n.hasAttribute(key!)) return false;
    } else if (op === "=") {
      if (n.getAttribute(key!) !== val) return false;
    } else if (op === "*=") {
      const actual = n.getAttribute(key!) ?? "";
      if (!actual.includes(val!)) return false;
    }
  }
  rest = rest.replace(attrRe, "");

  const classRe = /\.([a-zA-Z0-9_-]+)/g;
  while ((m = classRe.exec(rest)) !== null) {
    if (!classes.includes(m[1]!)) return false;
  }
  return true;
}

class MockDocument {
  nodeType = 9;
  body: MockElement;
  location: { href: string; origin: string; pathname: string; hostname: string };
  defaultView: Record<string, unknown>;

  constructor(href: string) {
    const u = new URL(href);
    this.location = { href: u.href, origin: u.origin, pathname: u.pathname, hostname: u.hostname };
    this.body = new MockElement(this, "body");
    this.defaultView = {
      DataTransfer: MockDataTransfer,
      File: MockFile,
      Event: MockEvent,
      location: this.location,
      getComputedStyle: (n: MockElement) => ({
        display: n.style.display ?? (n.hasAttribute("hidden") ? "none" : "block"),
        visibility: n.style.visibility ?? "visible",
        opacity: n.style.opacity ?? "1",
        clip: n.style.clip ?? "auto",
        clipPath: n.style.clipPath ?? "none",
        overflow: n.style.overflow ?? "visible",
      }),
    };
  }

  el(tag: string, attrs: Record<string, string> = {}, text = ""): MockElement {
    const n = new MockElement(this, tag, text);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  }

  querySelector(sel: string): MockElement | null { return this.body.querySelector(sel); }
  querySelectorAll(sel: string): MockElement[] { return this.body.querySelectorAll(sel); }
}

const PDF_BYTES = new TextEncoder().encode("%PDF-1.4\n%synthetic resume\n%%EOF\n");
const COVER_BYTES = new TextEncoder().encode("%PDF-1.4\n%synthetic cover letter body\n%%EOF\n");

function fileRef(el: MockElement, overrides: Partial<FieldInfo> = {}): FieldRef {
  return {
    info: {
      kind: "file",
      label: "Resume",
      name: el.name || el.id || "resume",
      autocomplete: "",
      automationId: el.getAttribute("data-automation-id") ?? "",
      options: [],
      required: true,
      value: [],
      ...overrides,
    },
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
  };
}

interface PortalFixture {
  portal: UploadPortalId;
  url: string;
  mount: (doc: MockDocument, inputAttrs?: Record<string, string>) => {
    container: MockElement;
    input: MockElement;
    addPending: () => MockElement;
    addItem: (filename: string) => MockElement;
    addError: (message: string) => MockElement;
    remountInput: () => MockElement;
  };
}

const PORTAL_FIXTURES: PortalFixture[] = [
  {
    portal: "workday",
    url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Engineer/apply",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { role: "group", "aria-labelledby": "Resume/CV-section", id: "wd-resume" });
      const wd = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
      const pick = doc.el("button", { type: "button", "data-automation-id": "select-files" }, "Select files");
      const input = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref", name: "resume", ...inputAttrs });
      input.rendered = false;
      const list = doc.el("div", { "data-automation-id": "file-upload-items" });
      wd.append(pick, input);
      container.append(wd, list);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { "data-automation-id": "loading-spinner", role: "progressbar" }); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { "data-automation-id": "file-upload-item" }, name); list.append(row); return row; },
        addError: msg => { const err = doc.el("div", { "data-automation-id": "errorMessage", role: "alert" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
  {
    portal: "greenhouse",
    url: "https://boards.greenhouse.io/acme/jobs/12345",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { role: "group", class: "file-upload", "data-field": "resume" });
      const btn = doc.el("button", { type: "button", class: "btn" }, "Attach");
      const input = doc.el("input", { type: "file", id: "resume", name: "resume", ...inputAttrs });
      input.rendered = false;
      const hint = doc.el("p", { class: "file-upload__filetypes" }, "Accepted file types: pdf, doc, docx");
      container.append(btn, input, hint);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { class: "file-upload__loading", "aria-busy": "true" }, "Uploading..."); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { class: "file-upload__filename" }, name); container.append(row); return row; },
        addError: msg => { const err = doc.el("div", { class: "file-upload__error", role: "alert" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", id: "resume", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
  {
    portal: "lever",
    url: "https://jobs.lever.co/acme/abc-123/apply",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { class: "application-field", id: "lever-resume-field" });
      const trigger = doc.el("a", { class: "application-file-input", href: "#" }, "Attach Resume/CV");
      const input = doc.el("input", { type: "file", name: "resume", ...inputAttrs });
      input.rendered = false;
      // Pre-rendered hidden error banner (common on Lever) must NOT false-trigger while hidden.
      const hiddenFail = doc.el("div", { class: "resume-upload-fail" }, "Upload failed");
      hiddenFail.style.display = "none";
      trigger.append(input);
      container.append(trigger, hiddenFail);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { class: "resume-upload-working" }, "Analyzing resume..."); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { class: "resume-upload-success" }, name); container.append(row); return row; },
        addError: msg => { const err = doc.el("div", { class: "resume-upload-fail" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
  {
    portal: "ashby",
    url: "https://jobs.ashbyhq.com/acme/999/application",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { class: "ashby-upload-box", id: "ashby-resume-field" });
      const btn = doc.el("button", { type: "button" }, "Upload File");
      const input = doc.el("input", { type: "file", name: "resume", ...inputAttrs });
      input.rendered = false;
      container.append(btn, input);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { class: "ashby-spinner", role: "progressbar" }); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { class: "filePreview" }, name); container.append(row); return row; },
        addError: msg => { const err = doc.el("div", { class: "errorMessage", role: "alert" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
  {
    portal: "icims",
    url: "https://careers-acme.icims.com/jobs/1001/apply",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { class: "icims-upload", id: "icims-resume-field" });
      const btn = doc.el("button", { type: "button" }, "Upload from Computer");
      const input = doc.el("input", { type: "file", id: "icims-resume", name: "resume", ...inputAttrs });
      input.rendered = false;
      container.append(btn, input);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { class: "iCIMS_Progress", role: "progressbar" }); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { class: "iCIMS_UploadedFile" }, name); container.append(row); return row; },
        addError: msg => { const err = doc.el("div", { class: "iCIMS_ErrorMsg", role: "alert" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", id: "icims-resume", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
  {
    portal: "successfactors",
    url: "https://careers.sapsf.com/career?career_ns=job_application&jobId=42",
    mount(doc, inputAttrs = {}) {
      const container = doc.el("div", { class: "sf-upload", id: "sf-resume-field" });
      const btn = doc.el("button", { type: "button", "aria-label": "Upload Resume" }, "Browse");
      const input = doc.el("input", { type: "file", id: "sf-resume", name: "resume", ...inputAttrs });
      input.rendered = false;
      container.append(btn, input);
      doc.body.append(container);
      return {
        container,
        input,
        addPending: () => { const s = doc.el("div", { class: "sapMBusyIndicator", "aria-busy": "true" }); container.append(s); return s; },
        addItem: name => { const row = doc.el("div", { class: "sapMUCItem" }, name); container.append(row); return row; },
        addError: msg => { const err = doc.el("div", { class: "sapMMessageStripError", role: "alert" }, msg); container.append(err); return err; },
        remountInput: () => {
          const fresh = doc.el("input", { type: "file", id: "sf-resume", name: "resume", ...inputAttrs });
          fresh.rendered = false;
          input.replaceWith(fresh);
          return fresh;
        },
      };
    },
  },
];

afterEach(() => {
  resetPageUploadState();
});

describe("per-portal ATS upload adapters", () => {
  test("registry exposes all 6 ATS adapters plus generic fallback", () => {
    expect(UPLOAD_ADAPTERS.map(a => a.id)).toEqual([
      "workday",
      "greenhouse",
      "lever",
      "ashby",
      "icims",
      "successfactors",
      "generic",
    ]);
    expect(getUploadAdapterByPortal("workday").id).toBe("workday");
    expect(getUploadAdapterByPortal("general").id).toBe("generic");
  });

  for (const fx of PORTAL_FIXTURES) {
    describe(`${fx.portal} adapter`, () => {
      test("resolves the right adapter and confirms successful async upload after spinner settles", async () => {
        const doc = new MockDocument(fx.url);
        const ui = fx.mount(doc);
        const adapter = getUploadAdapter(ui.input as unknown as Element);
        expect(adapter.id).toBe(fx.portal);
        expect(adapter.resolveContainer(ui.input as unknown as Element)).toBe(ui.container as unknown as Element);

        let spinner: MockElement | null = null;
        ui.input.addEventListener("change", () => {
          spinner = ui.addPending();
          setTimeout(() => {
            spinner?.remove();
            ui.addItem("Resume_Synthetic.pdf");
          }, 30);
        });

        const resume: ResumeFetch = { ok: true, name: "Resume_Synthetic.pdf", bytes: PDF_BYTES, pickedAt: "2026-12-10" };
        const [out] = await fillAll(
          [fileRef(ui.input)],
          emptyBank(),
          doc.location.hostname,
          { resume: async () => resume, uploadMs: 1000 },
        );

        expect(out?.filled).toBe(true);
        expect(out?.review).toBe(true);
        expect(out?.check).toBeUndefined();
        expect(adapter.itemCount(ui.input as unknown as Element)).toBe(1);
        expect(adapter.verifyAttachment(ui.input as unknown as Element, { name: resume.name, size: PDF_BYTES.length })).toBe(true);
        expect(adapter.holdsAttachment(ui.input as unknown as Element)).toBe(true);

        // Duplicate-send protection: second fill even with overwrite leaves the confirmed upload alone.
        let asked = 0;
        const [second] = await fillAll(
          [fileRef(ui.input)],
          emptyBank(),
          doc.location.hostname,
          { resume: async () => { asked++; return resume; }, overwrite: true, uploadMs: 1000 },
        );
        expect(second?.reason).toBe("has_value");
        expect(asked).toBe(0);
      });

      test("confirms cleared-input upload and verifies remounted input node for writesOf / coverGate", async () => {
        const doc = new MockDocument(fx.url);
        const ui = fx.mount(doc, { name: "cover_letter" });
        const adapter = getUploadAdapter(ui.input as unknown as Element);

        ui.input.addEventListener("change", () => {
          // Widget clears el.files immediately and mounts confirmed file row asynchronously.
          ui.input.files = new MockDataTransfer().files;
          setTimeout(() => {
            ui.addItem("Cover_Synthetic.pdf");
          }, 25);
        });

        const cover: CoverFetch = {
          ok: true,
          name: "Cover_Synthetic.pdf",
          bytes: COVER_BYTES,
          body: "",
          pickedAt: "2026-12-10",
          hasPDF: true,
        };
        const [out] = await fillAll(
          [fileRef(ui.input, { label: "Cover Letter", name: "cover_letter" })],
          emptyBank(),
          doc.location.hostname,
          { cover: async () => cover, uploadMs: 1000 },
        );

        expect(out?.filled).toBe(true);
        expect(ui.input.files?.length).toBe(0);

        // Simulate React/Workday remounting a brand-new <input type="file"> inside the same container.
        const remounted = ui.remountInput();
        const remountedRef = fileRef(remounted, { label: "Cover Letter", name: "cover_letter" });

        expect(auditHasValue(remountedRef)).toBe(true);
        expect(auditForm([remountedRef]).missed).toEqual([]);
        expect(adapter.sentFile(remounted as unknown as Element)).toEqual({ name: "Cover_Synthetic.pdf", size: COVER_BYTES.length });

        // Exact name & byte size passes coverGate / writesOf verification.
        expect(adapter.verifyAttachment(remounted as unknown as Element, { name: "Cover_Synthetic.pdf", size: COVER_BYTES.length })).toBe(true);
        // Mismatched name or byte size MUST fail verification (triggers code: "cover" in submit.ts).
        expect(adapter.verifyAttachment(remounted as unknown as Element, { name: "Other_Cover.pdf", size: COVER_BYTES.length })).toBe(false);
        expect(adapter.verifyAttachment(remounted as unknown as Element, { name: "Cover_Synthetic.pdf", size: COVER_BYTES.length + 1 })).toBe(false);
      });

      test("detects explicit error banner rejection and allows retry", async () => {
        const doc = new MockDocument(fx.url);
        const ui = fx.mount(doc);
        const adapter = getUploadAdapter(ui.input as unknown as Element);

        let attempt = 0;
        ui.input.addEventListener("change", () => {
          attempt++;
          const spinner = ui.addPending();
          if (attempt === 1) {
            setTimeout(() => {
              spinner.remove();
              ui.addError("File exceeds maximum allowed size.");
            }, 25);
          } else {
            // Remove error banner and succeed on retry.
            for (const err of ui.container.querySelectorAll("[role='alert'], .resume-upload-fail")) err.remove();
            setTimeout(() => {
              spinner.remove();
              ui.addItem("Resume_Synthetic.pdf");
            }, 25);
          }
        });

        const resume: ResumeFetch = { ok: true, name: "Resume_Synthetic.pdf", bytes: PDF_BYTES, pickedAt: "2026-12-10" };
        const [first] = await fillAll(
          [fileRef(ui.input)],
          emptyBank(),
          doc.location.hostname,
          { resume: async () => resume, uploadMs: 1000 },
        );

        expect(first?.filled).toBe(false);
        expect(first?.reason).toBe("refused");
        expect(first?.detail).toBe(PAGE_REFUSED_FILE);
        expect(adapter.wasSent(ui.input as unknown as Element)).toBe(false);
        expect(adapter.detectError(ui.input as unknown as Element)).toContain("maximum allowed size");

        // Retry after rejection is permitted (not blocked by duplicate-send guard).
        ui.input.files = new MockDataTransfer().files;
        const [retry] = await fillAll(
          [fileRef(ui.input)],
          emptyBank(),
          doc.location.hostname,
          { resume: async () => resume, uploadMs: 1000 },
        );
        expect(retry?.filled).toBe(true);
        expect(attempt).toBe(2);
      });

      test("detects user file deletion and clears attachment & audit state", async () => {
        const doc = new MockDocument(fx.url);
        const ui = fx.mount(doc);
        const adapter = getUploadAdapter(ui.input as unknown as Element);

        let itemEl: MockElement | null = null;
        ui.input.addEventListener("change", () => {
          ui.input.files = new MockDataTransfer().files;
          setTimeout(() => {
            itemEl = ui.addItem("Resume_Synthetic.pdf");
          }, 20);
        });

        const resume: ResumeFetch = { ok: true, name: "Resume_Synthetic.pdf", bytes: PDF_BYTES, pickedAt: "2026-12-10" };
        const ref = fileRef(ui.input);
        const [out] = await fillAll([ref], emptyBank(), doc.location.hostname, { resume: async () => resume, uploadMs: 1000 });
        expect(out?.filled).toBe(true);
        expect(auditHasValue(ref)).toBe(true);
        expect(adapter.verifyAttachment(ui.input as unknown as Element, { name: resume.name, size: PDF_BYTES.length })).toBe(true);

        // User clicks Delete / Remove on the uploaded item row.
        itemEl!.remove();

        expect(adapter.verifyAttachment(ui.input as unknown as Element, { name: resume.name, size: PDF_BYTES.length })).toBe(false);
        expect(adapter.holdsAttachment(ui.input as unknown as Element)).toBe(false);
        expect(auditHasValue(ref)).toBe(false);
        expect(auditForm([ref]).missed.map(m => m.reason)).toEqual(["unattached_file"]);
      });
    });
  }
});

describe("generic fallback adapter on custom career sites", () => {
  test("falls back safely to genericUploadAdapter without throwing or blocking synchronous submissions", async () => {
    const doc = new MockDocument("https://careers.custom-startup.example/apply/backend");
    const box = doc.el("div", { class: "custom-upload-box" });
    const btn = doc.el("button", { type: "button" }, "Upload Resume");
    const input = doc.el("input", { type: "file", id: "custom-resume", name: "resume" });
    input.rendered = false;
    box.append(btn, input);
    doc.body.append(box);

    const adapter = getUploadAdapter(input as unknown as Element);
    expect(adapter).toBe(genericUploadAdapter);
    expect(adapter.resolveContainer(input as unknown as Element)).toBe(box as unknown as Element);

    const resume: ResumeFetch = { ok: true, name: "Resume_Synthetic.pdf", bytes: PDF_BYTES, pickedAt: "2026-12-10" };
    const ref = fileRef(input);
    const [out] = await fillAll([ref], emptyBank(), doc.location.hostname, { resume: async () => resume, uploadMs: 500 });
    expect(out?.filled).toBe(true);
    expect(out?.check).toBeUndefined();
    expect(adapter.verifyAttachment(input as unknown as Element, { name: resume.name, size: PDF_BYTES.length })).toBe(true);
    expect(auditForm([ref]).isReadyToSubmit).toBe(true);

    const decision = decideSubmit({
      armed: true,
      missed: 0,
      finals: ["Submit application"],
      writes: [{ label: "Resume", held: adapter.verifyAttachment(input as unknown as Element, { name: resume.name, size: PDF_BYTES.length }) }],
      cover: "absent",
      unconfirmed: false,
    });
    expect(decision).toEqual({ click: true, label: "Submit application" });
  });

  test("generic adapter handles async upload, error banner, and malformed elements without throwing", async () => {
    const doc = new MockDocument("https://jobs.unknown-ats.example/apply");
    const box = doc.el("div", { class: "upload-dropzone" });
    const btn = doc.el("button", { type: "button" }, "Choose file");
    const input = doc.el("input", { type: "file", name: "cover" });
    input.rendered = false;
    box.append(btn, input);
    doc.body.append(box);

    input.addEventListener("change", () => {
      const spin = doc.el("div", { role: "progressbar" });
      box.append(spin);
      setTimeout(() => {
        spin.remove();
        box.append(doc.el("div", { role: "alert" }, "Unsupported file format"));
      }, 25);
    });

    const cover: CoverFetch = { ok: true, name: "Cover.pdf", bytes: COVER_BYTES, body: "", pickedAt: "", hasPDF: true };
    const [out] = await fillAll(
      [fileRef(input, { label: "Cover Letter", name: "cover" })],
      emptyBank(),
      doc.location.hostname,
      { cover: async () => cover, uploadMs: 800 },
    );
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_COVER);

    // Malformed / minimal element never throws.
    const minimal = { tagName: "INPUT", type: "file" } as unknown as Element;
    expect(() => getUploadAdapter(minimal)).not.toThrow();
    expect(getUploadAdapter(minimal).verifyAttachment(minimal)).toBe(false);
  });

  test("parseVaniFileMark parses valid marks and rejects malformed ones", () => {
    expect(parseVaniFileMark("Resume.pdf\t1024")).toEqual({ name: "Resume.pdf", size: 1024 });
    expect(parseVaniFileMark(null)).toBeNull();
    expect(parseVaniFileMark("Resume.pdf")).toBeNull();
    expect(parseVaniFileMark("Resume.pdf\tNaN")).toBeNull();
  });
});

describe("deadline bounding with uploadWaitMs and opts.until", () => {
  test("bounded wait stops by opts.until and delegates promise to opts.excluding", async () => {
    const doc = new MockDocument("https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Eng/apply");
    const ui = PORTAL_FIXTURES[0]!.mount(doc);
    let excluded = 0;
    const t0 = Date.now();
    const resume: ResumeFetch = { ok: true, name: "Resume_Synthetic.pdf", bytes: PDF_BYTES, pickedAt: "2026-12-10" };

    const [out] = await fillAll([fileRef(ui.input)], emptyBank(), doc.location.hostname, {
      resume: async () => resume,
      uploadMs: 5000,
      until: Date.now() + 120,
      excluding: <T>(p: Promise<T>): Promise<T> => {
        excluded++;
        return p;
      },
    });
    const elapsed = Date.now() - t0;
    expect(elapsed).toBeLessThan(1200);
    expect(excluded).toBe(1);
    expect(out?.filled).toBe(true);
    expect(out?.check).toBe(true);
  });
});

describe("submit gate: coverGate and writesOf contract", () => {
  test("mismatched cover letter size or name produces code: 'cover', while confirmed cleared cover passes", () => {
    const doc = new MockDocument("https://jobs.ashbyhq.com/acme/123/application");
    const ui = PORTAL_FIXTURES[3]!.mount(doc, { name: "cover_letter" });
    const adapter = getUploadAdapter(ui.input as unknown as Element);

    // Simulate cleared-input upload confirmed with Cover_JobA.pdf (COVER_BYTES.length)
    ui.addItem("Cover_JobA.pdf");
    adapter.noteSent(ui.input as unknown as Element, { name: "Cover_JobA.pdf", size: COVER_BYTES.length }, true);

    // Matching expected file -> coverGate "attached" -> submit allowed
    const okMatch = adapter.verifyAttachment(ui.input as unknown as Element, { name: "Cover_JobA.pdf", size: COVER_BYTES.length });
    expect(okMatch).toBe(true);
    expect(
      decideSubmit({
        armed: true,
        missed: 0,
        finals: ["Submit application"],
        writes: [{ label: "Cover Letter", held: okMatch }],
        cover: okMatch ? "attached" : "missing",
        unconfirmed: false,
      }),
    ).toEqual({ click: true, label: "Submit application" });

    // Mismatched file for Job B -> coverGate "missing" -> decideSubmit blocks with code: "cover"
    const wrongMatch = adapter.verifyAttachment(ui.input as unknown as Element, { name: "Cover_JobB.pdf", size: COVER_BYTES.length });
    expect(wrongMatch).toBe(false);
    const blocked = decideSubmit({
      armed: true,
      missed: 0,
      finals: ["Submit application"],
      writes: [{ label: "Cover Letter", held: true }],
      cover: wrongMatch ? "attached" : "missing",
      unconfirmed: false,
    });
    expect(blocked).toMatchObject({ click: false, code: "cover" });
  });
});

describe("SPA navigation lifecycle reset via tracker.ts", () => {
  test("popstate, hashchange, and Navigation API navigate events reset adapter caches and uploadedFields", () => {
    const winListeners = new Map<string, Array<(e?: unknown) => void>>();
    const navListeners = new Map<string, Array<(e?: unknown) => void>>();
    const docListeners = new Map<string, Array<(e?: unknown) => void>>();

    const loc = { href: "https://jobs.ashbyhq.com/acme/job-1/application", origin: "https://jobs.ashbyhq.com", pathname: "/acme/job-1/application", hostname: "jobs.ashbyhq.com" };
    const nav = {
      addEventListener: (t: string, fn: (e?: unknown) => void) => { navListeners.set(t, [...(navListeners.get(t) ?? []), fn]); },
      removeEventListener: (t: string, fn: (e?: unknown) => void) => { navListeners.set(t, (navListeners.get(t) ?? []).filter(f => f !== fn)); },
    };
    const fakeWin = {
      location: loc,
      navigation: nav,
      addEventListener: (t: string, fn: (e?: unknown) => void) => { winListeners.set(t, [...(winListeners.get(t) ?? []), fn]); },
      removeEventListener: (t: string, fn: (e?: unknown) => void) => { winListeners.set(t, (winListeners.get(t) ?? []).filter(f => f !== fn)); },
      setTimeout,
      clearTimeout,
    };
    const fakeDoc = {
      nodeType: 9,
      visibilityState: "visible",
      defaultView: fakeWin,
      location: loc,
      addEventListener: (t: string, fn: (e?: unknown) => void) => { docListeners.set(t, [...(docListeners.get(t) ?? []), fn]); },
      removeEventListener: (t: string, fn: (e?: unknown) => void) => { docListeners.set(t, (docListeners.get(t) ?? []).filter(f => f !== fn)); },
      querySelector: () => null,
      querySelectorAll: () => [],
      documentElement: null,
    } as unknown as Document;

    const g = globalThis as Record<string, unknown>;
    const prevMO = g.MutationObserver;
    g.MutationObserver = class {
      observe() {}
      disconnect() {}
    };

    const lifecycle = createUploadLifecycleManager();
    const reasons: string[] = [];
    const tracker = createTracker({
      doc: fakeDoc,
      host: loc.hostname,
      getBank: async () => emptyBank(),
      send: async () => null,
      onStep: reason => {
        reasons.push(reason);
        lifecycle.onStep(reason);
      },
    });

    try {
      const verifyRouteReset = (trigger: () => void, nextPath: string) => {
        const doc = new MockDocument(`https://jobs.ashbyhq.com${loc.pathname}`);
        const ui = PORTAL_FIXTURES[3]!.mount(doc, { name: "resume", "data-automation-id": "resume-file" });
        const adapter = getUploadAdapter(ui.input as unknown as Element);

        // Simulate a completed upload recorded in both adapter cache and formaudit uploadedFields.
        adapter.noteSent(ui.input as unknown as Element, { name: "Resume_Synthetic.pdf", size: PDF_BYTES.length }, true);
        noteVaniAttach(ui.input as unknown as Element);
        noteFileChange({
          isTrusted: true,
          target: Object.assign(ui.input, { files: { length: 1 } }),
        } as unknown as Event);
        ui.input.files = new MockDataTransfer().files;

        expect(adapter.wasSent(ui.input as unknown as Element)).toBe(true);
        expect(auditHasValue(fileRef(ui.input))).toBe(true);

        // Navigate to a new job posting inside the SPA workspace.
        loc.pathname = nextPath;
        loc.href = `https://jobs.ashbyhq.com${nextPath}`;
        trigger();

        // Next route renders an empty required file input with the EXACT same name & automation id.
        const nextDoc = new MockDocument(loc.href);
        const nextUi = PORTAL_FIXTURES[3]!.mount(nextDoc, { name: "resume", "data-automation-id": "resume-file" });
        const nextRef = fileRef(nextUi.input);
        const nextAdapter = getUploadAdapter(nextUi.input as unknown as Element);

        expect(nextAdapter.wasSent(nextUi.input as unknown as Element)).toBe(false);
        expect(auditHasValue(nextRef)).toBe(false);
        const report = auditForm([nextRef]);
        expect(report.fileMissing).toBe(true);
        expect(report.isReadyToSubmit).toBe(false);
        expect(report.missed.map(m => m.reason)).toEqual(["unattached_file"]);
      };

      verifyRouteReset(() => { for (const fn of winListeners.get("popstate") ?? []) fn(); }, "/acme/job-2/application");
      verifyRouteReset(() => { for (const fn of winListeners.get("hashchange") ?? []) fn(); }, "/acme/job-3/application");
      verifyRouteReset(() => { for (const fn of navListeners.get("navigate") ?? []) fn(); }, "/acme/job-4/application");

      expect(reasons).toEqual(["route change", "route change", "route change"]);
    } finally {
      tracker.dispose();
      g.MutationObserver = prevMO;
    }
  });
});
