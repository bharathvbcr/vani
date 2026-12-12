// Unified, provenance-aware combobox state reader. Everything here is realm-safe
// (localName and attribute checks, never instanceof) because extract.ts scans
// same-origin iframes whose elements belong to another window's constructors.
import { promptBox, promptIsMulti, promptValue } from "./workdayprompt";

export const MAX_LABEL = 300;
/**
 * What ownText leaves out, with everything inside it. An svg is an icon, never wording: Workable's radio questions carry an
 * icon whose fallback text ("SVGs not supported by this browser") was read as the question of eight self-ID groups (bank,
 * 2026-12-07; signatures race@2, gender@4, veteran@6, disability@8), saved as standard answers under that text.
 */
export const OWN_TEXT_SKIP = "input, select, textarea, option, button, script, style, svg, [aria-hidden=true]";

const PLACEHOLDER_TEXT = /^(select|choose|please select|pick|none selected|search|type to search|-+)\b/i;
const SINGLE = "[class*=single-value i], [class*=singlevalue i]";
// Chips of a multi-select: react-select's multi-value, MUI's chip label, or an element whose class is exactly chip/pill/tag/token.
const MULTI = "[class*=multi-value i], [class*=multivalue i], [class*=chip-label i], [class~=chip], [class~=pill], [class~=tag], [class~=token]";
const MULTI_LABEL = "[class*=multi-value__label i], [class*=multivalue__label i], [class*=chip-label i]";
// A wrapper that says the widget takes several values even before any is chosen.
const MULTI_WRAPPER = "[aria-multiselectable=true], [class*=is-multi i], [class*=ismulti i], [class*=multiselect i], [class*=multi-select i]";
const CONTROL_BOUNDARY = "input, select, textarea, button, [role=combobox]";

export type ComboValueSource =
  | "prompt"
  | "chips"
  | "single"
  | "aria-selected"
  | "input"
  | "text"
  | "none";

export interface WidgetState {
  values: string[];
  source: ComboValueSource;
  multi: boolean;
  icon: string;
  scope: HTMLElement | null;
}

function clean(s: string | null | undefined): string {
  return (s ?? "").replace(/\s+/g, " ").trim().slice(0, MAX_LABEL);
}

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
export function parentOf(n: Element): HTMLElement | null {
  if (n.parentElement) return n.parentElement;
  const root = n.getRootNode() as ShadowRoot;
  return (root.host as HTMLElement | undefined) ?? null;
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

/** A chip's text without its remove button or a trailing cross. */
function chipText(n: Element): string {
  return ownText(n).replace(/\s*[×✕✖⨯]$/, "").trim();
}

/** The options a listbox marks aria-selected, in document order. */
function selectedOptions(lb: Element): string[] {
  return Array.from(lb.querySelectorAll("[role=option][aria-selected=true]")).map(o => ownText(o)).filter(Boolean);
}

/**
 * Whether `c` is a foreign form control that marks the boundary of `self`'s widget wrapper.
 * Internal clear/toggle `<button>` elements and chip remove buttons are widget chrome, not
 * foreign controls; foreign inputs (non-hidden), selects, textareas, comboboxes, submit/reset
 * buttons, and unrelated listbox-trigger buttons stop the climb.
 */
function isForeignControl(c: Element, self: HTMLElement): boolean {
  if (c === self || c.closest(MULTI) !== null) return false;
  const tag = c.localName;
  if (tag === "input") return (c.getAttribute("type") ?? "").toLowerCase() !== "hidden";
  if (tag === "select" || tag === "textarea") return true;
  if (c.getAttribute("role") === "combobox") return true;
  if (tag === "button") {
    const type = (c.getAttribute("type") ?? "").toLowerCase();
    if (type === "submit" || type === "reset") return true;
    if (c.getAttribute("aria-haspopup") === "listbox") {
      const selfControls = self.getAttribute("aria-controls");
      const btnControls = c.getAttribute("aria-controls");
      if (!selfControls || !btnControls || selfControls !== btnControls) return true;
    }
    return false;
  }
  return false;
}

function hasForeignControl(container: Element, self: HTMLElement): boolean {
  for (const c of Array.from(container.querySelectorAll(CONTROL_BOUNDARY))) {
    if (isForeignControl(c, self)) return true;
  }
  return false;
}

/**
 * Resolve the widget's value display wrapper (`scope`) and whether an enclosing widget wrapper
 * declares multi-select (`multiWrapper`) in a single bounded climb.
 */
function resolveScope(el: HTMLElement): { scope: HTMLElement | null; multiWrapper: boolean } {
  const hasDisplay = (n: HTMLElement) => n.querySelector(`${SINGLE}, ${MULTI}`) !== null;
  if (el.localName !== "input") {
    const scope = hasDisplay(el) ? el : null;
    let multiWrapper = false;
    let n: HTMLElement | null = el;
    for (let d = 0; n && d < 4; d++, n = parentOf(n)) {
      if (d > 0 && hasForeignControl(n, el)) break;
      if (n.matches(MULTI_WRAPPER)) { multiWrapper = true; break; }
    }
    return { scope, multiWrapper };
  }
  let scope: HTMLElement | null = null;
  let multiWrapper = false;
  let n: HTMLElement | null = el;
  for (let d = 0; n && d < 4; d++, n = parentOf(n)) {
    if (hasForeignControl(n, el)) break;
    if (n.matches(MULTI_WRAPPER)) multiWrapper = true;
    if (scope === null && hasDisplay(n)) scope = n;
    if (scope !== null && multiWrapper) break;
  }
  return { scope, multiWrapper };
}

/**
 * Read a combobox/listbox/button dropdown's full state in one traversal:
 * chosen values, where they came from (`source`), multi-select status, flag/value icon, and wrapper `scope`.
 * Committed DOM displays (`prompt`, `chips`, `single`, `aria-selected`) take precedence over raw `<input>.value`
 * so typed search queries never mask committed selections or pose as chosen values.
 */
export function readComboState(el: HTMLElement): WidgetState {
  // A Workday prompt's answer is its chips; the text in its search box is a query and is never a value.
  const box = promptBox(el);
  if (box) {
    const values = promptValue(el) ?? [];
    return {
      values,
      source: values.length > 0 ? "prompt" : "none",
      multi: promptIsMulti(box),
      icon: "",
      scope: box,
    };
  }

  const role = el.getAttribute("role");
  const { scope, multiWrapper } = resolveScope(el);
  const singleEl = scope?.querySelector(SINGLE) ?? null;
  const icon = iconSignature(singleEl);
  const owned = role === "listbox" ? el : ownedListbox(el);
  const hasMultiChip = scope?.querySelector(MULTI) != null;
  const multi = owned?.getAttribute("aria-multiselectable") === "true" || multiWrapper || hasMultiChip;

  if (role === "listbox") {
    const values = selectedOptions(el);
    return { values, source: values.length > 0 ? "aria-selected" : "none", multi, icon, scope };
  }

  if (scope) {
    const multiLabels = Array.from(scope.querySelectorAll(MULTI_LABEL)).map(chipText).filter(Boolean);
    if (multiLabels.length) return { values: multiLabels, source: "chips", multi: true, icon, scope };
    // Chips without a label element: take the outermost matches only, so a chip and its inner parts are one value.
    const chips = Array.from(scope.querySelectorAll(MULTI));
    const multiBoxes = chips.filter(c => !chips.some(o => o !== c && o.contains(c))).map(chipText).filter(Boolean);
    if (multiBoxes.length) return { values: multiBoxes, source: "chips", multi: true, icon, scope };
    const single = clean(singleEl?.textContent);
    if (single) return { values: [single], source: "single", multi, icon, scope };
  }

  const chosen = owned ? selectedOptions(owned) : [];
  if (chosen.length) return { values: chosen, source: "aria-selected", multi, icon, scope };

  const t = el.localName;
  if (t === "input" || t === "textarea") {
    const v = clean((el as HTMLInputElement).value);
    return v
      ? { values: [v], source: "input", multi, icon, scope }
      : { values: [], source: "none", multi, icon, scope };
  }

  const own = ownText(el);
  return own && !PLACEHOLDER_TEXT.test(own)
    ? { values: [own], source: "text", multi, icon, scope }
    : { values: [], source: "none", multi, icon, scope };
}
