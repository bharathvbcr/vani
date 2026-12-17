import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { buildPickerPath, formatJobContext, initPicker, parsePickerParams } from "../src/picker";
import { MAX_RESUME_BYTES } from "../src/resume";
import { MAX_BANK_BYTES, exportBank } from "../src/bank";
import { LIGHT_TOKENS, TOKEN_END, TOKEN_START, injectHtmlTokens } from "../src/tokens";
import { type Answer, type Bank, emptyBank } from "../src/types";
import type { ExtensionToBackground } from "../src/messages";

const JOB_URL = "https://boards.greenhouse.io/acme/jobs/12345";
const PDF_BYTES = new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x37]); // %PDF-1.7

type FakeEl = {
  id: string;
  hidden: boolean;
  disabled: boolean;
  textContent: string;
  value: string;
  files: Array<{ name: string; size: number; arrayBuffer(): Promise<ArrayBuffer>; text(): Promise<string> }> | null;
  dataset: Record<string, string>;
  onclick: (() => Promise<void> | void) | null;
  onchange: (() => Promise<void> | void) | null;
  clicked: number;
  click(): void;
  focus(): void;
  children: Set<FakeEl>;
  contains(node: unknown): boolean;
  classes: Set<string>;
  classList: { add(c: string): void; remove(c: string): void; contains(c: string): boolean };
  listeners: Map<string, Array<(e: unknown) => void>>;
  addEventListener(type: string, fn: (e: unknown) => void): void;
  dispatch(type: string, event?: Record<string, unknown>): void;
};

function makeFakeDoc() {
  const map = new Map<string, FakeEl>();
  let activeElement: FakeEl | null = null;

  const makeEl = (id: string): FakeEl => {
    const classes = new Set<string>();
    const children = new Set<FakeEl>();
    const listeners = new Map<string, Array<(e: unknown) => void>>();
    const el: FakeEl = {
      id,
      hidden: false,
      disabled: false,
      textContent: "",
      value: "",
      files: null,
      dataset: {},
      onclick: null,
      onchange: null,
      clicked: 0,
      click() { this.clicked++; },
      focus() { activeElement = this; },
      children,
      contains(node: unknown): boolean {
        if (node === el) return true;
        for (const child of children) {
          if (child.contains(node)) return true;
        }
        return false;
      },
      classes,
      classList: {
        add(c: string) { classes.add(c); },
        remove(c: string) { classes.delete(c); },
        contains(c: string) { return classes.has(c); },
      },
      listeners,
      addEventListener(type: string, fn: (e: unknown) => void) {
        const list = listeners.get(type) ?? [];
        list.push(fn);
        listeners.set(type, list);
      },
      dispatch(type: string, event: Record<string, unknown> = {}) {
        const payload = { preventDefault() {}, target: el, ...event };
        for (const fn of listeners.get(type) ?? []) fn(payload);
      },
    };
    return el;
  };

  const get = (id: string): FakeEl => {
    let el = map.get(id);
    if (!el) {
      el = makeEl(id);
      map.set(id, el);
    }
    return el;
  };

  // Wire parent-child containment matching picker.html
  get("resume-dropzone").children.add(get("resume-file"));
  get("resume-dropzone").children.add(get("choose-pdf-btn"));
  get("attachment-row").children.add(get("view-resume-btn"));
  get("attachment-row").children.add(get("remove-resume-btn"));
  get("import-dropzone").children.add(get("import-file"));
  get("import-dropzone").children.add(get("choose-json-btn"));
  get("import-confirm").children.add(get("import-cancel-btn"));
  get("import-confirm").children.add(get("import-confirm-btn"));
  get("mode-switcher").children.add(get("mode-switch-btn"));

  const doc = {
    title: "",
    get activeElement() { return activeElement; },
    set activeElement(el: FakeEl | null) { activeElement = el; },
    getElementById: get,
  } as unknown as Document;
  return { doc, get, makeEl };
}

describe("picker URL helpers", () => {
  test("buildPickerPath and parsePickerParams round-trip resume and import modes", () => {
    const resumePath = buildPickerPath({ mode: "resume", url: JOB_URL, tabId: 42, title: "Senior Frontend Engineer" });
    expect(resumePath.startsWith("picker.html?")).toBe(true);
    const parsed = parsePickerParams(resumePath.slice("picker.html".length));
    expect(parsed).toEqual({
      mode: "resume",
      url: JOB_URL,
      tabId: 42,
      title: "Senior Frontend Engineer",
    });

    const importPath = buildPickerPath({ mode: "import" });
    expect(parsePickerParams(importPath.slice("picker.html".length))).toEqual({
      mode: "import",
      url: undefined,
      tabId: undefined,
      title: undefined,
    });
  });

  test("parsePickerParams rejects invalid tabId and defaults unknown mode to resume", () => {
    expect(parsePickerParams("?mode=unknown&tabId=-5")).toEqual({
      mode: "resume",
      url: undefined,
      tabId: undefined,
      title: undefined,
    });
    expect(parsePickerParams("?mode=resume&tabId=abc")).toEqual({
      mode: "resume",
      url: undefined,
      tabId: undefined,
      title: undefined,
    });
  });

  test("formatJobContext formats host and optional job title", () => {
    expect(formatJobContext(JOB_URL, "Senior Frontend Engineer")).toBe("boards.greenhouse.io · Senior Frontend Engineer");
    expect(formatJobContext(JOB_URL)).toBe("boards.greenhouse.io");
    expect(formatJobContext(undefined)).toBe("");
  });
});

describe("picker.ts resume mode", () => {
  test("loads existing resume info, validates PDF size/type/key, and sends resumePut", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    let closedCount = 0;

    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}&tabId=11&title=Staff+Engineer`,
      send: async msg => {
        sent.push(msg);
        if (msg.type === "resumeInfo") {
          return (sent.some(m => m.type === "resumePut")
            ? { found: true, name: "Candidate_Resume.pdf", bytes: PDF_BYTES.length, pickedAt: "2026-12-09T00:00:00Z" }
            : { found: false }) as never;
        }
        return { ok: true } as never;
      },
      confirmFn: () => true,
      closeTab: () => { closedCount++; },
    });

    expect(ctrl.getMode()).toBe("resume");
    expect(get("context-value").textContent).toBe("boards.greenhouse.io · Staff Engineer");
    expect(get("attachment-row").hidden).toBe(true);

    // Oversized file is rejected before sending resumePut
    await ctrl.handleResumeFile({
      name: "TooBig.pdf",
      size: MAX_RESUME_BYTES + 1,
      arrayBuffer: async () => new Uint8Array(MAX_RESUME_BYTES + 1).buffer,
    });
    expect(sent.filter(m => m.type === "resumePut")).toEqual([]);
    expect(get("resume-banner").dataset.tone).toBe("error");
    expect(get("resume-banner-text").textContent).toContain("over 512 KB");

    // Non-PDF bytes are rejected before sending resumePut
    await ctrl.handleResumeFile({
      name: "Fake.pdf",
      size: 16,
      arrayBuffer: async () => new TextEncoder().encode("not a pdf file!!").buffer,
    });
    expect(sent.filter(m => m.type === "resumePut")).toEqual([]);
    expect(get("resume-banner-text").textContent).toContain("not a valid PDF");

    // Valid PDF sends resumePut and displays confirmation banner
    await ctrl.handleResumeFile({
      name: "Candidate_Resume.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    const puts = sent.filter(m => m.type === "resumePut");
    expect(puts.length).toBe(1);
    expect(puts[0]).toMatchObject({ type: "resumePut", name: "Candidate_Resume.pdf" });
    expect(get("attachment-row").hidden).toBe(false);
    expect(get("resume-file-name").textContent).toContain("Candidate_Resume.pdf");
    expect(get("resume-banner").dataset.tone).toBe("ok");
    expect(get("resume-banner-text").textContent).toBe("Resume attached for this job posting.");

    // Close tab button calls closeTab
    get("close-tab-btn").onclick!();
    expect(closedCount).toBe(1);
  });

  test("blocks upload when job URL has no valid resumeKey", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const ctrl = await initPicker({
      doc,
      search: "?mode=resume&url=chrome://extensions",
      send: async msg => { sent.push(msg); return {} as never; },
      confirmFn: () => true,
      closeTab: () => {},
    });

    expect(get("choose-pdf-btn").disabled).toBe(true);
    expect(get("resume-banner").dataset.tone).toBe("error");

    await ctrl.handleResumeFile({
      name: "Candidate_Resume.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    expect(sent).toEqual([]);
  });

  test("sends tabId on resumeInfo and resumePreview and adopts the verified iframe info.key for preview, put, and delete", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const TOP_URL = "https://careers.acme.com/roles/1";
    const IFRAME_KEY = "https://boards.greenhouse.io/acme/jobs/99999";

    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(TOP_URL)}&tabId=42&title=Job+A`,
      send: async msg => {
        sent.push(msg);
        if (msg.type === "resumeInfo") {
          return {
            found: true,
            name: "Iframe_Resume.pdf",
            bytes: PDF_BYTES.length,
            pickedAt: "2026-12-09T00:00:00Z",
            key: IFRAME_KEY,
          } as never;
        }
        if (msg.type === "resumePreview") {
          return { ok: true, name: "Iframe_Resume.pdf", bytes: PDF_BYTES.length } as never;
        }
        return { ok: true } as never;
      },
      confirmFn: () => true,
      closeTab: () => {},
    });

    // refreshResume sends resumeInfo with url and tabId, and shows the iframe-bound resume
    expect(sent[0]).toEqual({ type: "resumeInfo", url: TOP_URL, tabId: 42 });
    expect(get("attachment-row").hidden).toBe(false);
    expect(get("resume-file-name").textContent).toContain("Iframe_Resume.pdf");
    expect(get("resume-file-name").textContent).toContain("2026-12-09");

    // Preview targets the adopted iframe info.key with tabId
    await get("view-resume-btn").onclick!();
    const previewMsg = sent.find(m => m.type === "resumePreview");
    expect(previewMsg).toEqual({ type: "resumePreview", key: IFRAME_KEY, tabId: 42 });
    expect(get("resume-banner").dataset.tone).toBe("ok");

    // Upload targets the adopted iframe info.key with tabId
    await ctrl.handleResumeFile({
      name: "Updated_Iframe.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    const putMsg = sent.find(m => m.type === "resumePut");
    expect(putMsg).toMatchObject({ type: "resumePut", url: IFRAME_KEY, name: "Updated_Iframe.pdf" });
    expect("tabId" in putMsg!).toBe(false);

    // Delete targets the adopted iframe info.key with tabId
    await get("remove-resume-btn").onclick!();
    const deleteMsg = sent.find(m => m.type === "resumeDelete");
    expect(deleteMsg).toEqual({ type: "resumeDelete", url: IFRAME_KEY });
  });

  test("without tabId, pins resumeInfo, resumePut, resumePreview, and resumeDelete to validJobKey and ignores differing info.key", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const OTHER_JOB_KEY = "https://boards.greenhouse.io/acme/jobs/99999";

    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}&title=Job+A`,
      send: async msg => {
        sent.push(msg);
        if (msg.type === "resumeInfo") {
          return {
            found: true,
            name: "JobA_Resume.pdf",
            bytes: PDF_BYTES.length,
            pickedAt: "2026-12-09T00:00:00Z",
            key: OTHER_JOB_KEY,
          } as never;
        }
        if (msg.type === "resumePreview") {
          return { ok: true, name: "JobA_Resume.pdf", bytes: PDF_BYTES.length } as never;
        }
        return { ok: true } as never;
      },
      confirmFn: () => true,
      closeTab: () => {},
    });

    expect(sent[0]).toEqual({ type: "resumeInfo", url: JOB_URL });
    expect("tabId" in sent[0]!).toBe(false);

    await get("view-resume-btn").onclick!();
    const previewMsg = sent.find(m => m.type === "resumePreview");
    expect(previewMsg).toEqual({ type: "resumePreview", key: JOB_URL });
    expect("tabId" in previewMsg!).toBe(false);

    await ctrl.handleResumeFile({
      name: "Updated_JobA.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    const putMsg = sent.find(m => m.type === "resumePut");
    expect(putMsg).toMatchObject({ type: "resumePut", url: JOB_URL, name: "Updated_JobA.pdf" });
    expect("tabId" in putMsg!).toBe(false);

    await get("remove-resume-btn").onclick!();
    const deleteMsg = sent.find(m => m.type === "resumeDelete");
    expect(deleteMsg).toEqual({ type: "resumeDelete", url: JOB_URL });
  });

  test("surfaces the several banner when multiple subframes hold resumes", async () => {
    const { doc, get } = makeFakeDoc();
    await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}&tabId=42`,
      send: async msg => {
        if (msg.type === "resumeInfo") return { found: false, several: true } as never;
        return { ok: true } as never;
      },
      confirmFn: () => true,
      closeTab: () => {},
    });

    expect(get("attachment-row").hidden).toBe(true);
    expect(get("resume-banner").hidden).toBe(false);
    expect(get("resume-banner").dataset.tone).toBe("info");
    expect(get("resume-banner-text").textContent).toBe("More than one resume is saved on this page.");
  });
});

describe("picker.ts import mode", () => {
  test("confirms replacement inline, sends replaceBank, and reports imported answer count", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    let confirmFnCalls = 0;
    const bankJson = exportBank(bankWith([answer("city", "Testville"), answer("passport number", "X9999999")]));

    const ctrl = await initPicker({
      doc,
      search: "?mode=import",
      send: async msg => {
        sent.push(msg);
        return { ok: true, answers: 14, droppedSecret: 1 } as never;
      },
      confirmFn: () => { confirmFnCalls++; return true; },
      closeTab: () => {},
    });

    expect(ctrl.getMode()).toBe("import");
    expect(get("mode-resume").hidden).toBe(true);
    expect(get("mode-import").hidden).toBe(false);
    expect(get("mode-switcher").hidden).toBe(true); // no job URL bound

    // Selecting a valid JSON file reveals inline confirmation with focus on Cancel and sends nothing yet
    await ctrl.handleImportFile({ name: "backup.json", size: bankJson.length, text: async () => bankJson });
    expect(confirmFnCalls).toBe(0);
    expect(sent).toEqual([]);
    expect(get("import-confirm").hidden).toBe(false);
    expect(doc.activeElement).toBe(get("import-cancel-btn"));
    expect(get("import-confirm-text").textContent).toContain("backup.json");
    expect(get("import-confirm-text").textContent).toContain("1 answer)");
    expect(get("import-confirm-text").textContent).toContain("1 secret-looking entry will be dropped");
    expect(get("import-confirm-text").textContent).not.toContain("X9999999");

    // Canceling hides the panel, clears pending state, and restores focus to #choose-json-btn
    get("import-cancel-btn").onclick!();
    expect(get("import-confirm").hidden).toBe(true);
    expect(doc.activeElement).toBe(get("choose-json-btn"));
    await get("import-confirm-btn").onclick!();
    expect(sent).toEqual([]);

    // Re-selecting and clicking Replace answers sends replaceBank and reports count
    await ctrl.handleImportFile({ name: "backup.json", size: bankJson.length, text: async () => bankJson });
    expect(get("import-confirm").hidden).toBe(false);
    get("import-confirm-btn").focus();
    await get("import-confirm-btn").onclick!();
    expect(sent).toEqual([{ type: "replaceBank", json: bankJson }]);
    expect(get("import-confirm").hidden).toBe(true);
    expect(doc.activeElement).toBe(get("choose-json-btn"));
    expect(get("import-banner").dataset.tone).toBe("ok");
    expect(get("import-banner-text").textContent).toBe("Imported 14 answers; 1 sensitive entries dropped.");
  });

  test("a file dropped while an import is being sent is ignored, not shown and then lost", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const bankA = exportBank(bankWith([answer("city", "Austin")]));
    const bankB = exportBank(bankWith([answer("city", "Boston")]));
    let release: (() => void) | null = null;
    const ctrl = await initPicker({
      doc,
      search: "?mode=import",
      send: async msg => {
        sent.push(msg);
        if (msg.type === "replaceBank") {
          await new Promise<void>(r => { release = r; });
          return { ok: true, answers: 1, droppedSecret: 0 } as never;
        }
        return { found: false } as never;
      },
      closeTab: () => {},
    });
    await ctrl.handleImportFile({ name: "a.json", size: bankA.length, text: async () => bankA });
    const commit = get("import-confirm-btn").onclick!();
    expect(get("choose-json-btn").disabled).toBe(true);
    get("import-dropzone").dispatch("drop", {
      dataTransfer: { files: [{ name: "b.json", size: bankB.length, text: async () => bankB }] },
    });
    await new Promise(r => setTimeout(r, 0));
    expect(get("import-confirm-text").textContent).not.toContain("b.json");
    release!();
    await commit;
    expect(sent.filter(m => m.type === "replaceBank")).toEqual([{ type: "replaceBank", json: bankA }]);
  });

  test("clears pending inline confirmation on mode switch or selecting another file", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const bankA = exportBank(bankWith([answer("city", "Austin")]));
    const bankB = exportBank(bankWith([answer("city", "Boston")]));

    const ctrl = await initPicker({
      doc,
      search: `?mode=import&url=${encodeURIComponent(JOB_URL)}`,
      send: async msg => {
        sent.push(msg);
        if (msg.type === "resumeInfo") return { found: false } as never;
        return { ok: true, answers: 1, droppedSecret: 0 } as never;
      },
      closeTab: () => {},
    });

    await ctrl.handleImportFile({ name: "first.json", size: bankA.length, text: async () => bankA });
    expect(get("import-confirm").hidden).toBe(false);

    // Switching modes clears pending state and moves focus to #choose-pdf-btn
    ctrl.setMode("resume");
    expect(get("import-confirm").hidden).toBe(true);
    expect(doc.activeElement).toBe(get("choose-pdf-btn"));
    await get("import-confirm-btn").onclick!();
    expect(sent.filter(m => m.type === "replaceBank")).toEqual([]);

    // Switching back to import moves focus to #choose-json-btn
    ctrl.setMode("import");
    expect(doc.activeElement).toBe(get("choose-json-btn"));

    // Selecting a valid file then a bad file clears the pending confirmation
    await ctrl.handleImportFile({ name: "first.json", size: bankA.length, text: async () => bankA });
    expect(get("import-confirm").hidden).toBe(false);
    await ctrl.handleImportFile({ name: "bad.json", size: 4, text: async () => "{bad" });
    expect(get("import-confirm").hidden).toBe(true);
    await get("import-confirm-btn").onclick!();
    expect(sent.filter(m => m.type === "replaceBank")).toEqual([]);

    // Selecting a second valid file replaces the pending payload
    await ctrl.handleImportFile({ name: "first.json", size: bankA.length, text: async () => bankA });
    await ctrl.handleImportFile({ name: "second.json", size: bankB.length, text: async () => bankB });
    expect(get("import-confirm-text").textContent).toContain("second.json");
    await get("import-confirm-btn").onclick!();
    expect(sent.filter(m => m.type === "replaceBank")).toEqual([{ type: "replaceBank", json: bankB }]);
  });

  test("a malformed, wrong-version or oversized file is refused before any confirmation or send", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const ctrl = await initPicker({
      doc,
      search: "?mode=import",
      send: async msg => { sent.push(msg); return { ok: true } as never; },
      closeTab: () => {},
    });
    get("import-confirm").hidden = true;

    for (const text of ["{not-json", '{"answers":{}}', "", "null", '{"version":1,"answers":[]}']) {
      await ctrl.handleImportFile({ name: "bad.json", size: text.length, text: async () => text });
      expect(get("import-banner").dataset.tone).toBe("error");
      expect(get("import-banner-text").textContent).toContain("Import refused:");
      expect(get("import-confirm").hidden).toBe(true);
    }

    let readCalled = false;
    await ctrl.handleImportFile({ name: "huge.json", size: MAX_BANK_BYTES + 1, text: async () => { readCalled = true; return "{}"; } });
    expect(readCalled).toBe(false);
    expect(get("import-banner-text").textContent).toContain("larger than");
    expect(get("import-confirm").hidden).toBe(true);

    expect(sent).toEqual([]);
  });

  test("mode switcher toggles between resume and import and moves focus into revealed section", async () => {
    const { doc, get } = makeFakeDoc();
    const replaced: string[] = [];
    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async () => ({ found: false }) as never,
      closeTab: () => {},
      replaceUrl: path => { replaced.push(path); },
    });

    expect(ctrl.getMode()).toBe("resume");
    get("mode-switch-btn").focus();
    get("mode-switch-btn").onclick!();
    expect(ctrl.getMode()).toBe("import");
    expect(get("mode-import").hidden).toBe(false);
    expect(get("mode-switcher").hidden).toBe(false);
    expect(doc.activeElement).toBe(get("choose-json-btn"));
    expect(replaced[0]).toContain("mode=import");

    // Without a valid job URL, switching to import hides #mode-switcher and focuses #choose-json-btn;
    // switching back to resume focuses #close-tab-btn because #choose-pdf-btn is disabled.
    const noJob = makeFakeDoc();
    const noJobCtrl = await initPicker({
      doc: noJob.doc,
      search: "?mode=resume&url=chrome://extensions",
      send: async () => ({}) as never,
      closeTab: () => {},
    });
    noJob.get("mode-switch-btn").focus();
    noJob.get("mode-switch-btn").onclick!();
    expect(noJob.get("mode-switcher").hidden).toBe(true);
    expect(noJob.doc.activeElement).toBe(noJob.get("choose-json-btn"));

    noJobCtrl.setMode("resume");
    expect(noJob.get("choose-pdf-btn").disabled).toBe(true);
    expect(noJob.doc.activeElement).toBe(noJob.get("close-tab-btn"));
  });
});

describe("picker.ts focus management and dropzone interactions", () => {
  test("moves focus to #choose-pdf-btn when removing a resume or preview hides #attachment-row", async () => {
    const { doc, get } = makeFakeDoc();
    let previewResp: unknown = { found: false };
    let infoResp: unknown = { found: true, name: "Resume.pdf", bytes: PDF_BYTES.length, pickedAt: "2026-12-09T00:00:00Z" };

    await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async msg => {
        if (msg.type === "resumeInfo") return infoResp as never;
        if (msg.type === "resumePreview") return previewResp as never;
        if (msg.type === "resumeDelete") {
          infoResp = { found: false };
          return { ok: true } as never;
        }
        return { ok: true } as never;
      },
      closeTab: () => {},
    });

    expect(get("attachment-row").hidden).toBe(false);

    // Preview returning found:false hides attachment-row and moves focus to #choose-pdf-btn
    get("view-resume-btn").focus();
    await get("view-resume-btn").onclick!();
    expect(get("attachment-row").hidden).toBe(true);
    expect(doc.activeElement).toBe(get("choose-pdf-btn"));

    // Restore visible row and test removeResumeBtn moving focus to #choose-pdf-btn
    get("attachment-row").hidden = false;
    get("remove-resume-btn").focus();
    await get("remove-resume-btn").onclick!();
    expect(get("attachment-row").hidden).toBe(true);
    expect(doc.activeElement).toBe(get("choose-pdf-btn"));
  });

  test("dragleave ignores child elements inside dropzone and removes .drag-over only when leaving", async () => {
    const { doc, get, makeEl } = makeFakeDoc();
    await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async () => ({ found: false }) as never,
      closeTab: () => {},
    });

    const resumeZone = get("resume-dropzone");
    const hintChild = makeEl("resume-hint");
    resumeZone.children.add(hintChild);
    const outside = makeEl("outside-node");

    resumeZone.dispatch("dragover");
    expect(resumeZone.classList.contains("drag-over")).toBe(true);

    // Moving to a child inside the dropzone must not flicker .drag-over off
    resumeZone.dispatch("dragleave", { relatedTarget: hintChild });
    expect(resumeZone.classList.contains("drag-over")).toBe(true);
    resumeZone.dispatch("dragleave", { relatedTarget: get("choose-pdf-btn") });
    expect(resumeZone.classList.contains("drag-over")).toBe(true);

    // Leaving to an outside element or null clears .drag-over
    resumeZone.dispatch("dragleave", { relatedTarget: outside });
    expect(resumeZone.classList.contains("drag-over")).toBe(false);

    const importZone = get("import-dropzone");
    importZone.dispatch("dragover");
    expect(importZone.classList.contains("drag-over")).toBe(true);
    importZone.dispatch("dragleave", { relatedTarget: get("choose-json-btn") });
    expect(importZone.classList.contains("drag-over")).toBe(true);
    importZone.dispatch("dragleave", { relatedTarget: null });
    expect(importZone.classList.contains("drag-over")).toBe(false);
  });

  test("dropzone clicks open file input once when enabled, ignore inner button bubbles, and ignore disabled dropzones", async () => {
    const { doc, get, makeEl } = makeFakeDoc();
    await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async () => ({ found: false }) as never,
      closeTab: () => {},
    });

    const resumeZone = get("resume-dropzone");
    const resumeFile = get("resume-file");
    const choosePdf = get("choose-pdf-btn");
    const pdfBtnSpan = makeEl("pdf-btn-span");
    choosePdf.children.add(pdfBtnSpan);
    const pdfHint = makeEl("pdf-hint");
    resumeZone.children.add(pdfHint);

    // Clicking the dropzone background or hint triggers resumeFile once
    resumeZone.dispatch("click", { target: resumeZone });
    expect(resumeFile.clicked).toBe(1);
    resumeZone.dispatch("click", { target: pdfHint });
    expect(resumeFile.clicked).toBe(2);

    // Clicking the inner button (or its span) and bubbling to dropzone triggers resumeFile only once
    choosePdf.onclick!();
    resumeZone.dispatch("click", { target: pdfBtnSpan });
    resumeZone.dispatch("click", { target: resumeFile });
    expect(resumeFile.clicked).toBe(3);

    // Import dropzone behaves identically
    const importZone = get("import-dropzone");
    const importFile = get("import-file");
    const chooseJson = get("choose-json-btn");
    importZone.dispatch("click", { target: importZone });
    expect(importFile.clicked).toBe(1);
    chooseJson.onclick!();
    importZone.dispatch("click", { target: chooseJson });
    importZone.dispatch("click", { target: importFile });
    expect(importFile.clicked).toBe(2);

    // Disabled resume dropzone ignores clicks and marks .is-disabled
    const disabled = makeFakeDoc();
    await initPicker({
      doc: disabled.doc,
      search: "?mode=resume&url=chrome://extensions",
      send: async () => ({}) as never,
      closeTab: () => {},
    });
    expect(disabled.get("choose-pdf-btn").disabled).toBe(true);
    expect(disabled.get("resume-dropzone").classList.contains("is-disabled")).toBe(true);
    disabled.get("resume-dropzone").dispatch("click", { target: disabled.get("resume-dropzone") });
    expect(disabled.get("resume-file").clicked).toBe(0);
  });
  test("announces banner messages through #live-announcer including repeated identical errors", async () => {
    const { doc, get } = makeFakeDoc();
    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async msg => {
        if (msg.type === "resumeInfo") return { found: false };
        return {};
      },
      closeTab: () => {},
    });

    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const queued: FrameRequestCallback[] = [];
    globalThis.requestAnimationFrame = (cb: FrameRequestCallback) => {
      queued.push(cb);
      return queued.length;
    };
    globalThis.cancelAnimationFrame = () => {};

    try {
      const oversized = {
        name: "BigResume.pdf",
        size: MAX_RESUME_BYTES + 1,
        arrayBuffer: async () => new ArrayBuffer(0),
      };
      await ctrl.handleResumeFile(oversized);
      expect(get("live-announcer").textContent).toBe("BigResume.pdf is over 512 KB; not attached.");

      // Dropping the same oversized file a second time clears and re-inserts on the next animation frame.
      await ctrl.handleResumeFile(oversized);
      expect(get("live-announcer").textContent).toBe("");
      expect(queued.length).toBe(1);
      queued.shift()!(0);
      expect(get("live-announcer").textContent).toBe("BigResume.pdf is over 512 KB; not attached.");
    } finally {
      globalThis.requestAnimationFrame = origRaf;
      globalThis.cancelAnimationFrame = origCancelRaf;
    }
  });
});

describe("picker.html static checks", () => {
  const html = readFileSync(join(import.meta.dir, "../static/picker.html"), "utf8");

  test("loads picker.js without external scripts or inline event handlers", () => {
    expect(html).toContain('<script src="picker.js"></script>');
    expect(html).not.toMatch(/https?:\/\/cdn\./i);
    expect(html).not.toMatch(/\son(click|change|load|error)=/i);
  });

  test("mounts one permanent .sr-only live announcer and omits live roles on hidden-toggled banners", () => {
    expect(html).toMatch(/\.sr-only\s*\{[^}]*\bposition\s*:\s*absolute\s*;/);
    const announcerMatch = html.match(/<[^>]+id="live-announcer"[^>]*>/);
    expect(announcerMatch).not.toBeNull();
    const announcer = announcerMatch![0];
    expect(announcer).toContain('class="sr-only"');
    expect(announcer).toContain('role="status"');
    expect(announcer).toContain('aria-live="polite"');
    expect(announcer).toContain('aria-atomic="true"');
    expect(announcer).not.toMatch(/\bhidden\b/);

    for (const id of ["resume-banner", "import-banner"]) {
      const m = html.match(new RegExp(`<[^>]+\\bid="${id}"[^>]*>`));
      expect(m, `missing #${id}`).not.toBeNull();
      expect(m![0]).not.toContain('role="status"');
      expect(m![0]).not.toContain("aria-live=");
    }
  });

  test("includes @vani-tokens markers and stays synced with extension/src/tokens.ts", () => {
    expect(html).toContain(TOKEN_START);
    expect(html).toContain(TOKEN_END);
    expect(injectHtmlTokens(html, "picker.html")).toBe(html);
  });

  test("uses only canonical tokens defined in LIGHT_TOKENS with no bespoke variable references", () => {
    const declared = new Set(Object.keys(LIGHT_TOKENS));
    const used = [...html.matchAll(/var\((--[a-z0-9-]+)/g)].map(m => m[1]!);
    expect(used.length).toBeGreaterThan(20);
    expect(used.filter(n => !declared.has(n))).toEqual([]);
    expect(html).not.toContain("--danger-hover");
    expect(html).not.toContain("--surface-low");
    expect(html).not.toContain("--border-subtle");
  });

  test("separates dropzone hover from drag-over, disables transitions under reduced motion, and avoids window.confirm", () => {
    const pickerTs = readFileSync(join(import.meta.dir, "../src/picker.ts"), "utf8");
    expect(html).not.toMatch(/\.dropzone:hover,\s*\.dropzone\.drag-over/);
    expect(html).toMatch(/\.dropzone:hover:not\(\.is-disabled\)\s*\{[^}]*border-color:\s*var\(--border-control-hover\)/);
    expect(html).toMatch(/\.dropzone\.drag-over\s*\{[^}]*border-color:\s*var\(--accent\)[^}]*background:\s*var\(--ok-bg\)/);
    expect(html).toMatch(/@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{[\s\S]*\.dropzone,\s*button\s*\{[^}]*transition:\s*none;/);
    expect(pickerTs).not.toContain("window.confirm");
  });
});

function answer(key: string, value: string): Answer {
  return { key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 1, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function bankWith(entries: Answer[]): Bank {
  const b = emptyBank();
  for (const a of entries) b.answers[a.key] = a;
  return b;
}