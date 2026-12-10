// Shared zero-dependency ARIA modal controller for extension popup light DOM and content script closed shadow DOM.
// Keeps ASCII-only source so Safari bundle output remains safe without non-ASCII characters.

const FOCUSABLE_SELECTOR = [
  "a[href]",
  "area[href]",
  "button:not([disabled])",
  "input:not([disabled]):not([type=\"hidden\"])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "iframe",
  "[contenteditable]:not([contenteditable=\"false\"])",
  "[tabindex]:not([tabindex=\"-1\"])",
].join(", ");

export interface ModalWindow {
  addEventListener?: (type: string, listener: (e: KeyboardEvent) => void, options?: boolean | AddEventListenerOptions) => void;
  removeEventListener?: (type: string, listener: (e: KeyboardEvent) => void, options?: boolean | EventListenerOptions) => void;
}

export interface ModalOptions {
  /** Dialog container element (e.g. .modal-card or .rv-box) whose focusable controls are trapped. */
  dialog: HTMLElement;
  /** Optional backdrop/overlay element; direct clicks on it invoke onClose. */
  backdrop?: HTMLElement | null;
  /** Owning ShadowRoot or Document; defaults to dialog.ownerDocument. */
  root?: Document | ShadowRoot | null;
  /** Window for capturing keydown listener; defaults to dialog.ownerDocument.defaultView ?? globalThis.window. */
  win?: ModalWindow | null;
  /** Invoked when Escape is pressed or the backdrop is clicked. */
  onClose: () => void;
  /** Optional element to receive initial focus; defaults to first focusable control inside dialog. */
  initialFocus?: HTMLElement | null;
  /** Non-modal sibling containers to mark inert while open (popup light DOM only; never host-page DOM). */
  inertSiblings?: readonly HTMLElement[];
  /** Fallback element (or getter) to focus on close if the captured opener is detached or unfocusable. */
  fallbackFocus?: HTMLElement | (() => HTMLElement | null) | null;
}

export interface ModalSession {
  /** Deactivate listeners, restore inert state on siblings, and optionally restore focus. */
  close(opts?: { restoreFocus?: boolean }): void;
  /** Restore focus to the captured opener if still connected and focusable, else fallbackFocus. */
  restoreFocus(): void;
  /** The element that held focus when the modal opened, if any. */
  readonly opener: HTMLElement | null;
}

function isFocusableCandidate(el: HTMLElement | null): el is HTMLElement {
  return !!el && typeof el.focus === "function";
}

function isInert(el: HTMLElement): boolean {
  if ((el as HTMLElement & { inert?: boolean }).inert === true) return true;
  return typeof el.hasAttribute === "function" && el.hasAttribute("inert");
}

function setInert(el: HTMLElement, value: boolean): void {
  if ("inert" in el) {
    (el as HTMLElement & { inert: boolean }).inert = value;
  }
  if (value) {
    if (typeof el.setAttribute === "function") el.setAttribute("inert", "");
  } else {
    if (typeof el.removeAttribute === "function") el.removeAttribute("inert");
  }
}

function isVisibleAndFocusable(el: HTMLElement): boolean {
  if (!isFocusableCandidate(el)) return false;
  if ((el as HTMLButtonElement).disabled === true) return false;
  if (typeof el.hasAttribute === "function") {
    if (el.hasAttribute("disabled") || el.hasAttribute("hidden")) return false;
    if (el.getAttribute("aria-hidden") === "true") return false;
  }
  if (el.hidden === true) return false;
  if (isInert(el)) return false;
  if (typeof el.tabIndex === "number" && el.tabIndex < 0) return false;
  if (typeof el.closest === "function" && el.closest("[hidden], [inert]")) return false;
  const view = el.ownerDocument?.defaultView;
  if (view && typeof view.getComputedStyle === "function") {
    try {
      const style = view.getComputedStyle(el);
      if (style && (style.display === "none" || style.visibility === "hidden")) return false;
    } catch {
      // Ignore computed style errors in non-browser test environments.
    }
  }
  if (typeof el.getClientRects === "function" && el.getClientRects().length === 0) return false;
  return true;
}

/** Return visible, enabled, tabbable elements inside container in DOM order. */
export function getFocusableElements(container: HTMLElement): HTMLElement[] {
  if (!container || typeof container.querySelectorAll !== "function") return [];
  const nodes = Array.from(container.querySelectorAll(FOCUSABLE_SELECTOR)) as HTMLElement[];
  return nodes.filter(isVisibleAndFocusable);
}

/** Read active focus from a shadow root first before falling back to document.activeElement. */
export function getActiveElement(root: Document | ShadowRoot | null | undefined, doc: Document | null | undefined): HTMLElement | null {
  const rootActive = root?.activeElement as HTMLElement | null | undefined;
  if (isFocusableCandidate(rootActive ?? null)) return rootActive as HTMLElement;
  const docActive = doc?.activeElement as HTMLElement | null | undefined;
  if (isFocusableCandidate(docActive ?? null)) return docActive as HTMLElement;
  return null;
}

function canRestoreFocus(el: HTMLElement | null): el is HTMLElement {
  if (!isFocusableCandidate(el)) return false;
  if (el.isConnected === false) return false;
  if (!isVisibleAndFocusable(el)) return false;
  return true;
}

function focusDialogFallback(dialog: HTMLElement): void {
  if (!isFocusableCandidate(dialog)) return;
  if (typeof dialog.hasAttribute === "function" && !dialog.hasAttribute("tabindex") && typeof dialog.setAttribute === "function") {
    dialog.setAttribute("tabindex", "-1");
  }
  dialog.focus();
}

/**
 * Activate keyboard focus trapping, Escape dismissal, optional backdrop click dismissal,
 * optional inert sibling management, and focus restoration for a modal dialog.
 */
export function activateModal(options: ModalOptions): ModalSession {
  const { dialog, backdrop, onClose, initialFocus, inertSiblings = [], fallbackFocus } = options;
  const doc = dialog.ownerDocument ?? (typeof document !== "undefined" ? document : null);
  const root = options.root ?? doc;
  const win: ModalWindow | null = options.win ?? doc?.defaultView ?? (typeof window !== "undefined" ? window : null);

  const opener = getActiveElement(root, doc);

  const priorInert = new Map<HTMLElement, boolean>();
  for (const el of inertSiblings) {
    if (!el || el === dialog || el === backdrop) continue;
    priorInert.set(el, isInert(el));
    setInert(el, true);
  }

  let closed = false;

  const onKeyDown = (e: KeyboardEvent): void => {
    if (closed) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key !== "Tab" || e.ctrlKey || e.altKey || e.metaKey) return;

    const focusables = getFocusableElements(dialog);
    if (focusables.length === 0) {
      e.preventDefault();
      focusDialogFallback(dialog);
      return;
    }
    const first = focusables[0]!;
    const last = focusables[focusables.length - 1]!;
    const active = getActiveElement(root, doc);
    const inDialog = active !== null && typeof dialog.contains === "function" && dialog.contains(active);

    if (e.shiftKey) {
      if (!inDialog || active === first || active === dialog) {
        e.preventDefault();
        last.focus();
      }
    } else {
      if (!inDialog || active === last) {
        e.preventDefault();
        first.focus();
      }
    }
  };

  const onBackdropClick = (e: Event): void => {
    if (closed) return;
    if (e.target === backdrop) onClose();
  };

  win?.addEventListener?.("keydown", onKeyDown, true);
  backdrop?.addEventListener?.("click", onBackdropClick);

  if (initialFocus && isVisibleAndFocusable(initialFocus)) {
    initialFocus.focus();
  } else {
    const first = getFocusableElements(dialog)[0];
    if (first) first.focus();
    else focusDialogFallback(dialog);
  }

  const restoreFocus = (): void => {
    if (canRestoreFocus(opener)) {
      opener.focus();
      return;
    }
    const fallback = typeof fallbackFocus === "function" ? fallbackFocus() : (fallbackFocus ?? null);
    if (canRestoreFocus(fallback)) {
      fallback.focus();
    }
  };

  const close = (opts?: { restoreFocus?: boolean }): void => {
    if (closed) return;
    closed = true;
    win?.removeEventListener?.("keydown", onKeyDown, true);
    backdrop?.removeEventListener?.("click", onBackdropClick);
    for (const [el, prev] of priorInert) {
      setInert(el, prev);
    }
    priorInert.clear();
    if (opts?.restoreFocus !== false) {
      restoreFocus();
    }
  };

  return { close, restoreFocus, opener };
}
