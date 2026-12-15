// Lightweight MAIN-world document_start hook for pre-Safari 26 browsers that lack
// dom.openOrClosedShadowRoot. Wraps Element.prototype.attachShadow to record script-created
// closed shadow roots in a private WeakMap (excluding Vani's own data-vani-ui host) and serves
// them only to an ISOLATED-world content script that completes a one-time randomized event
// handshake. Never leaks the WeakMap or token onto window/globalThis and never alters
// attachShadow's return value, error behavior, or property descriptor semantics.

const VANI_UI_ATTR = "data-vani-ui";
const HANDSHAKE_EVENT = "vani:sr:init";
const QUERY_PREFIX = "vani:sr:q:";
const REPLY_PREFIX = "vani:sr:r:";
const ACK_PREFIX = "vani:sr:ack:";
const TOKEN_RE = /^[0-9a-f]{16,64}$/;

export interface ShadowBridgeInstallResult {
  installed: boolean;
  teardown: () => void;
}

function isVaniUiHost(el: unknown): boolean {
  try {
    return typeof el === "object" && el !== null && typeof (el as Element).hasAttribute === "function"
      && (el as Element).hasAttribute(VANI_UI_ATTR);
  } catch {
    return false;
  }
}

function readToken(detail: unknown): string | null {
  const raw = typeof detail === "string"
    ? detail
    : (typeof detail === "object" && detail !== null ? (detail as { token?: unknown }).token : undefined);
  return typeof raw === "string" && TOKEN_RE.test(raw) ? raw : null;
}

/**
 * Install the MAIN-world attachShadow shim and one-time randomized handshake listener on `doc`
 * and `elementProto`. Returns a teardown handle for unit tests.
 */
export function installShadowBridge(
  doc: Document,
  elementProto: typeof Element.prototype,
  CustomEventCtor: typeof CustomEvent = CustomEvent,
): ShadowBridgeInstallResult {
  const desc = Object.getOwnPropertyDescriptor(elementProto, "attachShadow");
  if (!desc || typeof desc.value !== "function" || (desc.configurable === false && desc.writable === false)) {
    return { installed: false, teardown: () => {} };
  }

  const orig = desc.value as (this: Element, init: ShadowRootInit) => ShadowRoot;
  const closedRoots = new WeakMap<Element, ShadowRoot>();
  let activeToken: string | null = null;
  let queryEventName: string | null = null;

  function attachShadow(this: Element, init: ShadowRootInit): ShadowRoot {
    const root = orig.call(this, init);
    try {
      if (root && (init?.mode === "closed" || root.mode === "closed") && !isVaniUiHost(this)) {
        closedRoots.set(this, root);
      }
    } catch {
      // Never interfere with page scripts.
    }
    return root;
  }

  try {
    Object.defineProperty(elementProto, "attachShadow", {
      value: attachShadow,
      writable: desc.writable,
      enumerable: desc.enumerable,
      configurable: desc.configurable,
    });
  } catch {
    return { installed: false, teardown: () => {} };
  }

  const onQuery = (ev: Event): void => {
    if (!activeToken || readToken((ev as CustomEvent).detail) !== activeToken) return;
    ev.stopImmediatePropagation?.();
    const target = ev.target;
    if (!target || isVaniUiHost(target)) return;
    const root = closedRoots.get(target as Element);
    if (!root) return;
    try {
      target.dispatchEvent(new CustomEventCtor(REPLY_PREFIX + activeToken, { detail: { token: activeToken, root } }));
    } catch { /* ignore */ }
  };

  const onHandshake = (ev: Event): void => {
    if (activeToken !== null) return;
    const token = readToken((ev as CustomEvent).detail);
    if (!token) return;
    ev.stopImmediatePropagation?.();
    activeToken = token;
    queryEventName = QUERY_PREFIX + token;
    doc.removeEventListener(HANDSHAKE_EVENT, onHandshake, true);
    doc.addEventListener(queryEventName, onQuery, true);
    try {
      doc.dispatchEvent(new CustomEventCtor(ACK_PREFIX + token, { detail: token }));
    } catch { /* ignore */ }
  };

  doc.addEventListener(HANDSHAKE_EVENT, onHandshake, true);

  const teardown = (): void => {
    doc.removeEventListener(HANDSHAKE_EVENT, onHandshake, true);
    if (queryEventName) doc.removeEventListener(queryEventName, onQuery, true);
    try {
      Object.defineProperty(elementProto, "attachShadow", desc);
    } catch {
      // Ignore if descriptor cannot be restored.
    }
  };

  return { installed: true, teardown };
}

if (typeof document !== "undefined" && typeof Element !== "undefined" && typeof CustomEvent !== "undefined") {
  installShadowBridge(document, Element.prototype, CustomEvent);
}
