// Workday's search-and-pick prompts: How Did You Hear About Us?, Field of Study, Type to Add Skills. The field is an
// <input data-uxi-widget-type="selectinput"> inside a [data-uxi-widget-type="multiselect"] container; what it holds is
// the chips of that container's selectedItemList, never the text typed into the input (it is empty after a pick and
// Workday clears leftover text on blur). The choices are a popup appended to the page, tied back to the container by
// data-associated-widget, and virtualised (a window of a longer list), so a choice is made by searching, not scanning.
// Observed on a live Safari page, 2026-12-03; see extension/README.md "Workday prompts". Also seen live: the inputs carry
// aria-required="false" when not required, and a leaf carries data-automation-checked, data-uxi-multiselectlistitem-isselected
// and -hassidecharm. A click on the page's job heading (data-automation-id=jobTitleHeading) closes an open popup. This file only
// reads the DOM: fill.ts drives it.
import { closestComposed, composedContains } from "./domwidget";
import { clean, ownText } from "./optiontext";
export { exactLabel } from "./normalize";

export const PROMPT_BOX = "[data-uxi-widget-type=multiselect]";
export const PROMPT_POPUP = "[data-automation-id=responsiveMonikerPrompt]";
/** Longest chip or option label read; a longer one is a page's attack on the matcher, not a choice. */
export const MAX_PROMPT_LABEL = 300;
const MAX_CHIPS = 200;

function promptRoots(el: Element): ParentNode[] {
  const roots: ParentNode[] = [];
  const own = el.getRootNode?.() as ParentNode | undefined;
  if (own && typeof own.querySelectorAll === "function") roots.push(own);
  if (el.ownerDocument && el.ownerDocument !== own && typeof el.ownerDocument.querySelectorAll === "function") {
    roots.push(el.ownerDocument);
  }
  return roots;
}

function findByIdInRoot(root: ParentNode, id: string): HTMLElement | null {
  const docOrShadow = root as { getElementById?: (s: string) => HTMLElement | null };
  if (typeof docOrShadow.getElementById === "function") {
    const found = docOrShadow.getElementById(id);
    if (found) return found;
  }
  if (typeof root.querySelectorAll === "function") {
    for (const el of Array.from(root.querySelectorAll<HTMLElement>("[id]"))) {
      if (el.getAttribute("id") === id) return el;
    }
  }
  return null;
}

/** The container of a prompt's search input, or null when `el` is not one. */
export function promptBox(el: Element): HTMLElement | null {
  if (el.localName !== "input" || el.getAttribute("data-uxi-widget-type") !== "selectinput") return null;
  return closestComposed(el, PROMPT_BOX);
}

export const isPromptInput = (el: Element): boolean => promptBox(el) !== null;

/** A promptOption's own label attribute, else its text; one character past MAX_PROMPT_LABEL says it was cut. */
export function promptLabel(node: Element | null): string {
  if (!node) return "";
  const attr = node.getAttribute("data-automation-label");
  return attr !== null ? clean(attr, MAX_PROMPT_LABEL + 1) : ownText(node, MAX_PROMPT_LABEL + 1);
}

/** A chip's label, cut to MAX_PROMPT_LABEL. */
export function chipLabel(chip: Element): string {
  return promptLabel(chip.querySelector("[data-automation-id=promptOption]") ?? chip).slice(0, MAX_PROMPT_LABEL);
}

/** The chips this field holds, in order: only those of its own selectedItemList. */
export function promptChips(box: Element): HTMLElement[] {
  return Array.from(box.querySelectorAll<HTMLElement>("[data-automation-id=selectedItemList] [data-automation-id=selectedItem]")).slice(0, MAX_CHIPS);
}

/** The chip labels of a prompt's input (empty when it holds none), or null when `el` is not a prompt input. */
export function promptValue(el: Element): string[] | null {
  const box = promptBox(el);
  if (!box) return null;
  return promptChips(box).map(chipLabel).filter(Boolean);
}

/** The popup that belongs to this container: matched by exact id equality, never by a selector built from the id. */
export function promptPopup(box: Element): HTMLElement | null {
  const id = box.getAttribute("id");
  if (!id) return null;
  for (const root of promptRoots(box)) {
    for (const p of Array.from(root.querySelectorAll<HTMLElement>(PROMPT_POPUP))) {
      if (p.getAttribute("data-associated-widget") === id) return p;
    }
  }
  return null;
}

/**
 * The search input of the prompt a popup belongs to (a click inside the popup stands for that field). A real popup is
 * a separate tree: an element that names itself a popup but holds the field it names (a page wrapping its form) is none.
 */
export function popupInput(popup: Element): HTMLElement | null {
  const id = popup.getAttribute("data-associated-widget");
  if (!id) return null;
  let box: HTMLElement | null = null;
  for (const root of promptRoots(popup)) {
    box = findByIdInRoot(root, id);
    if (box) break;
  }
  const input = box?.querySelector<HTMLElement>("input[data-uxi-widget-type=selectinput]") ?? null;
  return input && promptBox(input) === box && !composedContains(popup, input) ? input : null;
}

/** Is `el` inside the popup of some prompt (its list, and the radio or checkbox in each option)? Not a question of the form. */
export function inPromptPopup(el: Element): boolean {
  const popup = closestComposed(el, PROMPT_POPUP);
  return popup !== null && popupInput(popup) !== null;
}

export type PromptMode = "single" | "multi";

/** The mode of a prompt, as its popup said when it was last open on this page. */
const modes = new WeakMap<Element, PromptMode>();

/** `single` or `multi` from the popup's data-uxi-prompt-type, remembered for the container; null when it says neither. */
export function notePromptMode(box: Element, popup: Element): PromptMode | null {
  const t = popup.getAttribute("data-uxi-prompt-type");
  const mode: PromptMode | null = t === "singleselect" ? "single" : t === "multiselect" ? "multi" : null;
  if (mode) modes.set(box, mode);
  return mode;
}

/** The mode a popup reported for this container on this page, or null when none has. */
export const knownPromptMode = (box: Element): PromptMode | null => modes.get(box) ?? null;

/**
 * Does this prompt take several values? Nothing on a closed prompt says (single and multi look alike; only the open
 * popup carries data-uxi-prompt-type), so: the mode a popup reported on this page; else more than one chip is multi
 * and exactly one chip is single (and is left alone by Fill); else, with no chip yet, it is treated as multi so every
 * saved value is offered, and the first popup Fill opens settles it (fill.ts stops after one value on a single).
 */
export function promptIsMulti(box: Element): boolean {
  const known = modes.get(box);
  if (known) return known === "multi";
  return promptChips(box).length !== 1;
}

/** One choice in an open popup. */
export interface PromptOption {
  label: string;
  /** The node to click: only a promptLeafNode, and only one that positively reads not selected. */
  leaf: HTMLElement | null;
  /** True for a leaf node (not a category) whatever its state. */
  isLeaf: boolean;
  selected: boolean;
}

/**
 * The options a popup renders. A menu item without a promptLeafNode, or whose leaf has a side charm (a category that
 * opens a sub-list), is a category: listed with isLeaf false and never clicked. A leaf is "not selected" only when its
 * own attributes say so exactly; an attribute that is missing or says anything else counts as selected, so it is never clicked.
 */
export function promptOptions(popup: Element): PromptOption[] {
  const out: PromptOption[] = [];
  for (const item of Array.from(popup.querySelectorAll<HTMLElement>("[data-automation-id=menuItem]")).slice(0, 500)) {
    const leaf = item.querySelector<HTMLElement>("[data-automation-id=promptLeafNode]");
    const raw = promptLabel((leaf ?? item).querySelector("[data-automation-id=promptOption]"));
    const label = raw.length > MAX_PROMPT_LABEL ? "" : raw; // an oversized label is no choice
    if (!leaf || leaf.getAttribute("data-uxi-multiselectlistitem-hassidecharm") === "true") {
      out.push({ label, leaf: null, isLeaf: false, selected: false });
      continue;
    }
    const checked = leaf.getAttribute("data-automation-checked");
    const aria = item.getAttribute("aria-selected");
    const free = leaf.getAttribute("data-uxi-multiselectlistitem-isselected") === "false"
      && (checked === null || checked === "Not Checked")
      && (aria === null || aria === "false");
    out.push({ label, leaf, isLeaf: true, selected: !free });
  }
  return out;
}
