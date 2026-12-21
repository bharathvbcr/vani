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
import { type FieldRef, inferSectionHeading, isRepeatingSectionHeading } from "./extract";
import type { Trigger } from "./fillreportwire";
import { type PromptBudget, PROMPT_TIMING, waitFor } from "./fill";
import { type ClassifiedHost, classifyHost } from "./jobsites";
import { normalizeLabel } from "./normalize";
import { entryAs, stripEntryMark } from "./sections";
import { GROUP, type WdEntry, byId, entriesOf, sectionGroupOf, sectionIdOf } from "./wdsections";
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

/** The most a page's heading is quoted back in a note. */
const MAX_NAME = 40;
const clean = (s: string | null | undefined, max: number): string => (s ?? "").replace(/\s+/g, " ").trim().slice(0, max);

export interface WdSection {
  el: HTMLElement;
  /** The id its heading carries (aria-labelledby), the key to find it again after the page re-renders. */
  id: string;
  name: string;
}

type SectionMode = "workday" | "heuristic";

interface DetectedSection extends WdSection {
  mode: SectionMode;
}

const ATS_HOSTS = new Set<ClassifiedHost>([
  "workday", "greenhouse", "lever", "ashby", "smartrecruiters",
  "taleo", "icims", "bamboohr", "rippling", "successfactors",
]);

/**
 * Whether a host is Workday's (backed by canonical `classifyHost`, covering `myworkdayjobs.com`,
 * `wd*.myworkdaysite.com`, `workday.com`, and `myworkday.com` while rejecting look-alike suffixes).
 */
export function isWorkdayHost(host: string): boolean {
  return classifyHost(host) === "workday";
}

function isApplicationForm(root: ParentNode): boolean {
  return root.querySelectorAll("form").length > 0 && root.querySelectorAll("input, select, textarea").length >= 2;
}

const LOOPBACK_OR_IP = /^(?:localhost|127(?:\.\d+){3}|\[?::1\]?|\d+(?:\.\d+){3})$/i;

/** Whether heuristic repeating-section expansion may run on this host and DOM. */
function canRunHeuristic(host: string, root: ParentNode): boolean {
  const h = host.trim().toLowerCase().replace(/\.$/, "");
  if (!h || LOOPBACK_OR_IP.test(h)) return false;
  const kind = classifyHost(h);
  if (kind === "glassdoor" || kind === "naukri") return false;
  if (kind !== null && ATS_HOSTS.has(kind)) return true;
  return kind === null && isApplicationForm(root);
}

const buttonText = (b: Element): string => (b.textContent ?? "").replace(/\s+/g, " ").trim().toLowerCase();

function isSubmitButton(b: Element): boolean {
  const attr = (b.getAttribute("type") ?? "").trim().toLowerCase();
  if (attr === "submit") return true;
  if (attr === "button" || attr === "reset") return false;
  const prop = (b as { type?: string }).type;
  return typeof prop === "string" && prop.toLowerCase() === "submit";
}

const btnLabel = (b: Element): string => buttonText(b) || clean(b.getAttribute("aria-label"), MAX_NAME).toLowerCase();

const ADD_BTN_RE = /^(?:\+\s*)?add(?:\s+(?:another|more))?(?:\s+(?:work\s+experience|experience|education|position|role|job|employer|employment|school|degree|certification|language|entry))?$/i;
const DELETE_BTN_RE = /^(?:delete|remove)(?:\s+(?:entry|experience|education|position|school))?$/i;
const WRAPPER_STOP = new Set(["body", "html", "form", "main"]);
const HEADING_RE = /^h[2-6]$/i;

const hasControls = (el: Element): boolean =>
  el.matches("input, select, textarea") || el.querySelectorAll("input, select, textarea").length > 0;

/** The add button of a Workday section: its own (not a nested section's), and the page's data-automation-id. */
function addButton(sec: Element): HTMLButtonElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>("button"))) {
    if (b.getAttribute("data-automation-id") === "add-button" && sectionGroupOf(b) === sec) return b;
  }
  return null;
}

/** Every Workday section of the page, in document order. */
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

/** The Delete button in a Workday entry's heading row, or null: no other button is ever pressed to remove an entry. */
function deleteButton(entry: HTMLElement): HTMLButtonElement | null {
  const head = byId(entry, entry.getAttribute("aria-labelledby") ?? "");
  const row = head?.parentElement;
  if (!row) return null;
  for (const b of Array.from(row.querySelectorAll<HTMLButtonElement>("button"))) if (buttonText(b) === "delete") return b;
  return null;
}

// --- heuristic repeating-section detection for non-Workday ATS and custom career forms ------------------------

function heuristicDeleteButton(entry: HTMLElement): HTMLButtonElement | null {
  for (const b of Array.from(entry.querySelectorAll<HTMLButtonElement>("button"))) {
    if (!isSubmitButton(b) && DELETE_BTN_RE.test(btnLabel(b))) return b;
  }
  return null;
}

function ownedBySection(btn: Element, sec: Element): boolean {
  for (let cur = btn.parentElement; cur && cur !== sec; cur = cur.parentElement) {
    if (hasControls(cur)) return false;
  }
  return sec.contains(btn);
}

function heuristicAddButton(sec: Element): HTMLButtonElement | null {
  for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>("button"))) {
    if (!isSubmitButton(b) && ADD_BTN_RE.test(btnLabel(b)) && ownedBySection(b, sec)) return b;
  }
  return null;
}

function sectionOwnHeading(sec: Element): string {
  for (const c of Array.from(sec.children ?? [])) {
    if (c.localName === "legend" || HEADING_RE.test(c.localName)) {
      const t = clean(c.textContent, MAX_NAME);
      if (t) return t;
    }
  }
  const labelledBy = clean(sec.getAttribute("aria-labelledby"), 120);
  if (labelledBy) {
    const text = labelledBy.split(/\s+/).map(id => clean(byId(sec, id)?.textContent, MAX_NAME)).filter(Boolean).join(" ");
    if (text) return clean(text, MAX_NAME);
  }
  return clean(sec.getAttribute("aria-label"), MAX_NAME);
}

function fieldSignature(el: Element): Set<string> {
  const sig = new Set<string>();
  for (const ctrl of Array.from(el.querySelectorAll("input, select, textarea"))) {
    const lbl = normalizeLabel(
      ctrl.getAttribute("data-label") ?? ctrl.getAttribute("aria-label") ?? ctrl.getAttribute("placeholder") ?? ctrl.getAttribute("name") ?? "",
    );
    if (lbl) sig.add(ctrl.localName + "|" + lbl);
  }
  return sig;
}

function looksLikeEntryList(wrapper: Element, children: readonly Element[]): boolean {
  if (wrapper.localName === "ul" || wrapper.localName === "ol") return true;
  if (children.length === 1) {
    const only = children[0]!;
    return only.querySelectorAll("input, select, textarea").length >= 2 || heuristicDeleteButton(only as HTMLElement) !== null;
  }
  // 2+ children: descend only if siblings share tag and either similar field sets or multiple controls / Delete buttons.
  const firstTag = children[0]!.localName;
  if (!children.every(c => c.localName === firstTag)) return false;
  if (children.every(c => heuristicDeleteButton(c as HTMLElement) !== null)) return true;
  const s0 = fieldSignature(children[0]!);
  if (s0.size === 0) return children.every(c => c.querySelectorAll("input, select, textarea").length >= 2);
  let matches = 0;
  for (let i = 1; i < children.length; i++) {
    const si = fieldSignature(children[i]!);
    let inter = 0;
    for (const k of s0) if (si.has(k)) inter++;
    if (inter > 0 && inter / (s0.size + si.size - inter) >= 0.5) matches++;
  }
  return matches > 0;
}

/** Heuristic entry containers inside a repeating section, in document order. */
function heuristicEntriesOf(sec: Element, addBtn: Element | null = heuristicAddButton(sec)): WdEntry[] {
  const fieldKids = (host: Element): HTMLElement[] =>
    Array.from(host.children ?? []).filter((c): c is HTMLElement =>
      !HEADING_RE.test(c.localName) && c.localName !== "legend" &&
      (addBtn === null || (c !== addBtn && !c.contains(addBtn))) &&
      hasControls(c),
    );
  let host: Element = sec;
  let kids = fieldKids(host);
  for (let depth = 0; depth < 3 && kids.length === 1; depth++) {
    const only = kids[0]!;
    const inner = fieldKids(only);
    if (inner.length > 0 && looksLikeEntryList(only, inner)) {
      host = only;
      kids = inner;
    } else {
      break;
    }
  }
  return kids.map((el, i) => ({ el, n: i + 1, id: `h-${i + 1}` }));
}

function findHeuristicSections(root: ParentNode): DetectedSection[] {
  const out: DetectedSection[] = [];
  const usedBtns = new Set<Element>();
  const usedSecs = new Set<Element>();
  const buttons = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).filter(
    b => !isSubmitButton(b) && ADD_BTN_RE.test(btnLabel(b)),
  );
  for (const btn of buttons) {
    if (usedBtns.has(btn)) continue;
    let picked: { el: HTMLElement; name: string } | null = null;
    for (let cur = btn.parentElement, d = 0; cur && d < 5; cur = cur.parentElement, d++) {
      if (WRAPPER_STOP.has(cur.localName)) break;
      if (!ownedBySection(btn, cur)) break;
      const heading = sectionOwnHeading(cur);
      if (heading && isRepeatingSectionHeading(heading)) {
        picked = { el: cur, name: heading };
        break;
      }
      const entries = heuristicEntriesOf(cur, btn);
      if (entries.length >= 2) {
        picked = { el: cur, name: heading || inferSectionHeading(entries[0]!.el) };
        break;
      }
    }
    if (!picked || usedSecs.has(picked.el)) continue;
    usedBtns.add(btn);
    usedSecs.add(picked.el);
    out.push({
      el: picked.el,
      id: `hsec:${out.length}:${normalizeLabel(picked.name) || "section"}`,
      name: clean(picked.name, MAX_NAME),
      mode: "heuristic",
    });
  }
  return out;
}

function detectSections(root: ParentNode, host: string): DetectedSection[] {
  if (isWorkdayHost(host)) {
    return findSections(root).map(s => ({ ...s, mode: "workday" as const }));
  }
  if (canRunHeuristic(host, root)) {
    return findHeuristicSections(root);
  }
  return [];
}

function sectionEntriesOf(sec: DetectedSection): WdEntry[] {
  return sec.mode === "workday" ? entriesOf(sec.el) : heuristicEntriesOf(sec.el);
}

function sectionAddButton(sec: DetectedSection): HTMLButtonElement | null {
  return sec.mode === "workday" ? addButton(sec.el) : heuristicAddButton(sec.el);
}

/** The section with this id now on the page, or null (the page may have re-rendered it). */
function refind(root: ParentNode, id: string, mode: SectionMode, hintEl?: HTMLElement): DetectedSection | null {
  if (mode === "workday") {
    const s = findSections(root).find(x => x.id === id);
    return s ? { ...s, mode: "workday" } : null;
  }
  if (hintEl && hintEl.isConnected) {
    return { el: hintEl, id, name: clean(sectionOwnHeading(hintEl), MAX_NAME), mode: "heuristic" };
  }
  return findHeuristicSections(root).find(s => s.id === id) ?? null;
}

const pressable = (b: Element | null): b is HTMLButtonElement =>
  b !== null && b.isConnected && !b.hasAttribute("disabled") && b.getAttribute("aria-disabled") !== "true";

// --- what Fill created, for the sweep and for Undo ------------------------------------------------------------

/** One field of an entry as read: its label, and what it holds (a file field: how many files it has). */
interface FieldState { label: string; value: string; els: readonly Element[] }
interface Snapshot { fields: FieldState[]; /** Uploaded-file items shown inside the entry, whatever input they belong to. */ items: number }

/**
 * An entry Fill pressed Add for, found again by its section's and its own heading id (never by element on Workday: the page
 * may re-render the section on any press), with what it held right after it rendered. An entry is "untouched" while it
 * still reads exactly that: the baseline is whatever the page itself puts in a new entry (a lone checkbox reads "no",
 * a select its default), so an entry is never judged by being empty.
 */
interface Created {
  root: ParentNode;
  mode: SectionMode;
  sectionId: string;
  panelId: string;
  n: number;
  name: string;
  /** Heuristic mode keeps the live section/entry elements so removal and undo track the exact sibling container. */
  sectionEl?: HTMLElement;
  entryEl?: HTMLElement;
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
  if (c.mode === "heuristic") {
    if (c.entryEl && c.entryEl.isConnected) return { el: c.entryEl, n: c.n, id: c.panelId };
    return null;
  }
  const sec = refind(c.root, c.sectionId, "workday");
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
  /** The page's host: Add and Delete are pressed on a Workday host only (isWorkdayHost). */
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
   * The page these entries belong to (origin and path). A Workday tab moves between applications without a reload, and the
   * next one reuses the same panel ids: a record made on another page is dropped, never pressed, swept or counted.
   */
  where?: string;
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

const bareLabel = (info: FieldInfo): string => {
  const base = normalizeLabel(stripEntryMark(info.label));
  const pre = info.sectionPrefix ? normalizeLabel(info.sectionPrefix) : "";
  return pre && base.startsWith(pre + " ") ? base.slice(pre.length + 1).trim() : base;
};
const keyOf = (r: FieldRef): string => r.info.kind + "|" + bareLabel(r.info);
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
function ownerSectionOf(x: Element, allSections: readonly DetectedSection[], mode: SectionMode): Element | null {
  if (mode === "workday") return sectionGroupOf(x);
  for (const s of allSections) if (s.el.contains(x)) return s.el;
  return null;
}

function deciding(first: readonly FieldRef[], page: readonly FieldRef[], sec: DetectedSection, allSections: readonly DetectedSection[]): Deciding {
  const outside = new Set(page.filter(r => r.els.some(x => { const g = ownerSectionOf(x, allSections, sec.mode); return g !== null && g !== sec.el; })).map(keyOf));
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
 * Press Delete on an entry and wait for it to go (found again by id on Workday, or disconnected on heuristic sections);
 * true when it is gone. False when there is no Delete, the host is not allowed for its mode, or the page kept the entry.
 */
async function removeEntry(ops: EntryOps, c: Created): Promise<boolean> {
  const e = findEntry(c);
  if (!e) return true;
  const del = c.mode === "workday"
    ? (isWorkdayHost(ops.host) ? deleteButton(e.el) : null)
    : (canRunHeuristic(ops.host, ops.root) ? heuristicDeleteButton(e.el) : null);
  if (!pressable(del)) return false;
  ops.click(del);
  return waitFor(() => findEntry(c) === null, ENTRY_LIMITS.goneMs, ops.root as unknown as Node);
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
 * Acts only for a Fill the person started (`trigger === "fill"`): Workday hosts (via `classifyHost`) use the fast Workday
 * path; classified non-Workday ATS hosts and custom career application forms use the heuristic repeating-section path.
 */
export async function runEntries(deps: EntriesDeps, trigger: Trigger): Promise<EntriesResult> {
  const result: EntriesResult = { added: 0, notes: [] };
  if (trigger !== "fill" || (!isWorkdayHost(deps.host) && !canRunHeuristic(deps.host, deps.root))) return result;
  onPage(deps.where);
  adoptLeftovers(deps);
  const start = Date.now();
  const end = start + Math.max(0, Math.min(ENTRY_LIMITS.capMs, PROMPT_TIMING.total - deps.budget.spent, (deps.until ?? Infinity) - start));
  const left = (): number => end - Date.now();
  let adds = 0;

  /** Track the new entries with what they hold now. */
  const claim = (sec: DetectedSection, fresh: readonly WdEntry[]): Created[] =>
    fresh.map(e => {
      let baseline: Snapshot | null = null;
      try { baseline = snapshotOf(deps, e.el); } catch { /* unread: never taken for untouched */ }
      const c: Created = {
        root: deps.root,
        mode: sec.mode,
        sectionId: sec.id,
        panelId: e.id,
        n: e.n,
        name: sec.name,
        ...(sec.mode === "heuristic" ? { sectionEl: sec.el, entryEl: e.el } : {}),
        baseline,
        ...(deps.where !== undefined ? { where: deps.where } : {}),
      };
      created.push(c);
      return c;
    });

  /** Press Add once and wait for the new entries and their fields: the entries (tracked), or why there are none. */
  const press = async (target: DetectedSection): Promise<{ entries: Created[] } | { why: string }> => {
    const s = refind(deps.root, target.id, target.mode, target.el);
    const add = s ? sectionAddButton(s) : null;
    if (!s || !pressable(add)) return { why: "the page's Add button is not available" };
    if (adds >= ENTRY_LIMITS.adds) return { why: "stopped at the limit of entries added in one Fill: press Fill again" };
    if (left() <= 0) return { why: "ran out of time adding entries: press Fill again" };
    const beforeEntries = sectionEntriesOf(s);
    const beforeIds = new Set(beforeEntries.map(e => e.id));
    const beforeEls = new Set<Element>(beforeEntries.map(e => e.el));
    const beforeParent = beforeEntries[0]?.el.parentElement ?? null;
    const fresh = (): WdEntry[] => {
      const now = refind(deps.root, target.id, target.mode, s.el);
      if (!now) return [];
      const list = sectionEntriesOf(now);
      if (now.mode === "workday") return list.filter(e => !beforeIds.has(e.id));
      return list.filter(e => !beforeEls.has(e.el) && (beforeParent === null || e.el.parentElement === beforeParent));
    };
    adds++;
    deps.click(add);
    let shown: boolean;
    try {
      shown = await waitFor(() => {
        const f = fresh();
        return f.length > 0 && f.every(e => deps.scan(e.el).length > 0);
      }, Math.min(ENTRY_LIMITS.appearMs, Math.max(0, left())), deps.root as unknown as Node);
    } catch (e) {
      for (const x of claim(s, fresh())) await dropEntry(deps, x); // an error must not leave the entry just made
      throw e;
    }
    const sec = refind(deps.root, target.id, target.mode, s.el) ?? s;
    const got = claim(sec, fresh());
    if (got.length === 0) return { why: "the page did not show a new entry: press Fill again" };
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
  const noMoreAdds = new Set<string>();
  const say = (id: string, text: string): void => { parts.set(id, [...(parts.get(id) ?? []), text]); };
  const kept = (id: string, n: number): void => { made.set(id, (made.get(id) ?? 0) + n); result.added += n; };
  const count = (target: DetectedSection): number => {
    const s = refind(deps.root, target.id, target.mode, target.el) ?? target;
    return sectionEntriesOf(s).length;
  };

  const pending = new Map<string, Created[]>(); // probes pressed, not yet judged
  const dropPending = async (): Promise<void> => {
    for (const cs of pending.values()) for (const c of cs) await dropEntry(deps, c).catch(() => false); // an error does not leave a probe it could not judge
    pending.clear();
  };

  /**
   * First pass, one section at a time: a section with no entry gets one press of Add. Every empty section is probed before any
   * is judged or topped up, so the judgement sees which fields the sections share (a "Description" asked by Work Experience and by
   * Education is the same question at the same entry number, and must not keep an Education entry, or count entries, for either).
   * Heuristic empty sections are probed only when their heading matches the repeating-section allowlist; if no Delete control
   * can be verified on the probed entry, further additions on that section are skipped with a clear user-facing note.
   */
  const probe = async (first: DetectedSection): Promise<void> => {
    const sec = refind(deps.root, first.id, first.mode, first.el);
    if (!sec || sectionEntriesOf(sec).length > 0) return;
    if (sec.mode === "heuristic" && !isRepeatingSectionHeading(sec.name)) return;
    const memoKey = deps.page === undefined || deps.bankKey === undefined ? "" : deps.page + "\u0000" + first.id;
    if (memoKey && noAnswers.get(memoKey) === deps.bankKey) { say(first.id, "no saved entries (not looked for again on this page: save more answers or reload the page to check again)"); return; }
    const r = await press(sec);
    if ("why" in r) { say(first.id, r.why); return; }
    if (sec.mode === "heuristic") {
      const hasDelete = r.entries.some(c => {
        const e = findEntry(c);
        return e !== null && pressable(heuristicDeleteButton(e.el));
      });
      if (!hasDelete) {
        noMoreAdds.add(first.id);
        say(first.id, "no Delete control found after probe; stopped adding entries");
      }
    }
    pending.set(first.id, r.entries);
  };

  /** What decides each section's entries, from the page with every probe on it (see deciding()). */
  const plan = new Map<string, Deciding>();

  /** A probe stays when the section's deciding fields read a saved answer as entry 1 (the numbering the page gave it); else it is deleted again. */
  const judge = async (first: DetectedSection, pageRefs: readonly FieldRef[]): Promise<void> => {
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
  const topUp = async (first: DetectedSection, allSections: readonly DetectedSection[]): Promise<void> => {
    if (noMoreAdds.has(first.id)) return;
    const sec = refind(deps.root, first.id, first.mode, first.el);
    if (!sec) return;
    const initialEntries = sectionEntriesOf(sec);
    let k = initialEntries.length;
    if (k === 0) return;
    const pageRefs = deps.scan(deps.root);
    const first1 = inside(pageRefs, initialEntries[0]!.el);
    const d = plan.get(first.id) ?? deciding(first1, pageRefs, sec, allSections);
    const want = wanted(poolOf(first1, d), d.need, deps.usable);
    while (k < want) {
      const r = await press(sec);
      if ("why" in r) { say(first.id, r.why); return; }
      kept(first.id, r.entries.length);
      k = count(sec);
    }
  };

  const run = async (): Promise<void> => {
    const sections = detectSections(deps.root, deps.host);
    try {
      for (const first of sections) await probe(first);
      const pageRefs = deps.scan(deps.root);
      for (const first of sections) {
        const sec = refind(deps.root, first.id, first.mode, first.el);
        const entries = sec ? sectionEntriesOf(sec) : [];
        if (sec && entries.length > 0) plan.set(first.id, deciding(inside(pageRefs, entries[0]!.el), pageRefs, sec, sections));
      }
      for (const first of sections) await judge(first, pageRefs);
      for (const first of sections) await topUp(first, sections);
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
