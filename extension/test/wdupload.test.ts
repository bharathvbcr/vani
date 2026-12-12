// The pure rules of Workday's upload widget (wdupload.ts). Its DOM behaviour (scan, send, confirm, never twice) is checked in a real
// browser by test/workdayresume.html. Every label here is synthetic.
import { afterEach, describe, expect, test } from "bun:test";
import {
  UPLOAD_CONFIRM_MS,
  UPLOAD_SETTLE_MS,
  forgetUploadSent,
  hasUploadedFile,
  isUploadPending,
  noteUploadSent,
  noteUploadVerified,
  readsAsApplicationDoc,
  resetUploadsSent,
  uploadChanged,
  uploadItems,
  uploadSnapshot,
  uploadWaitMs,
  uploadWasSent,
  verifyUploadReadback,
} from "../src/wdupload";
import { FILL_SOFT_MS } from "../src/fill";

class TestNode {
  nodeType = 1;
  parentElement: TestNode | null = null;
  children: TestNode[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  isConnected = true;
  rendered = true;
  rect = { width: 100, height: 32 };
  disabled = false;
  inert = false;
  files: { length: number; [i: number]: { name: string; size: number } } | null = { length: 0 };
  constructor(public ownerDocument: TestDoc, public localName: string, public text = "") {}
  get id(): string { return this.attrs["id"] ?? ""; }
  set id(v: string) { this.attrs["id"] = v; }
  get name(): string { return this.attrs["name"] ?? ""; }
  set name(v: string) { this.attrs["name"] = v; }
  get type(): string { return this.attrs["type"] ?? (this.localName === "input" ? "text" : ""); }
  get textContent(): string { return this.text + this.children.map(c => c.textContent).join(""); }
  set textContent(v: string) { this.text = v; this.children = []; }
  append(...kids: TestNode[]): this {
    for (const c of kids) {
      c.parentElement = this;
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
  contains(other: TestNode): boolean {
    for (let n: TestNode | null = other; n; n = n.parentElement) if (n === this) return true;
    return false;
  }
  getRootNode(): TestDoc { return this.ownerDocument; }
  getClientRects(): unknown[] { return this.rendered ? [this.rect] : []; }
  getBoundingClientRect(): { width: number; height: number } { return this.rendered ? this.rect : { width: 0, height: 0 }; }
  matches(sel: string): boolean {
    return sel.split(",").map(s => s.trim()).filter(Boolean).some(part => matchTestSelector(this, part));
  }
  closest(sel: string): TestNode | null {
    for (let n: TestNode | null = this; n; n = n.parentElement) if (n.matches(sel)) return n;
    return null;
  }
  querySelector(sel: string): TestNode | null { return this.querySelectorAll(sel)[0] ?? null; }
  querySelectorAll(sel: string): TestNode[] {
    const out: TestNode[] = [];
    const walk = (n: TestNode): void => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
}

function matchTestSelector(n: TestNode, part: string): boolean {
  if (part === "[tabindex]:not([tabindex='-1'])") {
    return n.hasAttribute("tabindex") && n.getAttribute("tabindex") !== "-1";
  }
  const tagMatch = /^([a-z]+)/i.exec(part);
  if (tagMatch && n.localName !== tagMatch[1]!.toLowerCase()) return false;
  const classMatches = part.match(/\.[a-z0-9_-]+/gi);
  if (classMatches) {
    const classes = (n.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
    for (const cm of classMatches) {
      if (!classes.includes(cm.slice(1))) return false;
    }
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

class TestDoc {
  nodeType = 9;
  body: TestNode;
  location = { origin: "https://jobs.example", pathname: "/acme/apply/1" };
  defaultView = {
    getComputedStyle: (n: TestNode) => ({
      display: n.style.display ?? (n.hasAttribute("hidden") ? "none" : "block"),
      visibility: n.style.visibility ?? "visible",
      opacity: n.style.opacity ?? "1",
      clip: n.style.clip ?? "auto",
      clipPath: n.style.clipPath ?? "none",
      overflow: n.style.overflow ?? "visible",
    }),
  };
  constructor() { this.body = new TestNode(this, "body"); }
  el(tag: string, attrs: Record<string, string> = {}, text = ""): TestNode {
    const n = new TestNode(this, tag, text);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  }
  querySelectorAll(sel: string): TestNode[] { return this.body.querySelectorAll(sel); }
}

afterEach(() => {
  resetUploadsSent();
});

describe("readsAsApplicationDoc", () => {
  test.each(["Resume/CV", "Resume", "Résumé", "Upload your CV", "Curriculum Vitae", "Cover Letter", "Cover letter (optional)"])("%p is a document Fill attaches", label => {
    expect(readsAsApplicationDoc(label)).toBe(true);
  });
  test.each(["Transcript", "Other Documents", "Portfolio", "Certificate", "Cover", "Letter of recommendation", "", "Select files"])("%p is left unseen", label => {
    expect(readsAsApplicationDoc(label)).toBe(false);
  });
  test("a very long label is read only in part", () => expect(readsAsApplicationDoc("x ".repeat(400) + "resume")).toBe(false));
});

describe("uploadWaitMs", () => {
  test("its own bound when there is no deadline", () => expect(uploadWaitMs(UPLOAD_CONFIRM_MS, undefined, 5)).toBe(UPLOAD_CONFIRM_MS));
  test("never past the deadline, and never negative", () => {
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 400)).toBe(600);
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 1_000)).toBe(0);
    expect(uploadWaitMs(UPLOAD_CONFIRM_MS, 1_000, 9_000)).toBe(0);
  });
  test("an attach that starts at any time before the soft deadline ends by it", () => {
    for (const t of [0, 1, 3_999, 4_001, FILL_SOFT_MS - 1, FILL_SOFT_MS]) expect(t + uploadWaitMs(UPLOAD_CONFIRM_MS, FILL_SOFT_MS, t)).toBeLessThanOrEqual(FILL_SOFT_MS);
  });
  test("UPLOAD_SETTLE_MS is much shorter than UPLOAD_CONFIRM_MS", () => {
    expect(UPLOAD_SETTLE_MS).toBeGreaterThan(0);
    expect(UPLOAD_SETTLE_MS).toBeLessThan(500);
    expect(UPLOAD_SETTLE_MS).toBeLessThan(UPLOAD_CONFIRM_MS);
  });
});

describe("cross-portal upload detection and readback verifier", () => {
  test("detects Workday file-upload-item and ignores empty file-upload-items container", () => {
    const doc = new TestDoc();
    const group = doc.el("div", { role: "group", "aria-labelledby": "Resume/CV-section" });
    const wd = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
    const pick = doc.el("button", { type: "button", "data-automation-id": "select-files" }, "Select files");
    const inp = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref" });
    inp.rendered = false;
    inp.style.display = "none";
    const list = doc.el("div", { "data-automation-id": "file-upload-items" });
    wd.append(pick, inp);
    group.append(wd, list);
    doc.body.append(group);

    const before = uploadSnapshot(group as unknown as Element);
    expect(uploadItems(inp as unknown as Element)).toBe(0);
    expect(hasUploadedFile(inp as unknown as Element)).toBe(false);
    expect(uploadChanged(group as unknown as Element, before, inp as unknown as Element)).toBe(false);

    const item = doc.el("div", { "data-automation-id": "file-upload-item" }, "Resume.pdf");
    list.append(item);
    expect(uploadItems(inp as unknown as Element)).toBe(1);
    expect(hasUploadedFile(inp as unknown as Element)).toBe(true);
    expect(uploadChanged(group as unknown as Element, before, inp as unknown as Element)).toBe(true);
  });

  test("detects non-Workday attachment indicators (preview, uploaded pill, file-name, remove button) and ignores placeholders & spinners", () => {
    const doc = new TestDoc();
    const box = doc.el("div", { class: "ashby-upload-box" });
    const btn = doc.el("button", { type: "button" }, "Upload File");
    const placeholder = doc.el("span", { class: "file-name" }, "No file chosen");
    const inp = doc.el("input", { type: "file", id: "ashby-resume" });
    inp.rendered = false;
    inp.style.display = "none";
    box.append(btn, placeholder, inp);
    doc.body.append(box);

    const before = uploadSnapshot(box as unknown as Element);
    expect(uploadItems(inp as unknown as Element)).toBe(0);
    expect(isUploadPending(box as unknown as Element, before)).toBe(false);

    // Adding a spinner / progressbar indicates pending upload, NOT confirmed attachment
    const spinner = doc.el("div", { role: "progressbar", class: "upload-spinner" }, "Uploading...");
    box.append(spinner);
    expect(isUploadPending(box as unknown as Element, before)).toBe(true);
    expect(uploadChanged(box as unknown as Element, before, inp as unknown as Element)).toBe(false);
    expect(uploadItems(inp as unknown as Element)).toBe(0);

    // Replacing spinner with uploaded preview + remove button confirms upload
    spinner.remove();
    const preview = doc.el("div", { class: "file-preview" }, "Resume_Test.pdf");
    const removeBtn = doc.el("button", { type: "button", "aria-label": "Remove file" }, "Remove");
    preview.append(removeBtn);
    box.append(preview);
    expect(isUploadPending(box as unknown as Element, before)).toBe(false);
    expect(uploadChanged(box as unknown as Element, before, inp as unknown as Element)).toBe(true);
    expect(uploadItems(inp as unknown as Element)).toBeGreaterThan(0);
    expect(hasUploadedFile(inp as unknown as Element)).toBe(true);
  });

  test("verifyUploadReadback checks el.files[0] first, falls back to verified page-scoped metadata + widget item, and rejects mismatches or route changes", () => {
    const doc = new TestDoc();
    const box = doc.el("div", { class: "gh-upload-widget" });
    const btn = doc.el("button", { type: "button" }, "Attach");
    const inp = doc.el("input", { type: "file", id: "cover_letter", name: "cover_letter" });
    inp.rendered = false;
    inp.style.display = "none";
    box.append(btn, inp);
    doc.body.append(box);

    const el = inp as unknown as Element;
    // 1. Native file match
    inp.files = { length: 1, 0: { name: "Cover_A.pdf", size: 1234 } };
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(true);
    expect(verifyUploadReadback(el, { name: "Cover_B.pdf", size: 1234 })).toBe(false);
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 9999 })).toBe(false);

    // 2. Verified metadata recorded, then widget clears el.files and renders an uploaded pill
    noteUploadVerified(el, { name: "Cover_A.pdf", size: 1234 }, { async: true, saw: true });
    const pill = doc.el("div", { class: "uploaded-file-pill" }, "Cover_A.pdf");
    box.append(pill);
    inp.files = { length: 0 };
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(true);
    // Mismatched name or size MUST fail even with visible pill
    expect(verifyUploadReadback(el, { name: "Cover_B.pdf", size: 1234 })).toBe(false);
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 4321 })).toBe(false);

    // 3. If el.files holds a DIFFERENT file, it must NOT fall back to old verified metadata
    inp.files = { length: 1, 0: { name: "Wrong.pdf", size: 55 } };
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(false);

    // 4. Route change invalidates page-scoped metadata
    inp.files = { length: 0 };
    doc.location.pathname = "/acme/apply/2";
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(false);

    // 5. Back on original route, deleting the pill invalidates readback and forgets sent state
    doc.location.pathname = "/acme/apply/1";
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(true);
    pill.remove();
    expect(verifyUploadReadback(el, { name: "Cover_A.pdf", size: 1234 })).toBe(false);
    expect(uploadWasSent(el)).toBe(false);
  });

  test("sent tracking prevents duplicate async uploads across portals without blocking sync native inputs", () => {
    const doc = new TestDoc();
    const box = doc.el("div", { class: "lever-upload" });
    const btn = doc.el("button", { type: "button" }, "Attach Resume");
    const inp = doc.el("input", { type: "file", name: "resume" });
    inp.rendered = false;
    inp.style.display = "none";
    box.append(btn, inp);
    doc.body.append(box);

    const el = inp as unknown as Element;
    // Sync native input: verified with async=false -> uploadWasSent is false
    noteUploadVerified(el, { name: "Resume.pdf", size: 500 }, { async: false, saw: false });
    expect(uploadWasSent(el)).toBe(false);

    // Async widget: noteUploadSent -> uploadWasSent is true until forgotten or reset
    noteUploadSent(el, { name: "Resume.pdf", size: 500 });
    expect(uploadWasSent(el)).toBe(true);
    forgetUploadSent(el);
    expect(uploadWasSent(el)).toBe(false);

    noteUploadSent(el, { name: "Resume.pdf", size: 500 });
    expect(uploadWasSent(el)).toBe(true);
    resetUploadsSent();
    expect(uploadWasSent(el)).toBe(false);
  });
});
