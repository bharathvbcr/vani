// Unified choice-group model shared across extract.ts, fill.ts, and formaudit.ts:
// canonical selection modes, checked-state reading, container-aware group boundary resolution,
// and toggleability rules for native inputs, ARIA roles, and aria-pressed buttons.
import type { FieldInfo } from "./types";

export type ChoiceMode = "single-toggle" | "single-choice" | "multi-choice";
export type ChoiceFamily = "native-radio" | "native-checkbox" | "aria-radio" | "aria-checkbox" | "aria-pressed";

export interface ChoiceRefLike {
  widget: string;
  els: readonly HTMLElement[];
  info: Pick<FieldInfo, "kind" | "options" | "multi">;
}

export interface ResolvedChoiceGroup {
  key: string;
  container: Element | null;
  /** True when a row container was split out of a wider enclosing fieldset/radiogroup/group. */
  splitRow: boolean;
}

const GROUP_CONTAINER = "fieldset, [role=radiogroup], [role=group]";
const PRESSED_SELECTOR = "button[aria-pressed], [role=button][aria-pressed]";
const FAMILY_SELECTOR: Readonly<Record<ChoiceFamily, string>> = {
  "native-radio": "input[type=radio]",
  "native-checkbox": "input[type=checkbox]",
  "aria-radio": "[role=radio]",
  "aria-checkbox": "[role=checkbox], [role=switch]",
  "aria-pressed": PRESSED_SELECTOR,
};
const MULTI_LABEL = /\b(?:(?:select|choose|check|pick)\s+(?:all|any|multiple|one\s+or\s+more|up\s+to)|all\s+that\s+apply|multiple\s+(?:choices|options|selections))\b/i;

function tagOf(el: Element): string {
  return (el.localName || el.tagName || "").toLowerCase();
}

/** Unified checked/selected/pressed reader across native inputs, aria-checked, and aria-pressed. */
export function isChoiceOn(el: Element): boolean {
  if (tagOf(el) === "input") return (el as HTMLInputElement).checked === true;
  if (el.getAttribute("aria-pressed") !== null) return el.getAttribute("aria-pressed") === "true";
  if (el.getAttribute("aria-checked") !== null) return el.getAttribute("aria-checked") === "true";
  return (el as HTMLInputElement).checked === true;
}

/** Whether clicking this choice control when it is on can turn it off (checkboxes, switches, aria-pressed buttons). */
export function isChoiceToggleable(el: Element): boolean {
  if (tagOf(el) === "input") return (el as HTMLInputElement).type === "checkbox";
  if (el.getAttribute("aria-pressed") !== null) return true;
  const role = el.getAttribute("role");
  return role === "checkbox" || role === "switch";
}

/** Canonical choice mode for a FieldRef, or null when the ref is not a choice-group control. */
export function choiceModeOf(ref: ChoiceRefLike): ChoiceMode | null {
  const { widget, info, els } = ref;
  const first = els[0];
  if (first && tagOf(first) === "select") return null;
  const isChoice = widget === "aria-radio" || widget === "aria-checkbox"
    || (widget === "native" && (info.kind === "radio" || info.kind === "checkbox"));
  if (!isChoice) return null;
  if (info.kind === "radio") return "single-choice";
  if (info.multi === true || els.length > 1 || info.options.length > 1) return "multi-choice";
  return "single-toggle";
}

/** Unified hasValue rule for all choice controls across fill.ts and formaudit.ts. */
export function hasChoiceValue(ref: ChoiceRefLike): boolean {
  return ref.els.some(isChoiceOn);
}

/** Unified value reader for all choice controls: ["yes"]|[] for single-toggle, selected option labels otherwise. */
export function readChoiceValue(ref: ChoiceRefLike, optionLabel: (el: HTMLElement) => string): string[] {
  const mode = choiceModeOf(ref);
  if (mode === "single-toggle") {
    const first = ref.els[0];
    return first && isChoiceOn(first) ? ["yes"] : [];
  }
  return ref.els.filter(isChoiceOn).map(optionLabel);
}

/**
 * Container-aware grouping resolver shared by native radios/checkboxes, ARIA radios/checkboxes/switches,
 * and aria-pressed buttons. Uses HTML `name` when present on native inputs, otherwise falls back to
 * enclosing fieldset / [role=radiogroup] / [role=group] or row containers.
 */
export function resolveChoiceGroup(
  el: HTMLElement,
  family: ChoiceFamily,
  scope: number,
  panel: number,
  parentOf: (e: Element) => HTMLElement | null,
  nodeId: (o: object) => number,
): ResolvedChoiceGroup {
  const isNative = family === "native-radio" || family === "native-checkbox";
  const name = isNative ? (el as HTMLInputElement).name : "";
  const enclosing = el.closest(GROUP_CONTAINER);
  if (isNative && name) {
    return { key: `${family}|${scope}|${panel}|n:${name}`, container: enclosing, splitRow: false };
  }

  const parent = parentOf(el) ?? el;

  if (family === "aria-pressed") {
    if (!enclosing) {
      return { key: `${family}|${scope}|${panel}|e:${nodeId(parent)}`, container: parent, splitRow: false };
    }
    const all = Array.from(enclosing.querySelectorAll(PRESSED_SELECTOR));
    const singleRow = all.every(b => (parentOf(b) ?? b) === parent);
    const group = singleRow ? enclosing : parent;
    return { key: `${family}|${scope}|${panel}|e:${nodeId(group)}`, container: group, splitRow: !singleRow };
  }

  if (enclosing) {
    // A wide fieldset/group may hold several distinct question rows, each with multiple controls directly
    // inside the row element (while single-question fieldsets wrap each input in its own <label>/<div>).
    if (parent !== enclosing) {
      const sel = FAMILY_SELECTOR[family];
      const inParent = Array.from(parent.querySelectorAll(sel)).filter(c => (parentOf(c) ?? c) === parent);
      if (inParent.length >= 2) {
        const all = Array.from(enclosing.querySelectorAll(sel));
        if (all.length > inParent.length) {
          return { key: `${family}|${scope}|${panel}|e:${nodeId(parent)}`, container: parent, splitRow: true };
        }
      }
    }
    return { key: `${family}|${scope}|${panel}|e:${nodeId(enclosing)}`, container: enclosing, splitRow: false };
  }

  // Nameless radios and ARIA radios without an explicit fieldset/radiogroup/group fall back to their
  // row/parent container (stepping out of a wrapping <label> so sibling labeled radios stay grouped).
  if (family === "native-radio" || family === "aria-radio") {
    const row = tagOf(parent) === "label" ? (parentOf(parent) ?? parent) : parent;
    return { key: `${family}|${scope}|${panel}|e:${nodeId(row)}`, container: row, splitRow: false };
  }

  // Nameless native checkboxes and ARIA checkboxes/switches outside any fieldset/group stay standalone
  // so unrelated checkboxes directly inside a <form> or <div> never merge.
  return { key: `${family}|${scope}|${panel}|s:${nodeId(el)}`, container: null, splitRow: false };
}

/** Whether a multi-button aria-pressed group allows multiple selections (multi-choice) vs single-choice. */
export function isPressedMulti(container: Element | null, els: readonly HTMLElement[], label: string): boolean {
  const scope = container?.closest(GROUP_CONTAINER) ?? container;
  if (scope?.getAttribute("role") === "radiogroup" || container?.getAttribute("role") === "radiogroup") return false;
  for (const node of [container, scope]) {
    if (!node) continue;
    if (
      node.getAttribute("aria-multiselectable") === "true" ||
      node.getAttribute("data-multi") === "true" ||
      node.getAttribute("data-multiple") === "true" ||
      node.getAttribute("data-selection-mode") === "multiple"
    ) {
      return true;
    }
  }
  if (els.filter(isChoiceOn).length > 1) return true;
  return MULTI_LABEL.test(label);
}
