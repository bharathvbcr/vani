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
  const popup = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf8");

  test("opening a draft shows the full panel, and minimizing does not abort it", () => {
    const start = between(content, "async function startDraft(", "async function draftJob(");
    expect(start).toContain("expandPanel()");
    expect(between(content, "function expandPanel(", "function ensurePanel(")).toContain("setMinimized(false)");
    const minAt = content.indexOf("onMinimize:");
    const min = content.slice(minAt, content.indexOf("onClose:", minAt));
    expect(min).toContain("savedMin = m");
    expect(min).not.toContain("draftEpoch");
    expect(min).not.toContain("dismissPanel");
  });

  test("a tailored insert and a one-field save rescan, and the header Save stays page-wide", () => {
    const save = between(content, "async function saveOne(", "function beginDraft(");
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

    const handler = between(content, "insertTailored:", "resumeNoted:");
    const ok = handler.lastIndexOf("return { ok: true }");
    expect(handler.lastIndexOf("void scheduleScan()")).toBeGreaterThan(handler.indexOf("insertDraft"));
    expect(handler.lastIndexOf("void scheduleScan()")).toBeLessThan(ok);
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

  test("Insert draft hoists its replace confirmation flag outside the click listener", () => {
    const block = between(content, 'const use = btn("f", "Insert draft");', "row.append(use);");
    const listenerAt = block.indexOf('use.addEventListener("click"');
    const declAt = block.indexOf("let replace = false;");
    expect(declAt).toBeGreaterThan(0);
    expect(listenerAt).toBeGreaterThan(declAt);
    const inside = block.slice(listenerAt);
    expect(inside).not.toContain("let replace");
    expect(inside).toContain("insertDraft(ref, note.draft, { overwrite: replace })");
    expect(inside).toContain("replace = true;");
  });

  test("async panel actions share a reference-counted busy helper and ensurePanel syncs it", () => {
    const helper = between(content, "let panelBusyCount = 0;", "/** The dock position");
    expect(helper).toContain("async function withPanelBusy");
    expect(helper).toContain("panelBusyCount++");
    expect(helper).toContain("panelH?.setBusy(true)");
    expect(helper).toContain("finally");
    expect(helper).toContain("if (panelBusyCount === 0) panelH?.setBusy(false)");

    const ensure = between(content, "function ensurePanel(", "/** The cards that hold");
    expect(ensure).toContain("h.setBusy(panelBusyCount > 0)");

    const captureFn = between(content, "async function capture(", "// The last scan's");
    expect(captureFn).toContain("withPanelBusy(");

    const fillFn = between(content, "async function fill(", "/** This frame's own result");
    expect(fillFn).toContain("withPanelBusy(");

    const undoFn = between(content, "async function undoLastFill(", "// --- floating panel");
    expect(undoFn).toContain("withPanelBusy(");

    const suggestFn = between(content, "async function suggestAll(", "async function fillChoice(");
    expect(suggestFn).toContain("withPanelBusy(");
    expect(suggestFn).not.toContain(".disabled =");

    const reviewFn = between(content, "async function reviewAll(", "function closeReview(");
    expect(reviewFn).toContain("withPanelBusy(");
    expect(reviewFn).not.toContain(".disabled =");
  });
});
