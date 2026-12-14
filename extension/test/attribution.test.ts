import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  deduplicatedSourceNotes,
  renderSourceAttributionElement,
  renderSourceAttributionFooter,
  sourceNoteOf,
} from "../src/attribution";
import { applyVaniRow, parseJobRow } from "../src/jobrow";
import { DEFAULT_PROFILE, evaluateRelevance } from "../src/relevance";
import { createFakePage } from "./fakepage";

const REPO_ROOT = join(import.meta.dir, "../..");
const golden = JSON.parse(readFileSync(join(REPO_ROOT, "internal/jobview/testdata/rows.golden.json"), "utf8")) as {
  rows: Array<Record<string, unknown>>;
};

const estimate = () =>
  evaluateRelevance({ title: "Backend Engineer", description: "Go and Rust services", location: "Remote" }, DEFAULT_PROFILE);

describe("reusable attribution helper", () => {
  test("applyVaniRow preserves Dice source_note from Go golden contract", () => {
    const diceRaw = golden.rows.find((r) => String(r.key).startsWith("dc:"));
    expect(diceRaw).toBeDefined();
    const parsed = parseJobRow(diceRaw);
    if (!parsed.ok) throw new Error(parsed.error);

    const rel = applyVaniRow(estimate(), parsed.row);
    expect(rel.fitLabel).toContain("· via Dice");
    expect(rel.sourceNote).toBe(parsed.row.source_note);
    expect(sourceNoteOf(rel)).toBe(parsed.row.source_note);
    expect(sourceNoteOf(rel)).toContain("AI");
  });

  test("applyVaniRow preserves Adzuna source_note and omits note for employer boards", () => {
    const base = golden.rows[0]!;
    const adzunaParsed = parseJobRow({
      ...base,
      key: "ad:board:123",
      source: "Adzuna",
      source_note: "Jobs by Adzuna (the Adzuna API, adzuna.com).",
    });
    const employerParsed = parseJobRow(base);
    if (!adzunaParsed.ok || !employerParsed.ok) throw new Error("failed to parse rows");

    const adzunaRel = applyVaniRow(estimate(), adzunaParsed.row);
    expect(adzunaRel.fitLabel).toContain("· via Adzuna");
    expect(sourceNoteOf(adzunaRel)).toBe("Jobs by Adzuna (the Adzuna API, adzuna.com).");

    const employerRel = applyVaniRow(estimate(), employerParsed.row);
    expect(sourceNoteOf(employerRel)).toBeUndefined();
  });

  test("deduplicatedSourceNotes deduplicates repeated Dice and Adzuna notices in first-seen order", () => {
    const diceRaw = golden.rows.find((r) => String(r.key).startsWith("dc:"));
    const diceParsed = parseJobRow(diceRaw);
    const adzunaParsed = parseJobRow({
      ...golden.rows[0]!,
      key: "ad:board:999",
      source: "Adzuna",
      source_note: "Jobs by Adzuna (the Adzuna API, adzuna.com).",
    });
    if (!diceParsed.ok || !adzunaParsed.ok) throw new Error("failed to parse rows");

    const diceRel = applyVaniRow(estimate(), diceParsed.row);
    const adzunaRel = applyVaniRow(estimate(), adzunaParsed.row);
    const notes = deduplicatedSourceNotes([estimate(), diceRel, diceRel, adzunaRel, adzunaRel, undefined]);
    expect(notes).toEqual([diceParsed.row.source_note!, "Jobs by Adzuna (the Adzuna API, adzuna.com)."]);
  });

  test("DOM helpers render accessible visible elements for single cards and deduplicated list footers", () => {
    const { doc } = createFakePage("https://example.com/jobs", [], null);
    const note = "Jobs by Adzuna (the Adzuna API, adzuna.com).";

    const el = renderSourceAttributionElement(doc as unknown as Document, note, "job-source-note");
    expect(el.className).toBe("job-source-note");
    expect(el.getAttribute("role")).toBe("note");
    expect(el.textContent).toBe(note);

    expect(renderSourceAttributionFooter(doc as unknown as Document, [])).toBeNull();
    const footer = renderSourceAttributionFooter(doc as unknown as Document, [note, "Dice AI notice"]);
    expect(footer).not.toBeNull();
    expect(footer!.getAttribute("role")).toBe("note");
    expect(footer!.getAttribute("aria-label")).toBe("Job board notices");
    const lines = ((footer as unknown as { kids: Array<{ textContent: string }> }).kids).map((c) => c.textContent);
    expect(lines).toEqual([note, "Dice AI notice"]);
  });

  test("client attribution and legal modules do not duplicate board notice or license strings", () => {
    const clientFiles = [
      join(REPO_ROOT, "extension/src/attribution.ts"),
      join(REPO_ROOT, "extension/src/legaldocs.ts"),
      join(REPO_ROOT, "macos/Sources/VaniApplyKit/SourceAttribution.swift"),
      join(REPO_ROOT, "macos/Sources/VaniApplyKit/LegalNoticesLoader.swift"),
    ];
    for (const file of clientFiles) {
      const src = readFileSync(file, "utf8");
      expect(src).not.toContain("Dice listings were retrieved through Dice's AI");
      expect(src).not.toContain("Jobs by Adzuna (the Adzuna API");
      expect(src).not.toContain("PolyForm Noncommercial License 1.0.0");
    }
  });
});
