// Shared composed-tree traversal, shadow-root resolution, and custom ARIA listbox trigger descriptor.
// Realm-safe (nodeType / localName checks, never instanceof) so iframe elements
// and minimal test DOMs work identically.

/** Attribute marking Vani's own in-page UI host (excluded from all shadow traversal and bridge queries). */
export const VANI_UI_HOST_ATTR = "data-vani-ui";

const BRIDGE_INIT_EVENT = "vani:sr:init";
const BRIDGE_QUERY_PREFIX = "vani:sr:q:";
const BRIDGE_REPLY_PREFIX = "vani:sr:r:";
const BRIDGE_ACK_PREFIX = "vani:sr:ack:";
const SHADOW_HOST_RE = /^(?:article|aside|blockquote|body|div|footer|h[1-6]|header|main|nav|p|section|span)$/;

interface BridgeState {
  active: boolean;
  token: string;
}

let bridgeByDoc: WeakMap<Document, BridgeState> | undefined;
let closedRootCache: WeakMap<Element, ShadowRoot> | undefined;

/** Whether `el` is Vani's own in-page UI host element (`data-vani-ui`). */
export function isVaniUiHost(el: Element | null | undefined): boolean {
  if (!el || typeof el.hasAttribute !== "function") return false;
  return el.hasAttribute(VANI_UI_HOST_ATTR);
}

function nativeOpenOrClosedShadowRoot(): ((el: HTMLElement) => ShadowRoot | null) | null {
  try {
    const c = (globalThis as { chrome?: { dom?: { openOrClosedShadowRoot?: (el: HTMLElement) => ShadowRoot | null } } }).chrome?.dom?.openOrClosedShadowRoot;
    if (typeof c === "function") return c;
  } catch { /* ignore */ }
  try {
    const b = (globalThis as { browser?: { dom?: { openOrClosedShadowRoot?: (el: HTMLElement) => ShadowRoot | null } } }).browser?.dom?.openOrClosedShadowRoot;
    if (typeof b === "function") return b;
  } catch { /* ignore */ }
  return null;
}

function randomHexToken(): string {
  const bytes = new Uint8Array(16);
  const c = (globalThis as { crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array } }).crypto;
  if (c && typeof c.getRandomValues === "function") {
    c.getRandomValues(bytes);
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
  }
  let out = "";
  for (let i = 0; i < bytes.length; i++) out += bytes[i]!.toString(16).padStart(2, "0");
  return out;
}

function customEventCtor(doc: Document): typeof CustomEvent | null {
  const ctor = (doc.defaultView as { CustomEvent?: typeof CustomEvent } | null | undefined)?.CustomEvent
    ?? (typeof CustomEvent !== "undefined" ? CustomEvent : undefined);
  return typeof ctor === "function" ? ctor : null;
}

function ensureBridge(doc: Document): BridgeState {
  bridgeByDoc ??= new WeakMap<Document, BridgeState>();
  const existing = bridgeByDoc.get(doc);
  if (existing) return existing;
  const inactive: BridgeState = { active: false, token: "" };
  const CE = customEventCtor(doc);
  if (!CE || typeof doc.addEventListener !== "function" || typeof doc.dispatchEvent !== "function") {
    bridgeByDoc.set(doc, inactive);
    return inactive;
  }
  const token = randomHexToken();
  const ackEvent = BRIDGE_ACK_PREFIX + token;
  let acked = false;
  const onAck = (ev: Event): void => {
    if ((ev as CustomEvent).detail === token) acked = true;
  };
  try {
    doc.addEventListener(ackEvent, onAck, true);
    doc.dispatchEvent(new CE(BRIDGE_INIT_EVENT, { detail: token, bubbles: false, composed: false }));
  } catch {
    acked = false;
  } finally {
    try { doc.removeEventListener(ackEvent, onAck, true); } catch { /* ignore */ }
  }
  const state: BridgeState = acked ? { active: true, token } : inactive;
  bridgeByDoc.set(doc, state);
  return state;
}

function canHostShadow(el: Element): boolean {
  const tag = typeof el.localName === "string" ? el.localName : (typeof el.tagName === "string" ? el.tagName.toLowerCase() : "");
  return tag.includes("-") || SHADOW_HOST_RE.test(tag);
}

/**
 * Resolve an element's open or closed ShadowRoot, excluding Vani's `data-vani-ui` host.
 * Prefers open `el.shadowRoot`, then `chrome.dom.openOrClosedShadowRoot` / `browser.dom.openOrClosedShadowRoot`,
 * and falls back to the per-document randomized MAIN-world attachShadow bridge when the native API is absent.
 */
export function shadowRootOf(el: Element | null | undefined): ShadowRoot | null {
  if (!el || isVaniUiHost(el)) return null;
  const open = (el as Element & { shadowRoot?: ShadowRoot | null }).shadowRoot;
  if (open) return open;
  const nativeApi = nativeOpenOrClosedShadowRoot();
  if (nativeApi) {
    try {
      return nativeApi(el as HTMLElement) ?? null;
    } catch {
      return null;
    }
  }
  const cached = closedRootCache?.get(el);
  if (cached) return cached;
  if (!canHostShadow(el)) return null;
  const doc = el.ownerDocument;
  if (!doc || typeof el.addEventListener !== "function" || typeof el.dispatchEvent !== "function") return null;
  const bridge = ensureBridge(doc);
  if (!bridge.active) return null;
  const CE = customEventCtor(doc);
  if (!CE) return null;
  let found: ShadowRoot | null = null;
  const replyEvent = BRIDGE_REPLY_PREFIX + bridge.token;
  const onReply = (ev: Event): void => {
    const d = (ev as CustomEvent).detail as { token?: unknown; root?: unknown } | null | undefined;
    if (d && d.token === bridge.token && d.root && typeof d.root === "object") {
      found = d.root as ShadowRoot;
    }
  };
  try {
    el.addEventListener(replyEvent, onReply, false);
    el.dispatchEvent(new CE(BRIDGE_QUERY_PREFIX + bridge.token, {
      detail: bridge.token,
      bubbles: false,
      composed: false,
    }));
  } catch {
    return null;
  } finally {
    try { el.removeEventListener(replyEvent, onReply, false); } catch { /* ignore */ }
  }
  if (found) {
    closedRootCache ??= new WeakMap<Element, ShadowRoot>();
    closedRootCache.set(el, found);
  }
  return found;
}

/** Collect all open and closed shadow roots reachable under `root`, excluding Vani's `data-vani-ui` host. */
export function collectShadowRoots(root: ParentNode, maxDepth = 12, maxNodes = 10_000): ShadowRoot[] {
  const out: ShadowRoot[] = [];
  const seen = new Set<Node>();
  let visited = 0;
  const walk = (node: Node, depth: number): void => {
    if (!node || seen.has(node) || depth > maxDepth || visited >= maxNodes) return;
    seen.add(node);
    visited++;
    if (node.nodeType === 1 || (node.nodeType === undefined && typeof (node as Element).tagName === "string")) {
      const el = node as Element;
      if (isVaniUiHost(el)) return;
      const sr = shadowRootOf(el);
      if (sr && !seen.has(sr)) {
        out.push(sr);
        walk(sr, depth + 1);
      }
    }
    const n = node as { children?: ArrayLike<Node>; childNodes?: ArrayLike<Node>; documentElement?: Node | null; body?: Node | null };
    const kids = n.children ?? n.childNodes;
    if (kids && kids.length > 0) {
      for (let i = 0; i < kids.length; i++) {
        const k = kids[i];
        if (k) walk(k, depth);
      }
      return;
    }
    if (n.documentElement) walk(n.documentElement, depth);
    if (n.body) walk(n.body, depth);
  };
  walk(root as unknown as Node, 0);
  return out;
}

/** Query `selector` across `root` and all reachable open/closed shadow roots without duplicates, skipping `data-vani-ui`. */
export function querySelectorAllDeep<T extends Element = HTMLElement>(
  root: ParentNode,
  selector: string,
  maxDepth = 12,
): T[] {
  const out: T[] = [];
  const seen = new Set<Element>();
  const scan = (r: ParentNode): void => {
    if (typeof r.querySelectorAll !== "function") return;
    let list: ArrayLike<Element>;
    try { list = r.querySelectorAll(selector); } catch { return; }
    for (let i = 0; i < list.length; i++) {
      const el = list[i];
      if (!el || seen.has(el) || isVaniUiHost(el)) continue;
      seen.add(el);
      out.push(el as T);
    }
  };
  scan(root);
  for (const sr of collectShadowRoots(root, maxDepth)) scan(sr);
  return out;
}

/** An element's parent in the composed tree, stepping out of a shadow root to its host. */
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
