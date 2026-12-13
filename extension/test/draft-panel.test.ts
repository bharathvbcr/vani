import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  const b = src.indexOf(end, a + start.length);
  if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
  return src.slice(a, b);
}

describe("the draft panel stays in step with the page", () => {
  const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");
  const drafting = readFileSync(join(import.meta.dir, "../src/packs/drafting.ts"), "utf8");
  const popup = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");

  test("opening a draft shows the full panel, and minimizing does not abort it", () => {
    const start = between(drafting, "async function startDraft(", "async function suggestAll(");
    expect(start).toContain("c.expandPanel()");
    expect(between(content, "function expandPanel(", "function ensurePanel(")).toContain("setMinimized(false)");
    const minAt = content.indexOf("onMinimize:");
    const min = content.slice(minAt, content.indexOf("onClose:", minAt));
    expect(min).toContain("savedMin = m");
    expect(min).not.toContain("draftEpoch");
    expect(min).not.toContain("dismissPanel");
  });

  test("a tailored insert and a one-field save rescan, and the header Save stays page-wide", () => {
    const save = between(content, "async function saveOne(", "function renderBankUnreadable(");
    expect(save.indexOf("tracker.noteSent")).toBeGreaterThan(0);
    expect(save.indexOf("tracker.noteSent")).toBeLessThan(save.indexOf("void scheduleScan()"));
    expect(save).not.toContain("tracker.flush");
    const header = content.slice(content.indexOf("onSave:"), content.indexOf("onClear:"));
    expect(header).toContain('capture("saved")');
    expect(header).not.toContain("saveOne");

    // The tailor button used to insert an invented biography. It now holds an
    // empty field, and inserts only a saved answer or a grounded draft.
    const tailorAt = content.indexOf("openAnswerFill(");
    const tailor = content.slice(tailorAt, content.indexOf("row.append(tb)", tailorAt));
    const held = tailor.indexOf("toast(");
    const inserted = tailor.indexOf("insertDraft");
    const rescanned = tailor.indexOf("void scheduleScan()");
    expect(tailor).toContain("Why blank");
    expect(tailor).not.toContain("generateTailoredDraft");
    expect(tailor).not.toContain("requestSubmit");
    expect(tailor).not.toContain(".submit(");
    expect(held).toBeGreaterThan(0);
    expect(inserted).toBeGreaterThan(held);
    expect(rescanned).toBeGreaterThan(inserted);

    const handler = between(drafting, "function insertTailored(", "const cap: DraftingCapability = {");
    const ok = handler.lastIndexOf("return { ok: true }");
    expect(handler.lastIndexOf("c.scheduleScan()")).toBeGreaterThan(handler.indexOf("insertDraft"));
    expect(handler.lastIndexOf("c.scheduleScan()")).toBeLessThan(ok);
  });

  test("the popup explains a blank open answer and does not insert one", () => {
    // The popup tailor button used to send insertTailored with invented prose.
    const block = between(popup, "Why blank", "if (q.note !== UNDRAFTED_NOTE)");
    expect(block).toContain("openAnswerFill(");
    expect(block).toContain("toast(");
    expect(block).not.toContain("insertTailored");
    expect(block).not.toContain("generateTailoredDraft");
    expect(popup).not.toContain('type: "insertTailored"');
  });
});
