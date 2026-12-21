// Unified upload lifecycle controller tests:
// covers collision-free uploadWidgetFingerprint across repeated Workday containers & shadow roots,
// async non-Workday rejection (zero single-tick false confirmation), shadow-root upload confirmation,
// and retryable: true on transient refused and unconfirmed outcomes in attachResume / attachCover.
import { afterEach, describe, expect, test } from "bun:test";
import { uploadWidgetFingerprint, resetUploadsSent } from "../src/wdupload";
import { fillAll } from "../src/fill";
import type { FieldRef } from "../src/extract";
import type { ResumeFetch } from "../src/resume";
import type { CoverFetch } from "../src/cover";
import { resetUploadedFields } from "../src/formaudit";
import { emptyBank } from "../src/types";
import { FDocument, FElement, FInput } from "./wddom";

const PDF = new TextEncoder().encode("%PDF-1.4\n%test\n%%EOF\n");
const resumeOk = async (): Promise<ResumeFetch> => ({ ok: true, name: "Jane_Resume.pdf", bytes: PDF, pickedAt: "2026-12-10T00:00:00Z" });
const coverOk = async (): Promise<CoverFetch> => ({ ok: true, name: "Jane_Cover.pdf", bytes: PDF, body: "Hello", pickedAt: "2026-12-10T00:00:00Z", hasPDF: true });

class FakeFile {
  name: string;
  type: string;
  size: number;
  constructor(parts: BlobPart[], name: string, opts?: { type?: string }) {
    this.name = name;
    this.type = opts?.type ?? "";
    this.size = parts.reduce((n, p) => n + (typeof p === "string" ? p.length : (p as Uint8Array).byteLength ?? 0), 0);
  }
}

class FakeDataTransfer {
  private list: FakeFile[] = [];
  items = { add: (f: FakeFile) => { this.list.push(f); } };
  get files(): ArrayLike<FakeFile> {
    return [...this.list] as unknown as FileList;
  }
}

class FShadowRoot extends FElement {
  readonly nodeType = 11;
  host: FElement;
  constructor(doc: FDocument, host: FElement) {
    super(doc, "#shadow-root");
    this.host = host;
  }
  override get isConnected(): boolean {
    return this.host.isConnected;
  }
  override getRootNode(): FShadowRoot {
    return this;
  }
}

function makeUploadDoc(): FDocument {
  const doc = new FDocument();
  Object.assign(doc.defaultView, { DataTransfer: FakeDataTransfer, File: FakeFile });
  return doc;
}

function fileRef(el: FInput, label: string, name = "resume"): FieldRef {
  return {
    info: {
      kind: "file",
      label,
      name,
      autocomplete: "",
      automationId: el.getAttribute("data-automation-id") ?? "",
      options: [],
      required: true,
      value: [],
    },
    els: [el as unknown as HTMLElement],
    widget: "native",
    manual: "",
  };
}

afterEach(() => {
  resetUploadsSent();
  resetUploadedFields();
});

describe("collision-free uploadWidgetFingerprint", () => {
  test("disambiguates repeated Workday attachments-FileUpload containers without leaking file names", () => {
    const doc = makeUploadDoc();
    const form = doc.el("form", {});

    const w1 = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
    const f1 = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref" }) as FInput;
    w1.append(f1);

    const w2 = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
    const f2 = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref" }) as FInput;
    w2.append(f2);

    form.append(w1, w2);
    doc.body.append(form);

    const fp1 = uploadWidgetFingerprint(f1 as unknown as Element);
    const fp2 = uploadWidgetFingerprint(f2 as unknown as Element);
    expect(fp1.key).not.toBeNull();
    expect(fp2.key).not.toBeNull();
    expect(fp1.key).not.toBe(fp2.key);

    // In-place re-render of slot 1 produces the exact same fingerprint.
    const f1Rerender = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref" }) as FInput;
    w1.children.splice(w1.children.indexOf(f1), 1);
    w1.append(f1Rerender);
    expect(uploadWidgetFingerprint(f1Rerender as unknown as Element).key).toBe(fp1.key);
  });

  test("disambiguates file inputs inside separate shadow roots", () => {
    const doc = makeUploadDoc();
    const h1 = doc.el("div", { class: "upload-host" });
    const s1 = new FShadowRoot(doc, h1);
    const i1 = doc.el("input", { type: "file", name: "doc" }) as FInput;
    (i1 as unknown as { getRootNode: () => FShadowRoot }).getRootNode = () => s1;
    s1.append(i1);

    const h2 = doc.el("div", { class: "upload-host" });
    const s2 = new FShadowRoot(doc, h2);
    const i2 = doc.el("input", { type: "file", name: "doc" }) as FInput;
    (i2 as unknown as { getRootNode: () => FShadowRoot }).getRootNode = () => s2;
    s2.append(i2);

    doc.body.append(h1, h2);
    expect(uploadWidgetFingerprint(i1 as unknown as Element).key).not.toBe(uploadWidgetFingerprint(i2 as unknown as Element).key);
  });
});

describe("unified async upload confirmation and retryable failures", () => {
  test("non-Workday input cleared asynchronously after first settle tick returns refused (no single-tick false confirmation) and retryable: true", async () => {
    const doc = makeUploadDoc();
    const wrap = doc.el("div", { class: "file-upload" });
    const inp = doc.el("input", { id: "resume-async", type: "file", name: "resume" }) as FInput;
    (inp as unknown as { files: unknown[] }).files = [];
    wrap.append(inp);
    doc.body.append(wrap);

    // Portal keeps el.files during change and first settle tick, then rejects at 60ms without rendering any preview.
    inp.addEventListener("change", () => {
      setTimeout(() => {
        (inp as unknown as { files: unknown[] }).files = [];
      }, 60);
    });

    const outcomes = await fillAll([fileRef(inp, "Resume")], emptyBank(), "boards.greenhouse.io", {
      resume: resumeOk,
      uploadMs: 120,
    });
    const res = outcomes[0]!;
    expect(res.filled).toBe(false);
    expect(res.reason).toBe("refused");
    expect(res.retryable).toBe(true);
  });

  test("non-Workday cover letter input returns retryable: true when refused", async () => {
    const doc = makeUploadDoc();
    const wrap = doc.el("div", { class: "file-upload" });
    const inp = doc.el("input", { id: "cover-async", type: "file", name: "cover_letter" }) as FInput;
    (inp as unknown as { files: unknown[] }).files = [];
    wrap.append(inp);
    doc.body.append(wrap);

    inp.addEventListener("change", () => {
      (inp as unknown as { files: unknown[] }).files = [];
    });

    const outcomes = await fillAll([fileRef(inp, "Cover Letter", "cover_letter")], emptyBank(), "boards.greenhouse.io", {
      cover: coverOk,
      uploadMs: 60,
    });
    const res = outcomes[0]!;
    expect(res.filled).toBe(false);
    expect(res.reason).toBe("refused");
    expect(res.retryable).toBe(true);
  });

  test("async upload confirmation renders preview inside an open shadow root", async () => {
    const doc = makeUploadDoc();
    const host = doc.el("div", { class: "shadow-upload-host" });
    const sr = new FShadowRoot(doc, host);
    (host as unknown as { shadowRoot: FShadowRoot }).shadowRoot = sr;

    const wrap = doc.el("div", { class: "file-upload" });
    const inp = doc.el("input", { id: "sr-resume", type: "file", name: "resume" }) as FInput;
    (inp as unknown as { files: unknown[] }).files = [];
    const preview = doc.el("span", { class: "file-name" }, "");
    preview.css.display = "none";
    wrap.append(inp, preview);
    sr.append(wrap);
    for (const n of [wrap, inp, preview]) {
      (n as unknown as { getRootNode: () => FShadowRoot }).getRootNode = () => sr;
      Object.defineProperty(n, "isConnected", { get: () => host.isConnected, configurable: true });
    }
    doc.body.append(host);

    inp.addEventListener("change", () => {
      // Portal clears input and renders shadow-root preview asynchronously at 35ms.
      (inp as unknown as { files: unknown[] }).files = [];
      setTimeout(() => {
        preview.css.display = "inline";
        preview.textContent = "Jane_Resume.pdf";
      }, 35);
    });

    const outcomes = await fillAll([fileRef(inp, "Resume")], emptyBank(), "boards.greenhouse.io", {
      resume: resumeOk,
      uploadMs: 250,
    });
    expect(outcomes[0]!.filled).toBe(true);
  });

  test("Workday upload unconfirmed timeout returns retryable: true from attachResume", async () => {
    const doc = makeUploadDoc();
    const box = doc.el("div", { "data-automation-id": "file-upload-drop-zone" });
    const inp = doc.el("input", { id: "wd-timeout", type: "file", "data-automation-id": "file-upload-input-ref" }) as FInput;
    (inp as unknown as { files: unknown[] }).files = [];
    box.append(inp);
    doc.body.append(box);

    // Workday widget never renders a file item before uploadMs expires.
    const outcomes = await fillAll([fileRef(inp, "Resume")], emptyBank(), "acme.wd5.myworkdayjobs.com", {
      resume: resumeOk,
      uploadMs: 50,
    });
    const res = outcomes[0]!;
    expect(res.check).toBe(true);
    expect(res.review).toBe(true);
    expect(res.retryable).toBe(true);
  });
});
