// Unit tests for the ATS upload adapter registry (uploadadapters.ts) and formaudit integration.
// Real-browser DOM behaviour (scanForm, fillAll, visibility:hidden, display:none, aria-hidden)
// is additionally verified in Chrome by test/atsupload.html and test/workdayresume.html.
import { beforeEach, describe, expect, test } from "bun:test";
import {
  UPLOAD_ADAPTERS,
  forgetUploadSent,
  matchUploadAdapter,
  noteUploadSent,
  resetUploadsSent,
  uploadChanged,
  uploadItems,
  uploadRoot,
  uploadSeen,
  uploadSnapshot,
  uploadWasSent,
} from "../src/uploadadapters";
import { hasValue } from "../src/formaudit";
import type { FieldRef } from "../src/extract";

/** Minimal selector-capable mock DOM node for bun:test without external dependencies. */
class MockEl {
  localName: string;
  tagName: string;
  parentElement: MockEl | null = null;
  children: MockEl[] = [];
  attrs: Record<string, string> = {};
  style: Record<string, string> = {};
  textContent = "";
  type = "";
  id = "";
  name = "";
  disabled = false;
  rendered = true;
  computedStyle: Record<string, string> = {};
  isConnected = true;
  files: { length: number } | null = null;
  ownerDocument: { location: { origin: string; pathname: string }; defaultView: { getComputedStyle(el: MockEl): Record<string, string> } };

  constructor(tag: string, doc: MockEl["ownerDocument"], attrs: Record<string, string> = {}, text = "") {
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.ownerDocument = doc;
    this.textContent = text;
    for (const [k, v] of Object.entries(attrs)) this.setAttribute(k, v);
  }

  append(...kids: MockEl[]): this {
    for (const k of kids) {
      k.parentElement = this;
      this.children.push(k);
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
  hasAttribute(k: string): boolean { return Object.prototype.hasOwnProperty.call(this.attrs, k); }
  setAttribute(k: string, v: string): void {
    this.attrs[k] = v;
    if (k === "id") this.id = v;
    if (k === "name") this.name = v;
    if (k === "type") this.type = v;
    if (k === "disabled") this.disabled = true;
  }
  removeAttribute(k: string): void {
    delete this.attrs[k];
    if (k === "disabled") this.disabled = false;
  }
  getClientRects(): unknown[] { return this.rendered ? [{}] : []; }
  contains(other: MockEl | null): boolean {
    let cur = other;
    while (cur) { if (cur === this) return true; cur = cur.parentElement; }
    return false;
  }

  matches(selector: string): boolean {
    return selector.split(",").some(s => this.matchesSingle(s.trim()));
  }

  private matchesSingle(sel: string): boolean {
    if (!sel) return false;
    // Split simple compound selector into tag, .classes, and [attr...] tokens
    const tokens = sel.match(/^[a-zA-Z0-9_-]+|\.[a-zA-Z0-9_-]+|\[[^\]]+\]/g);
    if (!tokens || tokens.join("") !== sel) return false;
    const clsList = (this.attrs.class ?? "").split(/\s+/).filter(Boolean);
    for (const tok of tokens) {
      if (tok.startsWith(".")) {
        if (!clsList.includes(tok.slice(1))) return false;
      } else if (tok.startsWith("[")) {
        const m = tok.match(/^\[([a-zA-Z0-9_-]+)(?:(\*?=)(['"]?)([^'"\]]*)\3(?:\s+(i))?)?\]$/);
        if (!m) return false;
        const [, attr, op, , want, flags] = m;
        const val = this.getAttribute(attr!);
        if (val === null) return false;
        if (op === "=") {
          const cmp = flags === "i" ? val.toLowerCase() === want!.toLowerCase() : val === want;
          if (!cmp) return false;
        } else if (op === "*=") {
          const cmp = flags === "i" ? val.toLowerCase().includes(want!.toLowerCase()) : val.includes(want!);
          if (!cmp) return false;
        }
      } else {
        if (this.localName !== tok.toLowerCase()) return false;
      }
    }
    return true;
  }

  closest(selector: string): MockEl | null {
    let cur: MockEl | null = this;
    while (cur) {
      if (cur.matches(selector)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  querySelectorAll(selector: string): MockEl[] {
    const out: MockEl[] = [];
    const walk = (n: MockEl): void => {
      for (const c of n.children) {
        if (c.matches(selector)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }

  querySelector(selector: string): MockEl | null {
    return this.querySelectorAll(selector)[0] ?? null;
  }
}

function makeDoc(pathname = "/apply"): MockEl["ownerDocument"] {
  return {
    location: { origin: "https://jobs.example.com", pathname },
    defaultView: {
      getComputedStyle: (el: MockEl) => ({ display: el.style.display ?? "", visibility: el.style.visibility ?? "", ...el.computedStyle }),
    },
  };
}

function el(doc: MockEl["ownerDocument"], tag: string, attrs: Record<string, string> = {}, text = ""): MockEl {
  return new MockEl(tag, doc, attrs, text);
}

beforeEach(() => resetUploadsSent());

describe("UPLOAD_ADAPTERS registry", () => {
  test("registers Workday first and includes all six ATS platforms", () => {
    expect(UPLOAD_ADAPTERS.map(a => a.id)).toEqual([
      "workday",
      "greenhouse",
      "ashby",
      "lever",
      "icims",
      "successfactors",
    ]);
  });

  test("returns null for non-file inputs and stray file inputs outside ATS widgets", () => {
    const doc = makeDoc();
    const textInput = el(doc, "input", { type: "text" });
    const strayFile = el(doc, "input", { type: "file" });
    const genericBox = el(doc, "div", { class: "custom-widget" }).append(el(doc, "button", {}, "Upload"), strayFile);
    expect(genericBox).toBeDefined();
    expect(matchUploadAdapter(textInput as unknown as Element)).toBeNull();
    expect(matchUploadAdapter(strayFile as unknown as Element)).toBeNull();
    expect(uploadRoot(strayFile as unknown as Element)).toBeNull();
    expect(uploadSeen(strayFile as unknown as Element)).toBe(false);
    expect(uploadItems(strayFile as unknown as Element)).toBe(0);
  });
});

describe("per-ATS adapter resolution, visibility, items, and confirmation", () => {
  const cases = [
    {
      id: "workday",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", "data-automation-id": "file-upload-input-ref", id: "wd-resume" });
        input.rendered = false;
        const btn = el(doc, "button", { type: "button", "data-automation-id": "select-files" }, "Select files");
        const drop = el(doc, "div", { "data-automation-id": "file-upload-drop-zone" }).append(btn);
        const widget = el(doc, "div", { "data-automation-id": "attachments-FileUpload" }).append(drop, input);
        const root = el(doc, "div", { role: "group", "aria-labelledby": "Resume/CV-section" }).append(widget);
        const addItem = () => root.append(el(doc, "div", { "data-automation-id": "file-upload-item" }, "Resume.pdf"));
        return { root, input, trigger: btn, container: drop, addItem };
      },
    },
    {
      id: "greenhouse",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", id: "resume", class: "visually-hidden" });
        input.rendered = false;
        const btn = el(doc, "button", { type: "button", class: "btn btn--rounded" }, "Attach");
        const pair = el(doc, "div").append(btn, input);
        const dropbox = el(doc, "button", { type: "button", "data-testid": "resume-dropbox" }, "Dropbox");
        const wrapper = el(doc, "div", { class: "file-upload__wrapper" }).append(pair, dropbox);
        const root = el(doc, "div", { role: "group", "aria-labelledby": "upload-label-resume", class: "file-upload" }).append(wrapper);
        const addItem = () => wrapper.append(el(doc, "div", { class: "file-upload__filename" }, "Resume.pdf"));
        return { root, input, trigger: btn, container: wrapper, addItem };
      },
    },
    {
      id: "ashby",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", id: "ashby-resume", name: "_systemfield_resume" });
        input.rendered = false;
        const btn = el(doc, "button", { type: "button" }, "Upload File");
        const root = el(doc, "div", { class: "ashby-application-form-field-entry" }).append(btn, input);
        const addItem = () => root.append(el(doc, "div", { class: "ashby-file-upload-item" }, "Resume.pdf"));
        return { root, input, trigger: btn, container: root, addItem };
      },
    },
    {
      id: "lever",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", class: "application-file-input", name: "resume", id: "lever-resume" });
        input.rendered = false;
        const btn = el(doc, "a", { class: "visible-resume-upload postings-btn" }, "Attach Resume/CV");
        const preHiddenSuccess = el(doc, "div", { class: "resume-upload-success" }, "Success!");
        preHiddenSuccess.style.display = "none";
        const upload = el(doc, "div", { class: "application-upload" }).append(btn, input, preHiddenSuccess);
        const root = el(doc, "div", { class: "application-field" }).append(upload);
        const addItem = () => { preHiddenSuccess.style.display = "block"; };
        return { root, input, trigger: btn, container: upload, addItem };
      },
    },
    {
      id: "icims",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", id: "icims-resume", name: "resume" });
        input.rendered = false;
        const btn = el(doc, "button", { type: "button", class: "iCIMS_Button" }, "Upload Resume");
        const root = el(doc, "div", { class: "iCIMS_FileUpload" }).append(btn, input);
        const addItem = () => root.append(el(doc, "span", { class: "iCIMS_UploadedFile" }, "Resume.pdf"));
        return { root, input, trigger: btn, container: root, addItem };
      },
    },
    {
      id: "successfactors",
      build: (doc: MockEl["ownerDocument"]) => {
        const input = el(doc, "input", { type: "file", id: "sf-resume", name: "resume" });
        input.rendered = false;
        const btn = el(doc, "button", { type: "button", class: "sapMBtn" }, "Upload");
        const fup = el(doc, "div", { class: "sapUiFup" }).append(btn, input);
        const root = el(doc, "div", { class: "sapMUploadCollection" }).append(fup);
        const addItem = () => root.append(el(doc, "div", { class: "sapMUCItem" }, "Resume.pdf"));
        return { root, input, trigger: btn, container: fup, addItem };
      },
    },
  ] as const;

  for (const tc of cases) {
    test(`${tc.id}: resolves adapter, checks trigger visibility/enabled, counts items, confirms upload, and integrates with formaudit`, () => {
      const doc = makeDoc(`/jobs/${tc.id}`);
      const { root, input, trigger, container, addItem } = tc.build(doc);

      const matched = matchUploadAdapter(input as unknown as Element);
      expect(matched).not.toBeNull();
      expect(matched!.adapter.id).toBe(tc.id);
      expect(matched!.root).toBe(root as unknown as Element);

      // Visible + enabled trigger => uploadSeen is true
      expect(uploadSeen(input as unknown as Element)).toBe(true);
      expect(uploadItems(input as unknown as Element)).toBe(0);

      // Disabled trigger => uploadSeen is false (even if Greenhouse has sibling Dropbox button)
      trigger.setAttribute("disabled", "");
      if (tc.id === "workday") {
        // Workday also treats the drop-zone/widget container itself as a trigger
        container.setAttribute("aria-disabled", "true");
        root.querySelector("[data-automation-id='attachments-FileUpload']")?.setAttribute("aria-disabled", "true");
      }
      expect(uploadSeen(input as unknown as Element)).toBe(false);
      trigger.removeAttribute("disabled");
      trigger.disabled = false;
      container.removeAttribute("aria-disabled");
      root.querySelector("[data-automation-id='attachments-FileUpload']")?.removeAttribute("aria-disabled");

      // aria-disabled="true" on input => uploadSeen is false
      input.setAttribute("aria-disabled", "true");
      expect(uploadSeen(input as unknown as Element)).toBe(false);
      input.removeAttribute("aria-disabled");
      expect(uploadSeen(input as unknown as Element)).toBe(true);

      // Snapshot + change detection
      const before = uploadSnapshot(root as unknown as Element, matched!.adapter);
      expect(uploadChanged(root as unknown as Element, before, input as unknown as Element, matched!.adapter)).toBe(false);

      // Simulate async upload: widget adds item marker and input.files stays empty
      addItem();
      expect(uploadItems(input as unknown as Element)).toBe(1);
      expect(uploadChanged(root as unknown as Element, before, input as unknown as Element, matched!.adapter)).toBe(true);

      // formaudit.hasValue recognizes the uploaded item even though input.files is empty
      const ref: FieldRef = {
        info: { kind: "file", label: "Resume", name: input.name, autocomplete: "", automationId: "", options: [], required: true, value: [] },
        els: [input as unknown as HTMLElement],
        widget: "native",
        manual: "",
      };
      expect(hasValue(ref)).toBe(true);
    });
  }
});

describe("duplicate-send tracking across multiple widgets on the same page", () => {
  test("keys Resume and Cover Letter widgets separately on Greenhouse", () => {
    const doc = makeDoc("/anthropic/jobs/123");
    const makeGh = (id: string, labelId: string) => {
      const input = el(doc, "input", { type: "file", id });
      const btn = el(doc, "button", { type: "button" }, "Attach");
      const wrap = el(doc, "div", { class: "file-upload__wrapper" }).append(el(doc, "div").append(btn, input));
      el(doc, "div", { role: "group", "aria-labelledby": labelId, class: "file-upload" }).append(wrap);
      return input;
    };
    const resume = makeGh("resume", "upload-label-resume");
    const cover = makeGh("cover_letter", "upload-label-cover");

    noteUploadSent(resume as unknown as Element);
    expect(uploadWasSent(resume as unknown as Element)).toBe(true);
    expect(uploadWasSent(cover as unknown as Element)).toBe(false);

    forgetUploadSent(resume as unknown as Element);
    expect(uploadWasSent(resume as unknown as Element)).toBe(false);
  });
});
