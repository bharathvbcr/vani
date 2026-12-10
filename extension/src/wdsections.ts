// Universal heuristic repeating-section detector (with Workday ARIA fast-path).
// Identifies repeating section boundaries, entry containers, and safe Add / Delete buttons using
// ARIA roles, heading proximity, button wording, and repeated DOM structure across Workday,
// major ATS portals (Greenhouse, Lever, Ashby, iCIMS, SmartRecruiters), and custom HTML forms.
// Reads only through parentElement, children, localName/tagName, matches, getAttribute, hasAttribute,
// contains, textContent, and querySelectorAll so both real browser DOM and fake DOM tests run it.
import { canonicalSection } from "./sections";

export interface WdEntry {
  el: HTMLElement;
  /** Entry counter (Workday panel id counter, or 1-based ordinal for heuristic entries). */
  n: number;
  /** Stable identifier to find this entry again after the page re-renders. */
  id: string;
}

export interface DetectedSection {
  el: HTMLElement;
  /** Stable identifier for this section (Workday aria-labelledby, element id, or synthetic key). */
  id: string;
  /** Display heading text (trimmed, capped at 40 chars). */
  name: string;
  /** Canonical section category ("work_experience", "education", ...). */
  canonical: string;
  /** True when matched via Workday's explicit ARIA section markers. */
  workday: boolean;
}

export const GROUP = "[role=group][aria-labelledby]";
const CONTROL_SEL = "input, select, textarea, [role=combobox], [contenteditable=true]";
const BUTTON_SEL = "button, [role=button], input[type=button]";
const HEADING_SEL = "h1, h2, h3, h4, h5, h6, legend, [role=heading]";
const MAX_SECTION_NAME = 40;

const tagOf = (el: Element): string => ((el as { localName?: string }).localName || el.tagName || "").toLowerCase();
const normText = (s: string | null | undefined): string => (s ?? "").replace(/\s+/g, " ").trim().toLowerCase();
const cleanName = (s: string | null | undefined, max = MAX_SECTION_NAME): string => (s ?? "").replace(/\s+/g, " ").trim().slice(0, max);

/** Words that identify submit, navigation, save, or unrelated action buttons that must NEVER be clicked. */
const EXCLUDED_TEXT = /\b(submit|continue|next|back|previous|prev|save|apply|send|finish|complete|review|cancel|close|sign\s+in|log\s+in|sign\s+out|log\s+out|register|upload|download|search|filter|reset|clear|skip|edit|share|print|help|menu|home|confirm|publish|post|checkout|pay)\b/i;
const EXCLUDED_ID = /(?:^|[-_\s])(submit|continue|next|back|prev|previous|save|apply|send|finish|complete|review|cancel|close|signin|login|signout|logout|register|upload|download|search|filter|reset|clear|skip|nav|navigation)(?:$|[-_\s])/i;

/** Positive wording for an Add-entry button. */
const SECTION_NOUN = "(?:entry|item|row|record|position|role|job|employer|work|experience|work\\s+experience|employment|employment\\s+history|education|school|degree|language|certification|certificate|license|website|link|project|reference|skill|award|volunteer|volunteering|history)";
const ADD_TEXT = new RegExp(`^(?:\\+\\s*)?(?:add(?:\\s+(?:another|more|new|a|an)(?:\\s+${SECTION_NOUN})?|\\s+${SECTION_NOUN})?|new\\s+${SECTION_NOUN}|insert\\s+(?:row|entry))$`, "i");
const ADD_ID = /^(?:add[-_]?(?:button|another|entry|item|row|experience|education|position|school|language|certification|website|project|reference|section))$/i;

/** Positive wording for a Delete/Remove-entry button. */
const DELETE_TEXT = new RegExp(`^(?:delete|remove)(?:\\s+(?:this(?:\\s+${SECTION_NOUN})?|${SECTION_NOUN}|\\d+))?$`, "i");
const DELETE_ID = /^(?:delete|remove)[-_]?(?:button|entry|item|row|btn)?$/i;

const ENTRY_CLASS_OR_ID = /(?:^|[-_\s])(entry|item|row|card|block|repeat|repeatable|experience|education|employment|position|school)(?:[-_\s]?(item|entry|row|card|block|group|container))?(?:$|[-_\s])/i;

/** Whether `el` sits inside a navigation, header, or footer landmark. */
function inNavigationLandmark(el: Element): boolean {
  for (let n: Element | null = el.parentElement; n; n = n.parentElement) {
    const tag = tagOf(n);
    if (tag === "nav" || tag === "header" || tag === "footer") return true;
    const role = normText(n.getAttribute("role"));
    if (role === "navigation" || role === "banner" || role === "contentinfo") return true;
  }
  return false;
}

/**
 * True when `el` is a submit, continue, next, save, navigation, link, or unrelated action button
 * that the heuristic engine must strictly exclude.
 */
export function isExcludedActionButton(el: Element): boolean {
  const tag = tagOf(el);
  if (tag === "a" || el.hasAttribute("href")) return true;
  const type = normText(el.getAttribute("type"));
  if (type === "submit" || type === "reset") return true;
  if (inNavigationLandmark(el)) return true;
  const text = normText(el.textContent);
  const aria = normText(el.getAttribute("aria-label"));
  const title = normText(el.getAttribute("title"));
  if (EXCLUDED_TEXT.test(text) || EXCLUDED_TEXT.test(aria) || EXCLUDED_TEXT.test(title)) return true;
  for (const attr of ["data-automation-id", "data-testid", "data-qa", "name", "id"]) {
    const v = el.getAttribute(attr);
    if (v && EXCLUDED_ID.test(v)) return true;
  }
  return false;
}

function isButtonCandidate(el: Element): boolean {
  const tag = tagOf(el);
  if (tag === "button") return true;
  if (tag === "input" && normText(el.getAttribute("type")) === "button") return true;
  if (normText(el.getAttribute("role")) === "button" && tag !== "a" && !el.hasAttribute("href")) return true;
  return false;
}

/** True when `el` is a safe, non-excluded Add-entry button. */
export function isAddButton(el: Element): boolean {
  if (!isButtonCandidate(el) || isExcludedActionButton(el)) return false;
  for (const attr of ["data-automation-id", "data-testid", "data-qa"]) {
    const v = el.getAttribute(attr);
    if (v && ADD_ID.test(v.trim())) return true;
  }
  const text = normText(el.textContent);
  const aria = normText(el.getAttribute("aria-label"));
  const val = normText(el.getAttribute("value"));
  const candidates = [text, aria, val].filter(s => s.length > 0 && s.length <= 60);
  return candidates.some(s => ADD_TEXT.test(s));
}

/** True when `el` is a safe, non-excluded Delete/Remove-entry button. */
export function isDeleteButton(el: Element): boolean {
  if (!isButtonCandidate(el) || isExcludedActionButton(el)) return false;
  for (const attr of ["data-automation-id", "data-testid", "data-qa"]) {
    const v = el.getAttribute(attr);
    if (v && DELETE_ID.test(v.trim())) return true;
  }
  const text = normText(el.textContent);
  const aria = normText(el.getAttribute("aria-label"));
  const title = normText(el.getAttribute("title"));
  const candidates = [text, aria, title].filter(s => s.length > 0 && s.length <= 60);
  return candidates.some(s => DELETE_TEXT.test(s));
}

/** True if `container` holds a submit button (so we avoid treating the whole form as a single repeating section). */
function containsSubmitButton(container: Element): boolean {
  for (const el of Array.from(container.querySelectorAll("button, input"))) {
    const tag = tagOf(el);
    const type = normText(el.getAttribute("type"));
    if (type === "submit") return true;
    if (tag === "button") {
      const text = normText(el.textContent);
      if (/^(submit|submit\s+application|apply|apply\s+now|save\s+and\s+continue|continue|next)$/.test(text)) return true;
    }
  }
  return false;
}

/** The heading id of a Workday section group ("<Name>-section"), or "" when this group is not one. */
export const sectionIdOf = (g: Element): string => {
  const id = g.getAttribute("aria-labelledby") ?? "";
  return id.endsWith("-section") ? id : "";
};

/** The element with this id inside `scope`, or null (an id is looked up in the scope, never in the whole page). */
export function byId(scope: Element, id: string): HTMLElement | null {
  if (!id) return null;
  for (const e of Array.from(scope.querySelectorAll<HTMLElement>("[id]"))) if (e.getAttribute("id") === id) return e;
  return null;
}

/** Whether `el` is a Workday section group or a heuristic repeating section container. */
function isWorkdaySection(g: Element): boolean {
  return g.matches(GROUP) && sectionIdOf(g) !== "";
}

/** The nearest Workday section group an element is inside, or null. */
export function workdaySectionGroupOf(el: Element | null): Element | null {
  for (let n: Element | null = el; n; n = n.parentElement) if (isWorkdaySection(n)) return n;
  return null;
}

/** Extract heading text associated with a container (ARIA label, heading child, legend, or preceding sibling heading). */
export function sectionHeadingOf(sec: Element): string {
  const wdId = sectionIdOf(sec);
  if (wdId) {
    return cleanName(byId(sec, wdId)?.textContent) || cleanName(wdId.replace(/-section$/, "").replace(/-+/g, " "));
  }
  const labelledBy = sec.getAttribute("aria-labelledby") ?? "";
  if (labelledBy) {
    const target = byId(sec, labelledBy) ?? (sec.parentElement ? byId(sec.parentElement, labelledBy) : null);
    const txt = cleanName(target?.textContent);
    if (txt) return txt;
  }
  const ariaLabel = cleanName(sec.getAttribute("aria-label"));
  if (ariaLabel) return ariaLabel;
  // Direct or shallow heading child (not inside a nested entry with controls).
  for (const c of Array.from(sec.children)) {
    if (c.matches(HEADING_SEL)) {
      const txt = cleanName(c.textContent);
      if (txt) return txt;
    }
    if (!c.querySelectorAll(CONTROL_SEL).length) {
      for (const h of Array.from(c.querySelectorAll(HEADING_SEL))) {
        const txt = cleanName(h.textContent);
        if (txt) return txt;
      }
    }
  }
  // Preceding sibling heading.
  const parent = sec.parentElement;
  if (parent) {
    const siblings = Array.from(parent.children);
    const idx = siblings.indexOf(sec);
    if (idx > 0) {
      const prev = siblings[idx - 1]!;
      if (prev.matches(HEADING_SEL)) {
        const txt = cleanName(prev.textContent);
        if (txt) return txt;
      }
    }
  }
  return "";
}

/** Infer a section name from an Add button's wording ("Add Work Experience" -> "Work Experience"), or "". */
function sectionNameFromAddButton(btn: Element): string {
  const raw = cleanName(btn.textContent) || cleanName(btn.getAttribute("aria-label"));
  const m = /^(?:\+\s*)?(?:add|new|insert)\s+(?:another\s+|more\s+|new\s+|a\s+|an\s+)?(.+)$/i.exec(raw);
  if (!m) return "";
  const rest = m[1]!.trim();
  if (/^(entry|item|row|record|more|another)$/i.test(rest)) return "";
  return cleanName(rest);
}

/** The Add button belonging directly to `sec` (not a nested section's), or null. */
export function addButtonOf(sec: Element): HTMLButtonElement | null {
  if (isWorkdaySection(sec)) {
    for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>("button"))) {
      if (b.getAttribute("data-automation-id") === "add-button" && workdaySectionGroupOf(b) === sec && !isExcludedActionButton(b)) return b;
    }
    return null;
  }
  for (const b of Array.from(sec.querySelectorAll<HTMLButtonElement>(BUTTON_SEL))) {
    if (isAddButton(b)) return b;
  }
  return null;
}

/** The Delete button of an entry (Workday heading row first, then heuristic Delete/Remove button inside entry). */
export function deleteButtonOf(entry: HTMLElement): HTMLButtonElement | null {
  const labelledBy = entry.getAttribute("aria-labelledby") ?? "";
  if (/-\d+-panel$/.test(labelledBy)) {
    const head = byId(entry, labelledBy);
    const row = head?.parentElement;
    if (!row) return null;
    for (const b of Array.from(row.querySelectorAll<HTMLButtonElement>("button"))) {
      if (normText(b.textContent) === "delete" && !isExcludedActionButton(b)) return b;
    }
    return null;
  }
  const matches: HTMLButtonElement[] = [];
  for (const b of Array.from(entry.querySelectorAll<HTMLButtonElement>(BUTTON_SEL))) {
    if (isDeleteButton(b)) matches.push(b);
  }
  return matches.length === 1 ? matches[0]! : matches[0] ?? null;
}

/** Walk up from an Add button to find its tightest heuristic repeating-section container. */
function heuristicContainerForAdd(btn: Element, claimed: ReadonlySet<Element>): { el: HTMLElement; name: string } | null {
  let fallback: { el: HTMLElement; name: string } | null = null;
  let cur: Element | null = btn.parentElement;
  for (let depth = 0; cur && depth < 6; depth++, cur = cur.parentElement) {
    const tag = tagOf(cur);
    if (tag === "body" || tag === "html") break;
    if (claimed.has(cur) || isWorkdaySection(cur)) break;
    // Do not swallow another Add button or a submit button.
    const otherAdd = Array.from(cur.querySelectorAll(BUTTON_SEL)).some(b => b !== btn && isAddButton(b));
    if (otherAdd) break;
    if (containsSubmitButton(cur)) break;

    const heading = sectionHeadingOf(cur);
    if (heading) return { el: cur as HTMLElement, name: heading };

    // A semantic container (section/fieldset/group/region) with an Add button that names the section ("Add Experience").
    const btnName = sectionNameFromAddButton(btn);
    if (!fallback && btnName && (tag === "section" || tag === "fieldset" || tag === "article" || cur.getAttribute("role") === "group" || cur.getAttribute("role") === "region" || cur.hasAttribute("data-section"))) {
      fallback = { el: cur as HTMLElement, name: btnName };
    }
  }
  return fallback;
}

/** Every repeating section on the page (Workday explicit + universal heuristic), in document order. */
export function findAllSections(root: ParentNode): DetectedSection[] {
  const out: DetectedSection[] = [];
  const seenIds = new Set<string>();
  const claimedEls = new Set<Element>();

  // 1. Workday explicit sections (highest confidence, preserves exact Workday behavior).
  for (const g of Array.from(root.querySelectorAll<HTMLElement>(GROUP))) {
    const id = sectionIdOf(g);
    if (!id || seenIds.has(id) || workdaySectionGroupOf(g) !== g || !addButtonOf(g)) continue;
    seenIds.add(id);
    claimedEls.add(g);
    const name = cleanName(byId(g, id)?.textContent);
    const canon = canonicalSection(name || id);
    out.push({ el: g, id, name, canonical: canon, workday: true });
  }

  // 2. Universal heuristic repeating sections (ARIA, heading proximity, button wording, repeated DOM structure).
  const canonCounts = new Map<string, number>();
  for (const btn of Array.from(root.querySelectorAll<HTMLElement>(BUTTON_SEL))) {
    if (!isAddButton(btn)) continue;
    if (workdaySectionGroupOf(btn) !== null) continue;
    if ([...claimedEls].some(c => c.contains(btn))) continue;
    const found = heuristicContainerForAdd(btn, claimedEls);
    if (!found) continue;
    if ([...claimedEls].some(c => c.contains(found.el) || found.el.contains(c))) continue;
    const canon = canonicalSection(found.name);
    const keyBase = canon || "section";
    const occ = (canonCounts.get(keyBase) ?? 0) + 1;
    canonCounts.set(keyBase, occ);
    const explicitId = found.el.getAttribute("id") || found.el.getAttribute("aria-labelledby") || "";
    const id = explicitId && !seenIds.has(explicitId) ? explicitId : `hsec:${keyBase}#${occ}`;
    if (seenIds.has(id)) continue;
    seenIds.add(id);
    claimedEls.add(found.el);
    out.push({ el: found.el, id, name: found.name, canonical: canon, workday: false });
  }

  return out;
}

/** The section group an element is inside (Workday or heuristic, nearest one, the element itself included), or null. */
export function sectionGroupOf(el: Element | null): Element | null {
  const wd = workdaySectionGroupOf(el);
  if (wd) return wd;
  if (!el) return null;
  let cur: Element | null = el;
  for (let depth = 0; cur && depth < 8; depth++, cur = cur.parentElement) {
    const tag = tagOf(cur);
    if (tag === "body" || tag === "html") break;
    if (containsSubmitButton(cur)) break;
    const adds = Array.from(cur.querySelectorAll(BUTTON_SEL)).filter(isAddButton);
    if (adds.length === 1 && (sectionHeadingOf(cur) !== "" || sectionNameFromAddButton(adds[0]!) !== "")) {
      return cur;
    }
  }
  return null;
}

function hasControls(el: Element): boolean {
  return el.querySelectorAll(CONTROL_SEL).length > 0;
}

const LIST_WRAPPER_CLASS = /(?:^|[-_\s])(list|lists|entries|items|rows|cards|blocks|wrapper|section|sections|collection)(?:$|[-_\s])/i;

function looksLikeEntryContainer(el: Element): boolean {
  const tag = tagOf(el);
  if (tag === "fieldset" || tag === "article" || tag === "li") return true;
  if (normText(el.getAttribute("role")) === "group") return true;
  if (el.hasAttribute("data-entry") || el.hasAttribute("data-index") || el.hasAttribute("data-item") || el.hasAttribute("data-row")) return true;
  const cls = el.getAttribute("class") ?? "";
  const auto = el.getAttribute("data-automation-id") ?? el.getAttribute("data-testid") ?? "";
  if (LIST_WRAPPER_CLASS.test(cls) && !/(?:^|[-_\s])(entry|item|row|card|block)(?:$|[-_\s])/i.test(cls)) return false;
  return ENTRY_CLASS_OR_ID.test(cls) || ENTRY_CLASS_OR_ID.test(auto);
}

/** Find heuristic entry containers inside a non-Workday section container. */
function heuristicEntriesOf(sec: Element): WdEntry[] {
  const addBtn = addButtonOf(sec);
  const containsAdd = (el: Element): boolean => addBtn !== null && (el === addBtn || el.contains(addBtn));
  const secId = sec.getAttribute("id") || sec.getAttribute("aria-labelledby") || canonicalSection(sectionHeadingOf(sec)) || "hsec";

  // Pass 1: explicit semantic/class entry containers (not list wrappers, not containing Add button, holding form controls).
  const explicit: HTMLElement[] = [];
  const walkExplicit = (node: Element): void => {
    for (const c of Array.from(node.children)) {
      if (containsAdd(c)) { walkExplicit(c); continue; }
      const childEntries = Array.from(c.children).some(k => !containsAdd(k) && looksLikeEntryContainer(k) && hasControls(k));
      if (!childEntries && looksLikeEntryContainer(c) && hasControls(c)) {
        explicit.push(c as HTMLElement);
        continue;
      }
      walkExplicit(c);
    }
  };
  walkExplicit(sec);
  if (explicit.length > 0) {
    return explicit.map((el, i) => ({
      el,
      n: i + 1,
      id: el.getAttribute("id") || el.getAttribute("data-entry-id") || el.getAttribute("data-index") || `${secId}#entry-${i + 1}`,
    }));
  }

  // Pass 2: repeated sibling DOM structure (or single sibling container beside the Add button holding controls).
  const findSiblingGroup = (node: Element): HTMLElement[] => {
    const kids = Array.from(node.children).filter(c => !c.matches(HEADING_SEL) && !containsAdd(c) && hasControls(c));
    if (kids.length >= 2) {
      // Group by tagName: if multiple siblings share the same tag and each holds controls, they are repeating entries.
      const byTag = new Map<string, HTMLElement[]>();
      for (const k of kids) {
        const t = tagOf(k);
        if (t === "input" || t === "select" || t === "textarea" || t === "label") continue;
        byTag.set(t, [...(byTag.get(t) ?? []), k as HTMLElement]);
      }
      for (const group of byTag.values()) {
        if (group.length >= 2) return group;
      }
    }
    // Descend into a single list wrapper (e.g. <div class="entries"> holding entry divs).
    for (const c of Array.from(node.children)) {
      if (containsAdd(c) || c.matches(HEADING_SEL)) continue;
      const t = tagOf(c);
      if (t === "input" || t === "select" || t === "textarea" || t === "label") continue;
      const inner = findSiblingGroup(c);
      if (inner.length > 0) return inner;
    }
    // Single container beside the Add button that holds controls (e.g. 1 initial entry before Add is pressed).
    if (kids.length === 1) {
      const only = kids[0]!;
      const t = tagOf(only);
      if (t !== "input" && t !== "select" && t !== "textarea" && t !== "label") {
        return [only as HTMLElement];
      }
    }
    return [];
  };

  const siblings = findSiblingGroup(sec);
  return siblings.map((el, i) => ({
    el,
    n: i + 1,
    id: el.getAttribute("id") || el.getAttribute("data-entry-id") || el.getAttribute("data-index") || `${secId}#entry-${i + 1}`,
  }));
}

/** A section's entries in document order. Their position in this list is the entry number a saved answer is keyed by. */
export function entriesOf(sec: Element): WdEntry[] {
  if (isWorkdaySection(sec)) {
    const out: WdEntry[] = [];
    for (const g of Array.from(sec.querySelectorAll<HTMLElement>(GROUP))) {
      const m = /-(\d+)-panel$/.exec(g.getAttribute("aria-labelledby") ?? "");
      if (m && workdaySectionGroupOf(g) === sec) out.push({ el: g, n: Number(m[1]), id: g.getAttribute("aria-labelledby") ?? "" });
    }
    return out;
  }
  return heuristicEntriesOf(sec);
}

export interface WdPanel {
  /** The entry's container. */
  entry: Element;
  /** The section container it is in. */
  section: Element;
  /** The entry's 1-based position among its section's entries, in document order. */
  ordinal: number;
  /** Canonical section category ("work_experience", "education", ...), or "". */
  canonicalSection?: string;
}

/**
 * The entry an element is in and its position in its section, or null when it is in none.
 * Works for both Workday ARIA panels and universal heuristic repeating sections.
 * `cache` holds the entries of sections already listed: one scan asks about every field.
 */
export function panelOf(el: Element | null, cache: Map<Element, WdEntry[]> = new Map()): WdPanel | null {
  // 1. Workday fast-path.
  for (let n: Element | null = el; n; n = n.parentElement) {
    if (!n.matches(GROUP) || !/-\d+-panel$/.test(n.getAttribute("aria-labelledby") ?? "")) continue;
    const section = workdaySectionGroupOf(n.parentElement);
    if (!section) return null;
    let list = cache.get(section);
    if (!list) cache.set(section, list = entriesOf(section));
    const i = list.findIndex(e => e.el === n);
    if (i < 0) return null;
    const canon = canonicalSection(sectionHeadingOf(section));
    return { entry: n, section, ordinal: i + 1, ...(canon ? { canonicalSection: canon } : {}) };
  }

  // 2. Universal heuristic section path.
  if (!el) return null;
  const section = sectionGroupOf(el);
  if (!section || isWorkdaySection(section)) return null;
  let list = cache.get(section);
  if (!list) cache.set(section, list = entriesOf(section));
  const i = list.findIndex(e => e.el.contains(el));
  if (i < 0) return null;
  const heading = sectionHeadingOf(section) || sectionNameFromAddButton(addButtonOf(section) ?? section);
  const canon = canonicalSection(heading);
  return { entry: list[i]!.el, section, ordinal: i + 1, ...(canon ? { canonicalSection: canon } : {}) };
}
