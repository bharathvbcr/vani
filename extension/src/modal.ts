// Shared zero-dependency modal controller for native HTML <dialog> elements.
// Pure ASCII for Safari extension bundle compatibility.

const FOCUSABLE_SELECTOR = [
  "a[href]",
  "area[href]",
  "button:not([disabled])",
  "input:not([disabled]):not([type=\"hidden\"])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "iframe",
  "embed",
  "object",
  "[tabindex]:not([tabindex=\"-1\"])",
  "[contenteditable=\"true\"]",
  "[contenteditable=\"\"]",
].join(", ");

export interface ModalOptions {
  /** Invoked once per open cycle when the dialog closes (Escape, backdrop, or close()). */
  onClose?: () => void;
  /** Deterministic fallback focus target when the recorded opener is detached or unfocusable. */
  fallbackFocus?: () => HTMLElement | null;
  /**
   * When true, attaches a capturing window keydown listener for Escape while open.
   * Useful when an embedded PDF viewer may intercept Escape before the dialog cancel event.
   */
  captureEscape?: boolean;
}

export interface ModalOpenOptions {
  /** Element to focus immediately after showModal(). */
  initialFocus?: HTMLElement | null;
  /** Per-open override for the fallback focus target. */
  fallbackFocus?: () => HTMLElement | null;
}

export interface ModalCloseOptions {
  /** When false, defers focus restoration until restoreFocus() is called. Defaults to true. */
  restoreFocus?: boolean;
}

export interface ModalController {
  open(opts?: ModalOpenOptions): void;
  close(opts?: ModalCloseOptions): void;
  restoreFocus(fallback?: () => HTMLElement | null): void;
  closeAfter(work: () => Promise<void> | void, fallback?: () => HTMLElement | null): Promise<void>;
  isOpen(): boolean;
  destroy(): void;
}

function activeInRoot(dialog: HTMLDialogElement): Element | null {
  const root = dialog.getRootNode();
  if (root && "activeElement" in root) {
    const active = (root as Document | ShadowRoot).activeElement;
    if (active) return active;
  }
  return dialog.ownerDocument?.activeElement ?? null;
}

function canFocus(el: Element | null | undefined): el is HTMLElement {
  if (!el || typeof (el as HTMLElement).focus !== "function") return false;
  if ("isConnected" in el && !el.isConnected) return false;
  if ("disabled" in el && (el as HTMLButtonElement).disabled) return false;
  if (typeof el.hasAttribute === "function" && el.hasAttribute("hidden")) return false;
  if (typeof el.closest === "function" && el.closest("[hidden]")) return false;
  return true;
}

function focusablesIn(dialog: HTMLDialogElement): HTMLElement[] {
  if (typeof dialog.querySelectorAll !== "function") return [];
  const nodes = Array.from(dialog.querySelectorAll(FOCUSABLE_SELECTOR));
  const out: HTMLElement[] = [];
  for (const node of nodes) {
    if (!canFocus(node)) continue;
    const ti = node.getAttribute("tabindex");
    if (ti !== null && Number(ti) < 0) continue;
    out.push(node);
  }
  return out;
}

export function createModalController(dialog: HTMLDialogElement, opts: ModalOptions = {}): ModalController {
  let openState = false;
  let opener: Element | null = null;
  let openFallback: (() => HTMLElement | null) | undefined;
  let pendingRestore = false;
  let pendingOpener: Element | null = null;
  let pendingFallback: (() => HTMLElement | null) | undefined;

  const onCancel = (e: Event): void => {
    e.preventDefault();
    close();
  };

  const onClick = (e: Event): void => {
    if (e.target === dialog) close();
  };

  const onKeyDown = (e: Event): void => {
    const ke = e as KeyboardEvent;
    if (ke.key !== "Tab") return;
    const items = focusablesIn(dialog);
    if (items.length === 0) {
      ke.preventDefault();
      if (typeof dialog.focus === "function") dialog.focus();
      return;
    }
    const first = items[0]!;
    const last = items[items.length - 1]!;
    const active = activeInRoot(dialog);
    if (ke.shiftKey) {
      if (active === first || !active || !items.includes(active as HTMLElement)) {
        ke.preventDefault();
        last.focus();
      }
    } else if (active === last || !active || !items.includes(active as HTMLElement)) {
      ke.preventDefault();
      first.focus();
    }
  };

  const onWindowKeyDown = (e: Event): void => {
    const ke = e as KeyboardEvent;
    if (ke.key !== "Escape") return;
    ke.preventDefault();
    ke.stopPropagation();
    close();
  };

  function detachListeners(): void {
    dialog.removeEventListener("cancel", onCancel);
    dialog.removeEventListener("click", onClick);
    dialog.removeEventListener("keydown", onKeyDown);
    if (opts.captureEscape) {
      const win = dialog.ownerDocument?.defaultView ?? (typeof window !== "undefined" ? window : null);
      win?.removeEventListener("keydown", onWindowKeyDown, true);
    }
  }

  function attachListeners(): void {
    dialog.addEventListener("cancel", onCancel);
    dialog.addEventListener("click", onClick);
    dialog.addEventListener("keydown", onKeyDown);
    if (opts.captureEscape) {
      const win = dialog.ownerDocument?.defaultView ?? (typeof window !== "undefined" ? window : null);
      win?.addEventListener("keydown", onWindowKeyDown, true);
    }
  }

  function focusTarget(savedOpener: Element | null, fallback?: () => HTMLElement | null): void {
    if (canFocus(savedOpener)) {
      savedOpener.focus();
      return;
    }
    const target = fallback?.() ?? opts.fallbackFocus?.() ?? null;
    if (canFocus(target)) {
      target.focus();
    }
  }

  function restoreFocus(fallback?: () => HTMLElement | null): void {
    if (!pendingRestore) return;
    const savedOpener = pendingOpener;
    const savedFallback = fallback ?? pendingFallback;
    pendingRestore = false;
    pendingOpener = null;
    pendingFallback = undefined;
    focusTarget(savedOpener, savedFallback);
  }

  function open(openOpts: ModalOpenOptions = {}): void {
    pendingRestore = false;
    pendingOpener = null;
    pendingFallback = undefined;
    if (!openState) {
      opener = activeInRoot(dialog);
      openState = true;
      attachListeners();
    }
    openFallback = openOpts.fallbackFocus;
    if (!dialog.open) {
      dialog.showModal();
    }
    if (openOpts.initialFocus && canFocus(openOpts.initialFocus)) {
      openOpts.initialFocus.focus();
    }
  }

  function close(closeOpts: ModalCloseOptions = {}): void {
    if (!openState && !dialog.open) return;
    const savedOpener = opener;
    const savedFallback = openFallback;
    openState = false;
    opener = null;
    openFallback = undefined;
    detachListeners();
    if (dialog.open) {
      dialog.close();
    }
    opts.onClose?.();
    if (closeOpts.restoreFocus === false) {
      pendingRestore = true;
      pendingOpener = savedOpener;
      pendingFallback = savedFallback;
      return;
    }
    pendingRestore = false;
    pendingOpener = null;
    pendingFallback = undefined;
    focusTarget(savedOpener, savedFallback);
  }

  async function closeAfter(work: () => Promise<void> | void, fallback?: () => HTMLElement | null): Promise<void> {
    close({ restoreFocus: false });
    try {
      await work();
    } finally {
      restoreFocus(fallback);
    }
  }

  function isOpen(): boolean {
    return openState || !!dialog.open;
  }

  function destroy(): void {
    pendingRestore = false;
    pendingOpener = null;
    pendingFallback = undefined;
    if (isOpen()) {
      close();
    } else {
      detachListeners();
    }
  }

  return { open, close, restoreFocus, closeAfter, isOpen, destroy };
}
