// Workday's repeatable sections (Work Experience, Education, Websites, Languages, Certifications...): they open with no entry
// at all, so a saved entry has nowhere to go until the page's Add button is pressed. Markers (read live from Safari,
// 2026-12-04; see extension/README.md "Workday repeatable sections"):
//   a section  = [role=group][aria-labelledby$="-section"] holding button[data-automation-id=add-button];
//   an entry   = a [role=group][aria-labelledby$="-<n>-panel"] inside it, its heading the element with that id;
//   its delete = the button of that heading's row whose text is "Delete" (and no other button).
// Nothing here applies to any other page: a generic "Add another" is never pressed, and on a host that is not Workday's
// (isWorkdayHost) no button is pressed at all, whatever the markup says.
// Only a Fill the person started presses Add (runEntries takes the trigger and acts for "fill" alone); the step audit
// and every background path never reach it. This file reads the DOM and presses buttons through injected functions;
// content.ts wires it to the real page and fill.ts's pointer sequence.
import type { FieldRef } from "./extract";
import type { Trigger } from "./fillreportwire";
import { type PromptBudget, PROMPT_TIMING, waitFor } from "./fill";
import { normalizeLabel } from "./normalize";
import { entryAs, stripEntryMark } from "./sections";
import {
  type DetectedSection, type WdEntry, addButtonOf, deleteButtonOf, entriesOf, findAllSections, isAddButton, isExcludedActionButton, sectionGroupOf,
} from "./wdsections";
import type { FieldInfo } from "./types";

export { type WdEntry, entriesOf };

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
   * What the phase may spend of one fill's prompt budget (fill.ts PROMPT_FILL_CAP_MS): the entries phase and the Workday
   * prompts draw from the same one. Besides this share, every wait is cut at the fill's one deadline (fill.ts FILL_SOFT_MS,
   * given as `until`), which is what keeps a tab-wide Fill inside frames.ts FRAME_REPLY_MS (asserted in
   * test/workdayentries.test.ts from the real constants).
   */
  capMs: 6000,
};

export interface WdSection {
  el: HTMLElement;
  /** The stable section key (Workday aria-labelledby, element id, or synthetic heuristic key) to find it again after re-renders. */
  id: string;
  name: string;
  /** Canonical section category ("work_experience", "education", ...). */
  canonical?: string;
  /** True when matched via Workday's explicit ARIA section markers. */
  workday?: boolean;
}

const WORKDAY_HOSTS = ["myworkdayjobs.com", "myworkdaysite.com", "workday.com"];
/**
 * Whether a host is Workday's: the domain itself or a subdomain of it (a suffix match on label boundaries, so
 * "myworkdayjobs.com.example.net" is not). Kept for callers that inspect host identity; repeating-section
 * expansion now uses the universal heuristic section engine on all hosts.
 */
export function isWorkdayHost(host: string): boolean {
  const h = host.toLowerCase().replace(/\.$/, "");
  return WORKDAY_HOSTS.some(d => h === d || h.endsWith("." + d));
}

/** The add button of a section: its own (not a nested section's), verified safe by the heuristic engine. */
function addButton(sec: Element): HTMLButtonElement | null {
  return addButtonOf(sec);
}

/** Every repeating section of the page (Workday + universal heuristic), in document order. */
export function findSections(root: ParentNode): WdSection[] {
  return findAllSections(root).map((s: DetectedSection) => ({
    el: s.el,
    id: s.id,
    name: s.name,
    canonical: s.canonical,
    workday: s.workday,
  }));
}

/** The section with this id now on the page, or null (the page may have re-rendered it). */
function refind(root: ParentNode, id: string): WdSection | null {
  return findSections(root).find(s => s.id === id) ?? null;
}

/** The Delete/Remove button of an entry, or null: no excluded action button is ever pressed. */
function deleteButton(entry: HTMLElement): HTMLButtonElement | null {
  return deleteButtonOf(entry);
}

const pressable = (b: Element | null): b is HTMLButtonElement =>
  b !== null && b.isConnected && !b.hasAttribute("disabled") && b.getAttribute("aria-disabled") !== "true";

// --- what Fill created, for the sweep and for Undo ------------------------------------------------------------

/** One field of an entry as read: its label, and what it holds (a file field: how many files it has). */
interface FieldState { label: string; value: string; els: readonly Element[] }
interface Snapshot { fields: FieldState[]; /** Uploaded-file items shown inside the entry, whatever input they belong to. */ items: number }

/**
 * An entry Fill pressed Add for, found again by its section's and its own heading id (never by element: the page may
 * re-render the section on any press), with what it held right after it rendered. An entry is "untouched" while it
 * still reads exactly that: the baseline is whatever the page itself puts in a new entry (a lone checkbox reads "no",
 * a select its default), so an entry is never judged by being empty.
 */
interface Created {
  root: ParentNode;
  sectionId: string;
  panelId: string;
  n: number;
  name: string;
  /** null: could not be read when it was made, so it is never taken for untouched. */
  baseline: Snapshot | null;
  /** The page it was made on (EntryOps.where). */
  where?: string;
}
let created: Created[] = [];

/** Forget the entries made on another page than this one (EntryOps.where): their panel ids may now name the person's own. */
function onPage(where: string | undefined): void {
  if (where !== undefined) created = created.filter(c => c.where === where);
}

/** The marks of an uploaded file inside an entry (formaudit.ts reads the same ones; verified live only for the input's own files). */
const FILE_ITEM = ".attached-document, .file-name, [data-automation-id*='file-upload-item'], [class*='uploaded'], [class*='file-preview']";

const filesOf = (r: FieldRef): number => r.els.reduce((n, e) => n + ((e as HTMLInputElement).files?.length ?? 0), 0);

function snapshotOf(ops: Pick<EntryOps, "scan" | "read">, entry: HTMLElement): Snapshot {
  const fields = ops.scan(entry).map((r): FieldState => ({
    label: r.info.label,
    value: r.info.kind === "file" ? "file:" + filesOf(r) : ops.read(r).map(v => v.trim()).join("\n"),
    els: r.els,
  }));
  return { fields, items: entry.querySelectorAll(FILE_ITEM).length };
}

const findEntry = (c: Created): WdEntry | null => {
  const sec = refind(c.root, c.sectionId);
  return sec ? entriesOf(sec.el).find(e => e.id === c.panelId) ?? null : null;
};

/**
 * Deletion order: sections in the order Fill first made an entry in them, and within a section the last entry first, so a
 * page that renumbers its panels after a Delete cannot shift the next one. A total order (the two passes of runEntries make
 * entries of different sections alternate in `created`).
 */
function inDeletionOrder(list: readonly Created[]): Created[] {
  const rank = new Map<string, number>();
  for (const c of created) if (!rank.has(c.sectionId)) rank.set(c.sectionId, rank.size);
  for (const c of list) if (!rank.has(c.sectionId)) rank.set(c.sectionId, rank.size);
  return [...list].sort((a, b) => (rank.get(a.sectionId)! - rank.get(b.sectionId)!) || b.n - a.n);
}

/** A new Fill starts with nothing carried over (tests; the page's own Fill goes through runEntries, which keeps what the last one left untouched). */
export function resetEntries(): void {
  created = [];
}

/** How many entries the last Fill made that are still on the page: Undo has something to do while this is above 0. */
export function entriesCount(where?: string): number {
  return created.filter(c => (where === undefined || c.where === where) && findEntry(c) !== null).length;
}

/** A section whose probe found no saved answer, per page and bank (see runEntries). Bounded. */
const noAnswers = new Map<string, string>();
const MAX_MEMO = 200;
export function resetEntryMemo(): void {
  noAnswers.clear();
}

// --- the page, as the phase sees it ---------------------------------------------------------------------------

export interface EntryOps {
  root: ParentNode;
  /** The page's host. */
  host: string;
  /** The fields under a node (scanForm): a scan of one entry numbers its fields as a scan of the page does (by the entry's position in its section). */
  scan(root: ParentNode): FieldRef[];
  /** What a control holds now (extract.readRefValue). */
  read(ref: FieldRef): string[];
  /** The page's pointer sequence on a button (fill.ts realClick). */
  click(el: HTMLElement): void;
  /** Epoch ms after which no new Delete is started (the fill's deadline). */
  until?: number;
  /**
   * The page these entries belong to (origin and path). A tab may move between applications without a reload, and the
   * next one may reuse the same panel ids: a record made on another page is dropped, never pressed, swept or counted.
   */
  where?: string;
  /** Current page URL reader for navigation detection (defaults to globalThis.location?.href). */
  href?: () => string;
  /** Optional rollback hook called if an Add button click triggers navigation. */
  rollbackNavigation?: () => void;
}

export interface EntriesDeps extends EntryOps {
  /** Does this field, as written, have a usable saved answer: Fill's own matching, a held or manual-only reading is none. */
  usable(info: FieldInfo): boolean;
  /** One fill's prompt budget, shared with the prompt drive; the phase adds the time it takes. */
  budget: PromptBudget;
  /** Wraps the phase so the caller's rounds clock leaves its time out, as it does the prompts' and the meaning wait. */
  excluding?<T>(wait: Promise<T>): Promise<T>;
  /** The page's address and a token of the saved answers (their count and newest save): a section whose probe found nothing is not probed again for the same pair. */
  page?: string;
  bankKey?: string;
}

export interface EntriesResult {
  /** Entries pressed into existence and kept (probes that were removed are not counted). */
  added: number;
  /** Sentences for the panel, one per section that has something to say. */
  notes: string[];
}

const noun = (n: number): string => (n === 1 ? "entry" : "entries");
const label = (name: string): string => (name ? name + ": " : "");

/** Fields of a scan that sit inside this node and could take a saved answer. */
const inside = (refs: readonly FieldRef[], node: Element): FieldRef[] =>
  refs.filter(r => r.els.length > 0 && r.els.every(e => node.contains(e)));
const writable = (r: FieldRef): boolean => r.manual === "" && r.info.kind !== "file" && r.info.kind !== "password";

/**
 * The field as the j-th entry of its section would present it. A field in an entry is numbered by its entry's position in the
 * section (extract.numberRefs), so a question read in entry 1 is the same question in entry j with only the number changed.
 */
const atEntry = (r: FieldRef, j: number): FieldInfo => entryAs(r.info, j);

/** A label as the same question in any entry: the entry's mark is not part of it. */
const sameLabel = (a: string, b: string): boolean => normalizeLabel(stripEntryMark(a)) === normalizeLabel(stripEntryMark(b));

const keyOf = (r: FieldRef): string => r.info.kind + "|" + normalizeLabel(stripEntryMark(r.info.label));
/** A label an entry has twice ("Year" and "Year 2") says nothing about how many entries are saved: it never decides. */
const identifying = (r: FieldRef): boolean => r.entry?.repeated !== true;

/** Which fields of a section decide whether an entry has a saved answer (kind|label keys), and how many of them must read one. */
interface Deciding { keys: ReadonlySet<string>; need: number }

/**
 * A field that only this section asks (no field of the same kind and label in another section group of the page: entry 2 of
 * Work Experience and of Education would read the same "Description (vani section 2)" question) decides alone; a section with
 * no such field needs two fields. A label repeated inside one entry (identifying()) is left out. Worked out once per Fill from
 * the page with every probe on it, and kept: a probe deleted afterwards does not make its fields unshared again.
 */
function deciding(first: readonly FieldRef[], page: readonly FieldRef[], sec: Element): Deciding {
  const outside = new Set(page.filter(r => r.els.some(x => { const g = sectionGroupOf(x); return g !== null && g !== sec; })).map(keyOf));
  const fields = first.filter(r => writable(r) && identifying(r));
  const unique = fields.filter(r => !outside.has(keyOf(r)));
  return unique.length > 0 ? { keys: new Set(unique.map(keyOf)), need: 1 } : { keys: new Set(fields.map(keyOf)), need: 2 };
}
const poolOf = (first: readonly FieldRef[], d: Deciding): FieldRef[] => first.filter(r => writable(r) && d.keys.has(keyOf(r)));

/**
 * The entries the saved answers fill: the largest j (2..perSection) such that every entry up to j has an answer (the deciding
 * fields, read as entry j). The first j with none ends the count: a stale "...vani section 7" key does not add seven entries.
 * An entry's number is its position in the section, so a field hidden while another is on ("To" under "I currently work
 * here"), another entry's Delete or the page's id counter does not move the numbers the count reads.
 */
function wanted(pool: readonly FieldRef[], need: number, usable: (i: FieldInfo) => boolean): number {
  let n = 1;
  for (let j = 2; j <= ENTRY_LIMITS.perSection; j++) {
    const hits = pool.filter(r => usable(atEntry(r, j))).length;
    if (hits < need) break;
    n = j;
  }
  return n;
}

/**
 * Press Delete on an entry and wait for it to go (found again by id, so a re-render does not read as gone or as kept); true
 * when it is gone. False when there is no safe Delete button, or the page kept the entry.
 */
async function removeEntry(ops: EntryOps, c: Created): Promise<boolean> {
  const e = findEntry(c);
  if (!e) return true;
  const del = deleteButton(e.el);
  if (!pressable(del)) return false;
  const secBefore = refind(ops.root, c.sectionId);
  const countBefore = secBefore ? entriesOf(secBefore.el).length : 0;
  ops.click(del);
  return waitFor(() => {
    const secNow = refind(ops.root, c.sectionId);
    if (!secNow) return true;
    const nowEntries = entriesOf(secNow.el);
    // Workday panel ids disappear on delete; heuristic synthetic ids renumber so count drops.
    return nowEntries.every(x => x.id !== c.panelId) || nowEntries.length < countBefore;
  }, ENTRY_LIMITS.goneMs, ops.root as unknown as Node);
}

/** Delete a tracked entry; it stops being tracked only when it is gone, so a failed delete is tried again by the sweep. */
async function dropEntry(ops: EntryOps, c: Created): Promise<boolean> {
  if (!(await removeEntry(ops, c))) return false;
  created = created.filter(x => x !== c);
  return true;
}

/** The entries the last Fill left untouched stay Fill's (a cut-off sweep, a failed delete): this Fill continues with them. The rest are the person's now. */
function adoptLeftovers(ops: EntryOps): void {
  created = created.filter(c => {
    const e = findEntry(c);
    if (!e || !c.baseline) return false;
    try { return sameAsBaseline(c, snapshotOf(ops, e.el)); } catch { return false; }
  });
}

function sameAsBaseline(c: Created, now: Snapshot): boolean {
  const b = c.baseline;
  if (!b || now.items !== b.items || now.fields.length !== b.fields.length) return false;
  return now.fields.every((f, i) => sameLabel(f.label, b.fields[i]!.label) && f.value === b.fields[i]!.value);
}

/**
 * Bring the page's repeatable sections to the entries the saved answers fill, one section at a time, in document order.
 * Acts only for a Fill the person started (`trigger === "fill"`); works on any host via the universal heuristic section
 * detector, with strict button exclusions, sibling entry verification, and navigation rollback.
 */
export async function runEntries(deps: EntriesDeps, trigger: Trigger): Promise<EntriesResult> {
  const result: EntriesResult = { added: 0, notes: [] };
  if (trigger !== "fill") return result;
  onPage(deps.where);
  adoptLeftovers(deps);
  const start = Date.now();
  const end = start + Math.max(0, Math.min(ENTRY_LIMITS.capMs, PROMPT_TIMING.total - deps.budget.spent, (deps.until ?? Infinity) - start));
  const left = (): number => end - Date.now();
  const getHref = (): string => deps.href ? deps.href() : (typeof globalThis.location?.href === "string" ? globalThis.location.href : "");
  let adds = 0;
  let abortedByNavigation = false;

  /** Track the new entries with what they hold now. */
  const claim = (sec: WdSection, fresh: readonly WdEntry[]): Created[] =>
    fresh.map(e => {
      let baseline: Snapshot | null = null;
      try { baseline = snapshotOf(deps, e.el); } catch { /* unread: never taken for untouched */ }
      const c: Created = { root: deps.root, sectionId: sec.id, panelId: e.id, n: e.n, name: sec.name, baseline, ...(deps.where !== undefined ? { where: deps.where } : {}) };
      created.push(c);
      return c;
    });

  /** Press Add once and verify it inserts a valid sibling entry container without triggering navigation. */
  const press = async (id: string): Promise<{ entries: Created[] } | { why: string }> => {
    if (abortedByNavigation) return { why: "stopped after navigation was detected" };
    const s = refind(deps.root, id);
    const add = s ? addButton(s.el) : null;
    if (!s || !pressable(add) || !isAddButton(add) || isExcludedActionButton(add)) {
      return { why: "the page's Add button is not available" };
    }
    if (adds >= ENTRY_LIMITS.adds) return { why: "stopped at the limit of entries added in one Fill: press Fill again" };
    if (left() <= 0) return { why: "ran out of time adding entries: press Fill again" };
    const beforeHref = getHref();
    const beforeList = entriesOf(s.el);
    const beforeIds = new Set(beforeList.map(e => e.id));
    const beforeEls = new Set<Element>(beforeList.map(e => e.el));
    const beforeParents = new Set<Element>(beforeList.map(e => e.el.parentElement).filter((p): p is HTMLElement => p !== null));

    let navigated = false;
    const onNav = (): void => { navigated = true; };
    const win = typeof globalThis.window !== "undefined" && typeof globalThis.window.addEventListener === "function" ? globalThis.window : null;
    if (win) {
      win.addEventListener("hashchange", onNav);
      win.addEventListener("popstate", onNav);
      win.addEventListener("beforeunload", onNav);
    }

    const didNavigate = (): boolean => navigated || getHref() !== beforeHref;

    /** Newly inserted entries verified to be valid sibling entry containers inside this section. */
    const fresh = (): WdEntry[] => {
      if (didNavigate()) return [];
      const now = refind(deps.root, id);
      if (!now) return [];
      const all = entriesOf(now.el);
      const added = all.filter(e => !beforeIds.has(e.id));
      if (added.length === 0) return [];
      // For heuristic sections that already had entries, verify the new entry is a sibling container
      // (shares a parent with existing entries or sits alongside another entry in the same parent).
      if (!now.workday && beforeList.length > 0) {
        return added.filter(e => {
          const p = e.el.parentElement;
          if (!p) return false;
          if (beforeParents.has(p)) return true;
          return all.some(other => other.el !== e.el && other.el.parentElement === p);
        });
      }
      return added;
    };

    adds++;
    let shown = false;
    try {
      deps.click(add);
      shown = await waitFor(() => {
        if (didNavigate()) return true;
        const f = fresh();
        return f.length > 0 && f.every(e => deps.scan(e.el).length > 0);
      }, Math.min(ENTRY_LIMITS.appearMs, Math.max(0, left())), deps.root as unknown as Node);
    } catch (e) {
      for (const x of claim(s, fresh())) await dropEntry(deps, x); // an error must not leave the entry just made
      throw e;
    } finally {
      if (win) {
        win.removeEventListener("hashchange", onNav);
        win.removeEventListener("popstate", onNav);
        win.removeEventListener("beforeunload", onNav);
      }
    }

    if (didNavigate()) {
      abortedByNavigation = true;
      try {
        if (deps.rollbackNavigation) deps.rollbackNavigation();
        else if (typeof globalThis.history?.back === "function") globalThis.history.back();
      } catch { /* best-effort navigation rollback */ }
      return { why: "Add button triggered navigation: rolled back" };
    }

    const sec = refind(deps.root, id) ?? s;
    const newlyInserted = fresh();
    if (newlyInserted.length === 0) {
      // Roll back any unverified/non-sibling stray container if the click mutated DOM without a valid entry.
      const stray = entriesOf(sec.el).filter(e => !beforeIds.has(e.id) && !beforeEls.has(e.el));
      for (const x of claim(sec, stray)) await dropEntry(deps, x);
      return { why: "the page did not show a new entry: press Fill again" };
    }
    const got = claim(sec, newlyInserted);
    if (shown) return { entries: got };
    // Some new entry shows no fields: an entry with none is an empty entry, taken out again, or said to stay.
    const bare = got.filter(c => c.baseline !== null && c.baseline.fields.length === 0);
    const kept = got.filter(c => !bare.includes(c));
    let stuck = false;
    for (const c of bare) if (!(await dropEntry(deps, c))) stuck = true;
    if (stuck) return { why: "the page showed an empty entry Vani could not remove: delete it by hand" };
    return kept.length > 0 ? { entries: kept } : { why: "the page did not show the new entry's fields: press Fill again" };
  };

  const parts = new Map<string, string[]>();
  const made = new Map<string, number>();
  const say = (id: string, text: string): void => { parts.set(id, [...(parts.get(id) ?? []), text]); };
  const kept = (id: string, n: number): void => { made.set(id, (made.get(id) ?? 0) + n); result.added += n; };
  const count = (id: string, fallback: Element): number => entriesOf(refind(deps.root, id)?.el ?? fallback).length;

  const pending = new Map<string, Created[]>(); // probes pressed, not yet judged
  const dropPending = async (): Promise<void> => {
    for (const cs of pending.values()) for (const c of cs) await dropEntry(deps, c).catch(() => false); // an error does not leave a probe it could not judge
    pending.clear();
  };

  /**
   * First pass, one section at a time: a section with no entry gets one press of Add. Every empty section is probed before any
   * is judged or topped up, so the judgement sees which fields the sections share (a "Description" asked by Work Experience and by
   * Education is the same question at the same entry number, and must not keep an Education entry, or count entries, for either).
   */
  const probe = async (first: WdSection): Promise<void> => {
    const sec = refind(deps.root, first.id);
    if (!sec || entriesOf(sec.el).length > 0) return;
    const memoKey = deps.page === undefined || deps.bankKey === undefined ? "" : deps.page + "\u0000" + first.id;
    if (memoKey && noAnswers.get(memoKey) === deps.bankKey) { say(first.id, "no saved entries (not looked for again on this page: save more answers or reload the page to check again)"); return; }
    const r = await press(first.id);
    if ("why" in r) { say(first.id, r.why); return; }
    pending.set(first.id, r.entries);
  };

  /** What decides each section's entries, from the page with every probe on it (see deciding()). */
  const plan = new Map<string, Deciding>();

  /** A probe stays when the section's deciding fields read a saved answer as entry 1 (the numbering the page gave it); else it is deleted again. */
  const judge = async (first: WdSection, pageRefs: readonly FieldRef[]): Promise<void> => {
    const probes = pending.get(first.id);
    const d = plan.get(first.id);
    if (!probes || !d) return;
    const head = findEntry(probes[0]!);
    const pool = poolOf(head ? inside(pageRefs, head.el) : [], d);
    pending.delete(first.id);
    if (pool.filter(x => deps.usable(x.info)).length >= d.need) { kept(first.id, probes.length); return; }
    let stuck = false;
    for (const c of probes) if (!(await dropEntry(deps, c))) stuck = true;
    if (deps.page !== undefined && deps.bankKey !== undefined) {
      if (noAnswers.size >= MAX_MEMO) noAnswers.delete(noAnswers.keys().next().value as string);
      noAnswers.set(deps.page + "\u0000" + first.id, deps.bankKey);
    }
    say(first.id, stuck ? "no saved entries, and the empty entry Vani opened could not be removed: delete it by hand" : "no saved entries");
  };

  /** Second pass: a section with entries (the person's, an earlier Fill's, the probe) is brought up to the count wanted() says. */
  const topUp = async (first: WdSection): Promise<void> => {
    const sec = refind(deps.root, first.id);
    if (!sec) return;
    let k = entriesOf(sec.el).length;
    if (k === 0) return;
    const pageRefs = deps.scan(deps.root);
    const first1 = inside(pageRefs, entriesOf(sec.el)[0]!.el);
    const d = plan.get(first.id) ?? deciding(first1, pageRefs, sec.el);
    const want = wanted(poolOf(first1, d), d.need, deps.usable);
    while (k < want) {
      const r = await press(first.id);
      if ("why" in r) { say(first.id, r.why); return; }
      kept(first.id, r.entries.length);
      k = count(first.id, sec.el);
    }
  };

  const run = async (): Promise<void> => {
    const sections = findSections(deps.root);
    try {
      for (const first of sections) await probe(first);
      const pageRefs = deps.scan(deps.root);
      for (const first of sections) {
        const sec = refind(deps.root, first.id);
        const entries = sec ? entriesOf(sec.el) : [];
        if (sec && entries.length > 0) plan.set(first.id, deciding(inside(pageRefs, entries[0]!.el), pageRefs, sec.el));
      }
      for (const first of sections) await judge(first, pageRefs);
      for (const first of sections) await topUp(first);
    } catch (err) {
      await dropPending();
      throw err;
    }
    for (const first of sections) {
      const n = made.get(first.id) ?? 0;
      const said = [...(n > 0 ? ["added " + n + " " + noun(n)] : []), ...(parts.get(first.id) ?? [])];
      if (said.length > 0) result.notes.push(label(first.name) + said.join("; "));
    }
  };
  try {
    await (deps.excluding ? deps.excluding(run()) : run());
  } finally {
    deps.budget.spent += Math.max(0, Date.now() - start);
  }
  return result;
}

export interface Swept {
  removed: number;
  /** Entries whose Delete did nothing: still on the page, still tracked. */
  stuck: number;
  /** Untouched entries the fill's deadline left no time to delete: still tracked, the next Fill continues with them. */
  left: number;
}

/**
 * After the fill: an entry Fill made that still reads exactly as it did when it was made (nothing was written, or
 * what was written was put back) is of no use: delete it, so a Fill never leaves an untouched entry of its own behind.
 * An entry that cannot be read is kept (fail closed), as is one that no longer has the fields it had. Starts no
 * Delete past `ops.until`.
 */
export async function sweepEmptyEntries(ops: EntryOps): Promise<Swept> {
  const out: Swept = { removed: 0, stuck: 0, left: 0 };
  onPage(ops.where);
  for (const c of inDeletionOrder(created)) {
    const e = findEntry(c);
    if (!e) { created = created.filter(x => x !== c); continue; }
    let now: Snapshot;
    try { now = snapshotOf(ops, e.el); } catch { continue; }
    const untouched = c.baseline !== null && (now.fields.length === 0 ? c.baseline.fields.length === 0 && now.items === c.baseline.items : sameAsBaseline(c, now));
    if (!untouched) continue;
    if (ops.until !== undefined && Date.now() >= ops.until) { out.left++; continue; }
    if (await dropEntry(ops, c)) out.removed++; else out.stuck++;
  }
  return out;
}

export interface EntryUndo {
  /** Entries Fill made that are gone again. */
  deleted: number;
  /** Entries the person has put something into since (or that could not be read): left exactly as they are. */
  kept: number;
  /** Entries whose Delete did nothing: still on the page. */
  stuck: number;
}

/**
 * Undo's second half, run after the fields Fill wrote are put back: delete the entries this Fill made, those still on the
 * page and nothing else (an entry the person had or added never was in the list). An entry is the person's when a field
 * of it was changed since Fill wrote it (`edited`), or differs from what the entry held when it was made and is not
 * a control Fill wrote (`wrote`), or when its fields cannot be read or no longer match: kept.
 */
export async function undoEntries(ops: EntryOps, wrote: ReadonlySet<Element>, edited: ReadonlySet<Element>): Promise<EntryUndo> {
  onPage(ops.where);
  const todo = created;
  created = [];
  const report: EntryUndo = { deleted: 0, kept: 0, stuck: 0 };
  for (const c of inDeletionOrder(todo)) {
    const e = findEntry(c);
    if (!e) continue;
    let now: Snapshot;
    try { now = snapshotOf(ops, e.el); } catch { report.kept++; continue; }
    const b = c.baseline;
    const theirs = b === null
      ? true
      : now.items !== b.items || now.fields.length !== b.fields.length
        ? true
        : now.fields.some((f, i) => f.els.some(x => edited.has(x)) || !sameLabel(f.label, b.fields[i]!.label) || (f.value !== b.fields[i]!.value && !f.els.some(x => wrote.has(x))));
    if (theirs) { report.kept++; continue; }
    if (await dropEntry(ops, c)) report.deleted++; else { report.stuck++; created.push(c); }
  }
  return report;
}

/** The sentence the panel's status gets after a Fill: what the entries phase did and what the sweep took out again. */
export function entriesLine(r: EntriesResult, swept: Swept): string {
  const notes = [...r.notes];
  if (swept.removed > 0) notes.push("removed " + swept.removed + " empty " + noun(swept.removed) + " Fill could not fill");
  if (swept.stuck > 0) notes.push(swept.stuck + " empty " + noun(swept.stuck) + " Fill made could not be removed: delete " + (swept.stuck === 1 ? "it" : "them") + " by hand");
  if (swept.left > 0) notes.push("ran out of time removing " + swept.left + " empty " + noun(swept.left) + " Fill made: press Fill again");
  return notes.length > 0 ? ". " + notes.join(". ") : "";
}
