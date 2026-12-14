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
    const tailorEnd = content.indexOf('if (classify(ref.info) !== "secret")', tailorAt);
    expect(tailorAt).toBeGreaterThan(-1);
    expect(tailorEnd).toBeGreaterThan(tailorAt);
    const tailor = content.slice(tailorAt, tailorEnd);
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

  test("Insert draft hoists its replace confirmation state outside the click listener", () => {
    // Confirmation state must outlive a single click (and bind to field, live value, and replacement across rescans).
    const block = between(content, 'key: "suggest-draft",', "if (lastBank && !ref.manual)");
    expect(content.indexOf("const pendingReplace = new WeakMap")).toBeGreaterThan(-1);
    expect(content.indexOf("const pendingReplace = new WeakMap")).toBeLessThan(content.indexOf('key: "suggest-draft",'));
    expect(block).toContain("sameReplace(useBtn, el0, liveVal, note.draft)");
    expect(block).toContain("insertDraft(ref, note.draft, { overwrite: replace })");
    expect(block).toContain("pendingReplace.set(useBtn,");
  });

  // currentText folds whitespace, so an edit that only changed a line break to a space compared equal and the next
  // click overwrote the edited text without asking again. The confirmation compares the field's raw text.
  test("replace confirmation binds to the field's raw text, at render and at click, in both insert actions", () => {
    const row = between(content, 'if (r.kind === "unknown") {', 'key: "suggest-draft",');
    expect(row).toContain("const heldRaw = rawText(ref)");
    const draft = between(content, 'key: "suggest-draft",', "if (lastBank && !ref.manual)");
    expect(draft).toContain("fieldVal: heldRaw");
    expect(draft).toContain("const liveVal = rawText(ref)");
    expect(draft).not.toContain("currentText(");
    const tailor = between(content, 'key: "tailor",', "patchText(tb, baseText)");
    expect(tailor).toContain("fieldVal: heldRaw");
    expect(tailor).toContain("const liveVal = rawText(ref)");
    expect(tailor).not.toContain("currentText(");
  });
});
