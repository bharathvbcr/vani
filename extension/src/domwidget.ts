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

/**
 * Enclosing `[role=combobox]` ancestor of an `<input>` element in the composed tree, if any.
 * Bounded so distant containers are never mistaken for a wrapper combobox.
 */
export function comboWrapperOf(el: Element): HTMLElement | null {
  if (el.localName !== "input") return null;
  let cur: Element | null = parentOf(el);
  for (let d = 0; cur && d < 6; d++, cur = parentOf(cur)) {
    if (cur.getAttribute("role") === "combobox") return cur as HTMLElement;
  }
  return null;
}
