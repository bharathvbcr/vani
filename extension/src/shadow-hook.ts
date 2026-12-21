// Minimal document_start MAIN-world hook that wraps Element.prototype.attachShadow
// to record closed shadow roots in an isolated closure-private WeakMap.
// Exposes zero globals, properties, or privileged data to page scripts, and fails
// closed if a page freezes Element.prototype or locks attachShadow.

const closedRoots = new WeakMap<Element, ShadowRoot>();
const installedProtos = new WeakSet<object>();

/** Look up a closed ShadowRoot recorded by installShadowHook (same-realm / test access only). */
export function getRecordedShadowRoot(el: Element): ShadowRoot | null {
  try {
    return closedRoots.get(el) ?? null;
  } catch {
    return null;
  }
}

/**
 * Wrap `proto.attachShadow` to record closed shadow roots in the isolated WeakMap.
 * Fails closed (returns false, never throws) if `proto` is frozen or `attachShadow`
 * cannot be redefined or written.
 */
export function installShadowHook(proto?: object | null): boolean {
  const target = proto ?? (typeof Element !== "undefined" ? Element.prototype : null);
  if (!target || typeof target !== "object") return false;
  if (installedProtos.has(target)) return true;

  try {
    if (Object.isFrozen(target)) return false;
    const desc = Object.getOwnPropertyDescriptor(target, "attachShadow");
    if (!desc || typeof desc.value !== "function") return false;
    if (!desc.configurable && !desc.writable) return false;

    const orig = desc.value as (this: Element, init: ShadowRootInit) => ShadowRoot;
    const wrapped = function attachShadow(this: Element, init: ShadowRootInit): ShadowRoot {
      const root = orig.call(this, init);
      if (root && init && init.mode === "closed") {
        try {
          closedRoots.set(this, root);
        } catch {
          // Never break page attachShadow calls.
        }
      }
      return root;
    };

    if (desc.configurable) {
      Object.defineProperty(target, "attachShadow", {
        value: wrapped,
        writable: desc.writable,
        enumerable: desc.enumerable,
        configurable: true,
      });
    } else {
      (target as { attachShadow: typeof wrapped }).attachShadow = wrapped;
    }

    installedProtos.add(target);
    return true;
  } catch {
    return false;
  }
}

// Auto-install at document_start when loaded as a MAIN-world content script.
if (typeof Element !== "undefined" && Element.prototype) {
  installShadowHook(Element.prototype);
}
