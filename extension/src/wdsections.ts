// Workday repeating-section helpers, backed by workdayAdapter in sectionadapters.ts.
// Kept as a compatibility facade so existing callers of wdsections.ts keep working unchanged.
import {
  GROUP,
  type SectionEntry,
  type SectionPanel,
  byId,
  sectionGroupOf,
  sectionIdOf,
  workdayAdapter,
} from "./sectionadapters";

export type WdEntry = SectionEntry;
export type WdPanel = SectionPanel;
export { GROUP, byId, sectionGroupOf, sectionIdOf };

export const entriesOf = (sec: Element): WdEntry[] => workdayAdapter.entriesOf(sec);

export const panelOf = (el: Element | null, cache: Map<Element, WdEntry[]> = new Map()): WdPanel | null =>
  workdayAdapter.panelOf(el, cache);
