// Reusable job-board attribution helpers for the browser extension.
// Never duplicates board notice strings (diceNote, adzunaNote); every note comes
// from Go's posting.SourceOf contract carried on JobRow.source_note.

import type { RelevanceResult } from "./relevance";

export type AttributionCarrier = Pick<RelevanceResult, "vani">;

/** Trimmed board attribution note (posting.SourceOf, carried on JobRow.source_note) of a reading backed by a Vani row, if any. */
export function sourceNoteOf(rel?: AttributionCarrier | null): string | undefined {
  const raw = rel?.vani?.source_note;
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

/**
 * Distinct non-empty board attribution notes across a list of readings, in first-seen order.
 * Matches the deduplicated footer pattern in internal/digest/digest.go (posting.SourceNotes).
 */
export function deduplicatedSourceNotes(items: ReadonlyArray<AttributionCarrier | null | undefined>): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const item of items) {
    const note = sourceNoteOf(item);
    if (!note || seen.has(note)) continue;
    seen.add(note);
    out.push(note);
  }
  return out;
}

/** Creates a visible, accessible DOM element displaying a single job-board attribution note. */
export function renderSourceAttributionElement(doc: Document, note: string, className = "source-note"): HTMLElement {
  const el = doc.createElement("p");
  el.className = className;
  el.setAttribute("role", "note");
  el.textContent = note;
  return el;
}

/**
 * Creates a clean deduplicated footer element for list views (e.g. popup scraper list).
 * Returns null when there are no active board notices to show.
 */
export function renderSourceAttributionFooter(
  doc: Document,
  notes: readonly string[],
  className = "source-attribution-footer",
): HTMLElement | null {
  if (notes.length === 0) return null;
  const footer = doc.createElement("div");
  footer.className = className;
  footer.setAttribute("role", "note");
  footer.setAttribute("aria-label", "Job board notices");
  for (const note of notes) {
    const p = doc.createElement("p");
    p.className = "source-attribution-line";
    p.textContent = note;
    footer.append(p);
  }
  return footer;
}
