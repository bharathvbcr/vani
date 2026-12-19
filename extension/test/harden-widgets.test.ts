// Fixture tests for hardened shadow traversal, upload confirmation, multi-widget Workday keys,
// browser-only attachments, and split-date combobox rollback & preflight.
import { describe, expect, test } from "bun:test";
import { closestComposed } from "../src/domwidget";
import { type FieldRef, scanForm } from "../src/extract";
import { PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, fillAll, fillRef, restoreFor } from "../src/fill";
import { hasNewUploadedPreview, resetUploadedFields, snapshotUploadPreviews } from "../src/formaudit";
import { getUploadState, noteUploadPending, setUploadState, uploadWidget } from "../src/wdupload";
import { popupInput, promptBox, promptPopup } from "../src/workdayprompt";
import { BROWSER_COVERS_KEY, BROWSER_RESUMES_KEY, createBrowserAttachmentStore } from "../src/browserattachments";
import { MAX_RESUME_BYTES, parseResumeGet, runResume, toBase64 } from "../src/resume";
import { parseCoverGet, runCover } from "../src/cover";
import { type Answer, type Match, emptyBank } from "../src/types";
import { FDocument, FElement, FInput } from "./wddom";

class TestShadowRoot extends FElement {
  override readonly nodeType = 11;
  readonly host: FElement;
  constructor(doc: FDocument, host: FElement) {
    super(doc, "#shadow-root");
    this.host = host;
  }
  override get isConnected(): boolean {
    return this.host.isConnected;
  }
  override getRootNode(): FDocument {
    return this as unknown as FDocument;
  }
  override append(...nodes: Array<FElement | string>): void {
    super.append(...nodes);
    const bindRoot = (n: FElement) => {
      n.getRootNode = () => this as unknown as FDocument;
      Object.defineProperty(n, "isConnected", { get: () => this.host.isConnected, configurable: true });
      for (const c of n.children) bindRoot(c);
    };
    for (const n of nodes) {
      if (n instanceof FElement) {
        n.parentNode = this;
        bindRoot(n);
      }
    }
  }
  getElementById(id: string): FElement | null {
    for (const el of this.querySelectorAll("[id]")) {
      if (el.getAttribute("id") === id) return el;
    }
    return null;
  }
}

function attachOpenShadow(doc: FDocument, host: FElement): TestShadowRoot {
  const sr = new TestShadowRoot(doc, host);
  (host as unknown as { shadowRoot: TestShadowRoot | null }).shadowRoot = sr;
  return sr;
}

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
  items = { add: (f: FakeFile) => { this.list.push(f); } };
  get files(): FakeFile[] { return this.list.slice(); }
}

class FakeEvent {
  constructor(public type: string, public init?: EventInit) {}
}

function makeMatch(key: string, value: string[]): Match {
  const answer: Answer = {
    key,
    labels: [],
    kind: "select",
    value,
    sensitivity: "standard",
    signatures: [],
    uses: 0,
    fills: 0,
    updatedAt: "2026-12-12T00:00:00Z",
    review: false,
  };
  return { answer, via: "exact", score: 1, value, review: false };
}

function makePdfBytes(size = 32): Uint8Array {
  const out = new Uint8Array(Math.max(size, 16));
  const head = new TextEncoder().encode("%PDF-1.4\n%test\n");
  out.set(head, 0);
  const tail = new TextEncoder().encode("\n%%EOF");
  out.set(tail, out.length - tail.length);
  return out;
}

describe("Shadow DOM traversal, combobox watching, and widget lookups", () => {
  test("walk descends into closed shadow roots via chrome.dom.openOrClosedShadowRoot and falls back cleanly", () => {
    const doc = new FDocument();
    const host = doc.el("x-closed-form", {});
    const closedShadow = new TestShadowRoot(doc, host);
    const input = doc.el("input", { type: "text", "aria-label": "Preferred Name" }) as FInput;
    closedShadow.append(input);
    // Do NOT set host.shadowRoot (simulates mode: "closed")
    doc.body.append(host);

    // Without chrome.dom, closed shadow root is not visible.
    const g = globalThis as Record<string, unknown>;
    const savedChrome = g.chrome;
    try {
      g.chrome = undefined;
      expect(scanForm(doc as unknown as Document).refs.length).toBe(0);

      // With chrome.dom.openOrClosedShadowRoot, walk descends into closed shadow root.
      g.chrome = {
        dom: {
          openOrClosedShadowRoot: (el: unknown) => (el === host ? closedShadow : null),
        },
      };
      const scan = scanForm(doc as unknown as Document);
      expect(scan.refs.length).toBe(1);
      expect(scan.refs[0]!.info.label).toBe("Preferred Name");

      // If chrome.dom.openOrClosedShadowRoot throws, fall back cleanly to open shadowRoot.
      const openHost = doc.el("x-open-form", {});
      const openShadow = attachOpenShadow(doc, openHost);
      openShadow.append(doc.el("input", { type: "text", "aria-label": "Open Field" }));
      doc.body.append(openHost);
      g.chrome = {
        dom: {
          openOrClosedShadowRoot: () => { throw new Error("unavailable"); },
        },
      };
      const fallbackScan = scanForm(doc as unknown as Document);
      expect(fallbackScan.refs.map(r => r.info.label)).toEqual(["Open Field"]);
    } finally {
      g.chrome = savedChrome;
    }
  });

  test("watchList snapshots pre-existing shadow-root options so shadow combobox selects only newly opened options", async () => {
    const doc = new FDocument();
    const host = doc.el("x-shadow-combo", {});
    const shadow = attachOpenShadow(doc, host);
    doc.body.append(host);

    // Pre-existing visible option already inside the shadow root (e.g. from another widget or tablist).
    const preList = doc.el("div", { role: "listbox", id: "pre-existing" });
    const preOpt = doc.el("div", { role: "option" }, "Canada");
    let preClicked = false;
    preOpt.addEventListener("click", () => { preClicked = true; });
    preList.append(preOpt);
    shadow.append(preList);

    // Target combobox inside the same shadow root with no aria-controls (popup rendered on open).
    const trigger = doc.el("button", { role: "combobox", "aria-label": "Country", "aria-expanded": "false" });
    let picked = "";
    const popup = doc.el("div", { role: "listbox" });
    popup.css.display = "none";
    const newOptCanada = doc.el("div", { role: "option" }, "Canada");
    newOptCanada.addEventListener("click", () => {
      picked = "Canada";
      trigger.textContent = "Canada";
      trigger.setAttribute("aria-expanded", "false");
      popup.css.display = "none";
    });
    popup.append(newOptCanada);
    trigger.addEventListener("click", () => {
      trigger.setAttribute("aria-expanded", "true");
      popup.css.display = "block";
    });
    shadow.append(trigger, popup);

    const ref: FieldRef = {
      info: { kind: "select", label: "Country", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [trigger as unknown as HTMLElement],
      widget: "combobox",
      manual: "",
    };
    const out = await fillRef(ref, makeMatch("country", ["Canada"]));
    expect(out.filled).toBe(true);
    expect(preClicked).toBe(false);
    expect(picked).toBe("Canada");
  });

  test("closestComposed crosses shadow boundaries and respects maxDepth", () => {
    const doc = new FDocument();
    const outer = doc.el("div", { class: "file-upload" });
    const host = doc.el("x-uploader", {});
    const shadow = attachOpenShadow(doc, host);
    const inner = doc.el("div", {});
    const input = doc.el("input", { type: "file" });
    inner.append(input);
    shadow.append(inner);
    outer.append(host);
    doc.body.append(outer);

    expect(closestComposed(input as unknown as Element, ".file-upload")).toBe(outer as unknown as HTMLElement);
    // Bounded by maxDepth: 1 hop only reaches `inner`, not `outer`.
    expect(closestComposed(input as unknown as Element, ".file-upload", 1)).toBeNull();
  });

  test("uploadWidget resolves label[for] inside a shadow root and uploadContainer finds host container", () => {
    const doc = new FDocument();
    const host = doc.el("div", { class: "file-upload" });
    const shadow = attachOpenShadow(doc, host);
    const label = doc.el("label", { for: "shadow-resume" }, "Upload Resume");
    const input = doc.el("input", { type: "file", id: "shadow-resume" }) as FInput;
    input.css.display = "none";
    const preview = doc.el("span", { class: "file-name" }, "Resume_Shadow.pdf");
    shadow.append(label, input, preview);
    doc.body.append(host);

    const w = uploadWidget(input as unknown as Element);
    expect(w).toBe(label as unknown as HTMLElement);

    const before = snapshotUploadPreviews(input as unknown as Element);
    expect(before.size).toBe(1);
    const preview2 = doc.el("span", { class: "file-name" }, "Resume_New.pdf");
    shadow.append(preview2);
    expect(hasNewUploadedPreview(input as unknown as Element, before)).toBe(true);
  });

  test("promptPopup and popupInput resolve Workday prompt boxes inside a shadow root", () => {
    const doc = new FDocument();
    const host = doc.el("x-wd-prompt", {});
    const shadow = attachOpenShadow(doc, host);
    const box = doc.el("div", { id: "prompt-1", "data-uxi-widget-type": "multiselect" });
    const input = doc.el("input", { "data-uxi-widget-type": "selectinput" });
    box.append(input);
    const popup = doc.el("div", {
      "data-automation-id": "responsiveMonikerPrompt",
      "data-associated-widget": "prompt-1",
    });
    shadow.append(box, popup);
    doc.body.append(host);

    expect(promptBox(input as unknown as Element)).toBe(box as unknown as HTMLElement);
    expect(promptPopup(box as unknown as Element)).toBe(popup as unknown as HTMLElement);
    expect(popupInput(popup as unknown as Element)).toBe(input as unknown as HTMLElement);
  });
});

describe("Multi-widget Workday upload disambiguation", () => {
  test("two Workday upload widgets sharing data-automation-id without aria-labelledby maintain independent state", () => {
    resetUploadedFields();
    const doc = new FDocument();
    Object.defineProperty(doc, "location", { value: { origin: "https://acme.wd5.myworkdayjobs.com", pathname: "/en-US/apply" } });

    const makeWdWidget = (headingText?: string) => {
      const box = doc.el("div", { "data-automation-id": "attachments-FileUpload" });
      if (headingText) box.append(doc.el("h3", {}, headingText));
      const inp = doc.el("input", { type: "file", "data-automation-id": "file-upload-input-ref" }) as FInput;
      box.append(inp);
      doc.body.append(box);
      return inp as unknown as Element;
    };

    const resumeInput = makeWdWidget("Resume / CV");
    const coverInput = makeWdWidget("Cover Letter");
    const anonInputA = makeWdWidget();
    const anonInputB = makeWdWidget();

    noteUploadPending(resumeInput);
    setUploadState(resumeInput, "confirmed");
    expect(getUploadState(resumeInput)).toBe("confirmed");
    expect(getUploadState(coverInput)).toBeNull();

    noteUploadPending(coverInput);
    expect(getUploadState(coverInput)).toBe("pending");
    expect(getUploadState(resumeInput)).toBe("confirmed");

    // Even widgets with identical data-automation-id and NO label text do not collide.
    noteUploadPending(anonInputA);
    setUploadState(anonInputA, "refused");
    noteUploadPending(anonInputB);
    expect(getUploadState(anonInputA)).toBe("refused");
    expect(getUploadState(anonInputB)).toBe("pending");
  });
});

describe("Delayed non-Workday upload rejection and retryable outcomes", () => {
  function makeAsyncNonWorkdayInput(opts: {
    name?: string;
    inShadow?: boolean;
    disabled?: boolean;
    onChange?: (el: any, container: any) => void;
  }) {
    const doc = new FDocument();
    Object.defineProperty(doc, "location", { value: { origin: "https://jobs.lever.co", pathname: "/acme/apply" } });
    (doc.defaultView as Record<string, unknown>).DataTransfer = FakeDataTransfer;
    (doc.defaultView as Record<string, unknown>).File = FakeFile;
    (doc.defaultView as Record<string, unknown>).Event = FakeEvent;
    (doc.defaultView as Record<string, unknown>).InputEvent = FakeEvent;

    const container = doc.el("div", { class: "file-upload" });
    let rootParent: FElement = container;
    if (opts.inShadow) {
      const shadow = attachOpenShadow(doc, container);
      rootParent = shadow;
    }
    const el = doc.el("input", { type: "file", name: opts.name ?? "resume", id: opts.name ?? "resume" }) as FInput & { files: FakeFile[] };
    el.files = [];
    if (opts.disabled) {
      el.disabled = true;
      el.setAttribute("disabled", "");
    }
    el.addEventListener("change", () => opts.onChange?.(el, rootParent));
    rootParent.append(el);
    doc.body.append(container);
    return { doc, container, rootParent, el };
  }

  function fileRef(el: unknown, label: string, name = "resume"): FieldRef {
    return {
      info: { kind: "file", label, name, autocomplete: "", automationId: "", options: [], required: true, value: [] },
      els: [el as HTMLElement],
      widget: "native",
      manual: "",
    };
  }

  const PDF = makePdfBytes(48);
  const resumeOk = async () => ({ ok: true as const, name: "Resume_Test.pdf", bytes: PDF, pickedAt: "2026-12-10T00:00:00Z" });
  const coverOk = async () => ({ ok: true as const, name: "Cover_Test.pdf", bytes: PDF, body: "Hello", pickedAt: "2026-12-10T00:00:00Z", hasPDF: true });

  test("non-Workday file input asynchronously cleared after one tick reports refused with retryable:true instead of taken", async () => {
    resetUploadedFields();
    const { el } = makeAsyncNonWorkdayInput({
      onChange: target => {
        // Clears el.files asynchronously AFTER settle(el) (~16ms) but within the async debounce window.
        setTimeout(() => { target.files = []; }, 25);
      },
    });
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "jobs.lever.co", { resume: resumeOk, uploadMs: 140 });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_FILE);
    expect(out?.retryable).toBe(true);
    expect(el.getAttribute("data-vani-file")).toBeNull();
  });

  test("cover letter input asynchronously cleared reports refused with PAGE_REFUSED_COVER and retryable:true", async () => {
    resetUploadedFields();
    const { el } = makeAsyncNonWorkdayInput({
      name: "cover_letter",
      onChange: target => { setTimeout(() => { target.files = []; }, 25); },
    });
    const [out] = await fillAll([fileRef(el, "Cover Letter", "cover_letter")], emptyBank(), "jobs.lever.co", { cover: coverOk, uploadMs: 140 });
    expect(out?.filled).toBe(false);
    expect(out?.reason).toBe("refused");
    expect(out?.detail).toBe(PAGE_REFUSED_COVER);
    expect(out?.retryable).toBe(true);
  });

  test("shadow-root non-Workday upload confirms when preview appears inside shadow root", async () => {
    resetUploadedFields();
    const { doc, el } = makeAsyncNonWorkdayInput({
      inShadow: true,
      onChange: (target, shadow) => {
        target.files = [];
        setTimeout(() => {
          shadow.append(doc.el("span", { class: "file-name" }, "Resume_Test.pdf"));
        }, 20);
      },
    });
    const [out] = await fillAll([fileRef(el, "Resume")], emptyBank(), "jobs.lever.co", { resume: resumeOk, uploadMs: 250 });
    expect(out?.filled).toBe(true);
    expect(out?.review).toBe(true);
    expect(el.getAttribute("data-vani-file")).toBe(`Resume_Test.pdf\t${PDF.length}`);
  });
});

describe("Browser-only attachment storage", () => {
  function makeMemArea() {
    const data: Record<string, unknown> = {};
    return {
      data,
      area: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in data).map(x => [x, data[x]])),
        set: async (items: Record<string, unknown>) => { Object.assign(data, items); },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete data[x]; },
      },
    };
  }

  test("stores and serves per-posting PDF resumes up to MAX_RESUME_BYTES and cover letter text without unavailable errors", async () => {
    const { data, area } = makeMemArea();
    const store = createBrowserAttachmentStore(area, () => new Date("2026-12-19T00:00:00Z"));
    const url = "https://boards.greenhouse.io/acme/jobs/42";
    const pdf = makePdfBytes(64);
    const pdfB64 = toBase64(pdf);

    // Put + Info (no pdf bytes!) + Get + Delete
    const put = await runResume({ type: "resumePut", url, name: "Resume_Browser.pdf", pdf: pdfB64 }, store.resumeOp);
    expect(put).toMatchObject({ ok: true, name: "Resume_Browser.pdf", bytes: pdf.length });

    const info = await runResume({ type: "resumeInfo", url }, store.resumeOp);
    expect(info).toEqual({ found: true, name: "Resume_Browser.pdf", bytes: pdf.length, pickedAt: "2026-12-19T00:00:00.000Z" });
    expect(JSON.stringify(info)).not.toContain(pdfB64);

    const got = await runResume({ type: "resumeGet", url }, store.resumeOp);
    const parsed = parseResumeGet(got);
    expect(parsed.ok).toBe(true);
    if (parsed.ok) {
      expect(parsed.name).toBe("Resume_Browser.pdf");
      expect(parsed.bytes.length).toBe(pdf.length);
    }

    // Oversized PDF (> MAX_RESUME_BYTES) is rejected.
    const tooBig = makePdfBytes(MAX_RESUME_BYTES + 1);
    const rejected = await runResume({ type: "resumePut", url, name: "Huge.pdf", pdf: toBase64(tooBig) }, store.resumeOp);
    expect(rejected).toMatchObject({ code: "too_large" });

    // Delete removes the binding.
    await runResume({ type: "resumeDelete", url }, store.resumeOp);
    expect(await runResume({ type: "resumeGet", url }, store.resumeOp)).toEqual({ found: false });

    // Cover letter text + optional PDF stored in browser-local storage.
    await store.coverOp({ op: "coverPut", key: url, name: "Cover_Browser.pdf", body: "Dear Hiring Team,\nExcited to apply.", pdf: pdfB64 });
    const coverRaw = await runCover({ type: "coverGet", url }, store.coverOp);
    const cover = parseCoverGet(coverRaw);
    expect(cover.ok).toBe(true);
    if (cover.ok) {
      expect(cover.name).toBe("Cover_Browser.pdf");
      expect(cover.body).toContain("Dear Hiring Team");
      expect(cover.hasPDF).toBe(true);
      expect(cover.bytes.length).toBe(pdf.length);
    }
    expect(BROWSER_RESUMES_KEY in data).toBe(true);
    expect(BROWSER_COVERS_KEY in data).toBe(true);
  });
});

describe("Split-date combobox rollback, restoreFor, and ownedListbox preflight", () => {
  function makeClearableCombo(doc: FDocument, id: string, label: string, options: string[], opts: { initial?: string; visibleList?: boolean; withClear?: boolean } = {}) {
    const wrap = doc.el("div", { class: "combo-wrap" });
    const trigger = doc.el("button", {
      id,
      role: "combobox",
      "aria-label": label,
      "aria-expanded": opts.visibleList ? "true" : "false",
      "aria-controls": `${id}-list`,
    });
    const valueSpan = doc.el("span", { class: "combo-value" }, opts.initial ?? "");
    trigger.append(valueSpan);
    wrap.append(trigger);

    if (opts.withClear) {
      const clearBtn = doc.el("button", { type: "button", "aria-label": `Clear ${label}` });
      clearBtn.addEventListener("click", () => { valueSpan.textContent = ""; });
      wrap.append(clearBtn);
    }

    const list = doc.el("div", { id: `${id}-list`, role: "listbox" });
    if (!opts.visibleList) list.css.display = "none";
    for (const optText of options) {
      const opt = doc.el("div", { role: "option" }, optText);
      opt.addEventListener("click", () => {
        valueSpan.textContent = optText;
        trigger.setAttribute("aria-expanded", "false");
        if (!opts.visibleList) list.css.display = "none";
      });
      list.append(opt);
    }
    trigger.addEventListener("click", () => {
      trigger.setAttribute("aria-expanded", "true");
      list.css.display = "block";
    });
    return { wrap, trigger, valueSpan, list };
  }

  test("split-date combobox month rolls back to blank via clear button when year part fails, and restoreFor returns working undo", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Start Date"));
    const mo = makeClearableCombo(doc, "rb-m", "Month", ["January", "March", "April"], { withClear: true });
    const yr = makeClearableCombo(doc, "rb-y", "Year", ["2020", "2021"]); // 2022 missing -> fails!
    row.append(mo.wrap, yr.wrap);
    doc.body.append(row, mo.list, yr.list);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo.trigger as unknown as HTMLElement, yr.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("start date", ["2022-03"]));
    expect(out.filled).toBe(false);
    // Month was rolled back cleanly to blank!
    expect(mo.valueSpan.textContent).toBe("");
    expect(yr.valueSpan.textContent).toBe("");

    // Now fill a valid date (2021-03) and verify restoreFor returns a working undo handler!
    const undo = restoreFor(ref);
    expect(undo).not.toBeNull();
    const okOut = await fillRef(ref, makeMatch("start date", ["2021-03"]));
    expect(okOut.filled).toBe(true);
    expect(mo.valueSpan.textContent).toBe("March");
    expect(yr.valueSpan.textContent).toBe("2021");

    // Undo restores month back to blank (year has no clear button in this widget; test with both clearable below).
    await undo!();
    expect(mo.valueSpan.textContent).toBe("");
  });

  test("split-date combobox month rolls back to its non-empty prior value via driveCombo when year part fails", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "End Date"));
    const mo = makeClearableCombo(doc, "rb2-m", "Month", ["January", "March", "April"], { initial: "January" });
    const yr = makeClearableCombo(doc, "rb2-y", "Year", ["2020", "2021"]); // 2025 missing
    row.append(mo.wrap, yr.wrap);
    doc.body.append(row, mo.list, yr.list);

    const ref: FieldRef = {
      info: { kind: "date", label: "End Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo.trigger as unknown as HTMLElement, yr.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("end date", ["2025-03"]), { overwrite: true });
    expect(out.filled).toBe(false);
    // Month was restored back to its prior value "January"!
    expect(mo.valueSpan.textContent).toBe("January");
  });

  test("fillSplitDate preflight validates populated visible ownedListbox before mutating earlier parts", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    row.append(doc.el("legend", {}, "Graduation Date"));
    const mo = makeClearableCombo(doc, "pf-m", "Month", ["January", "March"], { visibleList: false });
    const yr = makeClearableCombo(doc, "pf-y", "Year", ["2020", "2021"], { visibleList: true }); // visible ownedListbox without 2026
    let monthOpened = false;
    mo.trigger.addEventListener("click", () => { monthOpened = true; });
    row.append(mo.wrap, yr.wrap);
    doc.body.append(row, mo.list, yr.list);

    const ref: FieldRef = {
      info: { kind: "date", label: "Graduation Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo.trigger as unknown as HTMLElement, yr.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const out = await fillRef(ref, makeMatch("graduation date", ["2026-03"]));
    expect(out.filled).toBe(false);
    expect(out.reason).toBe("no_option");
    expect(monthOpened).toBe(false);
    expect(mo.valueSpan.textContent).toBe("");
  });

  test("restoreFor undo respects stop() and never overwrites user edits during rollback", async () => {
    const doc = new FDocument();
    const row = doc.el("fieldset", {});
    const mo = makeClearableCombo(doc, "st-m", "Month", ["January", "March"], { withClear: true });
    const yr = makeClearableCombo(doc, "st-y", "Year", ["2020", "2021"], { withClear: true });
    row.append(mo.wrap, yr.wrap);
    doc.body.append(row, mo.list, yr.list);

    const ref: FieldRef = {
      info: { kind: "date", label: "Start Date", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] },
      els: [mo.trigger as unknown as HTMLElement, yr.trigger as unknown as HTMLElement],
      widget: "split-date",
      manual: "",
      parts: ["month", "year"],
    };

    const undo = restoreFor(ref)!;
    await fillRef(ref, makeMatch("start date", ["2021-03"]));
    expect(mo.valueSpan.textContent).toBe("March");
    expect(yr.valueSpan.textContent).toBe("2021");

    // User is actively editing (`stop` returns true): rollback aborts without touching either part.
    const undone = await undo(() => true);
    expect(undone).toBe(false);
    expect(mo.valueSpan.textContent).toBe("March");
    expect(yr.valueSpan.textContent).toBe("2021");
  });
});
