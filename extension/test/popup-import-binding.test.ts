// MV3 CSP drops inline handlers. Import and resume picking open the dedicated extension tab
// (picker.html) via chrome.tabs.create instead of opening native file inputs inside the popup.
// These checks read the files on disk — no browser.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
const pickerHtml = readFileSync(join(import.meta.dir, "../static/picker.html"), "utf8");
const ts = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");
const pickerTs = readFileSync(join(import.meta.dir, "../src/picker.ts"), "utf8");

const INLINE = /onclick|onload|onerror|javascript:/i;

/** Case-insensitive hits. A case-sensitive `includes("onclick")` misses ONCLICK. */
function inlineHits(markup: string): string[] {
  return [...markup.matchAll(/onclick|onload|onerror|javascript:/gi)].map(m => m[0]);
}

function startTag(markup: string, id: string): string | null {
  const m = markup.match(new RegExp(`<(button|input)\\b[^>]*\\bid="${id}"[^>]*>`, "i"));
  return m ? m[0] : null;
}

/** The label element that contains `id`, if any. Labels in this popup are not nested. */
function wrappingLabel(markup: string, id: string): string | null {
  for (const m of markup.matchAll(/<label\b[^>]*>[\s\S]*?<\/label>/gi)) {
    if (m[0].includes(`id="${id}"`)) return m[0];
  }
  return null;
}

describe("import picker binding", () => {
  test("popup.html and picker.html have no onclick, onload, onerror, or javascript: (any case)", () => {
    expect(inlineHits(html)).toEqual([]);
    expect(INLINE.test(html)).toBe(false);
    expect(inlineHits(pickerHtml)).toEqual([]);
    expect(INLINE.test(pickerHtml)).toBe(false);
  });

  test("an uppercase ONCLICK fixture fails the case-insensitive check; the real files pass", () => {
    const hostile = [
      '<button type="button" id="import-btn" ONCLICK="document.getElementById(\'import\').click()">Import</button>',
      '<body ONLOAD="steal()">',
      '<img ONERROR="steal()" src="x">',
      '<a href="JAVASCRIPT:alert(1)">x</a>',
    ].join("\n");
    // The pre-existing scan is case-sensitive and would miss every one of these.
    expect(hostile.includes("onclick")).toBe(false);
    expect(hostile.includes("onload")).toBe(false);
    expect(hostile.includes("onerror")).toBe(false);
    expect(hostile.includes("javascript:")).toBe(false);
    expect(inlineHits(hostile).map(s => s.toLowerCase())).toEqual([
      "onclick",
      "onload",
      "onerror",
      "javascript:",
    ]);
    expect(inlineHits(html)).toEqual([]);
    expect(inlineHits(pickerHtml)).toEqual([]);
  });

  test("#import-btn is a standalone type=button (not inside a label) that opens picker.html in import mode", () => {
    const btn = startTag(html, "import-btn");
    expect(btn).not.toBeNull();
    expect(btn).toMatch(/^<button\b/i);
    expect(btn).toMatch(/\btype="button"/);
    expect(wrappingLabel(html, "import-btn")).toBeNull();
    expect(startTag(html, "import")).toBeNull();
    expect(html.match(/\bid="import-btn"/g)).toEqual(['id="import-btn"']);

    expect(ts.split('$("#import-btn").onclick').length - 1).toBe(1);
    const start = ts.indexOf('$("#import-btn").onclick');
    const body = ts.slice(start, ts.indexOf("buildBasics();", start));
    expect(body).toContain("chrome.tabs.create");
    expect(body).toContain('mode: "import"');
  });

  test("picker.html holds the JSON file input and picker.ts clears input.value before replaceBank", () => {
    const input = startTag(pickerHtml, "import-file");
    expect(input).not.toBeNull();
    expect(input).toMatch(/^<input\b/i);
    expect(input).toMatch(/\btype="file"/);
    expect(input).toMatch(/\baccept="application\/json,\.json"/);

    const start = pickerTs.indexOf("importInput.onchange = async () => {");
    expect(start).toBeGreaterThan(-1);
    const handler = pickerTs.slice(start, pickerTs.indexOf("// Drag-and-drop", start));
    const clearAt = handler.indexOf('importInput.value = ""');
    expect(clearAt).toBeGreaterThan(handler.indexOf("importInput.files"));
    expect(clearAt).toBeLessThan(handler.indexOf("if (!file)"));
    expect(pickerTs).toContain("replaceBank");
  });

  test("#export onclick stays assigned and independent of #import-btn", () => {
    const exportAt = ts.indexOf('$("#export").onclick = async () => {');
    expect(exportAt).toBeGreaterThan(-1);
    expect(ts.indexOf('$("#export").onclick', exportAt + 1)).toBe(-1);
    const exportBody = ts.slice(exportAt, ts.indexOf('$("#import-btn").onclick', exportAt));
    expect(exportBody).toContain("exportBank(current)");
    expect(exportBody).not.toContain("picker.html");
  });
});
