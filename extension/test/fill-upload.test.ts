// Unit tests for non-Workday post-dispatch upload settle checks in fill.ts (putFile / attachResume / attachCover).
import { describe, expect, test } from "bun:test";
import { PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, fillAll } from "../src/fill";
import { resetUploadedFields } from "../src/formaudit";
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

function makeNonWorkdayFileInput(opts: {
  name?: string;
  onChange?: (el: any, container: any) => void;
  previewInitially?: boolean;
}) {
  let hasPreview = opts.previewInitially ?? false;
  const attrs: Record<string, string> = {};
  const style: Record<string, string> = {};
  const view: any = {
    DataTransfer: FakeDataTransfer,
    File: FakeFile,
    Event: FakeEvent,
    InputEvent: FakeEvent,
    requestAnimationFrame: (cb: () => void) => setTimeout(cb, 5),
  };
  const doc: any = {
    defaultView: view,
    hidden: false,
    location: { origin: "https://boards.greenhouse.io", pathname: "/acme/jobs/42" },
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  const container: any = {
    nodeType: 1,
    localName: "div",
    isConnected: true,
    ownerDocument: doc,
    parentElement: null,
    style: {},
    setPreview(v: boolean) { hasPreview = v; },
    getAttribute: () => null,
    hasAttribute: () => false,
    setAttribute: () => {},
    querySelectorAll(sel: string) { return sel === "input[type='file']" ? [el] : []; },
    querySelector(sel: string) { return hasPreview && sel.includes(".file-name") ? { className: "file-name" } : null; },
    getClientRects: () => [{}],
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 100, height: 30 }),
  };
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
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk });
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
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "boards.greenhouse.io", { resume: resumeOk });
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
    const [out] = await fillAll([fileRef(el, "Cover Letter", "cover_letter")], emptyBank(), "boards.greenhouse.io", { cover: coverOk });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_COVER);
    expect(el.getAttribute("data-vani-file")).toBeNull();
  });
});
