import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

function between(src: string, start: string, end: string): string {
  const a = src.indexOf(start);
  const b = src.indexOf(end, a + start.length);
  if (a < 0 || b < 0) throw new Error(`missing slice ${start} .. ${end}`);
  return src.slice(a, b);
}

describe("the keyed panel cards keep what the rebuilt cards had", () => {
  const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");

  test("a missed-field row clips its page text, as pageui's section did", () => {
    // The page names the field: untrusted and unbounded. section() wrote it through make(), which clips to MAX_TEXT;
    // the reconciled row writes textContent itself, so it must clip.
    const missed = between(content, "function renderMissed(", "function clearMissed(");
    expect(missed).toContain("text: clip(m.description)");
    expect(missed).not.toContain("text: m.description");
  });

  test("the fit card keeps the board's attribution note, patched in place and dropped when the reading has none", () => {
    const rel = between(content, "function showRelevance(", "let scanRetries");
    expect(rel).toContain("sourceNoteOf(rel)");
    expect(rel).toContain("renderSourceAttributionElement(document, sourceNote, \"why\")");
    expect(rel).toContain("noteEl?.remove()");
    expect(rel).toContain("patchText(noteEl, sourceNote)");
    expect(rel).not.toContain("replaceChildren");
  });
});
