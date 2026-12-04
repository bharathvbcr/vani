// Where a field sits in Workday's repeatable sections (entries.ts presses their Add and Delete; extract.ts numbers what is
// inside them). Markers, read live from Safari 2026-12-04 (extension/README.md "Workday repeatable sections"):
//   a section = [role=group][aria-labelledby="<Name>-section"], the label element's id being that value;
//   an entry  = a [role=group][aria-labelledby="<Name>-<n>-panel"] inside it, its heading the element with that id.
// A leaf module (no imports): entries.ts imports fill.ts, which imports extract.ts, so the lookup both need lives here. It
// reads through parentElement, matches, getAttribute and querySelectorAll alone, so a test's fake DOM runs it too.

export interface WdEntry {
  el: HTMLElement;
  /** The number in the panel's id: a counter of the page's own, which is not the entry's position (see entriesOf). */
  n: number;
  /** The id of its heading (aria-labelledby, "<Section>-<n>-panel"): what finds it again after the page re-renders. */
  id: string;
}

export const GROUP = "[role=group][aria-labelledby]";

/** The heading id of a section group ("<Name>-section"), or "" when this group is not one. */
export const sectionIdOf = (g: Element): string => {
  const id = g.getAttribute("aria-labelledby") ?? "";
  return id.endsWith("-section") ? id : "";
};

/** The section group an element is inside (the nearest one, the element itself included), or null. */
export function sectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) if (n.matches(GROUP) && sectionIdOf(n)) return n;
  return null;
}

/** The element with this id inside `scope`, or null (an id is looked up in the scope, never in the whole page). */
export function byId(scope: Element, id: string): HTMLElement | null {
  for (const e of Array.from(scope.querySelectorAll<HTMLElement>("[id]"))) if (e.getAttribute("id") === id) return e;
  return null;
}

/** A section's entries in document order. Their position in this list is the entry number a saved answer is keyed by. */
export function entriesOf(sec: Element): WdEntry[] {
  const out: WdEntry[] = [];
  for (const g of Array.from(sec.querySelectorAll<HTMLElement>(GROUP))) {
    const m = /-(\d+)-panel$/.exec(g.getAttribute("aria-labelledby") ?? "");
    if (m && sectionGroupOf(g) === sec) out.push({ el: g, n: Number(m[1]), id: g.getAttribute("aria-labelledby") ?? "" });
  }
  return out;
}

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
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (!n.matches(GROUP) || !/-\d+-panel$/.test(n.getAttribute("aria-labelledby") ?? "")) continue;
    const section = sectionGroupOf(n.parentElement);
    if (!section) return null;
    let list = cache.get(section);
    if (!list) cache.set(section, list = entriesOf(section));
    const i = list.findIndex(e => e.el === n);
    return i < 0 ? null : { entry: n, section, ordinal: i + 1 };
  }
  return null;
}
