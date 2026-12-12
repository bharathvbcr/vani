// Read the questions on an application form from the DOM: native controls,
// ARIA widgets (combobox, listbox, radio, checkbox, switch), contenteditable
// editors, open shadow roots and same-origin iframes. Radio/checkbox groups,
// split dates and split phone numbers each become one field. Everything here
// is realm-safe (tag names, not instanceof) because iframe elements belong to
// another window's constructors.
import type { FieldInfo, FieldKind } from "./types";
import { normalizeLabel } from "./normalize";
import { classify } from "./classify";
import { maxLengthOf } from "./guards";
import { inPromptPopup, isPromptInput, promptBox, promptIsMulti, promptValue } from "./workdayprompt";
import {
  type DatePart, type PanelCtx, assignSections, composeDate, composePhone, datePartRole, isPhoneCode, isPhoneNumber, stripEntryMark,
} from "./sections";
import { type WdEntry, byId, panelOf, sectionIdOf } from "./wdsections";
import { hasHiddenOrDisabledAncestor, readsAsApplicationDoc, uploadRoot, uploadSeen, uploadWidget } from "./wdupload";

export type Widget = "native" | "combobox" | "aria-radio" | "aria-checkbox" | "contenteditable" | "split-date" | "split-phone" | "button-group";

export interface FieldRef {
  info: FieldInfo;
  /** The control, every member of a radio/checkbox group, or every part of a split field, in order. */
  els: HTMLElement[];
  widget: Widget;
  /** Why this cannot be driven (shown as "manual"); empty when it can. */
  manual: string;
  /** For split fields: the role of each element in `els` ("month"|"day"|"year", "code"|"number"). */
  parts?: string[];
  /**
   * Set when the field is inside one of Workday's repeatable-section entries (wdsections.ts): the entry's position in its
   * section, which is the number in the field's "(vani section n)" label. Never sent anywhere: FieldInfo is the wire shape.
   */
  entry?: EntryOf;
}

export interface EntryOf {
  /** The section's heading id ("Work-Experience-section"). */
  section: string;
  /** The entry's 1-based position among its section's entries. */
  n: number;
  /** The label occurs more than once in this entry (two "Year" controls): it cannot say which entry a saved answer is for. */
  repeated?: true;
}

export interface FormScan {
  refs: FieldRef[];
  /** Every document or shadow root walked, so callers can listen and observe in each. */
  roots: ParentNode[];
  /** True when a cap stopped the scan: `refs` is a sample, not the whole page. */
  capped: boolean;
  /** Controls seen after the field cap (at least this many were not read). */
  unread: number;
  /** The element or time budget ran out before the whole tree was walked. */
  nodesCapped: boolean;
}

const SKIP_TYPES = new Set(["hidden", "submit", "button", "reset", "image"]);
const QUESTION_CONTAINER = /(question|field|form-group|formgroup|form-item|input-wrapper|application-|custom-question)/i;
export const MAX_FIELDS = 500;
export const MAX_SCAN_NODES = 40_000;
const MAX_SCAN_MS = 1500;
const MAX_DEPTH = 6;
export const MAX_LABEL = 300;
const CANDIDATE = "input, select, textarea, button[aria-haspopup=listbox], button[aria-pressed], button[type=button], [contenteditable], [role=combobox], [role=listbox], [role=radio], [role=checkbox], [role=switch]";
const MAX_BUTTON_GROUP_SIZE = 6;
const MAX_BUTTON_OPTION_LABEL = 60;
const EXCLUDED_BUTTON_ROLES = new Set(["tab", "menuitem", "menuitemradio", "menuitemcheckbox", "option", "link", "treeitem", "gridcell", "combobox", "listbox", "radio", "checkbox", "switch"]);
const EXCLUDED_BUTTON_ANCESTOR = "[role=toolbar], [role=tablist], [role=menubar], [role=menu], nav, header, footer";
const NON_CHOICE_BUTTON_LABEL = /^(submit|apply(\s+now)?|send(\s+application)?|next|continue|back|previous|prev|cancel|close|dismiss|done|ok|save(\s+and\s+continue|\s+draft)?|skip|review|attach(\s+.*)?|upload(\s+.*)?|choose\s+file|browse|import(\s+.*)?|autofill(\s+.*)?|add(\s+.*)?|remove(\s+.*)?|delete(\s+.*)?|edit|clear|reset|search|sign\s+in|log\s+in|sign\s+out|log\s+out|learn\s+more|show\s+more|show\s+less|view\s+more)$/i;
const ACTIVE_CLASS_TOKEN = /(?:^|[-_])(active|selected|checked|pressed|current)(?:[-_]|$)|(?:^|[^a-z])(Active|Selected|Checked|Pressed)$/;
const REQUIRED_LABEL_MARK = /\*\s*$|\(\s*required\s*\)|\brequired\s*$/i;
const REQUIRED_CLASS_TOKEN = /(?:^|[-_\s])required(?:$|[-_\s])/i;
const PLACEHOLDER_TEXT = /^(select|choose|please select|pick|none selected|search|type to search|-+)\b/i;
const SINGLE = "[class*=single-value i], [class*=singlevalue i]";
// Chips of a multi-select: react-select's multi-value, MUI's chip label, or an element whose class is exactly chip/pill/tag/token.
const MULTI = "[class*=multi-value i], [class*=multivalue i], [class*=chip-label i], [class~=chip], [class~=pill], [class~=tag], [class~=token]";
const MULTI_LABEL = "[class*=multi-value__label i], [class*=multivalue__label i], [class*=chip-label i]";
// A wrapper that says the widget takes several values even before any is chosen.
const MULTI_WRAPPER = "[aria-multiselectable=true], [class*=is-multi i], [class*=ismulti i], [class*=multiselect i], [class*=multi-select i]";

function clean(s: string | null | undefined): string {
  return (s ?? "").replace(/\s+/g, " ").trim().slice(0, MAX_LABEL);
}

/**
 * What ownText leaves out, with everything inside it. An svg is an icon, never wording: Workable's radio questions carry an
 * icon whose fallback text ("SVGs not supported by this browser") was read as the question of eight self-ID groups (bank,
 * 2026-12-07; signatures race@2, gender@4, veteran@6, disability@8), saved as standard answers under that text.
 */
export const OWN_TEXT_SKIP = "input, select, textarea, option, button, script, style, svg, [aria-hidden=true]";

/**
 * Text of an element without the text of controls or select options inside it.
 * It walks the text in place: cloning the subtree to delete those parts cost a
 * deep copy per field, up to five container levels each, on every scan. The
 * element itself is never skipped, as the clone's querySelectorAll never
 * matched it.
 */
export function ownText(el: Element): string {
  const walker = el.ownerDocument.createTreeWalker(el, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT | NodeFilter.SHOW_CDATA_SECTION, {
    acceptNode: n => n !== el && n.nodeType === Node.ELEMENT_NODE && (n as Element).matches(OWN_TEXT_SKIP)
      ? NodeFilter.FILTER_REJECT // the element and all it holds
      : NodeFilter.FILTER_ACCEPT,
  });
  let text = "";
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    if (n.nodeType !== Node.ELEMENT_NODE) text += (n as CharacterData).data;
  }
  return clean(text);
}

/** An element's parent, stepping out of a shadow root to its host. */
function parentOf(n: Element): HTMLElement | null {
  if (n.parentElement) return n.parentElement;
  const root = n.getRootNode() as ShadowRoot;
  return (root.host as HTMLElement | undefined) ?? null;
}

/** ids resolve inside the element's own root (document or shadow root). */
function byIds(ids: string, el: Element): string {
  const root = el.getRootNode() as DocumentFragment;
  const doc = el.ownerDocument;
  return clean(ids.split(/\s+/).map(id => root.getElementById?.(id) ?? doc.getElementById(id)).filter(Boolean).map(n => ownText(n!)).join(" "));
}

/** The elements `ids` names, resolved as byIds resolves them. */
function idTargets(ids: string, el: Element): Element[] {
  const root = el.getRootNode() as DocumentFragment;
  const doc = el.ownerDocument;
  return ids.split(/\s+/).filter(Boolean).map(id => root.getElementById?.(id) ?? doc.getElementById(id)).filter((n): n is HTMLElement => n !== null);
}

/** A date, or a date's input mask: "05/2020", "6/2026", "2014", "MM/YYYY", "MM/DD/YYYY". */
const DATE_TOKEN = String.raw`(?:\d{1,4}|mm|dd|yyyy|yy)(?:\s*[/.-]\s*(?:\d{1,4}|mm|dd|yyyy|yy))*`;
const DATE_ONLY = new RegExp(`^${DATE_TOKEN}$`, "i");
/**
 * The screen-reader text a date widget gives its group, at the end of a name: Workday's reads "current value is MM/YYYY" while
 * empty and "current value is 6/2026" once filled (fill reports 2026-12-05, two Workday tenants: labels "Work Experience current
 * value is MM/YYYY"; the filled wording is a third party's claim, unverified). Anchored to the end and to a date or mask, so a
 * question that merely uses the words ("What is the current value of your equity?", "Current value is required") is kept.
 */
const VALUE_ANNOUNCEMENT = new RegExp(`\\s*\\bcurrent value is\\s*(?:${DATE_TOKEN})\\s*$`, "i");
/** In a split date's own group name only: the announcement and whatever follows it in that element ("… June 2026", "… 6/2026 Required"). */
const ANNOUNCEMENT_ONWARD = /\s*\bcurrent value is\b[\s\S]*$/i;

/** How one element's text becomes question text: every label source reads its text through one. */
type Phrase = (text: string) => string;

/**
 * Page text as any question's label: as it reads, less a trailing "current value is <date or mask>" (the value would otherwise
 * be in the label). Every other text, a short or numeric one included ("2024", "4.0", "MM/DD/YYYY"), is kept as it is.
 * Exported for the tests.
 */
export const withoutAnnouncement: Phrase = text => clean(text).replace(VALUE_ANNOUNCEMENT, "").trim();

/**
 * Page text as the name of a split date's own group (dateRef only): cut at "current value is", and "" for text that is only a
 * date or a mask. Either would put the typed value or the mask in the date's label, so its bank key would change between an
 * empty and a filled date and From and To would share one key. Exported for the tests.
 */
export const dateGroupText: Phrase = text => {
  const t = clean(text).replace(ANNOUNCEMENT_ONWARD, "").trim();
  return DATE_ONLY.test(t) ? "" : t;
};

/** The text of the elements `ids` names, each read through `phrase`, so an id naming the announcement drops out alone. */
function labelByIds(ids: string, el: Element, phrase: Phrase): string {
  return clean(idTargets(ids, el).map(n => phrase(ownText(n))).filter(Boolean).join(" "));
}

function kindOf(el: HTMLElement): FieldKind {
  const t = el.localName;
  if (t === "textarea") return "textarea";
  if (t === "select") return (el as HTMLSelectElement).multiple ? "checkbox" : "select";
  if (t !== "input") return "other";
  switch ((el as HTMLInputElement).type) {
    case "text": return "text";
    case "email": return "email";
    case "tel": return "tel";
    case "url": return "url";
    case "number": return "number";
    case "date": case "month": case "week": return "date";
    case "password": return "password";
    case "file": return "file";
    case "checkbox": return "checkbox";
    case "radio": return "radio";
    case "hidden": return "hidden";
    default: return "other";
  }
}

/** How many ancestors the clipping test climbs. */
const CLIP_DEPTH = 16;

/**
 * A control a person could see and use: at least 1 CSS px each way, inside the document's scrollable area (not
 * parked at left:-9999px), not transparent or visibility:hidden (checkVisibility where the browser has it) and
 * not clipped to nothing by an ancestor. A page hides a control it wants to set a value in exactly like this,
 * so capture asks for all of it; fill keeps the lighter test (scanForm's `strict`).
 */
function trulyVisible(el: HTMLElement): boolean {
  const view = el.ownerDocument.defaultView;
  if (typeof el.checkVisibility === "function" && !el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) return false;
  const r = el.getBoundingClientRect();
  if (!(r.width >= 1 && r.height >= 1)) return false;
  const de = el.ownerDocument.documentElement, body = el.ownerDocument.body;
  if (view && hiddenByClipPath(el, view)) return false;
  // The ancestors that can clip this control are the ones on its containing-block chain: a fixed control, or an
  // absolute one whose containing block lies above an ancestor, is not clipped by that ancestor. The root and body
  // are skipped: their overflow belongs to the viewport, and body is 0 px tall when its children are positioned.
  let scroller: HTMLElement | null = null;
  if (view) {
    let cur: HTMLElement = el;
    for (let n = 0; n < CLIP_DEPTH; n++) {
      const p = containingBlock(cur, view);
      if (!p || p === body || p === de) break;
      const cs = view.getComputedStyle(p);
      if (cs.overflowX !== "visible" || cs.overflowY !== "visible") {
        const pr = p.getBoundingClientRect();
        if (!(pr.width >= 1 && pr.height >= 1)) return false;
        if (!scroller && /auto|scroll|overlay/.test(`${cs.overflowX} ${cs.overflowY}`)) scroller = p;
      }
      cur = p;
    }
  }
  if (scroller) {
    // Inside a scroller (an SPA's app root) a control below the fold is far past the document's own height: only
    // one parked before the start of the scroller's content, which no scrolling reaches, is off the page.
    const sr = scroller.getBoundingClientRect();
    return r.right - sr.left + scroller.scrollLeft > 0 && r.bottom - sr.top + scroller.scrollTop > 0;
  }
  const sx = view?.scrollX ?? 0, sy = view?.scrollY ?? 0;
  if (r.right + sx <= 0 || r.bottom + sy <= 0) return false;
  if (view && parkedByTransform(el, view, r, sx, sy, Math.max(de.clientWidth, de.clientHeight))) return false;
  return r.left + sx < Math.max(de.scrollWidth, de.clientWidth) && r.top + sy < Math.max(de.scrollHeight, de.clientHeight);
}

/** A CSS length or percentage in px against `size`; NaN for a unit this does not resolve (em, calc...), which counts as unknown. */
function cssLen(tok: string, size: number): number {
  const m = /^(-?\d*\.?\d+)(px|%)?$/.exec(tok.trim());
  if (!m) return Number.NaN;
  const n = parseFloat(m[1]!);
  return m[2] === "%" ? (n / 100) * size : m[2] === "px" || n === 0 ? n : Number.NaN;
}

/**
 * Whether a computed clip-path leaves nothing of a box w x h showing: an inset whose two sides meet or pass each
 * other on either axis (inset(100%), inset(50%)), a circle or ellipse of radius 0, a polygon of zero area. A value
 * it cannot resolve (calc, em, a path(), a keyword radius) is treated as showing something: the cheap test errs
 * toward reading the control.
 */
export function clipsToNothing(clipPath: string | undefined, w: number, h: number): boolean {
  const m = /^\s*(inset|circle|ellipse|polygon)\(([^)]*)\)/.exec(clipPath ?? "");
  if (!m) return false;
  const body = m[2]!;
  switch (m[1]) {
    case "inset": {
      const sides = body.split(/\s+round\s+/)[0]!.trim().split(/\s+/);
      if (sides.length < 1 || sides.length > 4) return false;
      const [t, r, b = t, l = r] = [sides[0]!, sides[1] ?? sides[0]!, sides[2], sides[3]];
      const v = cssLen(t, h) + cssLen(b!, h), x = cssLen(r, w) + cssLen(l!, w);
      return v >= h || x >= w;
    }
    case "circle": {
      const rad = body.split(/\s+at\s+/)[0]!.trim();
      return rad !== "" && cssLen(rad, Math.sqrt((w * w + h * h) / 2)) === 0;
    }
    case "ellipse": {
      const rad = body.split(/\s+at\s+/)[0]!.trim().split(/\s+/);
      return rad.length === 2 && (cssLen(rad[0]!, w) === 0 || cssLen(rad[1]!, h) === 0);
    }
    default: {
      const pts = body.split(",").map(p => p.trim().split(/\s+/)).filter(p => p.length === 2).map(([px, py]) => [cssLen(px!, w), cssLen(py!, h)] as const);
      if (pts.length < 3 || pts.some(([px, py]) => Number.isNaN(px) || Number.isNaN(py))) return false;
      let area = 0;
      for (let i = 0; i < pts.length; i++) { const a = pts[i]!, c = pts[(i + 1) % pts.length]!; area += a[0] * c[1] - c[0] * a[1]; }
      return Math.abs(area) < 1e-6;
    }
  }
}

/** A clip-path on the control or an ancestor that clips it to nothing (a page hides a control it fills this way). */
function hiddenByClipPath(el: HTMLElement, view: Window): boolean {
  let n: HTMLElement | null = el;
  for (let i = 0; n && i < CLIP_DEPTH; i++, n = n.parentElement) {
    const cp = view.getComputedStyle(n).clipPath;
    if (!cp || cp === "none") continue;
    const b = n.getBoundingClientRect();
    if (clipsToNothing(cp, b.width, b.height)) return true;
  }
  return false;
}

/**
 * A transform (on the control or an ancestor) that parks the box more than a screen away from where layout put
 * it. getBoundingClientRect includes the transform, so a translateX(99999px) box also stretches the document's
 * scrollable area and passes the area test; the untransformed position is the offsetParent chain's. Skipped for a
 * fixed control and where the chain cannot be followed (a shadow root), which then read as unmoved.
 */
function parkedByTransform(el: HTMLElement, view: Window, r: DOMRect, sx: number, sy: number, screen: number): boolean {
  let transformed = false;
  let n: HTMLElement | null = el;
  for (let i = 0; n && i < CLIP_DEPTH && !transformed; i++, n = n.parentElement) {
    const cs = view.getComputedStyle(n);
    transformed = (!!cs.transform && cs.transform !== "none") || (!!cs.translate && cs.translate !== "none");
  }
  if (!transformed || typeof el.offsetLeft !== "number") return false;
  let left = 0, top = 0;
  let o: HTMLElement | null = el;
  for (let i = 0; o && i < CLIP_DEPTH * 4; i++) {
    left += o.offsetLeft; top += o.offsetTop;
    const next: HTMLElement | null = o.offsetParent as HTMLElement | null;
    if (!next) break;
    left -= next.scrollLeft; top -= next.scrollTop;
    o = next;
  }
  if (!o || (o.localName !== "body" && o.localName !== "html")) return false; // fixed, hidden or a shadow boundary: not followable
  if (view.getComputedStyle(el).position === "fixed") return false;
  return Math.abs(r.left + sx - left) > screen || Math.abs(r.top + sy - top) > screen;
}

/** The element whose box `el` is laid out in, for overflow clipping: null for a fixed one (the viewport). */
function containingBlock(el: HTMLElement, view: Window): HTMLElement | null {
  const position = view.getComputedStyle(el).position;
  if (position === "fixed") return null;
  let p = el.parentElement;
  if (position !== "absolute") return p;
  for (let n = 0; p && n < CLIP_DEPTH; p = p.parentElement, n++) if (view.getComputedStyle(p).position !== "static") return p;
  return null;
}

/** A hidden native checkbox or radio is its visible label's to click; any other input hidden for good is hidden. */
function labelledControl(el: HTMLElement): HTMLLabelElement | undefined {
  const i = el as HTMLInputElement;
  return i.localName === "input" && (i.type === "checkbox" || i.type === "radio") ? i.labels?.[0] : undefined;
}

/** A file input backed by a visible upload widget; Workday widgets still stay limited to application documents (Resume/CV, Cover Letter). */
function visibleFileWidget(el: HTMLElement): boolean {
  if (el.localName !== "input" || (el as HTMLInputElement).type !== "file") return false;
  if (uploadRoot(el) !== null) return uploadSeen(el) && readsAsApplicationDoc(groupLabel([el]));
  return uploadWidget(el) !== null;
}

function visibleEl(el: HTMLElement, strict: boolean): boolean {
  if (strict) {
    if (trulyVisible(el)) return true;
    // A Workday date part is typed into through the box the person sees: third-party notes (claimed, unverified live) say the
    // input itself is transparent under a "-display" box, or 0 px wide outside the viewport. Its date's wrapper being on the
    // page is what this test asks of it; the display box is not required (only claimed). Capture still reads such a date only
    // after a person's own event in it (tracker.ts). The part must still pass Fill's own test (visibleEl, not strict): capture never
    // learns a date Fill's scan cannot find (a visibility:hidden or unrendered part).
    if (workdayDatePart(el) && visibleEl(el, false)) {
      const wrapper = el.closest<HTMLElement>(WD_DATE_WRAPPER);
      if (wrapper && trulyVisible(wrapper)) return true;
    }
    const lab = labelledControl(el);
    return !!lab && trulyVisible(lab);
  }
  const isFile = el.localName === "input" && (el as HTMLInputElement).type === "file";
  if (isFile && (el.hasAttribute("inert") || (el as HTMLElement).inert === true || hasHiddenOrDisabledAncestor(el))) return false;
  if (el.getClientRects().length === 0) {
    // Hidden file inputs backed by a visible upload widget (Workday, Greenhouse, Ashby, Lever, iCIMS, SuccessFactors).
    if (isFile) return visibleFileWidget(el);
    // Custom-styled radios and checkboxes often hide the native input; their
    // visible <label> is what the user clicks, so count it.
    const lab = (el as HTMLInputElement).labels?.[0];
    return !!lab && lab.getClientRects().length > 0;
  }
  const cs = el.ownerDocument.defaultView?.getComputedStyle(el);
  if (cs && cs.visibility === "hidden") return isFile ? visibleFileWidget(el) : false;
  return true;
}

/** Whether capture would read this control (see trulyVisible). Exported for the tests. */
export const visibleForCapture = (el: HTMLElement): boolean => visibleEl(el, true);

export interface ScanOptions {
  /** Capture's visibility test instead of fill's: a control must be seen, sized and on the page to count. */
  strict?: boolean;
}

/**
 * A dropdown's own filter box rather than a question: a search input labelled only "Search" (the
 * phone picker's country search on job-boards.greenhouse.io), or one inside a site search. A
 * search-type combobox labelled with a question (a location typeahead) is still a field.
 */
function searchCombo(el: HTMLElement): boolean {
  if (el.closest("[role=search], search") !== null) return true;
  const searchy = (el as HTMLInputElement).type === "search" || el.getAttribute("role") === "searchbox";
  return searchy && /^(search|find|filter)\b/.test(normalizeLabel(widgetLabel(el)));
}

/** A site or page search box: what it holds is a query, not an answer to keep. */
function searchBox(el: HTMLElement): boolean {
  return (el as HTMLInputElement).type === "search" || el.getAttribute("role") === "searchbox" || el.closest("[role=search], search") !== null;
}

/**
 * A text box no person can reach: hidden from assistive technology and out of
 * the tab order. React-Select keeps one beside each required dropdown until a
 * value is chosen, only for the browser's required check (job-boards.greenhouse.io);
 * honeypots look the same. A select or a check/radio input hidden this way is
 * often the real value holder of a custom widget, so those are still read.
 */
function requiredProxy(el: HTMLElement, kind: FieldKind): boolean {
  if (el.localName === "select" || kind === "checkbox" || kind === "radio") return false;
  if (kind === "file" && visibleFileWidget(el)) return false; // an upload widget's own file input, not a mirror of another control
  return el.getAttribute("aria-hidden") === "true" && el.tabIndex < 0;
}

/**
 * A Workday field path: segments joined by "--", one of them an instance of a repeated section
 * ("workExperience-16--endDate-dateSectionMonth-input"). It names a place in the form, not a question.
 */
const SECTION_PATH_ID = /(?:^|--)[A-Za-z][\w-]*-\d+--/;

/**
 * The last-resort label for a control: its name or id, read as words. A generated id (Workday's carry a 24-byte hex run, or
 * a section path with an instance number) is not a question: such a label is empty, so it is never matched, saved as a bank
 * key or sent to the meaning check.
 */
function idLabel(el: HTMLElement): string {
  const raw = (el as HTMLInputElement).name || el.id || "";
  return /[0-9a-f]{16}/i.test(raw) || SECTION_PATH_ID.test(raw) ? "" : clean(raw.replace(/[_\-[\].]+/g, " "));
}

/** The question text for a single control. */
export function labelOf(el: HTMLElement): string {
  const lb = el.getAttribute("aria-labelledby");
  if (lb) { const t = labelByIds(lb, el, withoutAnnouncement); if (t) return t; }
  const al = withoutAnnouncement(el.getAttribute("aria-label") ?? "");
  if (al) return al;
  const labels = (el as HTMLInputElement).labels;
  if (labels && labels.length > 0) { const t = withoutAnnouncement(ownText(labels[0]!)); if (t) return t; }
  const q = containerQuestion(el);
  if (q) return q;
  return clean(el.getAttribute("placeholder")) || clean(el.getAttribute("title")) || idLabel(el);
}

/** The text of an upload button, which names the action and not the document. */
const UPLOAD_VERB = /^(attach|upload|browse|choose|select|add)( (a |your )?(file|files|document))?$/i;

/**
 * A file input's question. Upload widgets often label the hidden input with its
 * button's text ("Attach", job-boards.greenhouse.io); the document it asks for
 * (Resume/CV, Cover Letter) is the label of the group around it.
 */
function fileLabel(el: HTMLElement): string {
  // Workday's resume input has no question of its own (its id or button text would be the label): the section it sits in asks it.
  if (uploadRoot(el)) return groupLabel([el]) || labelOf(el);
  const own = labelOf(el);
  if (own && !UPLOAD_VERB.test(own)) return own;
  return groupLabel([el]) || own;
}

/**
 * A button dropdown whose accessible name carries the value it shows: Workday's is "<question> <value> [Required]" and
 * its text is the value ("Phone Device Type Select One Required"). Shape inferred from fill reports, not a captured page.
 */
function valueButton(el: HTMLElement): boolean {
  return el.localName === "button" && el.getAttribute("aria-haspopup") === "listbox";
}

/**
 * `label` without the value the button shows: its own text at the end, on a word boundary, and a "Required" only when it
 * directly follows that text. A label that does not end in the value is returned as it is, "Required" included.
 */
function withoutOwnValue(label: string, own: string): string {
  const l = clean(label), o = clean(own);
  const lo = l.toLowerCase(), oo = o.toLowerCase();
  if (o === "" || lo.length !== l.length) return l;
  for (const tail of [`${oo} required`, oo]) {
    if (!lo.endsWith(tail)) continue;
    const head = l.slice(0, l.length - tail.length);
    if (head === "" || /\s$/.test(head)) return head.trim();
  }
  return l;
}

/** A non-labelable widget (role=checkbox, a div combobox) is usually labelled by its own text. */
function widgetLabel(el: HTMLElement): string {
  const own = valueButton(el) ? ownText(el) : "";
  // A name that was nothing but the button's value says nothing; it must not be read again through labelOf.
  let valueOnly = false;
  const lb = el.getAttribute("aria-labelledby");
  if (lb) {
    const raw = labelByIds(lb, el, withoutAnnouncement);
    const t = el.id && lb.split(/\s+/).includes(el.id) ? withoutOwnValue(raw, own) : raw;
    if (t) return t;
    valueOnly = raw !== "";
  }
  const al = withoutAnnouncement(el.getAttribute("aria-label") ?? "");
  if (al) {
    const t = withoutOwnValue(al, own);
    if (t) return t;
    valueOnly = true;
  }
  const labels = (el as HTMLInputElement).labels;
  if (labels && labels.length > 0) {
    const t = withoutAnnouncement(ownText(labels[0]!));
    if (t && !(valueOnly && PLACEHOLDER_TEXT.test(t))) return t;
  }
  if (valueOnly) {
    const q = containerQuestion(el);
    if (q && !PLACEHOLDER_TEXT.test(q)) return q;
    return idLabel(el);
  }
  const text = el.getAttribute("role") === "checkbox" || el.getAttribute("role") === "switch" ? ownText(el) : "";
  return text || labelOf(el);
}

/**
 * The question shared by a radio/checkbox group (native or ARIA), or by a split date's parts. `phrase` reads each candidate's
 * text: dateRef passes dateGroupText (a date's own group can be named by its value announcement or a bare mask); every other
 * caller keeps the default.
 */
function groupLabel(els: HTMLElement[], avoid: string[] = [], enclosing = false, phrase: Phrase = withoutAnnouncement): string {
  const first = els[0]!;
  const group = first.closest("fieldset, [role=radiogroup], [role=group]");
  if (group) {
    const lb = group.getAttribute("aria-labelledby");
    if (lb) { const t = labelByIds(lb, group, phrase); if (t) return t; }
    const al = phrase(group.getAttribute("aria-label") ?? "");
    if (al) return al;
    const legend = group.querySelector(":scope > legend");
    if (legend) { const t = phrase(ownText(legend)); if (t) return t; }
  }
  return containerQuestion(first, avoid, phrase) || (enclosing ? enclosingLabel(first, avoid, phrase) : "") || idLabel(first);
}

/**
 * The question of the fieldset around a control (its legend), else of the form-field block around it (Workday's
 * formField-*): the places a label sits when it is more than five levels above the control, as a split date's is.
 */
function enclosingLabel(el: HTMLElement, avoid: string[], phrase: Phrase): string {
  const legend = el.closest("fieldset")?.querySelector(":scope > legend");
  const fromLegend = legend ? phrase(ownText(legend)) : "";
  if (fromLegend && !avoid.includes(normalizeLabel(fromLegend))) return fromLegend;
  const block = el.closest("[data-automation-id^=formField]");
  for (const cand of Array.from(block?.querySelectorAll("label") ?? [])) {
    if (cand.contains(el)) continue;
    const t = phrase(ownText(cand));
    if (t && !avoid.includes(normalizeLabel(t))) return t;
  }
  return "";
}

// Walk up a few levels to a question-like container and take its leading
// label-ish text: the shape most ATS forms use when <label for> is missing.
// `avoid` lists normalized texts that are a control's own label (a date part's
// "Month"), never the question.
function containerQuestion(el: HTMLElement, avoid: string[] = [], phrase: Phrase = withoutAnnouncement): string {
  let node: HTMLElement | null = parentOf(el);
  for (let depth = 0; node && depth < 5; depth++, node = parentOf(node)) {
    const cls = `${node.className && typeof node.className === "string" ? node.className : ""} ${node.id} ${node.getAttribute("data-automation-id") ?? ""} ${node.getAttribute("data-qa") ?? ""} ${node.getAttribute("data-testid") ?? ""}`;
    if (!QUESTION_CONTAINER.test(cls) && node.tagName !== "FIELDSET") continue;
    for (const cand of Array.from(node.querySelectorAll("legend, label, .label, [class*=label], [class*=Label], h3, h4, p"))) {
      if (cand.contains(el)) continue;
      const t = phrase(ownText(cand));
      if (t && !avoid.includes(normalizeLabel(t))) return t;
    }
  }
  return "";
}

function optionLabel(el: HTMLElement): string {
  const labels = (el as HTMLInputElement).labels;
  if (labels && labels.length > 0) { const t = ownText(labels[0]!); if (t) return t; }
  const lb = el.getAttribute("aria-labelledby");
  if (lb) { const t = byIds(lb, el); if (t) return t; }
  return clean(el.getAttribute("aria-label")) || ownText(el) || clean((el as HTMLInputElement).value);
}

/** Workday ids carry a per-instance counter ("education-17--fieldOfStudy"): a name read from one drops it, so the field keeps one name whichever instance it is. */
const WD_COUNTER_ID = /^([A-Za-z]+)-\d+--(.+)$/;
const stableId = (id: string): string => id.replace(WD_COUNTER_ID, "$1--$2");

function base(el: HTMLElement, kind: FieldKind, label: string): FieldInfo {
  const i = el as HTMLInputElement;
  const max = maxLengthOf(el); // the live limit, read where fill reads it (guards.maxLengthOf)
  return {
    kind,
    label,
    name: i.name || stableId(el.id || ""),
    autocomplete: (el.getAttribute("autocomplete") ?? "").toLowerCase(),
    automationId: el.getAttribute("data-automation-id") ?? el.getAttribute("data-qa") ?? el.getAttribute("data-testid") ?? "",
    options: [],
    required: i.required === true || el.getAttribute("aria-required") === "true",
    value: [],
    drafted: el.getAttribute("data-vani-draft") === "1",
    ...draftTextOf(el),
    ...reviewTags(el),
    ...(max !== null ? { maxChars: max } : {}),
  };
}

/** Review's Apply tags a field it wrote (content.applyProposal): the saved answer it copied as it is, or that the value is the provider's. */
export const ANSWER_OF_ATTR = "data-vani-answer-of";
export const AI_ATTR = "data-vani-ai";

/**
 * Review's tags, read from the field's element. They live on the page, not on a FieldInfo, because a capture can be
 * built from a scan that predates the Apply (the tracker's fold, an explicit Save) and would otherwise lose them.
 * An element with no getAttribute (a node mid-replacement) has none.
 */
export function reviewTags(el: Pick<Element, "getAttribute"> | undefined): Pick<FieldInfo, "answerOf" | "aiApplied" | "aiValue"> {
  if (typeof el?.getAttribute !== "function") return {};
  const of = el.getAttribute(ANSWER_OF_ATTR);
  const ai = el.getAttribute(AI_ATTR);
  const aiValue = ai !== null && ai !== "1" ? aiValueOf(ai) : undefined;
  return {
    ...(of !== null && of !== "" && of.length <= 512 ? { answerOf: of } : {}),
    ...(ai === "1" || aiValue ? { aiApplied: true } : {}),
    ...(aiValue ? { aiValue } : {}),
  };
}

/** The value AI_ATTR records (a JSON list of strings, as applyProposal writes it), or undefined when it is not one. */
function aiValueOf(s: string): string[] | undefined {
  if (s.length > 64_000) return undefined;
  try {
    const v: unknown = JSON.parse(s);
    return Array.isArray(v) && v.length <= 50 && v.every(x => typeof x === "string" && x.length <= 8000) ? (v as string[]) : undefined;
  } catch {
    return undefined;
  }
}

/**
 * `f` with Review's tags as `el` carries them now. A FieldInfo from a scan taken before Review's Apply has none, and
 * one from before an undo still has them: the element is the record.
 */
export function withReviewTags(f: FieldInfo, el: Pick<Element, "getAttribute"> | undefined): FieldInfo {
  const out: FieldInfo = { ...f };
  delete out.answerOf;
  delete out.aiApplied;
  delete out.aiValue;
  return Object.assign(out, reviewTags(el));
}

/** The wording last inserted, when the attribute is short enough to be that wording. */
function draftTextOf(el: HTMLElement): { draftText: string } | undefined {
  if (el.getAttribute("data-vani-draft") !== "1") return undefined;
  const t = el.getAttribute("data-vani-draft-text");
  if (t === null || t === "" || t.length > 8000) return undefined;
  return { draftText: t };
}

// --- ARIA widgets ------------------------------------------------------------------

function isCombo(el: HTMLElement): boolean {
  const t = el.localName;
  return el.getAttribute("role") === "combobox" ||
    ((t === "button" || t === "input") && el.getAttribute("aria-haspopup") === "listbox");
}

export function ownedListbox(el: HTMLElement): HTMLElement | null {
  const root = el.getRootNode() as DocumentFragment;
  for (const a of ["aria-controls", "aria-owns"]) {
    for (const id of (el.getAttribute(a) ?? "").split(/\s+/)) {
      if (!id) continue;
      const n = root.getElementById?.(id) ?? el.ownerDocument.getElementById(id);
      if (n) return n as HTMLElement;
    }
  }
  return null;
}

/**
 * Where a library shows the chosen value. A button or div widget shows it
 * inside itself. A search input (React-Select) sits beside it: climb a few
 * levels, but never into an ancestor that holds another control, or another
 * widget's value would be read as this one's. A chip's own remove button is
 * part of this widget's value, not another control (job-boards.greenhouse.io
 * puts a <button> in each chip of a multi-select).
 */
function valueScope(el: HTMLElement): HTMLElement | null {
  const has = (n: HTMLElement) => n.querySelector(`${SINGLE}, ${MULTI}`) !== null;
  if (el.localName !== "input") return has(el) ? el : null;
  const other = (c: Element) => c !== el && c.closest(MULTI) === null;
  let n: HTMLElement | null = el;
  for (let d = 0; n && d < 4; d++, n = parentOf(n)) {
    if (Array.from(n.querySelectorAll("input:not([type=hidden]), select, textarea, button, [role=combobox]")).filter(other).length > 0) return null;
    if (has(n)) return n;
  }
  return null;
}

/**
 * The class names of an element's empty, icon-like descendants (a flag) as one
 * comparable string, "" when it has none. job-boards.greenhouse.io's Country shows
 * only "+1" once chosen; the flag beside it is what tells Canada from the US.
 */
export function iconSignature(n: Element | null): string {
  if (!n) return "";
  const out: string[] = [];
  for (const e of Array.from(n.querySelectorAll("*")).slice(0, 20)) {
    if (!(e.textContent ?? "").trim() && e.classList.length > 0) out.push(Array.from(e.classList).sort().join(" "));
  }
  return out.join("|");
}

/** The icon a dropdown shows beside its chosen value ("" when none). */
export function widgetValueIcon(el: HTMLElement): string {
  return iconSignature(valueScope(el)?.querySelector(SINGLE) ?? null);
}

/** A chip's text without its remove button or a trailing cross. */
function chipText(n: Element): string {
  return ownText(n).replace(/\s*[×✕✖⨯]$/, "").trim();
}

/** The options a listbox marks aria-selected, in document order. */
function selectedOptions(lb: Element): string[] {
  return Array.from(lb.querySelectorAll("[role=option][aria-selected=true]")).map(o => ownText(o)).filter(Boolean);
}

/** What a combobox/listbox/button dropdown currently shows as chosen; placeholder text is not a value. */
export function readWidgetValue(el: HTMLElement): string[] {
  // A Workday prompt's answer is its chips; the text in its search box is a query and is never a value.
  const chips = promptValue(el);
  if (chips) return chips;
  const t = el.localName;
  if (el.getAttribute("role") === "listbox") return selectedOptions(el);
  if (t === "input" || t === "textarea") {
    const v = clean((el as HTMLInputElement).value);
    if (v) return [v];
  }
  const scope = valueScope(el);
  if (scope) {
    const multi = Array.from(scope.querySelectorAll(MULTI_LABEL)).map(chipText).filter(Boolean);
    if (multi.length) return multi;
    // Chips without a label element: take the outermost matches only, so a chip and its inner parts are one value.
    const chips = Array.from(scope.querySelectorAll(MULTI));
    const multiBoxes = chips.filter(c => !chips.some(o => o !== c && o.contains(c))).map(chipText).filter(Boolean);
    if (multiBoxes.length) return multiBoxes;
    const single = clean(scope.querySelector(SINGLE)?.textContent);
    if (single) return [single];
  }
  const owned = ownedListbox(el);
  const chosen = owned ? selectedOptions(owned) : [];
  if (chosen.length) return chosen;
  if (t === "input" || t === "textarea") return [];
  const own = ownText(el);
  return own && !PLACEHOLDER_TEXT.test(own) ? [own] : [];
}

/** Option labels already in the DOM for a combobox/listbox (an open popup, or an inline list). */
export function comboOptions(el: HTMLElement): string[] {
  const lb = el.getAttribute("role") === "listbox" ? el : ownedListbox(el);
  if (!lb) return [];
  return Array.from(lb.querySelectorAll("[role=option]")).map(o => ownText(o)).filter(Boolean).slice(0, 500);
}

const NON_EDITABLE_INPUT_TYPES = new Set(["hidden", "submit", "button", "reset", "image", "checkbox", "radio", "file", "password", "range", "color"]);

/** An editable <input> with aria-haspopup="dialog" or "grid": typed directly via writeKept, not blocked as manual. */
export function isEditableDialogInput(el: HTMLElement): boolean {
  const hp = el.getAttribute("aria-haspopup");
  if (hp !== "dialog" && hp !== "grid") return false;
  if (el.localName !== "input") return false;
  const i = el as HTMLInputElement;
  if (i.readOnly || el.getAttribute("aria-readonly") === "true") return false;
  return !NON_EDITABLE_INPUT_TYPES.has((i.type || "").toLowerCase());
}

/** A combobox or listbox control inside a split field (never a native <select> or an editable dialog input). */
export function isComboPart(el: HTMLElement): boolean {
  if (el.localName === "select" || isEditableDialogInput(el)) return false;
  return isCombo(el) || el.getAttribute("role") === "listbox";
}

function comboManual(el: HTMLElement): string {
  const hp = el.getAttribute("aria-haspopup");
  return (hp === "dialog" || hp === "grid") && !isEditableDialogInput(el) ? "date or dialog picker" : "";
}

/** Does this widget take several values (it is filled by choosing each, not one)? */
function isMultiWidget(el: HTMLElement): boolean {
  const lb = el.getAttribute("role") === "listbox" ? el : ownedListbox(el);
  if (lb?.getAttribute("aria-multiselectable") === "true") return true;
  let n: HTMLElement | null = el;
  for (let d = 0; n && d < 4; d++, n = parentOf(n)) if (n.matches(MULTI_WRAPPER)) return true; // the widget's own wrapper, not a page-level container
  return valueScope(el)?.querySelector(MULTI) != null;
}

// --- button groups -----------------------------------------------------------------

function classTokens(el: Element): string[] {
  const raw = typeof el.className === "string" ? el.className : (el.getAttribute?.("class") ?? "");
  if (raw.trim()) return raw.trim().split(/\s+/);
  if (el.classList && typeof (el.classList as unknown as Iterable<string>)[Symbol.iterator] === "function") {
    return Array.from(el.classList);
  }
  return [];
}

/**
 * The selected button in a button-group, or null when none is selected.
 * Checks aria-pressed="true", aria-current, data-selected="true", data-state="on",
 * data-active="true", and finally a single sibling carrying an active/selected class token
 * that no other sibling carries.
 */
export function selectedButton(els: readonly HTMLElement[]): HTMLElement | null {
  if (els.length === 0) return null;
  for (const e of els) if (e.getAttribute("aria-pressed") === "true") return e;
  for (const e of els) {
    const cur = e.getAttribute("aria-current");
    if (cur !== null && cur !== "" && cur !== "false") return e;
  }
  for (const e of els) if (e.getAttribute("data-selected") === "true") return e;
  for (const e of els) if (e.getAttribute("data-state") === "on") return e;
  for (const e of els) if (e.getAttribute("data-active") === "true") return e;
  if (els.length < 2) return null;
  const tokenSets = els.map(e => new Set(classTokens(e)));
  let hit: HTMLElement | null = null;
  for (let i = 0; i < els.length; i++) {
    let hasUniqueActive = false;
    for (const tok of tokenSets[i]!) {
      if (!ACTIVE_CLASS_TOKEN.test(tok)) continue;
      if (tokenSets.every((s, j) => j === i || !s.has(tok))) { hasUniqueActive = true; break; }
    }
    if (!hasUniqueActive) continue;
    if (hit !== null) return null; // ambiguous: more than one sibling carries a unique active token
    hit = els[i]!;
  }
  return hit;
}

function isQuestionContainerNode(node: Element): boolean {
  if (node.localName === "fieldset") return true;
  const role = node.getAttribute("role") ?? "";
  if (role === "group" || role === "radiogroup") return true;
  const cls = `${typeof node.className === "string" ? node.className : ""} ${node.id} ${node.getAttribute("data-automation-id") ?? ""} ${node.getAttribute("data-qa") ?? ""} ${node.getAttribute("data-testid") ?? ""}`;
  return QUESTION_CONTAINER.test(cls);
}

function hasQuestionContainer(el: HTMLElement): boolean {
  let node: HTMLElement | null = parentOf(el);
  for (let depth = 0; node && depth < 5; depth++, node = parentOf(node)) {
    if (CONTAINER_STOP.has(node.localName)) break;
    if (isQuestionContainerNode(node)) return true;
  }
  return false;
}

/** Group-level required state when individual buttons lack aria-required="true". */
function groupRequired(els: readonly HTMLElement[], label: string): boolean {
  if (els.some(e => e.getAttribute("aria-required") === "true")) return true;
  if (REQUIRED_LABEL_MARK.test(label)) return true;
  const first = els[0];
  if (!first) return false;
  let node: HTMLElement | null = parentOf(first);
  for (let depth = 0; node && depth < 5; depth++, node = parentOf(node)) {
    if (CONTAINER_STOP.has(node.localName)) break;
    if (node.getAttribute("aria-required") === "true" || node.hasAttribute("required") || node.getAttribute("data-required") === "true") return true;
    if (isQuestionContainerNode(node)) {
      for (const cand of Array.from(node.querySelectorAll("legend, label, .label, [class*=label], [class*=Label], .required, [class*=required], [aria-required=true], abbr"))) {
        if (cand.contains(first)) continue;
        if (cand.getAttribute("aria-required") === "true") return true;
        const c = typeof cand.className === "string" ? cand.className : "";
        if (REQUIRED_CLASS_TOKEN.test(c) && (cand.localName === "span" || cand.localName === "abbr" || cand.localName === "sup" || ownText(cand) === "*")) return true;
        if (REQUIRED_LABEL_MARK.test(ownText(cand))) return true;
      }
      break;
    }
  }
  return false;
}

function isChoiceButton(el: HTMLElement): boolean {
  if (el.localName !== "button") return false;
  const rawType = (el.getAttribute("type") ?? "").toLowerCase();
  if (rawType === "submit" || rawType === "reset") return false;
  const role = (el.getAttribute("role") ?? "").toLowerCase();
  if (role && EXCLUDED_BUTTON_ROLES.has(role)) return false;
  if (el.hasAttribute("aria-haspopup")) return false;
  if (el.closest(EXCLUDED_BUTTON_ANCESTOR)) return false;
  const text = optionLabel(el);
  if (!text || NON_CHOICE_BUTTON_LABEL.test(text)) return false;
  return true;
}

/** Shared question prompt from group/fieldset/question container (never a bare fallback button id). */
function buttonGroupPrompt(els: HTMLElement[], avoid: string[]): string {
  const first = els[0]!;
  const group = first.closest("fieldset, [role=radiogroup], [role=group]");
  if (group) {
    const lb = group.getAttribute("aria-labelledby");
    if (lb) { const t = labelByIds(lb, group, withoutAnnouncement); if (t) return t; }
    const al = withoutAnnouncement(group.getAttribute("aria-label") ?? "");
    if (al) return al;
    const legend = group.querySelector(":scope > legend");
    if (legend) { const t = withoutAnnouncement(ownText(legend)); if (t) return t; }
    for (const cand of Array.from(group.querySelectorAll("legend, label, .label, [class*=label], [class*=Label], h3, h4, p"))) {
      if (cand.contains(first)) continue;
      const t = withoutAnnouncement(ownText(cand));
      if (t && !avoid.includes(normalizeLabel(t))) return t;
    }
  }
  return containerQuestion(first, avoid, withoutAnnouncement);
}

// --- the walk ----------------------------------------------------------------------

interface Walk { cands: HTMLElement[]; roots: ParentNode[]; scanned: number; capped: boolean; t0: number }

function frameDoc(el: Element): Document | null {
  try { return (el as HTMLIFrameElement).contentDocument; } catch { return null; }
}

/** Candidates in document order, descending into open shadow roots and same-origin frames. */
function walk(root: ParentNode, w: Walk, depth: number): void {
  w.roots.push(root);
  const own = (root as Element).shadowRoot; // scanning from a shadow host itself
  if (own && depth < MAX_DEPTH) walk(own, w, depth + 1);
  for (const el of Array.from(root.querySelectorAll<HTMLElement>("*"))) {
    if (w.capped) return;
    if (++w.scanned > MAX_SCAN_NODES || ((w.scanned & 255) === 0 && performance.now() - w.t0 > MAX_SCAN_MS)) { w.capped = true; return; }
    if (el.matches(CANDIDATE)) w.cands.push(el);
    if (depth >= MAX_DEPTH) continue;
    if (el.shadowRoot) walk(el.shadowRoot, w, depth + 1);
    else if (el.localName === "iframe" || el.localName === "frame") {
      const d = frameDoc(el);
      if (d) walk(d, w, depth + 1);
    }
  }
}

interface Scopes { ids: WeakMap<object, number>; next: number }

function scopeId(o: object, s: Scopes): number {
  let n = s.ids.get(o);
  if (n === undefined) { n = s.next++; s.ids.set(o, n); }
  return n;
}

/** Every fillable question under root, in document order, plus how complete that is. */
export function scanForm(root: ParentNode = document, opts: ScanOptions = {}): FormScan {
  const visible = (el: HTMLElement): boolean => visibleEl(el, opts.strict === true);
  const w: Walk = { cands: [], roots: [], scanned: 0, capped: false, t0: performance.now() };
  walk(root, w, 0);

  const owned = new Set<string>();
  for (const el of w.cands) if (isCombo(el)) for (const a of ["aria-controls", "aria-owns"]) for (const id of (el.getAttribute(a) ?? "").split(/\s+/)) if (id) owned.add(id);

  interface ButtonGroupCand { parent: HTMLElement; tier1: HTMLElement[]; tier2: HTMLElement[] }
  type RawEntry = { kind: "ref"; ref: FieldRef } | { kind: "btn"; cand: ButtonGroupCand };
  const rawOut: RawEntry[] = [];
  let nonBtnCount = 0;
  const claimed = new Set<Element>();
  const scopeIds: Scopes = { ids: new WeakMap<object, number>(), next: 1 };
  const nativeGroups = new Map<string, FieldRef>();
  const panels = new Map<Element, WdEntry[]>(); // the entries of each Workday section met so far (wdsections.panelOf)
  const ariaGroups = new Map<Element, FieldRef>();
  const btnGroups = new Map<HTMLElement, ButtonGroupCand>();
  const finalize: Array<() => void> = [];
  let unread = 0;
  const full = (): boolean => { if (nonBtnCount < MAX_FIELDS) return false; unread++; return true; };
  const pushRef = (ref: FieldRef): void => { nonBtnCount++; rawOut.push({ kind: "ref", ref }); };

  for (const el of w.cands) {
    try {
      if (claimed.has(el) || !el.isConnected) continue;
      // The popup of a Workday prompt (its list and the radio/checkbox inside each option) is not a question; its field reads it.
      if (inPromptPopup(el)) continue;
      const t = el.localName;
      const role = el.getAttribute("role") ?? "";
      if ((el as HTMLInputElement).disabled === true || el.getAttribute("aria-disabled") === "true") continue;
      // Workday's page chrome (the language menu), not a question on the form.
      if (el.closest("[data-automation-id]")?.getAttribute("data-automation-id") === "utilityMenuButton") continue;
      const combo = isCombo(el) && t !== "select";

      if (t === "input" && isPromptInput(el)) {
        if (!visible(el) || full()) continue;
        const info = base(el, "select", labelOf(el));
        info.value = readWidgetValue(el);
        if (promptIsMulti(promptBox(el)!)) info.multi = true;
        pushRef({ info, els: [el], widget: "combobox", manual: "" });
        continue;
      }

      if (!combo && (t === "input" || t === "select" || t === "textarea")) {
        const i = el as HTMLInputElement;
        if (t === "input" && SKIP_TYPES.has(i.type)) continue;
        if (!visible(el)) continue;
        if (searchBox(el)) continue;
        const kind = kindOf(el);
        if (requiredProxy(el, kind)) continue;
        if (kind === "radio" || (kind === "checkbox" && t === "input" && i.name)) {
          // Workday gives every entry's box the same name ("currentlyWorkHere"): the entry is part of the group's identity.
          const panel = panelOf(el, panels);
          const key = `${kind}|${scopeId(i.form ?? el.getRootNode(), scopeIds)}|${panel ? scopeId(panel.entry, scopeIds) : 0}|${i.name}`;
          const g = nativeGroups.get(key);
          if (g) { g.els.push(el); continue; }
          if (full()) continue;
          const ref: FieldRef = { info: base(el, kind, ""), els: [el], widget: "native", manual: "" };
          nativeGroups.set(key, ref);
          pushRef(ref);
          finalize.push(() => {
            const members = ref.els as HTMLInputElement[];
            if (kind === "checkbox" && members.length === 1) {
              ref.info.label = labelOf(members[0]!);
              ref.info.value = [members[0]!.checked ? "yes" : "no"];
              return;
            }
            ref.info.label = groupLabel(members);
            ref.info.options = members.map(optionLabel);
            ref.info.value = members.filter(m => m.checked).map(optionLabel);
          });
          continue;
        }
        if (full()) continue;
        const info = base(el, kind, kind === "file" ? fileLabel(el) : labelOf(el));
        let manual = "";
        if (t === "select") {
          const s = el as HTMLSelectElement;
          info.options = Array.from(s.options).map(o => clean(o.text));
          if (s.multiple) info.multi = true;
          info.value = s.multiple
            ? Array.from(s.selectedOptions).map(o => clean(o.text))
            : s.value !== "" && s.selectedIndex >= 0 ? [clean(s.options[s.selectedIndex]!.text)] : [];
        } else if (kind === "checkbox") {
          info.value = [i.checked ? "yes" : "no"];
        } else if (kind !== "file" && kind !== "password") {
          info.value = i.value ? [i.value] : [];
          const hp = el.getAttribute("aria-haspopup");
          if ((hp === "dialog" || hp === "grid") && !isEditableDialogInput(el)) manual = "date or dialog picker";
          else if (i.type === "week") manual = "week picker"; // no saved answer is a week
          else if (i.readOnly && kind !== "date") manual = "read-only field (picker)";
        }
        pushRef({ info, els: [el], widget: "native", manual });
        continue;
      }

      if (combo) {
        if (!visible(el)) continue;
        if (searchCombo(el)) continue;
        if (full()) continue;
        el.querySelectorAll("input, textarea, [role=textbox]").forEach(n => claimed.add(n));
        const info = base(el, "select", widgetLabel(el));
        info.options = comboOptions(el);
        info.value = readWidgetValue(el);
        if (isMultiWidget(el)) info.multi = true;
        pushRef({ info, els: [el], widget: "combobox", manual: comboManual(el) });
        continue;
      }

      if (role === "radio") {
        if (!visible(el)) continue;
        const group = el.closest("[role=radiogroup]") ?? parentOf(el) ?? el;
        let ref = ariaGroups.get(group);
        if (!ref) {
          if (full()) continue;
          ref = { info: base(el, "radio", ""), els: [], widget: "aria-radio", manual: "" };
          ariaGroups.set(group, ref);
          pushRef(ref);
          const r = ref;
          finalize.push(() => {
            r.info.label = groupLabel(r.els);
            r.info.name = group.id || r.info.name;
            r.info.options = r.els.map(optionLabel);
            r.info.value = r.els.filter(m => m.getAttribute("aria-checked") === "true").map(optionLabel);
          });
        }
        ref.els.push(el);
        continue;
      }

      if (role === "checkbox" || role === "switch") {
        if (!visible(el)) continue;
        if (full()) continue;
        const info = base(el, "checkbox", widgetLabel(el));
        info.value = [el.getAttribute("aria-checked") === "true" ? "yes" : "no"];
        pushRef({ info, els: [el], widget: "aria-checkbox", manual: "" });
        continue;
      }

      if (role === "listbox") {
        // An inline list (not the popup of a combobox, which reads through its trigger).
        // Nor the selected-items list of a multi-select (Workday's selectedItemList): its owning widget reads those values.
        if ((el.id && owned.has(el.id)) || el.closest("[role=combobox], [data-automation-id=selectedItemList]") || !visible(el)) continue;
        if (!el.querySelector("[role=option]")) continue;
        if (full()) continue;
        const info = base(el, "select", widgetLabel(el));
        info.options = comboOptions(el);
        info.value = readWidgetValue(el);
        if (isMultiWidget(el)) info.multi = true;
        pushRef({ info, els: [el], widget: "combobox", manual: "" });
        continue;
      }

      if (t === "button") {
        if (!visible(el)) continue;
        const pressed = el.hasAttribute("aria-pressed");
        const rawType = (el.getAttribute("type") ?? "").toLowerCase();
        if (!pressed && rawType !== "button") continue;
        if (!isChoiceButton(el)) continue;
        const parent = parentOf(el);
        if (!parent) continue;
        let cand = btnGroups.get(parent);
        if (!cand) {
          cand = { parent, tier1: [], tier2: [] };
          btnGroups.set(parent, cand);
          rawOut.push({ kind: "btn", cand });
        }
        if (pressed) cand.tier1.push(el);
        else cand.tier2.push(el);
        continue;
      }

      const ce = el.getAttribute("contenteditable");
      if (ce === "" || ce === "true" || ce === "plaintext-only") {
        const up = parentOf(el)?.closest("[contenteditable]");
        const upCe = up?.getAttribute("contenteditable");
        if (up && (upCe === "" || upCe === "true" || upCe === "plaintext-only")) continue; // only the outermost editor
        if (!visible(el)) continue;
        if (full()) continue;
        const multiline = el.getAttribute("aria-multiline") === "true" || el.getBoundingClientRect().height > 60;
        const info = base(el, multiline ? "textarea" : "text", labelOf(el));
        const text = ((el as HTMLElement).innerText || el.textContent || "").trim();
        info.value = text ? [text] : [];
        pushRef({ info, els: [el], widget: "contenteditable", manual: "" });
      }
    } catch {
      // A node removed or replaced mid-scan: skip it, keep the rest.
    }
  }
  for (const f of finalize) { try { f(); } catch { /* group member detached */ } }

  const out: FieldRef[] = [];
  for (const entry of rawOut) {
    if (entry.kind === "ref") {
      if (out.length < MAX_FIELDS) out.push(entry.ref);
      else unread++;
      continue;
    }
    try {
      const { parent, tier1, tier2 } = entry.cand;
      let els: HTMLElement[] | null = null;
      let isTier1 = false;
      if (tier1.length >= 2) {
        els = tier1;
        isTier1 = true;
      } else if (tier1.length === 0 && tier2.length >= 2 && tier2.length <= MAX_BUTTON_GROUP_SIZE) {
        // Tier 2: reject if the parent also contains non-choice sibling buttons (e.g. Back/Next or Submit/Cancel)
        const siblingButtons = Array.from(parent.children).filter(c => c.localName === "button") as HTMLElement[];
        if (siblingButtons.length === tier2.length && hasQuestionContainer(tier2[0]!)) {
          els = tier2;
        }
      }
      if (!els) continue;
      const options = els.map(optionLabel);
      if (options.some(o => !o || o.length > MAX_BUTTON_OPTION_LABEL || NON_CHOICE_BUTTON_LABEL.test(o))) continue;
      const avoid = options.map(normalizeLabel).filter(Boolean);
      if (new Set(avoid).size < 2) continue;
      const label = isTier1 ? groupLabel(els, avoid) : buttonGroupPrompt(els, avoid);
      if (!isTier1 && !label) continue;
      if (out.length >= MAX_FIELDS) { unread++; continue; }
      const first = els[0]!;
      const info = base(first, "radio", label);
      const group = first.closest("fieldset, [role=radiogroup], [role=group]");
      info.name = group?.id || info.name;
      info.options = options;
      const sel = selectedButton(els);
      info.value = sel ? [optionLabel(sel)] : [];
      info.required = groupRequired(els, label);
      out.push({ info, els, widget: "button-group", manual: "" });
    } catch {
      // A button group node removed mid-scan: skip it.
    }
  }

  const refs = mergeSplits(out);
  numberRefs(refs, panels);
  for (const r of refs) {
    const by = filledBy(r.els[0], r.info.value);
    if (by) r.info.filledBy = by;
  }
  return { refs, roots: w.roots, capped: w.capped || unread > 0, unread, nodesCapped: w.capped };
}

/**
 * The name of the section a Workday entry is in, from its heading (the element whose id is the section's aria-labelledby),
 * else from that id ("Work-Experience-section" is "Work Experience").
 */
/** Longest section name put in a label: a long heading would push the legend past normalizeLabel's cut and make From and To one key. */
const MAX_SECTION_NAME = 40;

function sectionName(section: Element): string {
  const id = sectionIdOf(section);
  return clean(byId(section, id)?.textContent).slice(0, MAX_SECTION_NAME).trim() || id.replace(/-section$/, "").replace(/-+/g, " ").slice(0, MAX_SECTION_NAME).trim();
}

const CONTAINER_STOP = new Set(["body", "html", "form", "main"]);
const MAX_CONTAINER_DEPTH = 8;
const MIN_CONTAINER_SIMILARITY = 0.5;

function setJaccard(a: ReadonlySet<string>, b: ReadonlySet<string>): number {
  if (a.size === 0 || b.size === 0) return 0;
  let inter = 0;
  for (const x of a) if (b.has(x)) inter++;
  return inter === 0 ? 0 : inter / (a.size + b.size - inter);
}

/**
 * Read-only heuristic grouping for non-Workday forms (when `panelOf` returns null): finds repeated sibling containers
 * (fieldsets, list items, or cards with the same tag and similar field sets) and returns each grouped ref's container
 * and 1-based ordinal in document order. Single-section forms without repeated sibling containers return an empty map
 * so flat numbering is preserved.
 */
function siblingContainerOrdinals(refs: readonly FieldRef[], ungrouped: readonly number[]): Map<number, { container: Element; n: number }> {
  const result = new Map<number, { container: Element; n: number }>();
  if (ungrouped.length < 2) return result;

  // Map each candidate container to the field keys (kind|normalizedLabel) inside it, and each parent to its candidate children.
  const fieldsIn = new Map<Element, Set<string>>();
  const childrenOf = new Map<Element, Element[]>();
  const childSeen = new Map<Element, Set<Element>>();
  const ancestorsOf = new Map<number, Element[]>(); // outermost-first list of candidate containers for each ref

  for (const idx of ungrouped) {
    const r = refs[idx]!;
    const el = r.els[0];
    if (!el) continue;
    const base = normalizeLabel(stripEntryMark(r.info.label));
    const fieldKey = base ? `${r.info.kind}|${base}` : "";
    const chain: Element[] = [];
    for (let cur = el.parentElement, d = 0; cur && d < MAX_CONTAINER_DEPTH; cur = cur.parentElement, d++) {
      if (CONTAINER_STOP.has(cur.localName)) break;
      const parent = cur.parentElement;
      if (!parent) break;
      chain.push(cur);
      if (fieldKey) {
        let set = fieldsIn.get(cur);
        if (!set) { set = new Set(); fieldsIn.set(cur, set); }
        set.add(fieldKey);
      }
      let seen = childSeen.get(parent);
      if (!seen) { seen = new Set(); childSeen.set(parent, seen); }
      if (!seen.has(cur)) {
        seen.add(cur);
        let list = childrenOf.get(parent);
        if (!list) { list = []; childrenOf.set(parent, list); }
        list.push(cur);
      }
    }
    if (chain.length > 0) ancestorsOf.set(idx, chain.reverse()); // outermost first
  }

  // Cluster sibling containers under each parent by tag name and field-set Jaccard similarity.
  const ordinalOf = new Map<Element, number>();
  for (const siblings of childrenOf.values()) {
    if (siblings.length < 2) continue;
    const clusters: Array<{ tag: string; members: Element[] }> = [];
    for (const c of siblings) {
      const fset = fieldsIn.get(c);
      if (!fset || fset.size === 0) continue;
      let joined = false;
      for (const cl of clusters) {
        if (cl.tag !== c.localName) continue;
        if (cl.members.some(m => setJaccard(fieldsIn.get(m)!, fset) >= MIN_CONTAINER_SIMILARITY)) {
          cl.members.push(c);
          joined = true;
          break;
        }
      }
      if (!joined) clusters.push({ tag: c.localName, members: [c] });
    }
    for (const cl of clusters) {
      if (cl.members.length < 2) continue;
      cl.members.forEach((c, i) => ordinalOf.set(c, i + 1));
    }
  }

  if (ordinalOf.size === 0) return result;
  for (const idx of ungrouped) {
    const chain = ancestorsOf.get(idx);
    if (!chain) continue;
    // Outermost qualifying repeated sibling container gives the entry boundary (so duplicate fields inside one entry stay together).
    for (const c of chain) {
      const n = ordinalOf.get(c);
      if (n !== undefined) {
        result.set(idx, { container: c, n });
        break;
      }
    }
  }
  return result;
}

/**
 * Number the fields of a scan by entry (sections.assignSections), given the fields in document order.
 *
 * A field inside one of Workday's repeatable-section entries is entry n of that section, n being the entry's position among
 * its section's entries (wdsections.panelOf, found from the field up, so a scan of one entry numbers it as a scan of the page
 * does). Its label is prefixed with the section's name ("Work Experience Location", "Education From") so shared labels across
 * sections get distinct bank keys, and a label that appears more than once in one entry takes its occurrence ("Description 2")
 * and is marked `repeated`. Outside Workday, repeated sibling containers with similar field sets supply entry ordinals via
 * `PanelCtx`; every other field is counted over the page, as before. `cache` is panelOf's, shared with the scan.
 */
export function numberRefs(refs: FieldRef[], cache: Map<Element, WdEntry[]> = new Map()): void {
  const ctx: Array<PanelCtx | undefined> = new Array(refs.length);
  const inEntry = new Map<Element, Map<string, FieldRef[]>>();
  const ungrouped: number[] = [];
  for (let i = 0; i < refs.length; i++) {
    const r = refs[i]!;
    const p = r.els[0] ? panelOf(r.els[0], cache) : null;
    if (!p) { ungrouped.push(i); continue; }
    const secName = sectionName(p.section);
    const secNorm = normalizeLabel(secName);
    const rawNorm = normalizeLabel(stripEntryMark(r.info.label));
    if (secNorm && rawNorm) {
      if (rawNorm !== secNorm && !rawNorm.startsWith(secNorm + " ")) {
        r.info.label = `${secName} ${r.info.label}`;
      }
      r.info.sectionPrefix = secName;
    }
    r.entry = { section: sectionIdOf(p.section), n: p.ordinal };
    ctx[i] = { n: p.ordinal };
    const key = r.info.kind + "|" + normalizeLabel(stripEntryMark(r.info.label));
    const group = inEntry.get(p.entry) ?? new Map<string, FieldRef[]>();
    inEntry.set(p.entry, group);
    group.set(key, [...(group.get(key) ?? []), r]);
  }
  if (ungrouped.length >= 2) {
    const grouped = siblingContainerOrdinals(refs, ungrouped);
    for (const [i, g] of grouped) {
      ctx[i] = { n: g.n };
      const r = refs[i]!;
      const key = r.info.kind + "|" + normalizeLabel(stripEntryMark(r.info.label));
      const group = inEntry.get(g.container) ?? new Map<string, FieldRef[]>();
      inEntry.set(g.container, group);
      group.set(key, [...(group.get(key) ?? []), r]);
    }
  }
  for (const group of inEntry.values()) {
    for (const [key, same] of group) {
      if (same.length < 2 || key.endsWith("|")) continue;
      same.forEach((r, k) => {
        if (r.entry) r.entry.repeated = true;
        if (k > 0) r.info.label = `${stripEntryMark(r.info.label)} ${k + 1}`;
      });
    }
  }
  assignSections(refs.map(r => r.info), ctx);
}

export function collectFields(root: ParentNode = document): FieldRef[] {
  return scanForm(root).refs;
}

// --- split dates and phone numbers --------------------------------------------------

function nativeSingle(r: FieldRef): HTMLElement | null {
  if (r.widget !== "native" || r.els.length !== 1) return null;
  const k = r.info.kind;
  return k === "text" || k === "number" || k === "select" || k === "tel" ? r.els[0]! : null;
}

function ownHints(r: FieldRef): string[] {
  const el = r.els[0]!;
  return [r.info.label, el.getAttribute("aria-label") ?? "", el.getAttribute("placeholder") ?? "", el.getAttribute("title") ?? ""];
}

function ids(r: FieldRef): string[] {
  return [r.info.automationId, r.info.name, r.els[0]!.id];
}

function datePart(r: FieldRef): DatePart | "" {
  const el = r.els[0];
  if (!el || r.els.length !== 1 || isPromptInput(el)) return "";
  const ok = nativeSingle(r) !== null || (r.widget === "combobox" && !r.info.multi && !r.manual);
  if (!ok) return "";
  for (const h of ownHints(r)) {
    const p = datePartRole({ label: h, ids: [] });
    if (p) return p;
  }
  return datePartRole({ label: "", ids: ids(r) });
}

/** Do two controls share a small enclosing container (so they are one widget, not neighbours)? */
function together(a: HTMLElement, b: HTMLElement): boolean {
  let n: HTMLElement | null = a;
  for (let d = 0; n && d < 4; d++, n = parentOf(n)) if (n.contains(b)) return true;
  return false;
}

function partValue(el: HTMLElement): string {
  if (el.localName === "select") { const s = el as HTMLSelectElement; return s.selectedIndex >= 0 && s.value !== "" ? clean(s.options[s.selectedIndex]!.text) : ""; }
  if (isComboPart(el)) return readWidgetValue(el)[0] ?? "";
  return clean((el as HTMLInputElement).value);
}

/**
 * Whether a year control is a whole date by itself (Workday's Education From / To): the one control of a fieldset, whose legend
 * is the date's question. A fieldset with another control is a form section, and its year a question of its own ("Graduation
 * year" among a school and a degree). A month box that failed to pair with its year (together()) is such a neighbour too, so
 * the year is not taken alone and no month is left orphaned.
 */
function yearAlone(r: FieldRef): boolean {
  const el = r.els[0]!;
  // Workday's own shape only: its year part, or any control inside one of its entry panels. Another site's lone "year" box is a question.
  if (!workdayDatePart(el) && panelOf(el) === null) return false;
  // Structural: a Workday year part that is the only date part of its date's wrapper is a year-only date, fieldset or not (a
  // tenant may give the date no fieldset or legend). A wrapper that also holds a month or day part is not year-only.
  // Only when no month or day part shares its form field (or, with none, its fieldset, else its wrapper's parent): a date laid out one wrapper per
  // part is month+year, and taking its year alone would orphan the month (main's rule below then decides).
  const wrapper = workdayDatePart(el) ? el.closest(WD_DATE_WRAPPER) : null;
  const field = wrapper ? el.closest("[data-automation-id^=formField-]") ?? el.closest("fieldset") ?? wrapper.parentElement : null;
  const monthOrDay = (e: Element): boolean => /^dateSection(Month|Day)-input$/.test(e.getAttribute("data-automation-id") ?? "");
  if (wrapper && Array.from(wrapper.querySelectorAll("input, select")).filter(workdayDatePart).length === 1
    && !(field && Array.from(field.querySelectorAll("input, select")).some(monthOrDay))) return true;
  const set = el.closest("fieldset");
  return set !== null && set.querySelectorAll(CANDIDATE).length === 1;
}

/** The element around one Workday date's parts (and, as read by third parties, its display boxes and calendar icon). */
export const WD_DATE_WRAPPER = "[data-automation-id=dateInputWrapper]";

/** Workday's date controls: every month, day and year box is "dateSection<Part>-input", whatever date it belongs to. */
function workdayDatePart(el: Element): boolean {
  return /^dateSection(Month|Day|Year)-input$/.test(el.getAttribute("data-automation-id") ?? "");
}

/** A split date made of Workday's date parts: what the tracker's and Fill's Workday date handling is scoped to. */
export function workdayDate(r: FieldRef): boolean {
  return r.widget === "split-date" && r.els.length > 0 && workdayDatePart(r.els[0]!);
}

/** Whether an event target is in a Workday date: one of its parts, or anything inside its wrapper. Cheap: no scan. */
export function inWorkdayDate(el: Element): boolean {
  return workdayDatePart(el) || el.closest?.(WD_DATE_WRAPPER) != null;
}

function mergeSplits(refs: FieldRef[]): FieldRef[] {
  const out: FieldRef[] = [];
  for (let i = 0; i < refs.length; i++) {
    const r = refs[i]!;
    const role = datePart(r);
    if (role) {
      const run: FieldRef[] = [r];
      const roles: string[] = [role];
      while (i + run.length < refs.length && run.length < 3) {
        const n = refs[i + run.length]!;
        const nr = datePart(n);
        if (!nr || roles.includes(nr) || !together(r.els[0]!, n.els[0]!)) break;
        run.push(n); roles.push(nr);
      }
      if (run.length >= 2) {
        out.push(dateRef(run, roles as DatePart[]));
        i += run.length - 1;
        continue;
      }
      if (role === "year" && yearAlone(r)) { out.push(dateRef(run, ["year"])); continue; }
    }
    const next = refs[i + 1];
    if (next) {
      const pair = phonePair(r, next);
      if (pair) { out.push(pair); i++; continue; }
    }
    out.push(r);
  }
  return out;
}

/** Workday ids that structure a date rather than name its field: every date has them, so as an identity they would join all dates into one. */
const WORKDAY_DATE_STRUCTURE = /^(dateSection(Month|Day|Year)-input|dateInputWrapper)$/;

/** A Workday date part's identity: the form field around it ("formField-startDate"), else the nearest ancestor id that is not a date's own structure; "" when there is none. */
export function workdayDateId(el: Element): string {
  let near = "";
  for (let n = el.parentElement; n; n = n.parentElement) {
    const id = n.getAttribute("data-automation-id");
    if (!id) continue;
    if (id.startsWith("formField-")) return id;
    if (!near && !WORKDAY_DATE_STRUCTURE.test(id)) near = id;
  }
  return near;
}

function dateRef(run: FieldRef[], roles: DatePart[]): FieldRef {
  const els = run.map(r => r.els[0]!);
  const avoid = ["month", "day", "year", "mm", "dd", "yyyy", "yy", ...run.flatMap(ownHints).map(normalizeLabel)];
  // Workday: the form field around the date (workdayDateId), never a part's own automation id ("dateSectionYear-input" in every part)
  // nor the wrapper every date has ("dateInputWrapper"): either would give From and To of every entry one signature.
  // Another site's parts keep the nearest automation id, their own included.
  const automationId = workdayDatePart(els[0]!) ? workdayDateId(els[0]!) : els[0]!.closest("[data-automation-id]")?.getAttribute("data-automation-id") ?? "";
  // No question text at all: the form field's id still names the end of the period, so From and To never share "Date".
  // The name is cut at "current value is" (dateGroupText); the sensitivity is not. A question whose secret or self-ID words come
  // after those words ("If the current value is wrong, enter your date of birth") keeps its whole text, so it is classified as
  // what it asks for and never stored as a plain date.
  const cut = groupLabel([els[0]!], avoid, true, dateGroupText);
  const whole = groupLabel([els[0]!], avoid, true);
  // The stricter of the two wins (secret over self-ID over standard), so neither text can lower what the other found.
  const RANK = { standard: 0, self_id: 1, secret: 2 } as const;
  const rank = (label: string): number => RANK[classify({ kind: "date", label, name: "", autocomplete: "" })];
  const named = rank(whole) > rank(cut) ? whole : cut;
  const label = named || dateIdLabel(automationId) || "Date";
  const info = base(els[0]!, "date", label);
  delete info.maxChars; // the month box's limit says nothing about the date
  info.name = "";
  info.autocomplete = "";
  info.automationId = automationId;
  info.required = run.some(r => r.info.required);
  info.value = splitDateValue(els, roles);
  return { info, els, widget: "split-date", manual: "", parts: roles };
}

/**
 * "From" or "To" for a Workday date's form-field id (formField-startDate, formField-endDate, and Education's year-only
 * formField-firstYearAttended / formField-lastYearAttended, the latter pair claimed by third-party notes): the words
 * match.directionOf reads, so the fallback keeps the direction guard. "" for any other id.
 */
function dateIdLabel(automationId: string): string {
  const id = automationId.replace(/^formField-/, "");
  if (/^(startDate|firstYearAttended)$/.test(id)) return "From";
  if (/^(endDate|lastYearAttended)$/.test(id)) return "To";
  return "";
}

/** The saved-answer form of a split date's controls now: ISO, or "YYYY" for a date whose only control is a year; [] when incomplete. */
function splitDateValue(els: readonly HTMLElement[], roles: ReadonlyArray<string | undefined>): string[] {
  const v: { y?: string; m?: string; d?: string } = {};
  els.forEach((el, k) => { const p = roles[k]; if (p === "year" || p === "month" || p === "day") v[p === "year" ? "y" : p === "month" ? "m" : "d"] = partValue(el); });
  const iso = composeDate(v, els.length === 1 && roles[0] === "year");
  return iso ? [iso] : [];
}

/** A country-code control next to a phone-number control is one phone answer. */
function phonePair(a: FieldRef, b: FieldRef): FieldRef | null {
  for (const [code, num] of [[a, b], [b, a]] as const) {
    const ce = code.els[0]!, ne = num.els[0]!;
    if (code.els.length !== 1 || num.els.length !== 1) continue;
    // A Workday prompt is a search box whose answer is its chips: never a split phone's code control (only the prompt driver writes to it).
    const codeOk = !isPromptInput(ce) && ((code.widget === "native" && ["text", "select", "tel", "number"].includes(code.info.kind)) || code.widget === "combobox");
    if (!codeOk || num.widget !== "native" || !["tel", "text", "number"].includes(num.info.kind)) continue;
    if (!isPhoneCode({ label: ownHints(code).join(" "), autocomplete: code.info.autocomplete, ids: ids(code) })) continue;
    if (isPhoneCode({ label: ownHints(num).join(" "), autocomplete: num.info.autocomplete, ids: ids(num) })) continue;
    if (!isPhoneNumber(num.info) || !together(ce, ne)) continue;
    const info = { ...num.info, options: [], value: [] as string[] };
    delete info.maxChars; // the number box's limit does not bound the joined answer
    const codeVal = code.widget === "combobox" ? (readWidgetValue(ce)[0] ?? "") : partValue(ce);
    const joined = composePhone(codeVal, partValue(ne));
    info.value = joined ? [joined] : [];
    info.required = code.info.required || num.info.required;
    info.kind = "tel";
    return { info, els: [ce, ne], widget: "split-phone", manual: code.manual, parts: ["code", "number"] };
  }
  return null;
}

// --- what a field holds now, and what Fill wrote into it ---------------------------------------

/**
 * What a field holds right now, read the way scanForm reads `info.value` (test/dom-runner.ts holds the
 * two equal on a page of every widget). Fill uses it to record what it wrote, and to tell, later,
 * whether the field still holds that.
 */
export function readRefValue(ref: FieldRef): string[] {
  const els = ref.els;
  const first = els[0]!;
  switch (ref.widget) {
    case "split-date": return splitDateValue(els, ref.parts ?? []);
    case "split-phone": {
      const [ce, ne] = els as [HTMLElement, HTMLElement];
      const code = isCombo(ce) && ce.localName !== "select" ? (readWidgetValue(ce)[0] ?? "") : partValue(ce);
      const joined = composePhone(code, partValue(ne));
      return joined ? [joined] : [];
    }
    case "combobox": return readWidgetValue(first);
    case "aria-radio": return els.filter(m => m.getAttribute("aria-checked") === "true").map(optionLabel);
    case "button-group": {
      const sel = selectedButton(els);
      return sel ? [optionLabel(sel)] : [];
    }
    case "aria-checkbox": return [first.getAttribute("aria-checked") === "true" ? "yes" : "no"];
    case "contenteditable": {
      const text = (first.innerText || first.textContent || "").trim();
      return text ? [text] : [];
    }
    default: break;
  }
  if (first.localName === "select") {
    const s = first as HTMLSelectElement;
    if (s.multiple) return Array.from(s.selectedOptions).map(o => clean(o.text));
    return s.value !== "" && s.selectedIndex >= 0 ? [clean(s.options[s.selectedIndex]!.text)] : [];
  }
  const kind = ref.info.kind;
  if (kind === "radio" || (kind === "checkbox" && els.length > 1)) return (els as HTMLInputElement[]).filter(m => m.checked).map(optionLabel);
  if (kind === "checkbox") return [(first as HTMLInputElement).checked ? "yes" : "no"];
  if (kind === "file" || kind === "password") return [];
  const v = (first as HTMLInputElement).value;
  return v ? [v] : [];
}

export function sameValues(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((v, i) => v === b[i]);
}

interface FillRecord { key: string; review: boolean; meaning: boolean; value: string[] }

/**
 * What Fill last wrote into each control: the answer's key, whether it was a review fill, and the
 * value the field held right after. A WeakMap, so a removed control takes its record with it.
 * scanForm marks a field `filledBy` only while its value still equals the record: any edit, however
 * small, ends the claim that the value is Vani's own fill coming back.
 */
let fills = new WeakMap<Element, FillRecord>();

/**
 * How many Fill passes are writing now (fill.fillAll / fill.fillRef, from their first write to the record of what they wrote).
 * Fill's own focus moves fire trusted focus events (a Workday date part is focused to take its keystrokes), and a date it has
 * written is not yet in `fills` while the pass runs: the tracker reads this so such a focusout never takes Fill's value as the
 * person's.
 */
let fillPasses = 0;
/** Controls the running Fill pass has started on (fillTouching): forgotten when the last pass ends. */
let passTouched = new WeakSet<Element>();

/** A Fill pass is about to write `ref` (or put it back): from now until the pass ends, what it reads may be Fill's half-done work. */
export function fillTouching(ref: FieldRef): void {
  for (const e of ref.els) passTouched.add(e);
}

/** Whether a running Fill pass has started on `el`. */
export function fillTouched(el: Element): boolean {
  return fillPasses > 0 && passTouched.has(el);
}

/** Whether a Fill pass is writing now. */
export function fillWriting(): boolean {
  return fillPasses > 0;
}

/**
 * How many of Fill's (or Undo's) own calls that make the browser fire TRUSTED events are running now. Each fires them synchronously,
 * inside the call: click() or a synthetic click (fill.realClick) on a checkbox, a radio or a label that activates one fires a trusted
 * input and change; execCommand fires a trusted beforeinput and input. No event of the person's can land inside a synchronous call
 * (their input is a task of its own, run only once the call has returned), so every trusted event heard while one runs is Fill's:
 * fill.notePerson and the tracker's touch/settle pass it over. Every such call in fill.ts goes through byFill.
 */
let fillActs = 0;
export function byFill<T>(fn: () => T): T {
  fillActs++;
  try { return fn(); } finally { fillActs--; }
}

/** Whether one of Fill's own trusted-event calls (byFill) is running now. */
export function fillActing(): boolean {
  return fillActs > 0;
}

/** Told once the last running Fill pass has ended (its writes recorded): see onFillPassEnd. */
const passEndListeners = new Set<() => void>();

/** Call `fn` each time no Fill pass is running any more; returns the unsubscribe. A listener that throws does not stop the others. */
export function onFillPassEnd(fn: () => void): () => void {
  passEndListeners.add(fn);
  return () => { passEndListeners.delete(fn); };
}

/** Told each time Undo has put a field back as it was before Fill (fill.undoFill), or a Workday date was left unsettled: see onPutBack. */
const putBackListeners = new Set<(ref: FieldRef, settled: boolean) => void>();

/** Call `fn` with each field put back or left unsettled (putBackDone); returns the unsubscribe. A listener that throws does not stop the others. */
export function onPutBack(fn: (ref: FieldRef, settled: boolean) => void): () => void {
  putBackListeners.add(fn);
  return () => { putBackListeners.delete(fn); };
}

/**
 * What `ref` holds now is neither Fill's nor the person's. `settled`: Undo put it back as it was before Fill. Not settled: a Workday
 * date that Fill's failed write or put-back, or Undo's, left in a state that is neither (a mix such as Fill's month over the old year).
 */
export function putBackDone(ref: FieldRef, settled = true): void {
  for (const fn of [...putBackListeners]) { try { fn(ref, settled); } catch { /* one listener's failure is its own */ } }
}

/** Run one Fill pass, from its first write to remember(): fillWriting() is true throughout, whatever it throws. */
export async function asFillPass<T>(pass: () => Promise<T>): Promise<T> {
  fillPasses++;
  try { return await pass(); } finally {
    fillPasses--;
    if (fillPasses === 0) {
      passTouched = new WeakSet();
      for (const fn of [...passEndListeners]) { try { fn(); } catch { /* one listener's failure is its own */ } }
    }
  }
}

/**
 * Remember that Fill wrote `value` into `ref` for answer `key` (`meaning`: an embedding chose it); by default the field's current
 * value. Returns the value recorded.
 */
export function recordFill(ref: FieldRef, key: string, review: boolean, meaning = false, value: string[] = readRefValue(ref)): string[] {
  fills.set(ref.els[0]!, { key, review, meaning, value });
  return value;
}

/** Forget what Fill wrote into `ref` (its fill was undone). */
export function forgetFill(ref: FieldRef): void {
  fills.delete(ref.els[0]!);
}

/** Forget every record (the person cleared the marks). */
export function forgetFills(): void {
  fills = new WeakMap();
}

/** `{key, review, meaning?}` when `el` was filled by Fill and `value` is still exactly what Fill left in it. */
export function filledBy(el: Element | undefined, value: readonly string[]): FieldInfo["filledBy"] {
  const rec = el ? fills.get(el) : undefined;
  return rec && sameValues(rec.value, value) ? { key: rec.key, review: rec.review, ...(rec.meaning ? { meaning: true as const } : {}) } : undefined;
}

/** Whether Fill's record for `el` still matches `value`. none: Fill did not write it. */
export function writeStatus(el: Element | undefined, value: readonly string[]): "none" | "held" | "changed" {
  const rec = el ? fills.get(el) : undefined;
  if (!rec) return "none";
  return sameValues(rec.value, value) ? "held" : "changed";
}
