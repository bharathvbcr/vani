// Shared popup form validation helper: manages aria-invalid, token-safe aria-describedby
// merging/restoration, inline error visibility, input-driven clearing, and first-invalid focus.
// Pure ASCII and zero runtime dependencies.

export interface FieldErrorOptions {
  /** Optional inner element receiving textContent (defaults to errorEl). */
  textEl?: HTMLElement | null;
  /** Optional raw detail for errorEl.title. */
  detail?: string;
  /** When true, move focus to the invalid control. */
  focus?: boolean;
}

export interface FieldValidationEntry {
  control: HTMLElement | null;
  errorEl: HTMLElement | null;
  textEl?: HTMLElement | null;
  /** Error message to show, or null/empty when the field is valid. */
  message: string | null | undefined;
  detail?: string;
}

function readTokens(el: Element): string[] {
  const raw = el.getAttribute("aria-describedby") ?? "";
  return raw.split(/\s+/).filter(Boolean);
}

function writeTokens(el: Element, tokens: string[]): void {
  if (tokens.length === 0) {
    el.removeAttribute("aria-describedby");
  } else {
    el.setAttribute("aria-describedby", tokens.join(" "));
  }
}

/** Appends an element ID to aria-describedby without overwriting existing helper IDs. */
export function addDescribedBy(control: Element | null, id: string): void {
  if (!control || typeof id !== "string") return;
  const trimmed = id.trim();
  if (!trimmed) return;
  const tokens = readTokens(control);
  if (!tokens.includes(trimmed)) {
    tokens.push(trimmed);
    writeTokens(control, tokens);
  }
}

/** Removes a single element ID from aria-describedby while preserving other helper IDs. */
export function removeDescribedBy(control: Element | null, id: string): void {
  if (!control || typeof id !== "string") return;
  const trimmed = id.trim();
  if (!trimmed) return;
  const tokens = readTokens(control);
  const next = tokens.filter(t => t !== trimmed);
  if (next.length !== tokens.length) {
    writeTokens(control, next);
  }
}

/** Marks a control invalid, shows its inline error message, links aria-describedby, and optionally focuses it. */
export function setFieldError(
  control: HTMLElement | null,
  errorEl: HTMLElement | null,
  message: string,
  opts: FieldErrorOptions = {},
): void {
  if (errorEl) {
    const target = opts.textEl ?? errorEl;
    target.textContent = message;
    errorEl.title = opts.detail ?? "";
    errorEl.hidden = false;
  }
  if (control) {
    control.setAttribute("aria-invalid", "true");
    if (errorEl?.id) addDescribedBy(control, errorEl.id);
    if (opts.focus) control.focus();
  }
}

/** Clears invalid state and inline error for a control without removing static helper IDs from aria-describedby. */
export function clearFieldError(
  control: HTMLElement | null,
  errorEl: HTMLElement | null,
  opts: Pick<FieldErrorOptions, "textEl"> = {},
): void {
  if (control) {
    control.removeAttribute("aria-invalid");
    if (errorEl?.id) removeDescribedBy(control, errorEl.id);
  }
  if (errorEl) {
    const target = opts.textEl ?? errorEl;
    target.textContent = "";
    errorEl.title = "";
    errorEl.hidden = true;
  }
}

/** Clears a field's invalid state and inline error as soon as the user edits it. */
export function clearOnInput(
  control: HTMLElement | null,
  errorEl: HTMLElement | null,
  opts: Pick<FieldErrorOptions, "textEl"> = {},
): () => void {
  if (!control) return () => {};
  const handler = (): void => {
    if (control.getAttribute("aria-invalid") === "true" || (errorEl && !errorEl.hidden)) {
      clearFieldError(control, errorEl, opts);
    }
  };
  control.addEventListener("input", handler);
  return () => { control.removeEventListener("input", handler); };
}

/**
 * Validates one or more fields, setting per-field errors for invalid entries, clearing valid entries,
 * and moving focus to the first invalid control. Returns true when every entry is valid.
 */
export function validateFields(entries: readonly FieldValidationEntry[]): boolean {
  let firstInvalid: HTMLElement | null = null;
  for (const entry of entries) {
    const msg = entry.message?.trim() ?? "";
    if (msg) {
      setFieldError(entry.control, entry.errorEl, msg, {
        textEl: entry.textEl,
        detail: entry.detail,
      });
      if (!firstInvalid && entry.control) firstInvalid = entry.control;
    } else {
      clearFieldError(entry.control, entry.errorEl, { textEl: entry.textEl });
    }
  }
  if (firstInvalid) {
    firstInvalid.focus();
    return false;
  }
  return true;
}
