// Shared composed-tree traversal and custom ARIA listbox trigger descriptor.
// Realm-safe (nodeType / localName checks, never instanceof) so iframe elements
// and minimal test DOMs work identically.

/** An element's parent in the composed tree, stepping out of an open shadow root to its host. */
export function parentOf(n: Element): HTMLElement | null {
  if (n.parentElement) return n.parentElement;
  const root = n.getRootNode?.() as { nodeType?: number; host?: Element } | null | undefined;
  if (root && root.host && (root.nodeType === undefined || root.nodeType === 11)) {
    return root.host as HTMLElement;
  }
  return null;
}

/** Maximum composed-tree ancestor hops for `closestComposed`. */
export const MAX_COMPOSED_DEPTH = 32;

/**
 * Nearest ancestor of `el` (self included) matching `selector` in the composed tree,
 * crossing open shadow root boundaries via `parentOf`. Bounded to `maxDepth` hops.
 */
export function closestComposed(el: Element, selector: string, maxDepth = MAX_COMPOSED_DEPTH): HTMLElement | null {
  let cur: Element | null = el;
  for (let d = 0; cur && d <= maxDepth; d++) {
    if (typeof cur.matches === "function") {
      try {
        if (cur.matches(selector)) return cur as HTMLElement;
      } catch {
        return null;
      }
    }
    if (d === 0 && typeof cur.closest === "function") {
      try {
        const direct = cur.closest(selector);
        if (direct) return direct as HTMLElement;
      } catch {
        return null;
      }
    }
    cur = parentOf(cur);
  }
  return null;
}

/** Whether `ancestor` contains `descendant` in the composed tree (across open shadow roots). */
export function composedContains(ancestor: Element, descendant: Element): boolean {
  if (ancestor === descendant) return true;
  if (typeof ancestor.contains === "function" && ancestor.contains(descendant)) return true;
  for (let cur: Element | null = parentOf(descendant); cur; cur = parentOf(cur)) {
    if (cur === ancestor) return true;
  }
  return false;
}

/**
 * Nearest container of `a`, at most `maxDepth` nodes up from it (self included), that holds `b` in the
 * composed tree. Only `a`'s side is bounded, as extract.ts's split-field pairing always was: a part nested
 * deep inside the shared row still pairs, while controls whose nearest common container is far from `a`
 * never merge into a false split field.
 */
export function sharedContainer(a: Element, b: Element, maxDepth = 4): HTMLElement | null {
  let cur: Element | null = a;
  for (let d = 0; cur && d < maxDepth; d++, cur = parentOf(cur)) {
    if (composedContains(cur, b)) return cur as HTMLElement;
  }
  return null;
}

/** Single descriptor for native and ARIA combobox / listbox-button triggers. */
export const LISTBOX_TRIGGER_DESCRIPTOR = {
  /** Native tags whose `aria-haspopup="listbox"` marks a combobox trigger. */
  haspopupTags: ["button", "input"] as readonly string[],
  /** Native tags whose `aria-haspopup="listbox"` displays the chosen value as its own text. */
  valueButtonTags: ["button"] as readonly string[],
  /** ARIA roles whose `aria-haspopup="listbox"` marks a value-bearing listbox button trigger. */
  haspopupRoles: ["button"] as readonly string[],
  /** ARIA roles that are combobox triggers directly. */
  comboRoles: ["combobox"] as readonly string[],
} as const;

export const LISTBOX_TRIGGER_SELECTORS: readonly string[] = [
  ...LISTBOX_TRIGGER_DESCRIPTOR.comboRoles.map(r => `[role=${r}]`),
  ...LISTBOX_TRIGGER_DESCRIPTOR.haspopupTags.filter(t => t !== "input").map(t => `${t}[aria-haspopup=listbox]`),
  ...LISTBOX_TRIGGER_DESCRIPTOR.haspopupRoles.map(r => `[role=${r}][aria-haspopup=listbox]`),
];

export const CANDIDATE_SELECTOR = [
  "input",
  "select",
  "textarea",
  ...LISTBOX_TRIGGER_SELECTORS,
  "button[aria-pressed]",
  "[role=button][aria-pressed]",
  "[contenteditable]",
  "[role=listbox]",
  "[role=radio]",
  "[role=checkbox]",
  "[role=switch]",
].join(", ");

/**
 * A button dropdown (native `<button>` or `[role=button]`) with `aria-haspopup="listbox"`,
 * whose accessible name may carry the value it currently displays.
 */
export function isListboxValueButton(el: Element): boolean {
  if (el.getAttribute("aria-haspopup") !== "listbox") return false;
  return LISTBOX_TRIGGER_DESCRIPTOR.valueButtonTags.includes(el.localName)
    || LISTBOX_TRIGGER_DESCRIPTOR.haspopupRoles.includes(el.getAttribute("role") ?? "");
}

/** Whether `el` is a combobox or listbox-popup trigger derived from `LISTBOX_TRIGGER_DESCRIPTOR`. */
export function isComboTrigger(el: Element): boolean {
  const role = el.getAttribute("role") ?? "";
  if (LISTBOX_TRIGGER_DESCRIPTOR.comboRoles.includes(role)) return true;
  if (el.getAttribute("aria-haspopup") !== "listbox") return false;
  return LISTBOX_TRIGGER_DESCRIPTOR.haspopupTags.includes(el.localName)
    || LISTBOX_TRIGGER_DESCRIPTOR.haspopupRoles.includes(role);
}

/** Maximum composed-tree ancestor hops from an `<input>` to its enclosing `[role=combobox]` wrapper. */
export const COMBO_WRAPPER_DEPTH = 6;

/**
 * Enclosing `[role=combobox]` ancestor of an `<input>` element in the composed tree, if any.
 * Bounded so distant containers are never mistaken for a wrapper combobox.
 */
export function comboWrapperOf(el: Element): HTMLElement | null {
  if (el.localName !== "input") return null;
  let cur: Element | null = parentOf(el);
  for (let d = 0; cur && d < COMBO_WRAPPER_DEPTH; d++, cur = parentOf(cur)) {
    if (cur.getAttribute("role") === "combobox") return cur as HTMLElement;
  }
  return null;
}

/**
 * Resolved `aria-expanded` state for a combobox trigger, falling back to its enclosing
 * `[role=combobox]` wrapper only when unset on the trigger itself (`??` precedence).
 */
export function comboExpanded(trigger: Element): string | null {
  return trigger.getAttribute("aria-expanded") ?? comboWrapperOf(trigger)?.getAttribute("aria-expanded") ?? null;
}

/**
 * Whether `c` is a nested listbox toggle button (`button[aria-haspopup=listbox]` or
 * `[role=button][aria-haspopup=listbox]`) belonging directly to `wrap`, with no
 * intermediate `[role=combobox]` between them.
 */
export function isWrapperToggle(c: Element, wrap: HTMLElement | null): boolean {
  if (!wrap || c === wrap) return false;
  if (!isListboxValueButton(c) || c.getAttribute("role") === "combobox") return false;
  if (!composedContains(wrap, c)) return false;
  for (let cur: Element | null = parentOf(c); cur && cur !== wrap; cur = parentOf(cur)) {
    if (cur.getAttribute("role") === "combobox") return false;
  }
  return true;
}
