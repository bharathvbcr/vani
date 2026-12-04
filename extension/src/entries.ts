// Workday's repeatable sections (Work Experience, Education, Websites, Languages, Certifications...): they open with no entry
// at all, so a saved entry has nowhere to go until the page's Add button is pressed. Markers (read live from Safari,
// 2026-12-04; see extension/README.md "Workday repeatable sections"):
//   a section  = [role=group][aria-labelledby$="-section"] holding button[data-automation-id=add-button];
//   an entry   = a [role=group][aria-labelledby$="-<n>-panel"] inside it, its heading the element with that id;
//   its delete = the button of that heading's row whose text is "Delete" (and no other button).
// Nothing here applies to any other page: a generic "Add another" is never pressed.
// Only a Fill the person started presses Add (runEntries takes the trigger and acts for "fill" alone); the step audit
// and every background path never reach it. This file reads the DOM and presses buttons through injected functions;
// content.ts wires it to the real page and fill.ts's pointer sequence.
import type { FieldRef } from "./extract";
import type { Trigger } from "./fillreportwire";
import { type PromptBudget, PROMPT_TIMING, waitFor } from "./fill";
import { normalizeLabel } from "./normalize";
import { entryAs, sectionOf } from "./sections";
import type { FieldInfo } from "./types";

/** The limits of the phase. An object so a test can shorten the waits. */
export const ENTRY_LIMITS = {
  /** Most entries Fill brings a section to (an existing entry counts). */
  perSection: 10,
  /** Most Add presses in one Fill, the probe included, over every section. */
  adds: 20,
  /** How long a pressed Add is waited on for its new entry and fields. */
  appearMs: 3000,
  /** How long a pressed Delete is waited on for its entry to go. Counted in the budget, past the cap. */
  goneMs: 1500,
  /**
   * What the phase may spend of one fill's prompt budget (fill.ts PROMPT_FILL_CAP_MS, 12 s): the entries phase and the
   * Workday prompts draw from the same one, so together they cannot pass it. A tab-wide Fill must answer in
   * frames.ts FRAME_REPLY_MS (20 s): 12 s of both + one overshoot each (goneMs here, a close wait there) + the
   * 5 s left for the other fields stay under it (asserted in test/workdayentries.test.ts).
   */
  capMs: 6000,
};

/** The most a page's heading is quoted back in a note. */
const MAX_NAME = 40;
const clean = (s: string | null | undefined, max: number): string => (s ?? "").replace(/\s+/g, " ").trim().slice(0, max);

export interface WdSection {
  el: HTMLElement;
  /** The id its heading carries (aria-labelledby), the key to find it again after the page re-renders. */
  id: string;
  name: string;
}

export interface WdEntry {
  el: HTMLElement;
  n: number;
}

const GROUP = "[role=group][aria-labelledby]";
const sectionIdOf = (g: Element): string => {
  const id = g.getAttribute("aria-labelledby") ?? "";
  return id.endsWith("-section") ? id : "";
};
/** The section group an element is inside (the nearest one), or null. */
function sectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) if (n.matches(GROUP) && sectionIdOf(n)) return n;
  return null;
}
function byId(scope: Element, id: string): HTMLElement | null {
  for (const e of Array.from(scope.querySelectorAll<HTMLElement>("[id]"))) if (e.getAttribute("id") === id) return e;
  return null;
}
const buttonText = (b: Element): string => (b.textContent ?? "").replace(/\s+/g, " ").trim().toLowerCase();

/** The add button of a section: its own (not a nested section's), and the page's data-automation-id. */
function addButton(sec: Element): HTMLButtonElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>("button"))) {
    if (b.getAttribute("data-automation-id") === "add-button" && sectionGroupOf(b) === sec) return b;
  }
  return null;
}

/** Every section of the page, in document order. */
export function findSections(root: ParentNode): WdSection[] {
  const out: WdSection[] = [];
  const seen = new Set<string>();
  for (const g of Array.from(root.querySelectorAll<HTMLElement>(GROUP))) {
    const id = sectionIdOf(g);
    if (!id || seen.has(id) || sectionGroupOf(g) !== g || !addButton(g)) continue;
    seen.add(id);
    out.push({ el: g, id, name: clean(byId(g, id)?.textContent, MAX_NAME) });
  }
  return out;
}

/** The section with this heading id now on the page, or null (the page may have re-rendered it). */
function refind(root: ParentNode, id: string): WdSection | null {
  return findSections(root).find(s => s.id === id) ?? null;
}

/** A section's entries in document order. */
export function entriesOf(sec: Element): WdEntry[] {
  const out: WdEntry[] = [];
  for (const g of Array.from(sec.querySelectorAll<HTMLElement>(GROUP))) {
    const m = /-(\d+)-panel$/.exec(g.getAttribute("aria-labelledby") ?? "");
    if (m && sectionGroupOf(g) === sec) out.push({ el: g, n: Number(m[1]) });
  }
  return out;
}

/** The Delete button in an entry's heading row, or null: no other button is ever pressed to remove an entry. */
function deleteButton(entry: HTMLElement): HTMLButtonElement | null {
  const head = byId(entry, entry.getAttribute("aria-labelledby") ?? "");
  const row = head?.parentElement;
  if (!row) return null;
  for (const b of Array.from(row.querySelectorAll<HTMLButtonElement>("button"))) if (buttonText(b) === "delete") return b;
  return null;
}

const pressable = (b: Element | null): b is HTMLButtonElement =>
  b !== null && b.isConnected && !b.hasAttribute("disabled") && b.getAttribute("aria-disabled") !== "true";

// --- what Fill created, for the sweep and for Undo ------------------------------------------------------------

interface Created { el: HTMLElement; name: string }
let created: Created[] = [];

/** A new Fill starts: the entries the one before it made can no longer be undone. */
export function resetEntries(): void {
  created = [];
}

/** How many entries the last Fill made that are still on the page: Undo has something to do while this is above 0. */
export function entriesCount(): number {
  return created.filter(c => c.el.isConnected).length;
}

// --- the page, as the phase sees it ---------------------------------------------------------------------------

export interface EntryOps {
  root: ParentNode;
  /** The fields under a node (scanForm); called with the whole page to get the page's own entry numbering. */
  scan(root: ParentNode): FieldRef[];
  /** What a control holds now (extract.readRefValue). */
  read(ref: FieldRef): string[];
  /** The page's pointer sequence on a button (fill.ts realClick). */
  click(el: HTMLElement): void;
}

export interface EntriesDeps extends EntryOps {
  /** Does this field, as written, have a usable saved answer: Fill's own matching, a held or manual-only reading is none. */
  usable(info: FieldInfo): boolean;
  /** One fill's prompt budget, shared with the prompt drive; the phase adds the time it takes. */
  budget: PromptBudget;
  /** Wraps the phase so the caller's rounds clock leaves its time out, as it does the prompts' and the meaning wait. */
  excluding?<T>(wait: Promise<T>): Promise<T>;
}

export interface EntriesResult {
  /** Entries pressed into existence and kept (probes that were removed are not counted). */
  added: number;
  /** Sentences for the panel, one per section that has something to say. */
  notes: string[];
}

const noun = (n: number): string => (n === 1 ? "entry" : "entries");
const label = (name: string): string => (name ? `${name}: ` : "");

/** Fields of a scan that sit inside this node and could take a saved answer. */
const inside = (refs: readonly FieldRef[], node: Element): FieldRef[] =>
  refs.filter(r => r.els.length > 0 && r.els.every(e => node.contains(e)));
const writable = (r: FieldRef): boolean => r.manual === "" && r.info.kind !== "file" && r.info.kind !== "password";

/**
 * The entry number a field would have if its entry were the j-th of the section: the page numbers a question by its
 * occurrence over the whole page (sections.assignSections), so entry j is the first entry's number + j - 1.
 */
function atEntry(r: FieldRef, j: number): FieldInfo {
  return j <= 1 ? r.info : entryAs(r.info, sectionOf(normalizeLabel(r.info.label)) + j - 1);
}

/** The entries the saved answers fill: the largest j (2..perSection) at which a field of the first entry reads a saved answer, else 1. */
function wanted(first: readonly FieldRef[], usable: (i: FieldInfo) => boolean): number {
  let n = 1;
  for (let j = 2; j <= ENTRY_LIMITS.perSection; j++) {
    if (first.some(r => writable(r) && sectionOf(normalizeLabel(r.info.label)) + j - 1 <= 99 && usable(atEntry(r, j)))) n = j;
  }
  return n;
}

/** Press Delete on an entry and wait for it to go; false when there is no Delete or the page kept the entry. */
async function removeEntry(ops: EntryOps, entry: HTMLElement): Promise<boolean> {
  const del = deleteButton(entry);
  if (!pressable(del)) return false;
  ops.click(del);
  return waitFor(() => !entry.isConnected, ENTRY_LIMITS.goneMs, ops.root as unknown as Node);
}

/**
 * Bring the page's repeatable sections to the entries the saved answers fill, one section at a time, in document order.
 * Acts only for a Fill the person started (`trigger === "fill"`); any other trigger changes nothing.
 *
 * A section with no entry gets one press of Add as a probe: the new entry stays when some field of it reads a saved
 * answer, and is deleted again when none does (a Fill that found nothing to enter leaves the page as it was). A section
 * with entries is counted (the person's own, and the ones an earlier Fill made) and only topped up, never trimmed.
 * Entry n is wanted when entry 1's fields, relabelled as entry n, read a saved answer.
 */
export async function runEntries(deps: EntriesDeps, trigger: Trigger): Promise<EntriesResult> {
  const result: EntriesResult = { added: 0, notes: [] };
  if (trigger !== "fill") return result;
  const start = Date.now();
  const end = start + Math.max(0, Math.min(ENTRY_LIMITS.capMs, PROMPT_TIMING.total - deps.budget.spent));
  const left = (): number => end - Date.now();
  let adds = 0;

  /** Press Add once and wait for the new entry and its fields: the entry, or why there is none. */
  const press = async (id: string): Promise<{ el: HTMLElement } | { why: string }> => {
    const s = refind(deps.root, id);
    const add = s ? addButton(s.el) : null;
    if (!s || !pressable(add)) return { why: "the page's Add button is not available" };
    if (adds >= ENTRY_LIMITS.adds) return { why: "stopped at the limit of entries added in one Fill: press Fill again" };
    if (left() <= 0) return { why: "ran out of time adding entries: press Fill again" };
    const before = new Set(entriesOf(s.el).map(e => e.el));
    const fresh = (): WdEntry[] => {
      const now = refind(deps.root, id);
      return now ? entriesOf(now.el).filter(e => !before.has(e.el)) : [];
    };
    adds++;
    deps.click(add);
    let shown: boolean;
    try {
      shown = await waitFor(() => {
        const f = fresh();
        return f.length > 1 || (f.length === 1 && deps.scan(f[0]!.el).length > 0);
      }, Math.min(ENTRY_LIMITS.appearMs, Math.max(0, left())), deps.root as unknown as Node);
    } catch (e) {
      for (const x of fresh()) await removeEntry(deps, x.el); // an error must not leave the entry just made
      throw e;
    }
    const f = fresh();
    if (f.length > 1) return { why: "the page added more than one entry: left as it is, check it" };
    if (f.length === 0) return { why: shown ? "the page did not keep the new entry" : "the page did not show a new entry: press Fill again" };
    if (!shown) {
      // An entry with no fields is an empty entry: take it out again, or say it stays.
      if (!(await removeEntry(deps, f[0]!.el))) return { why: "the page showed an empty entry Vani could not remove: delete it by hand" };
      return { why: "the page did not show the new entry's fields: press Fill again" };
    }
    return { el: f[0]!.el };
  };

  /** One section; what to tell the person about it. */
  const section = async (first: WdSection): Promise<string[]> => {
    const parts: string[] = [];
    let probe: HTMLElement | null = null;
    let made = 0;
    try {
      const sec = refind(deps.root, first.id);
      if (!sec) return parts;
      let k = entriesOf(sec.el).length;
      let base: FieldRef[];
      if (k === 0) {
        const r = await press(first.id);
        if ("why" in r) return [r.why];
        probe = r.el;
        base = inside(deps.scan(deps.root), probe);
        if (!base.some(x => writable(x) && deps.usable(x.info))) {
          const gone = await removeEntry(deps, probe);
          probe = null;
          return [gone ? "no saved entries" : "no saved entries, and the empty entry Vani opened could not be removed: delete it by hand"];
        }
        created.push({ el: probe, name: first.name });
        probe = null;
        made++;
        k = 1;
      } else {
        base = inside(deps.scan(deps.root), entriesOf(sec.el)[0]!.el);
      }
      const want = wanted(base, deps.usable);
      while (k < want) {
        const r = await press(first.id);
        if ("why" in r) { parts.push(r.why); break; }
        created.push({ el: r.el, name: first.name });
        made++;
        k++;
      }
      return made > 0 ? [`added ${made} ${noun(made)}`, ...parts] : parts;
    } finally {
      result.added += made;
      if (probe && probe.isConnected && !(await removeEntry(deps, probe))) parts.push("an empty entry Vani opened could not be removed: delete it by hand");
    }
  };

  const run = async (): Promise<void> => {
    for (const first of findSections(deps.root)) {
      const parts = await section(first);
      if (parts.length > 0) result.notes.push(label(first.name) + parts.join("; "));
    }
  };
  try {
    await (deps.excluding ? deps.excluding(run()) : run());
  } finally {
    deps.budget.spent += Math.max(0, Date.now() - start);
  }
  return result;
}

/**
 * After the fill: an entry Fill made whose fields are all still empty is of no use (the page kept nothing, or time ran
 * out): delete it, so a Fill never leaves an empty entry of its own behind. Returns how many were removed and how many
 * could not be.
 */
export async function sweepEmptyEntries(ops: EntryOps): Promise<{ removed: number; stuck: number }> {
  let removed = 0, stuck = 0;
  for (const c of [...created]) {
    if (!c.el.isConnected) continue;
    let refs: FieldRef[];
    try { refs = ops.scan(c.el); } catch { continue; }
    if (refs.length > 0 && refs.some(r => r.els.some(e => !e.isConnected) || ops.read(r).some(v => v.trim() !== ""))) continue;
    if (await removeEntry(ops, c.el)) { removed++; created = created.filter(x => x !== c); } else stuck++;
  }
  return { removed, stuck };
}

export interface EntryUndo {
  /** Entries Fill made that are gone again. */
  deleted: number;
  /** Entries the person has put something into since: left exactly as they are. */
  kept: number;
  /** Entries whose Delete did nothing: still on the page. */
  stuck: number;
}

/**
 * Undo's second half, run after the fields Fill wrote are put back: delete the entries this Fill made, those still on the
 * page and nothing else (an entry the person had or added never was in the list). An entry holding something Fill did not
 * write (`wrote` is every control Fill wrote), or a field the person changed since (`edited`), is the person's now: kept.
 */
export async function undoEntries(ops: EntryOps, wrote: ReadonlySet<Element>, edited: ReadonlySet<Element>): Promise<EntryUndo> {
  const todo = created;
  created = [];
  const report: EntryUndo = { deleted: 0, kept: 0, stuck: 0 };
  for (const c of todo.reverse()) {
    if (!c.el.isConnected) continue;
    let refs: FieldRef[];
    try { refs = ops.scan(c.el); } catch { refs = []; }
    const theirs = refs.some(r => r.els.some(e => edited.has(e)) || (!r.els.some(e => wrote.has(e)) && ops.read(r).some(v => v.trim() !== "")));
    if (theirs) { report.kept++; continue; }
    if (await removeEntry(ops, c.el)) report.deleted++; else { report.stuck++; created.push(c); }
  }
  return report;
}

/** The sentence the panel's status gets after a Fill: what the entries phase did and what the sweep took out again. */
export function entriesLine(r: EntriesResult, swept: { removed: number; stuck: number }): string {
  const notes = [...r.notes];
  if (swept.removed > 0) notes.push(`removed ${swept.removed} empty ${noun(swept.removed)} Fill could not fill`);
  if (swept.stuck > 0) notes.push(`${swept.stuck} empty ${noun(swept.stuck)} Fill made could not be removed: delete ${swept.stuck === 1 ? "it" : "them"} by hand`);
  return notes.length > 0 ? `. ${notes.join(". ")}` : "";
}
