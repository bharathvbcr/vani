// Where a field sits in Workday's repeatable sections (entries.ts presses their Add and Delete; extract.ts numbers what is
// inside them). Markers, read live from Safari 2026-12-04 (extension/README.md "Workday repeatable sections"):
//   a section = [role=group][aria-labelledby="<Name>-section"], the label element's id being that value;
//   an entry  = a [role=group][aria-labelledby="<Name>-<n>-panel"] inside it, its heading the element with that id.
// Delegates to workdayAdapter in sectionadapters.ts so existing imports stay compatible.
import {
  type SectionEntry,
  WD_GROUP,
  byId,
  wdEntriesOf,
  wdSectionGroupOf,
  wdSectionIdOf,
  workdayAdapter,
} from "./sectionadapters";

export type WdEntry = SectionEntry;
export const GROUP = WD_GROUP;
export const sectionIdOf = wdSectionIdOf;
export const sectionGroupOf = wdSectionGroupOf;
export { byId };
export const entriesOf = wdEntriesOf;

export interface WdPanel {
  /** The entry's group. */
  entry: Element;
  /** The section group it is in. */
  section: Element;
  /** The entry's 1-based position among its section's entries, in document order. */
  ordinal: number;
}

/**
 * The entry an element is in and its position in its section, or null when it is in none. The section is found from the
 * element upward, so the answer is the same whether a scan started at the page or at one entry. `cache` holds the entries of
 * the sections already listed: one scan asks about every field.
 */
export function panelOf(el: Element | null, cache: Map<Element, WdEntry[]> = new Map()): WdPanel | null {
  const p = workdayAdapter.panelOf(el, cache);
  return p ? { entry: p.entry, section: p.section, ordinal: p.ordinal } : null;
}
