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

  test("the missed-field card stays bounded and says how many more there are, as pageui's section did", () => {
    // section() (removed with #545's port: no production caller left) showed at most its limit of rows and a
    // "+N more" row counted from the full total, so a short list was never taken for the whole one.
    const missed = between(content, "function renderMissed(", "function clearMissed(");
    expect(missed).toContain("audit.missed.slice(0, 10)");
    expect(missed).toContain("if (audit.missedCount > 10)");
    expect(missed).toContain("`+${audit.missedCount - 10} more`");
  });

  test("the fit card keeps the board's attribution note, patched in place and dropped when the reading has none", () => {
    const rel = between(content, "function showRelevance(", "let scanRetries");
    expect(rel).toContain("sourceNoteOf(rel)");
    expect(rel).toContain("renderSourceAttributionElement(document, sourceNote, \"why\")");
    expect(rel).toContain("noteEl?.remove()");
    expect(rel).toContain("patchText(noteEl, sourceNote)");
    expect(rel).not.toContain("replaceChildren");
  });

  // A card's badge is created by badge() as "badge badge-<tone>"; the update path used to rewrite it to "badge <tone>",
  // a class no stylesheet rule matches, so the missed-field count and fit score lost their tone on the first render.
  test("updating a card keeps the badge's tone class in badge()'s own format", () => {
    const sum = between(content, "function patchCardSummary(", "function renderMissed(");
    expect(sum).toContain('patchAttr(b, "class", badgeClass(tone))');
    expect(sum).not.toContain('"badge " + tone');
  });
});
