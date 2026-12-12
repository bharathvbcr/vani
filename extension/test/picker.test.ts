import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { buildPickerPath, formatJobContext, initPicker, parsePickerParams } from "../src/picker";
import { MAX_RESUME_BYTES } from "../src/resume";
import { MAX_BANK_BYTES, exportBank } from "../src/bank";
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
  classList: { add(c: string): void; remove(c: string): void };
  addEventListener(type: string, fn: (e: unknown) => void): void;
};

function makeFakeDoc() {
  const map = new Map<string, FakeEl>();
  const get = (id: string): FakeEl => {
    let el = map.get(id);
    if (!el) {
      el = {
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
        classList: { add() {}, remove() {} },
        addEventListener() {},
      };
      map.set(id, el);
    }
    return el;
  };
  const doc = {
    title: "",
    getElementById: get,
  } as unknown as Document;
  return { doc, get };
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

  test("source-tab drift never mutates shownKey automatically, shows drift banner, and rebinds atomically only on click", async () => {
    const JOB_B = "https://boards.greenhouse.io/acme/jobs/99999";
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    const replaced: string[] = [];
    let drifted = true;

    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}&tabId=11&title=Staff+Engineer`,
      send: async msg => {
        sent.push(msg);
        if (msg.type === "resumeInfo") {
          // Even if a buggy response tried to echo another key, picker must stay pinned to validJobKey.
          if (msg.url === JOB_URL) {
            return { found: true, name: "JobA_Resume.pdf", bytes: PDF_BYTES.length, pickedAt: "2026-12-09T00:00:00Z", key: JOB_B } as never;
          }
          return { found: false } as never;
        }
        if (msg.type === "resumeSessionStatus") {
          return (drifted
            ? { drifted: true, tabClosed: false, currentUrl: JOB_B, currentKey: JOB_B, currentTitle: "Principal Engineer" }
            : { drifted: false, tabClosed: false, currentUrl: JOB_B, currentKey: JOB_B, currentTitle: "Principal Engineer" }) as never;
        }
        return { ok: true } as never;
      },
      confirmFn: () => true,
      closeTab: () => {},
      replaceUrl: path => { replaced.push(path); },
    });

    // resumeInfo is queried strictly by pinned url (never tabId)
    expect(sent.filter(m => m.type === "resumeInfo")).toEqual([{ type: "resumeInfo", url: JOB_URL }]);
    // Header pill stays pinned to Job A
    expect(get("context-value").textContent).toBe("boards.greenhouse.io · Staff Engineer");
    // Drift banner and switch button are visible
    expect(get("resume-banner").hidden).toBe(false);
    expect(get("resume-banner").dataset.tone).toBe("info");
    expect(get("resume-banner-text").textContent).toContain("Principal Engineer");
    expect(get("resume-banner-action").hidden).toBe(false);
    expect(get("resume-banner-action").textContent).toBe("Switch to new job");

    // Uploading while drifted STILL saves under pinned Job A, never Job B
    await ctrl.handleResumeFile({
      name: "Still_JobA.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    const putsBeforeSwitch = sent.filter(m => m.type === "resumePut");
    expect(putsBeforeSwitch.length).toBe(1);
    expect((putsBeforeSwitch[0] as { url: string }).url).toBe(JOB_URL);

    // Refresh again so drift banner is shown, then click Switch to new job
    await ctrl.refreshResume();
    expect(get("resume-banner-action").hidden).toBe(false);
    drifted = false;
    get("resume-banner-action").onclick!();
    await new Promise(r => setTimeout(r, 0));

    // Header pill and URL atomically rebind to Job B
    expect(get("context-value").textContent).toBe("boards.greenhouse.io · Principal Engineer");
    expect(replaced.at(-1)).toContain(encodeURIComponent(JOB_B));
    expect(get("resume-banner-action").hidden).toBe(true);

    // Subsequent upload now targets Job B
    await ctrl.handleResumeFile({
      name: "Now_JobB.pdf",
      size: PDF_BYTES.length,
      arrayBuffer: async () => PDF_BYTES.buffer,
    });
    const putsAfterSwitch = sent.filter(m => m.type === "resumePut");
    expect(putsAfterSwitch.length).toBe(2);
    expect((putsAfterSwitch[1] as { url: string }).url).toBe(JOB_B);
  });
});

describe("picker.ts import mode", () => {
  test("confirms replacement, sends replaceBank, and reports imported answer count", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    let allowConfirm = false;
    const asked: string[] = [];
    const bankJson = exportBank(bankWith([answer("city", "Testville"), answer("passport number", "X9999999")]));

    const ctrl = await initPicker({
      doc,
      search: "?mode=import",
      send: async msg => {
        sent.push(msg);
        return { ok: true, answers: 14, droppedSecret: 1 } as never;
      },
      confirmFn: msg => { asked.push(msg); return allowConfirm; },
      closeTab: () => {},
    });

    expect(ctrl.getMode()).toBe("import");
    expect(get("mode-resume").hidden).toBe(true);
    expect(get("mode-import").hidden).toBe(false);
    expect(get("mode-switcher").hidden).toBe(true); // no job URL bound

    // Declined confirmation sends nothing; the question names the file and the counts, never a value
    await ctrl.handleImportFile({ name: "backup.json", size: bankJson.length, text: async () => bankJson });
    expect(sent).toEqual([]);
    expect(asked[0]).toContain("backup.json");
    expect(asked[0]).toContain("1 answer)");
    expect(asked[0]).toContain("1 secret-looking entry will be dropped");
    expect(asked[0]).not.toContain("X9999999");

    // Accepted confirmation sends replaceBank and reports count
    allowConfirm = true;
    await ctrl.handleImportFile({ name: "backup.json", size: bankJson.length, text: async () => bankJson });
    expect(sent).toEqual([{ type: "replaceBank", json: bankJson }]);
    expect(get("import-banner").dataset.tone).toBe("ok");
    expect(get("import-banner-text").textContent).toBe("Imported 14 answers; 1 sensitive entries dropped.");
  });

  test("a malformed, wrong-version or oversized file is refused before any confirmation or send", async () => {
    const { doc, get } = makeFakeDoc();
    const sent: ExtensionToBackground[] = [];
    let asked = 0;
    const ctrl = await initPicker({
      doc,
      search: "?mode=import",
      send: async msg => { sent.push(msg); return { ok: true } as never; },
      confirmFn: () => { asked++; return true; },
      closeTab: () => {},
    });

    for (const text of ["{not-json", '{"answers":{}}', "", "null", '{"version":1,"answers":[]}']) {
      await ctrl.handleImportFile({ name: "bad.json", size: text.length, text: async () => text });
      expect(get("import-banner").dataset.tone).toBe("error");
      expect(get("import-banner-text").textContent).toContain("Import refused:");
    }

    let readCalled = false;
    await ctrl.handleImportFile({ name: "huge.json", size: MAX_BANK_BYTES + 1, text: async () => { readCalled = true; return "{}"; } });
    expect(readCalled).toBe(false);
    expect(get("import-banner-text").textContent).toContain("larger than");

    expect(asked).toBe(0);
    expect(sent).toEqual([]);
  });

  test("mode switcher toggles between resume and import when a job URL is bound", async () => {
    const { doc, get } = makeFakeDoc();
    const replaced: string[] = [];
    const ctrl = await initPicker({
      doc,
      search: `?mode=resume&url=${encodeURIComponent(JOB_URL)}`,
      send: async () => ({ found: false }) as never,
      confirmFn: () => true,
      closeTab: () => {},
      replaceUrl: path => { replaced.push(path); },
    });

    expect(ctrl.getMode()).toBe("resume");
    get("mode-switch-btn").onclick!();
    expect(ctrl.getMode()).toBe("import");
    expect(get("mode-import").hidden).toBe(false);
    expect(get("mode-switcher").hidden).toBe(false);
    expect(replaced[0]).toContain("mode=import");
  });
});

describe("picker.html static checks", () => {
  const html = readFileSync(join(import.meta.dir, "../static/picker.html"), "utf8");

  test("loads picker.js without external scripts or inline event handlers", () => {
    expect(html).toContain('<script src="picker.js"></script>');
    expect(html).not.toMatch(/https?:\/\/cdn\./i);
    expect(html).not.toMatch(/\son(click|change|load|error)=/i);
  });

  test("uses status live regions for upload and import banners", () => {
    expect(html).toContain('id="resume-banner" class="banner" role="status" aria-live="polite"');
    expect(html).toContain('id="import-banner" class="banner" role="status" aria-live="polite"');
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
