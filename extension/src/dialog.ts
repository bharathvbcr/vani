// Shared accessible dialog controller for popup modals (#modal-edit, #modal-add).
// Manages role="dialog", aria-modal="true", focus trapping, Escape dismissal, and
// focus restoration to the triggering control.

const FOCUSABLE_SELECTOR = [
  "button:not(:disabled)",
  "[href]",
  'input:not(:disabled):not([type="hidden"])',
  "select:not(:disabled)",
  "textarea:not(:disabled)",
  '[tabindex]:not([tabindex="-1"])',
].join(", ");

export interface DialogControllerOptions {
  doc?: Document;
  onClose?: () => void;
}

function isFocusableVisible(el: HTMLElement): boolean {
  if (el.hidden) return false;
  if (el.getAttribute?.("aria-hidden") === "true") return false;
  if (el.style?.display === "none" || el.style?.visibility === "hidden") return false;
  return typeof el.focus === "function";
}

export class DialogController {
  private readonly el: HTMLElement;
  private readonly doc: Document;
  private readonly onClose?: () => void;
  private previousFocus: HTMLElement | null = null;
  private readonly handleKeyDown: (e: KeyboardEvent) => void;

  constructor(el: HTMLElement, options: DialogControllerOptions = {}) {
    this.el = el;
    this.doc = options.doc ?? document;
    this.onClose = options.onClose;

    if (typeof el.setAttribute === "function") {
      if (!el.getAttribute?.("role")) el.setAttribute("role", "dialog");
      el.setAttribute("aria-modal", "true");
    }

    this.handleKeyDown = (e: KeyboardEvent) => {
      if (this.el.hidden) return;
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation?.();
        this.close();
        return;
      }
      if (e.key === "Tab") {
        const focusables = this.getFocusableElements();
        if (focusables.length === 0) {
          e.preventDefault();
          return;
        }
        const first = focusables[0]!;
        const last = focusables[focusables.length - 1]!;
        const active = this.doc.activeElement as HTMLElement | null;
        const inside = active !== null && focusables.includes(active);
        if (e.shiftKey) {
          if (!inside || active === first) {
            e.preventDefault();
            last.focus();
          }
        } else {
          if (!inside || active === last) {
            e.preventDefault();
            first.focus();
          }
        }
      }
    };
  }

  private getFocusableElements(): HTMLElement[] {
    if (typeof this.el.querySelectorAll !== "function") return [];
    const list = Array.from(this.el.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR));
    return list.filter(isFocusableVisible);
  }

  isOpen(): boolean {
    return !this.el.hidden;
  }

  open(initialFocus?: HTMLElement | null, trigger?: HTMLElement | null): void {
    const active = (this.doc.activeElement as HTMLElement | null) ?? null;
    this.previousFocus = trigger ?? (active && typeof active.focus === "function" ? active : null);
    this.el.hidden = false;
    if (typeof this.doc.addEventListener === "function") {
      this.doc.addEventListener("keydown", this.handleKeyDown);
    }
    const target = initialFocus && isFocusableVisible(initialFocus)
      ? initialFocus
      : this.getFocusableElements()[0] ?? this.el;
    if (target && typeof target.focus === "function") {
      target.focus();
    }
  }

  close(): void {
    if (this.el.hidden) return;
    this.el.hidden = true;
    if (typeof this.doc.removeEventListener === "function") {
      this.doc.removeEventListener("keydown", this.handleKeyDown);
    }
    this.onClose?.();
    const restore = this.previousFocus;
    this.previousFocus = null;
    if (restore && typeof restore.focus === "function" && restore.isConnected !== false) {
      restore.focus();
    }
  }
}
