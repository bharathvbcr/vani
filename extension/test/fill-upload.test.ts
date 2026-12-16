/* eslint-disable @typescript-eslint/no-explicit-any */
// Unit tests for non-Workday post-dispatch upload settle checks in fill.ts (putFile / attachResume / attachCover).
import { describe, expect, test } from "bun:test";
import { PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, fillAll } from "../src/fill";
import { isTrackedUpload, resetUploadedFields } from "../src/formaudit";
import { getUploadState } from "../src/wdupload";
import type { FieldRef } from "../src/extract";
import type { ResumeFetch } from "../src/resume";
import type { CoverFetch } from "../src/cover";
import { emptyBank } from "../src/types";

class FakeFile {
  readonly name: string;
  readonly size: number;
  readonly type: string;
  constructor(parts: BlobPart[], name: string, opts?: FilePropertyBag) {
    this.name = name;
    this.type = opts?.type ?? "";
    this.size = parts.reduce((n, p) => n + (p instanceof Uint8Array ? p.byteLength : String(p).length), 0);
  }
}

class FakeDataTransfer {
  private list: FakeFile[] = [];
  items = {
    add: (f: FakeFile) => { this.list.push(f); },
  };
  get files(): FakeFile[] {
    return this.list.slice();
  }
}

class FakeEvent {
  constructor(public type: string, public init?: EventInit) {}
}

function makePreviewNode(doc: any, container: any, text: string, attrs: Record<string, string> = {}) {
  const attrMap: Record<string, string> = { class: "file-name", ...attrs };
  return {
    nodeType: 1,
    localName: "span",
    ownerDocument: doc,
    parentElement: container,
    textContent: text,
    getAttribute: (k: string) => attrMap[k] ?? null,
    setAttribute: (k: string, v: string) => { attrMap[k] = v; },
    removeAttribute: (k: string) => { delete attrMap[k]; },
    hasAttribute: (k: string) => k in attrMap,
  };
}

function makeNonWorkdayFileInput(opts: {
  name?: string;
  onChange?: (el: any, container: any) => void;
  previewInitially?: boolean;
  initialPreviews?: Array<{ text: string; attrs?: Record<string, string> }>;
}) {
  const attrs: Record<string, string> = {};
  const style: Record<string, string> = {};
  const view: any = {
    DataTransfer: FakeDataTransfer,
    File: FakeFile,
    Event: FakeEvent,
    InputEvent: FakeEvent,
    requestAnimationFrame: (cb: () => void) => setTimeout(cb, 5),
    getComputedStyle: () => ({ display: "block", visibility: "visible", opacity: "1" }),
  };
  const doc: any = {
    defaultView: view,
    hidden: false,
    location: { origin: "https://boards.greenhouse.io", pathname: "/acme/jobs/42" },
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  const previews: any[] = [];
  const container: any = {
    nodeType: 1,
    localName: "div",
    isConnected: true,
    ownerDocument: doc,
    parentElement: null,
    style: {},
    previews,
    setPreview(v: boolean, text = "Resume_Test.pdf") {
      previews.length = 0;
      if (v) previews.push(makePreviewNode(doc, container, text));
    },
    addPreview(text: string, pAttrs?: Record<string, string>) {
      const node = makePreviewNode(doc, container, text, pAttrs);
      previews.push(node);
      return node;
    },
    getAttribute: () => null,
    hasAttribute: () => false,
    setAttribute: () => {},
    querySelectorAll(sel: string) {
      if (sel === "input[type='file']") return [el];
      if (sel.includes(".file-name")) return previews.slice();
      return [];
    },
    querySelector(sel: string) {
      if (sel.includes(".file-name")) return previews[0] ?? null;
      return null;
    },
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
  };
  if (opts.previewInitially) previews.push(makePreviewNode(doc, container, "Existing_Resume.pdf"));
  for (const p of opts.initialPreviews ?? []) previews.push(makePreviewNode(doc, container, p.text, p.attrs));
  const el: any = {
    nodeType: 1,
    tagName: "INPUT",
    localName: "input",
    type: "file",
    name: opts.name ?? "resume",
    id: opts.name ?? "resume",
    isConnected: true,
    ownerDocument: doc,
    parentElement: container,
    files: [] as FakeFile[],
    style,
    getAttribute: (k: string) => attrs[k] ?? null,
    setAttribute: (k: string, v: string) => { attrs[k] = v; },
    hasAttribute: (k: string) => k in attrs,
    removeAttribute: (k: string) => { delete attrs[k]; },
    closest: (sel: string) => (sel.includes(".file-upload") ? container : null),
    matches: () => false,
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent(ev: { type: string }) {
      if (ev.type === "change") opts.onChange?.(el, container);
      return true;
    },
    getRootNode: () => doc,
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
  };
  return { el, container };
}

function fileRef(el: any, label: string, name = "resume"): FieldRef {
  return {
    info: {
      kind: "file",
      label,
      name,
      autocomplete: "",
      automationId: "",
      options: [],
      required: true,
      value: [],
    },
    els: [el],
    widget: "native",
    manual: "",
  };
}

const PDF = new TextEncoder().encode("%PDF-1.4\n%test\n%%EOF\n");
const resumeOk = async (): Promise<ResumeFetch> => ({ ok: true, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-10T00:00:00Z" });
const coverOk = async (): Promise<CoverFetch> => ({ ok: true, name: "Cover_Test.pdf", bytes: PDF, body: "Hello", pickedAt: "2026-12-10T00:00:00Z", hasPDF: true });

describe("putFile non-Workday post-dispatch settle check", () => {
  test("returns refused when a non-Workday input is cleared synchronously during change without a preview", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      onChange: target => { target.files = []; },
    });
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 60 });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_FILE);
    expect(el.getAttribute("data-vani-file")).toBeNull();
  });

  test("returns refused when a non-Workday input is cleared asynchronously within the settle window without a preview", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      onChange: target => { queueMicrotask(() => { target.files = []; }); },
    });
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 60 });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_FILE);
    expect(el.getAttribute("data-vani-file")).toBeNull();
  });

  test("returns taken when a non-Workday input is cleared during change but renders a visible preview", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      onChange: (target, container) => {
        target.files = [];
        container.setPreview(true);
      },
    });
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk });
    expect(out?.filled).toBe(true);
    expect(out?.review).toBe(true);
    expect(el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);
  });

  test("returns taken when a non-Workday input keeps the file after dispatch", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({});
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk });
    expect(out?.filled).toBe(true);
    expect(el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);
  });

  test("returns refused with PAGE_REFUSED_COVER when a non-Workday cover letter input is cleared without a preview", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      name: "cover_letter",
      onChange: target => { target.files = []; },
    });
    const [out] = await fillAll([fileRef(el, "Cover Letter", "cover_letter")], emptyBank(), "boards.greenhouse.io", { cover: coverOk, uploadMs: 60 });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_COVER);
    expect(el.getAttribute("data-vani-file")).toBeNull();
  });

  test("attachResume and attachCover upload instead of returning has_value when container holds only a hidden or empty preview", async () => {
    resetUploadedFields();
    const hiddenResume = makeNonWorkdayFileInput({
      initialPreviews: [{ text: "Old_Resume.pdf", attrs: { hidden: "" } }],
    });
    const [resumeOut] = await fillAll([fileRef(hiddenResume.el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk });
    expect(resumeOut?.filled).toBe(true);
    expect(hiddenResume.el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);

    resetUploadedFields();
    const emptyCover = makeNonWorkdayFileInput({
      name: "cover_letter",
      initialPreviews: [{ text: "No file chosen" }],
    });
    const [coverOut] = await fillAll([fileRef(emptyCover.el, "Cover Letter", "cover_letter")], emptyBank(), "boards.greenhouse.io", { cover: coverOk });
    expect(coverOut?.filled).toBe(true);
    expect(emptyCover.el.getAttribute("data-vani-file")).toBe(`Cover_Test.pdf\t${PDF.length}`);
  });

  test("returns refused without stamping data-vani-file or noteVaniAttach when cleared input leaves a pre-existing preview unchanged", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      previewInitially: true,
      onChange: target => { target.files = []; },
    });
    const [out] = await fillAll(
      [fileRef(el, "Resume")],
      emptyBank(),
      "boards.greenhouse.io",
      { resume: resumeOk, overwrite: true, uploadMs: 60 },
    );
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_FILE);
    expect(el.getAttribute("data-vani-file")).toBeNull();
    expect(isTrackedUpload(el)).toBe(false);
  });

  test("returns taken when cleared input updates an existing visible preview to new non-empty text", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      previewInitially: true,
      onChange: (target, container) => {
        target.files = [];
        container.previews[0].textContent = "Resume_Test.pdf";
      },
    });
    const [out] = await fillAll(
      [fileRef(el, "Resume")],
      emptyBank(),
      "boards.greenhouse.io",
      { resume: resumeOk, overwrite: true },
    );
    expect(out?.filled).toBe(true);
    expect(el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);
    expect(isTrackedUpload(el)).toBe(true);
  });
  test("returns refused when a cleared input's page re-renders the same pre-existing preview as a new node", async () => {
    resetUploadedFields();
    const { el } = makeNonWorkdayFileInput({
      previewInitially: true,
      onChange: (target, container) => {
        target.files = [];
        container.setPreview(true, "Existing_Resume.pdf");
      },
    });
    const [out] = await fillAll(
      [fileRef(el, "Resume")],
      emptyBank(),
      "boards.greenhouse.io",
      { resume: resumeOk, overwrite: true, uploadMs: 60 },
    );
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(el.getAttribute("data-vani-file")).toBeNull();
    expect(isTrackedUpload(el)).toBe(false);
  });

  test("slow non-Workday upload enters pending, blocks concurrent duplicate upload, and confirms when preview renders within uploadWaitMs", async () => {
    resetUploadedFields();
    let changes = 0;
    const { el, container } = makeNonWorkdayFileInput({
      onChange: (target) => {
        changes++;
        target.files = [];
        setTimeout(() => { container.setPreview(true, "Resume_Test.pdf"); }, 80);
      },
    });
    const ref = fileRef(el, "Resume");
    const firstPromise = fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 500 });
    await new Promise(r => setTimeout(r, 25));
    expect(getUploadState(el)).toBe("pending");
    const [dup] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, overwrite: true, uploadMs: 500 });
    expect(dup?.filled).toBe(false);
    expect(dup?.reason).toBe("has_value");
    const [first] = await firstPromise;
    expect(first?.filled).toBe(true);
    expect(first?.review).toBe(true);
    expect(getUploadState(el)).toBe("confirmed");
    expect(el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);
    expect(isTrackedUpload(el)).toBe(true);
    expect(changes).toBe(1);
  });

  test("refused non-Workday upload clears its pending lock so a later attach can proceed", async () => {
    resetUploadedFields();
    let allow = false;
    const { el, container } = makeNonWorkdayFileInput({
      onChange: (target) => {
        target.files = [];
        if (allow) container.setPreview(true, "Resume_Test.pdf");
      },
    });
    const ref = fileRef(el, "Resume");
    const [first] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 60 });
    expect(first?.filled).toBe(false);
    expect(first?.reason).toBe("refused");
    expect(getUploadState(el)).toBe("refused");
    expect(el.getAttribute("data-vani-file")).toBeNull();

    allow = true;
    const [second] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 200 });
    expect(second?.filled).toBe(true);
    expect(getUploadState(el)).toBe("confirmed");
  });

  test("confirmed non-Workday upload blocks duplicate overwrite until user clears the input", async () => {
    resetUploadedFields();
    let changes = 0;
    const { el, container } = makeNonWorkdayFileInput({
      onChange: (target) => {
        changes++;
        target.files = [];
        container.setPreview(true, "Resume_Test.pdf");
      },
    });
    const ref = fileRef(el, "Resume");
    const [first] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, uploadMs: 200 });
    expect(first?.filled).toBe(true);
    expect(changes).toBe(1);

    const [dup] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, overwrite: true, uploadMs: 200 });
    expect(dup?.filled).toBe(false);
    expect(dup?.reason).toBe("has_value");
    expect(changes).toBe(1);

    // User removes the uploaded file preview
    container.setPreview(false);
    const [afterClear] = await fillAll([ref], emptyBank(), "boards.greenhouse.io", { resume: resumeOk, overwrite: true, uploadMs: 200 });
    expect(afterClear?.filled).toBe(true);
    expect(changes).toBe(2);
  });
});
