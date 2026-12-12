// Site-scoped ATS widget adapter registry for button groups (e.g. Ashby yes/no
// buttons and standards-compliant button[aria-pressed] toggle groups).
// Pure DOM readers only: no network calls, realm-safe (no instanceof) across
// same-origin iframes and open shadow roots.

export interface ButtonGroupMatch {
  /** Container element representing the button group. */
  group: HTMLElement;
  /** The choice buttons in document order (at least 2). */
  buttons: HTMLElement[];
  /** Optional question label extracted by the adapter (extract.ts falls back to groupLabel()). */
  label?: string;
  /** Optional stable name/id for FieldInfo.name. */
  name?: string;
  /** Optional automation/test identifier for FieldInfo.automationId. */
  automationId?: string;
}

export interface ButtonGroupAdapter {
  /** Unique identifier attached to scanned FieldRef.adapterKey. */
  readonly key: string;
  /** Whether this adapter applies to the given hostname (lowercased). */
  matchesHost(host: string): boolean;
  /**
   * Optional DOM-marker check for embedded ATS forms (for example, an Ashby
   * form embedded on a company domain or iframe without an ashbyhq.com host).
   */
  matchesRoot?(root: ParentNode): boolean;
  /** Find all valid button groups under `root` (a single Document or ShadowRoot). */
  findGroups(root: ParentNode): ButtonGroupMatch[];
  /** Whether choice button `el` is currently selected within `group`. */
  isSelected(el: HTMLElement, group?: HTMLElement | null): boolean;
  /** Whether the button group is marked required. */
  isRequired(group: HTMLElement): boolean;
  /**
   * Whether a click target `el` (or its enclosing button) belongs to a choice
   * button handled by this adapter. Never matches navigation, submit, upload,
   * or modal buttons.
   */
  matchesClickTarget(el: Element): boolean;
}

const EXCLUDED_ROLES = new Set([
  "radio", "checkbox", "switch", "combobox", "listbox", "tab", "menuitem", "menuitemradio", "menuitemcheckbox", "link",
]);

const EXCLUDED_ANCESTOR =
  "nav, header, footer, [role=navigation], [role=banner], [role=contentinfo], [role=tablist], [role=toolbar], [role=menu], [role=menubar]";

const UPLOAD_OR_AUTOFILL_ANCESTOR =
  ".ashby-application-form-autofill-input-box, [class*=autofill i], [class*=dropzone i], [class*=file-upload i], [class*=fileupload i]";

const EXCLUDED_BUTTON_TEXT =
  /^(submit|apply|apply now|send application|next|continue|back|previous|cancel|close|dismiss|ok|done|save|save draft|save and continue|review|upload|upload resume|attach|attach resume|autofill|autofill from resume|choose file|browse|remove|delete|add|add another|edit|sign in|log in|login|register)\b/i;

const EXCLUDED_BUTTON_ATTR =
  /(submit|apply|next|continue|cancel|close|dismiss|upload|attach|autofill|remove|delete|modal-close|dialog-close)/i;

const REQUIRED_CLASS = /(?:^|[_-])required(?:[_-]|$)/i;
const ACTIVE_EXACT_CLASS = new Set(["active", "selected", "is-active", "is-selected", "checked", "is-checked"]);
const ACTIVE_TOKEN_CLASS = /^(?:_(?:active|selected|checked)_[a-z0-9_]+|.*(?:[_-])(?:active|selected|checked))$/i;
const NEGATED_ACTIVE_CLASS = /(?:^|[_-])(?:in|un|de|not|non|no)[_-]?(?:active|selected|checked)/i;
const ACTIVE_DATA_STATES = new Set(["on", "checked", "active", "selected", "true"]);

function cleanText(s: string | null | undefined): string {
  return (s ?? "").replace(/\s+/g, " ").trim();
}

function isButtonEl(el: Element | null | undefined): el is HTMLElement {
  if (!el || el.nodeType !== 1) return false;
  return (el.localName || el.tagName || "").toLowerCase() === "button";
}

function closestSafe(el: Element | null | undefined, selector: string): HTMLElement | null {
  if (!el || typeof el.closest !== "function") return null;
  try {
    return el.closest(selector) as HTMLElement | null;
  } catch {
    return null;
  }
}

function queryAllSafe<T extends Element = HTMLElement>(root: ParentNode | Element | null | undefined, selector: string): T[] {
  if (!root || typeof root.querySelectorAll !== "function") return [];
  try {
    return Array.from(root.querySelectorAll<T>(selector));
  } catch {
    return [];
  }
}

function querySafe<T extends Element = HTMLElement>(root: ParentNode | Element | null | undefined, selector: string): T | null {
  if (!root || typeof root.querySelector !== "function") return null;
  try {
    return root.querySelector<T>(selector);
  } catch {
    return null;
  }
}

function classTokens(el: Element): string[] {
  if (el.classList && typeof el.classList[Symbol.iterator] === "function") {
    return Array.from(el.classList);
  }
  const raw = typeof (el as HTMLElement).className === "string"
    ? (el as HTMLElement).className
    : el.getAttribute?.("class") ?? "";
  return raw.split(/\s+/).filter(Boolean);
}

/**
 * Shared guardrail: buttons that must never be treated as form choice buttons
 * (disabled, submit/reset, popup triggers, other ARIA roles, navigation/chrome,
 * upload/autofill widgets, or modal/submit/navigation action buttons).
 */
export function isExcludedButton(el: HTMLElement): boolean {
  if (!isButtonEl(el)) return true;
  const b = el as HTMLButtonElement;
  if (b.disabled === true || el.getAttribute("aria-disabled") === "true") return true;
  const typeAttr = (el.getAttribute("type") ?? "").toLowerCase();
  if (typeAttr === "submit" || typeAttr === "reset") return true;
  if (el.hasAttribute?.("aria-haspopup") || el.getAttribute("aria-haspopup")) return true;
  const role = (el.getAttribute("role") ?? "").toLowerCase();
  if (role && EXCLUDED_ROLES.has(role)) return true;
  if (closestSafe(el, EXCLUDED_ANCESTOR) !== null) return true;
  if (closestSafe(el, UPLOAD_OR_AUTOFILL_ANCESTOR) !== null) return true;
  const label = cleanText(el.getAttribute("aria-label")) || cleanText(el.textContent);
  if (!label) return true;
  if (EXCLUDED_BUTTON_TEXT.test(label)) return true;
  const attrId = `${el.getAttribute("data-automation-id") ?? ""} ${el.getAttribute("data-testid") ?? ""} ${el.getAttribute("data-qa") ?? ""}`;
  if (attrId.trim() && EXCLUDED_BUTTON_ATTR.test(attrId)) return true;
  // Modal close / dismiss buttons inside dialogs
  const dialog = closestSafe(el, "[role=dialog], [role=alertdialog]");
  if (dialog && (el.getAttribute("data-dismiss") !== null || el.getAttribute("data-close") !== null || /^[×xX✕✖]$/.test(label))) {
    return true;
  }
  return false;
}

function hasRequiredMarker(el: Element | null | undefined): boolean {
  if (!el || typeof el.getAttribute !== "function") return false;
  if (el.getAttribute("aria-required") === "true" || el.hasAttribute?.("required")) return true;
  if (classTokens(el).some(c => REQUIRED_CLASS.test(c))) return true;
  return false;
}

function labelFromIds(ids: string, refEl: Element): string {
  const root = (typeof refEl.getRootNode === "function" ? refEl.getRootNode() : refEl.ownerDocument) as ParentNode | null;
  if (!root) return "";
  const doc = refEl.ownerDocument;
  const parts: string[] = [];
  for (const id of ids.trim().split(/\s+/)) {
    if (!id) continue;
    const node =
      (typeof (root as Document).getElementById === "function" ? (root as Document).getElementById(id) : null) ??
      (doc && typeof doc.getElementById === "function" ? doc.getElementById(id) : null);
    const t = cleanText(node?.textContent);
    if (t) parts.push(t);
  }
  return parts.join(" ");
}

function hostOfRoot(root: ParentNode): string {
  const doc = (root as Node).nodeType === 9 ? (root as Document) : (root as Node).ownerDocument;
  try {
    return (doc?.location?.hostname ?? "").toLowerCase();
  } catch {
    return "";
  }
}

function hostMatchesDomain(host: string, domain: string): boolean {
  const h = host.toLowerCase().replace(/\.$/, "");
  return h === domain || h.endsWith(`.${domain}`);
}

// --- Ashby adapter ------------------------------------------------------------------------------

export const ASHBY_ROOT_MARKERS =
  "[data-ashby-embed], [class*='ashby-application'], .ashby-job-posting-brief, .ashby-job-posting-heading, .ashby-job-posting-description, script[src*='ashbyhq.com']";

const ASHBY_YESNO_CONTAINER =
  "[class*='_yesno_'], [class*='yesno' i], [class*='yes-no' i], [data-testid*='yesno' i], [data-qa*='yesno' i]";

const ASHBY_FIELD_ENTRY = ".ashby-application-form-field-entry, [class*='_fieldEntry_']";

const ASHBY_QUESTION_TITLE =
  ".ashby-application-form-question-title, [class*='_questionTitle_'], label, legend, [class*='_label_']";

const NON_BUTTON_FORM_CONTROLS =
  "input[type=file], input[type=text], input[type=email], input[type=tel], input[type=url], input[type=number], input[type=date], input[type=password], textarea, select, [role=combobox], [role=listbox], [role=radio]";

function ashbyIsActiveClass(el: Element): boolean {
  for (const tok of classTokens(el)) {
    if (NEGATED_ACTIVE_CLASS.test(tok)) continue;
    if (ACTIVE_EXACT_CLASS.has(tok.toLowerCase()) || ACTIVE_TOKEN_CLASS.test(tok)) return true;
  }
  return false;
}

function ashbyQuestionTitleEl(group: HTMLElement): HTMLElement | null {
  const entry = closestSafe(group, ASHBY_FIELD_ENTRY) ?? closestSafe(group, "fieldset, [role=group]");
  if (!entry) return null;
  for (const cand of queryAllSafe<HTMLElement>(entry, ASHBY_QUESTION_TITLE)) {
    if (cand.contains(group) || group.contains(cand)) continue;
    if (cleanText(cand.textContent)) return cand;
  }
  return null;
}

function ashbyExtractLabel(group: HTMLElement): string {
  const lb = group.getAttribute("aria-labelledby");
  if (lb) {
    const t = labelFromIds(lb, group);
    if (t) return t;
  }
  const al = cleanText(group.getAttribute("aria-label"));
  if (al) return al;
  const titleEl = ashbyQuestionTitleEl(group);
  if (titleEl) return cleanText(titleEl.textContent);
  return "";
}

function ashbyExtractName(group: HTMLElement): string {
  const proxy = querySafe<HTMLInputElement>(group, "input[name], input[id]");
  if (proxy) {
    const n = proxy.name || proxy.id;
    if (n) return n;
  }
  const titleEl = ashbyQuestionTitleEl(group);
  const htmlFor = titleEl?.getAttribute("for");
  if (htmlFor) return htmlFor;
  if (group.id) return group.id;
  const entry = closestSafe(group, ASHBY_FIELD_ENTRY);
  return entry?.id || "";
}

function ashbyExtractAutomationId(group: HTMLElement): string {
  for (const node of [group, closestSafe(group, ASHBY_FIELD_ENTRY)]) {
    if (!node) continue;
    const id = node.getAttribute("data-automation-id") ?? node.getAttribute("data-qa") ?? node.getAttribute("data-testid") ?? "";
    if (id) return id;
  }
  return "";
}

function eligibleButtonsIn(container: Element): HTMLElement[] {
  return queryAllSafe<HTMLElement>(container, "button").filter(b => !isExcludedButton(b));
}

export const ashbyAdapter: ButtonGroupAdapter = {
  key: "ashby",

  matchesHost(host: string): boolean {
    return hostMatchesDomain(host, "ashbyhq.com");
  },

  matchesRoot(root: ParentNode): boolean {
    const host = hostOfRoot(root);
    if (host && hostMatchesDomain(host, "ashbyhq.com")) return true;
    return querySafe(root, ASHBY_ROOT_MARKERS) !== null;
  },

  findGroups(root: ParentNode): ButtonGroupMatch[] {
    const candidates: HTMLElement[] = [];
    const seenContainers = new Set<Element>();

    // 1. Explicit Ashby yes/no containers
    for (const c of queryAllSafe<HTMLElement>(root, ASHBY_YESNO_CONTAINER)) {
      if (isButtonEl(c)) continue;
      if (seenContainers.has(c)) continue;
      seenContainers.add(c);
      candidates.push(c);
    }

    // 2. Fallback: Ashby field entries whose only interactive choice controls are 2+ buttons
    for (const entry of queryAllSafe<HTMLElement>(root, ASHBY_FIELD_ENTRY)) {
      if (querySafe(entry, NON_BUTTON_FORM_CONTROLS) !== null) continue;
      const btns = eligibleButtonsIn(entry);
      if (btns.length < 2) continue;
      // Prefer the immediate shared parent of the buttons inside the entry
      const parent = btns[0]!.parentElement;
      const container = parent && btns.every(b => parent.contains(b)) ? parent : entry;
      if (seenContainers.has(container)) continue;
      seenContainers.add(container);
      candidates.push(container);
    }

    const usedButtons = new Set<Element>();
    const out: ButtonGroupMatch[] = [];

    // Process tighter (deeper) containers first if nested, then preserve document order
    const ordered = candidates.filter(c => !candidates.some(other => other !== c && c.contains(other) && eligibleButtonsIn(other).length >= 2));

    for (const group of ordered) {
      const buttons = eligibleButtonsIn(group).filter(b => !usedButtons.has(b));
      if (buttons.length < 2) continue;
      for (const b of buttons) usedButtons.add(b);
      const label = ashbyExtractLabel(group);
      const name = ashbyExtractName(group);
      const automationId = ashbyExtractAutomationId(group);
      out.push({
        group,
        buttons,
        ...(label ? { label } : {}),
        ...(name ? { name } : {}),
        ...(automationId ? { automationId } : {}),
      });
    }
    return out;
  },

  isSelected(el: HTMLElement, _group?: HTMLElement | null): boolean {
    if (!isButtonEl(el)) return false;
    const pressed = el.getAttribute("aria-pressed");
    if (pressed === "true") return true;
    if (el.getAttribute("aria-checked") === "true" || el.getAttribute("aria-selected") === "true") return true;
    if (
      el.getAttribute("data-selected") === "true" ||
      el.getAttribute("data-active") === "true" ||
      el.getAttribute("data-checked") === "true"
    ) {
      return true;
    }
    const state = (el.getAttribute("data-state") ?? "").toLowerCase();
    if (state && ACTIVE_DATA_STATES.has(state)) return true;
    return ashbyIsActiveClass(el);
  },

  isRequired(group: HTMLElement): boolean {
    if (hasRequiredMarker(group)) return true;
    const entry = closestSafe(group, ASHBY_FIELD_ENTRY) ?? closestSafe(group, "fieldset, [role=group]");
    if (entry) {
      if (hasRequiredMarker(entry)) return true;
      const proxy = querySafe<HTMLInputElement>(entry, "input[required], input[aria-required='true']");
      if (proxy) return true;
      const titleEl = ashbyQuestionTitleEl(group);
      if (titleEl) {
        if (hasRequiredMarker(titleEl)) return true;
        if (querySafe(titleEl, "[class*='required' i], abbr[title*='required' i]") !== null) return true;
        if (/\*\s*$/.test(cleanText(titleEl.textContent))) return true;
      }
    }
    return false;
  },

  matchesClickTarget(el: Element): boolean {
    const btn = closestSafe(el, "button");
    if (!btn || isExcludedButton(btn)) return false;
    const yesno = closestSafe(btn, ASHBY_YESNO_CONTAINER);
    if (yesno && !isButtonEl(yesno) && eligibleButtonsIn(yesno).length >= 2) return true;
    const entry = closestSafe(btn, ASHBY_FIELD_ENTRY);
    if (entry && querySafe(entry, NON_BUTTON_FORM_CONTROLS) === null && eligibleButtonsIn(entry).length >= 2) return true;
    return false;
  },
};

// --- Generic aria-pressed fallback adapter ------------------------------------------------------

function ariaPressedGroupOf(btn: HTMLElement): HTMLElement | null {
  return closestSafe(btn, "fieldset, [role=group], [role=radiogroup]") ?? btn.parentElement;
}

function isAriaPressedChoiceButton(el: HTMLElement): boolean {
  if (isExcludedButton(el)) return false;
  const pressed = el.getAttribute("aria-pressed");
  return pressed === "true" || pressed === "false";
}

export const ariaPressedAdapter: ButtonGroupAdapter = {
  key: "aria-pressed",

  matchesHost(_host: string): boolean {
    return true;
  },

  findGroups(root: ParentNode): ButtonGroupMatch[] {
    const buttons = queryAllSafe<HTMLElement>(root, "button[aria-pressed]").filter(isAriaPressedChoiceButton);
    if (buttons.length < 2) return [];

    const byGroup = new Map<HTMLElement, HTMLElement[]>();
    for (const btn of buttons) {
      const group = ariaPressedGroupOf(btn);
      if (!group) continue;
      const list = byGroup.get(group);
      if (list) list.push(btn);
      else byGroup.set(group, [btn]);
    }

    const out: ButtonGroupMatch[] = [];
    for (const [group, members] of byGroup) {
      if (members.length < 2) continue;
      const name = group.id || undefined;
      const automationId =
        group.getAttribute("data-automation-id") ??
        group.getAttribute("data-qa") ??
        group.getAttribute("data-testid") ??
        undefined;
      out.push({
        group,
        buttons: members,
        ...(name ? { name } : {}),
        ...(automationId ? { automationId } : {}),
      });
    }
    return out;
  },

  isSelected(el: HTMLElement, _group?: HTMLElement | null): boolean {
    return isButtonEl(el) && el.getAttribute("aria-pressed") === "true";
  },

  isRequired(group: HTMLElement): boolean {
    if (hasRequiredMarker(group)) return true;
    const container = closestSafe(group, "fieldset, [role=group], [role=radiogroup]");
    if (container && hasRequiredMarker(container)) return true;
    const legend = querySafe(group, "legend, label");
    if (legend && (hasRequiredMarker(legend) || querySafe(legend, "[class*='required' i], abbr[title*='required' i]") !== null)) {
      return true;
    }
    return false;
  },

  matchesClickTarget(el: Element): boolean {
    const btn = closestSafe(el, "button[aria-pressed]");
    if (!btn || !isAriaPressedChoiceButton(btn)) return false;
    const group = ariaPressedGroupOf(btn);
    if (!group) return false;
    const siblings = queryAllSafe<HTMLElement>(group, "button[aria-pressed]").filter(
      b => isAriaPressedChoiceButton(b) && ariaPressedGroupOf(b) === group,
    );
    return siblings.length >= 2;
  },
};

// --- Registry -----------------------------------------------------------------------------------

/** Site-specific adapters (checked before the generic fallback). */
const siteAdapters: ButtonGroupAdapter[] = [ashbyAdapter];

/**
 * Register a site-specific button-group adapter. Replaces any existing adapter
 * with the same key. Returns an unregister callback (useful in tests).
 */
export function registerButtonGroupAdapter(adapter: ButtonGroupAdapter): () => void {
  const idx = siteAdapters.findIndex(a => a.key === adapter.key);
  if (idx >= 0) siteAdapters[idx] = adapter;
  else siteAdapters.push(adapter);
  return () => {
    const i = siteAdapters.indexOf(adapter);
    if (i >= 0) siteAdapters.splice(i, 1);
  };
}

/** Look up a registered adapter by key (including the built-in aria-pressed fallback). */
export function getButtonGroupAdapter(key: string): ButtonGroupAdapter | undefined {
  if (key === ariaPressedAdapter.key) return ariaPressedAdapter;
  return siteAdapters.find(a => a.key === key);
}

/** Resolve an adapter by key, falling back to the generic aria-pressed adapter. */
export function resolveButtonGroupAdapter(key?: string): ButtonGroupAdapter {
  return (key ? getButtonGroupAdapter(key) : undefined) ?? ariaPressedAdapter;
}

/** List all registered adapters in priority order (site-specific first, fallback last). */
export function listButtonGroupAdapters(): readonly ButtonGroupAdapter[] {
  return [...siteAdapters, ariaPressedAdapter];
}

/**
 * Return the active adapters for a given DOM root and optional host override,
 * with site-specific adapters first and the generic aria-pressed fallback last.
 * Respects embedded ATS iframes by checking the root's own document location
 * and DOM markers. When `walkedEls` is supplied (already scanned by extract.walk),
 * avoids redundant root.querySelector calls for built-in marker checks.
 */
export function activeAdaptersFor(
  root: ParentNode,
  host?: string,
  walkedEls?: readonly HTMLElement[],
): ButtonGroupAdapter[] {
  const frameHost = hostOfRoot(root);
  const fallbackHost = (host ?? "").toLowerCase();
  const doc = (root as Node).nodeType === 9 ? (root as Document) : (root as Node).ownerDocument;
  const active: ButtonGroupAdapter[] = [];

  for (const adapter of siteAdapters) {
    let matched =
      (frameHost !== "" && adapter.matchesHost(frameHost)) ||
      (fallbackHost !== "" && adapter.matchesHost(fallbackHost));
    if (!matched && adapter.matchesRoot) {
      if (adapter === ashbyAdapter && walkedEls) {
        matched = walkedEls.some(e => {
          try { return typeof e.matches === "function" && e.matches(ASHBY_ROOT_MARKERS); } catch { return false; }
        });
      } else {
        matched =
          adapter.matchesRoot(root) === true ||
          (doc !== null && doc !== undefined && doc !== root && adapter.matchesRoot(doc) === true);
      }
    }
    if (matched) active.push(adapter);
  }

  active.push(ariaPressedAdapter);
  return active;
}

/**
 * Fast click-target check for tracker.ts: verifies the target is inside a button
 * and matches an adapter's click selector BEFORE running any root DOM-marker queries,
 * avoiding full-document querySelector calls on unrelated clicks.
 */
export function matchesActiveAdapterClick(el: Element, host?: string): boolean {
  const btn = closestSafe(el, "button");
  if (!btn) return false;
  if (ariaPressedAdapter.matchesClickTarget(btn)) return true;
  const root = (typeof btn.getRootNode === "function" ? btn.getRootNode() : btn.ownerDocument) as ParentNode | null;
  if (!root) return false;
  const frameHost = hostOfRoot(root);
  const fallbackHost = (host ?? "").toLowerCase();
  const doc = (root as Node).nodeType === 9 ? (root as Document) : (root as Node).ownerDocument;
  for (const adapter of siteAdapters) {
    if (!adapter.matchesClickTarget(btn)) continue;
    if (
      (frameHost !== "" && adapter.matchesHost(frameHost)) ||
      (fallbackHost !== "" && adapter.matchesHost(fallbackHost)) ||
      adapter.matchesRoot?.(root) === true ||
      (doc !== null && doc !== undefined && doc !== root && adapter.matchesRoot?.(doc) === true)
    ) {
      return true;
    }
  }
  return false;
}
