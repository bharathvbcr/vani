// Shared DOM text-extraction helpers for option labels and widget text.
// Kept free of imports from extract.ts and fill.ts so both modules and
// workdayprompt.ts read identical option labels without circular dependencies.

export const MAX_LABEL = 300;

export function clean(s: string | null | undefined, max = MAX_LABEL): string {
  return (s ?? "").replace(/\s+/g, " ").trim().slice(0, max);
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
export function ownText(el: Element, max = MAX_LABEL): string {
  const doc = el.ownerDocument;
  if (!doc || typeof doc.createTreeWalker !== "function" || typeof NodeFilter === "undefined" || typeof Node === "undefined") {
    return clean(el.textContent, max);
  }
  const walker = doc.createTreeWalker(el, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT | NodeFilter.SHOW_CDATA_SECTION, {
    acceptNode: n => n !== el && n.nodeType === Node.ELEMENT_NODE && (n as Element).matches(OWN_TEXT_SKIP)
      ? NodeFilter.FILTER_REJECT // the element and all it holds
      : NodeFilter.FILTER_ACCEPT,
  });
  let text = "";
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    if (n.nodeType !== Node.ELEMENT_NODE) text += (n as CharacterData).data;
  }
  return clean(text, max);
}

/** ids resolve inside the element's own root (document or shadow root). */
export function byIds(ids: string, el: Element, max = MAX_LABEL): string {
  const root = el.getRootNode() as DocumentFragment;
  const doc = el.ownerDocument;
  return clean(ids.split(/\s+/).filter(Boolean).map(id => root.getElementById?.(id) ?? doc.getElementById(id)).filter(Boolean).map(n => ownText(n!, max)).join(" "), max);
}

/**
 * Option label for a native radio/checkbox or ARIA radio/checkbox option, bounded at the scan's MAX_LABEL. A fill
 * choosing among a group's options reads optionLabelUpTo with a larger bound (fill.ts), so options sharing a long prefix
 * stay told apart.
 */
export function optionLabel(el: HTMLElement): string {
  return optionLabelUpTo(el, MAX_LABEL);
}

/** optionLabel bounded at max (a separate function: optionLabel is passed to Array.map, whose index must not be a bound). */
export function optionLabelUpTo(el: HTMLElement, max: number): string {
  const labels = (el as HTMLInputElement).labels;
  if (labels && labels.length > 0) { const t = ownText(labels[0]!, max); if (t) return t; }
  const lb = el.getAttribute("aria-labelledby");
  if (lb) { const t = byIds(lb, el, max); if (t) return t; }
  return clean(el.getAttribute("aria-label"), max) || ownText(el, max) || clean((el as HTMLInputElement).value, max);
}

/**
 * Option label for an ARIA combobox/listbox [role="option"] node.
 * Prefers visible ownText first and falls back to aria-labelledby or aria-label
 * only when ownText is empty, so verbose aria-label attributes do not break
 * readback against visible trigger text. It is bounded at the scan's
 * MAX_LABEL; a fill choosing among options reads comboOptionTextUpTo with a
 * larger bound (fill.ts), so options sharing a long prefix stay told apart.
 */
export function comboOptionText(el: Element): string {
  return comboOptionTextUpTo(el, MAX_LABEL);
}

/** comboOptionText bounded at max (a separate function: comboOptionText is passed to Array.map, whose index must not be a bound). */
export function comboOptionTextUpTo(el: Element, max: number): string {
  const own = ownText(el, max);
  if (own) return own;
  const lb = el.getAttribute("aria-labelledby");
  if (lb) { const t = byIds(lb, el, max); if (t) return t; }
  return clean(el.getAttribute("aria-label"), max);
}
