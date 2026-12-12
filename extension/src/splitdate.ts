// Dedicated split-date adapter state machine.
// Orchestrates preflight, write, dismiss, verify, cross-part verification, and reverse-order
// transactional rollback across native inputs, editable dialog inputs, native selects,
// comboboxes, and Workday display-box date parts.

import {
  type FieldRef, WD_DATE_WRAPPER, isComboPart, isEditableDialogInput, ownedListbox, putBackDone, readWidgetValue,
} from "./extract";
import type { Detail } from "./fillreportwire";
import { normalizeLabel } from "./normalize";
import { monthIndex, parseDate } from "./sections";
import { isPromptInput } from "./workdayprompt";

export type DatePartRole = "month" | "day" | "year" | "";

export interface SplitDateBudget {
  spent: number;
  until?: number;
  cut?: boolean;
  comboSpent?: number;
}

export interface SplitDateContext {
  edited?: () => boolean;
  stop?: () => boolean;
  budget?: SplitDateBudget;
  excluding?: <T>(wait: Promise<T>) => Promise<T>;
}

export interface SplitDateDriveSeen {
  emptyList?: boolean;
  typed?: boolean;
  why?: Detail;
  options?: number;
  stopped?: boolean;
}

export interface SplitDateDriveCtl {
  exact?: () => boolean;
  budget?: SplitDateBudget;
  excluding?: SplitDateContext["excluding"];
  city?: boolean;
}

export interface SplitDateWriteResult {
  verdict: "kept" | "empty" | "lost";
  recheck?: () => boolean;
}

/** Primitives provided by fill.ts so splitdate.ts has no circular runtime import on fill.ts. */
export interface SplitDateDeps {
  driveCombo(
    trigger: HTMLElement,
    pick: (options: string[]) => string | null,
    typed: string,
    typeahead?: boolean,
    seen?: SplitDateDriveSeen,
    late?: (options: string[]) => Promise<string | null>,
    ctl?: SplitDateDriveCtl,
  ): Promise<false | "ok" | "check">;
  writeKept(
    el: HTMLInputElement | HTMLTextAreaElement,
    v: string,
    kept: (now: string, wrote: string, before: string) => boolean,
  ): Promise<SplitDateWriteResult>;
  setText(el: HTMLInputElement | HTMLTextAreaElement, v: string): string;
  fire(el: HTMLElement, type: string): void;
  key(el: HTMLElement, k: string): void;
  realClick(el: HTMLElement, pointer?: boolean): void;
  settle(el: Element): Promise<void>;
  waitFor(cond: () => boolean, timeout?: number, root?: Node | readonly Node[]): Promise<boolean>;
  widgetRoots(el: Element): Node[];
  selectedText(el: HTMLSelectElement): string;
  tooLong(el: Element, text: string, what: "answer" | "draft"): string | null;
  comboFillCapMs: number;
}

export interface PreflightResult {
  ok: boolean;
  /** Part is skipped (e.g. too_long) rather than failing immediately; caller marks partial=true. */
  skip?: true;
  long?: string;
  lost?: true;
  gone?: true;
}

export interface PartWriteResult {
  ok: boolean;
  /** Review flag (e.g. driveCombo returned "check"). */
  check?: true;
  lost?: true;
  code?: Detail;
  retryable?: true;
  recheck?: () => boolean;
  state?: unknown;
}

export interface DatePartAdapter {
  readonly kind: "native-input" | "dialog-input" | "native-select" | "combobox" | "workday-display";
  preflight(el: HTMLElement, role: DatePartRole, want: string, ctx: SplitDateContext): PreflightResult;
  write(el: HTMLElement, role: DatePartRole, want: string, ctx: SplitDateContext): Promise<PartWriteResult>;
  dismiss(el: HTMLElement, state: unknown, ctx: SplitDateContext): Promise<boolean>;
  verify(el: HTMLElement, role: DatePartRole, want: string, state?: unknown): boolean;
  rollback(el: HTMLElement, role: DatePartRole, was: string, ctx: SplitDateContext): Promise<boolean>;
}

export interface SplitDateResult {
  ok: boolean;
  partial: boolean;
  long?: string;
  lost?: true;
  gone?: true;
  edited?: true;
  code?: Detail;
  retryable?: true;
  recheck?: () => boolean;
}

type Win = Window & typeof globalThis;
const winOf = (el: Element): Win => (el.ownerDocument.defaultView ?? window) as Win;

/** The element that has focus in `el`'s own tree (its shadow root, else its document). */
function activeIn(el: Element): Element | null {
  return (el.getRootNode() as Partial<DocumentOrShadowRoot>).activeElement ?? el.ownerDocument.activeElement ?? null;
}

/** Whether a combobox option or displayed value matches the wanted date part. */
export function matchDatePartOption(text: string, role: string, want: string): boolean {
  const t = text.trim();
  if (!t) return false;
  if (role === "month") return monthIndex(t) === Number(want) && Number(want) > 0;
  if (role === "day") return /^\d{1,2}$/.test(t) && Number(t) === Number(want);
  if (role === "year") return /^\d+$/.test(t) && Number(t) === Number(want) && t === want;
  return t === want;
}

/** Whether an option's visible text explicitly names a different date part value than `want`. */
function optionTextConflicts(text: string, role: string, want: string): boolean {
  const t = text.trim();
  if (!t) return false;
  if (role === "month") {
    const idx = monthIndex(t);
    return idx > 0 && idx !== Number(want);
  }
  if (role === "day") {
    return /^\d{1,2}$/.test(t) && Number(t) !== Number(want);
  }
  if (role === "year") {
    return /^\d{2,4}$/.test(t) && Number(t) !== Number(want);
  }
  return false;
}

/**
 * Two-pass native <select> option lookup:
 * Pass 1 matches visible `o.text` across all enabled options.
 * Pass 2 falls back to `o.value` only when `o.text` does not conflict with `want`
 * (preventing 0-indexed or shifted option values from selecting an off-by-one month/day/year).
 */
export function findDateSelectOption(
  options: readonly HTMLOptionElement[],
  role: string,
  want: string,
): HTMLOptionElement | null {
  for (const o of options) {
    if (o.disabled) continue;
    if (matchDatePartOption(o.text, role, want)) return o;
  }
  for (const o of options) {
    if (o.disabled) continue;
    if (matchDatePartOption(o.value, role, want) && !optionTextConflicts(o.text, role, want)) return o;
  }
  return null;
}

/**
 * Strict verification for native and dialog date-part inputs:
 * requires numeric or monthIndex agreement with `wrote` (never short-circuits via textKept).
 */
export const datePartKept = (role: string) => (now: string, wrote: string): boolean => {
  const t = now.trim();
  if (!t) return false;
  if (role === "month") {
    const n = monthIndex(wrote);
    return n > 0 && monthIndex(t) === n;
  }
  if (role === "day") {
    const n = Number(wrote);
    return n > 0 && /^\d{1,2}$/.test(t) && Number(t) === n;
  }
  if (role === "year") {
    const n = Number(wrote);
    return n > 0 && /^\d+$/.test(t) && Number(t) === n;
  }
  return false;
};

/** Visible dialog or grid popups reachable from `el`'s roots. */
export function visibleDialogs(el: HTMLElement, widgetRootsFn: (el: Element) => Node[]): HTMLElement[] {
  const out: HTMLElement[] = [];
  for (const root of widgetRootsFn(el)) {
    if (typeof (root as ParentNode).querySelectorAll !== "function") continue;
    for (const d of Array.from((root as ParentNode).querySelectorAll<HTMLElement>("[role=dialog], [role=grid]"))) {
      if (d.getClientRects().length > 0) out.push(d);
    }
  }
  return out;
}

/** Whether writing/focusing an editable dialog input opened a dialog or grid popup. */
export function dialogOpened(
  el: HTMLElement,
  before: ReadonlySet<HTMLElement>,
  widgetRootsFn: (el: Element) => Node[],
): boolean {
  if (el.getAttribute("aria-expanded") === "true") return true;
  const owned = ownedListbox(el);
  if (owned && owned.getClientRects().length > 0) return true;
  return visibleDialogs(el, widgetRootsFn).some(d => !before.has(d));
}

/**
 * Dismiss an opened dialog/grid popup with Escape and await `settle` so the caller can
 * re-verify that Escape did not revert the input's value.
 */
export async function dismissDialog(
  el: HTMLElement,
  beforeDialogs: ReadonlySet<HTMLElement>,
  deps: Pick<SplitDateDeps, "key" | "settle" | "widgetRoots">,
): Promise<boolean> {
  if (!dialogOpened(el, beforeDialogs, deps.widgetRoots)) return false;
  deps.key(el, "Escape");
  await deps.settle(el);
  return true;
}

// --- Workday display-box helpers ----------------------------------------------------------------

/**
 * A Workday date part's display box ("dateSection<Part>-display", in the part's own segment inside
 * its date's wrapper): what the person sees, and the widget's own state.
 */
export function partDisplay(el: HTMLElement): HTMLElement | null {
  const m = /^dateSection(Month|Day|Year)-input$/.exec(el.getAttribute("data-automation-id") ?? "");
  const wrapper = m ? el.closest(WD_DATE_WRAPPER) : null;
  if (!m || !wrapper) return null;
  for (let n = el.parentElement; n; n = n.parentElement) {
    const d = n.querySelector<HTMLElement>(`[data-automation-id=dateSection${m[1]}-display]`);
    if (d) return d;
    if (n === wrapper) break;
  }
  return null;
}

/** The digits a part's display box shows: "" while it shows its mask ("MM", "YYYY") or anything that is not a number. */
export function shownDigits(display: HTMLElement): string {
  const t = (display.textContent ?? "").trim();
  return /^\d{1,4}$/.test(t) ? t : "";
}

/** Whether a Workday date part's display box shows digits (false for any other control, or one with no box). */
export function showsDigits(el: HTMLElement): boolean {
  const d = el.localName === "input" ? partDisplay(el) : null;
  return d !== null && shownDigits(d) !== "";
}

const shows = (display: HTMLElement, want: string): boolean => {
  const s = shownDigits(display);
  return s !== "" && Number(s) === Number(want);
};

/** Whether a part's display box shows `value`: its digits, or, for "", its mask (no digits at all). */
const showsValue = (display: HTMLElement, value: string): boolean => (value === "" ? shownDigits(display) === "" : shows(display, value));

/** Whether every Workday part of a split date shows in its display box what its input reads (the mask for ""); true for any other field. */
export function displaysAgree(ref: FieldRef): boolean {
  if (ref.widget !== "split-date") return true;
  return ref.els.every(e => {
    const d = e.localName === "input" ? partDisplay(e) : null;
    return d === null || showsValue(d, (e as HTMLInputElement).value);
  });
}

/** A split date's inputs/comboboxes and what its parts' boxes show, as one string to compare; null when it cannot be read. */
export function shownSnapshot(ref: FieldRef): string | null {
  try {
    return JSON.stringify(ref.els.map(e => {
      if (isComboPart(e)) return [readWidgetValue(e)[0] ?? "", null];
      const d = e.localName === "input" ? partDisplay(e) : null;
      return [(e as HTMLInputElement).value ?? "", d ? shownDigits(d) : null];
    }));
  } catch { return null; }
}

/** Whether a date no longer shows `snap` (shownSnapshot); one with no snapshot, or unreadable now, is left to the final check. */
export function changedSince(ref: FieldRef, snap: string | undefined): boolean {
  if (snap === undefined) return false;
  const now = shownSnapshot(ref);
  return now !== null && now !== snap;
}

/**
 * What each part of a split date holds as the person sees it: its combobox value, its input's value,
 * or, for a Workday part whose input reads "" while its display box shows digits, those digits.
 */
export function shownValues(ref: FieldRef): string[] {
  return ref.els.map(e => {
    if (isComboPart(e)) return readWidgetValue(e)[0] ?? "";
    const v = (e as HTMLInputElement).value ?? "";
    const d = v === "" && e.localName === "input" ? partDisplay(e) : null;
    return d ? shownDigits(d) : v;
  });
}

/** Whether one part of a split date reads `v`: a Workday part by its box and its input, a combobox by readWidgetValue, any other by its value. */
export function partReads(e: HTMLElement, v: string): boolean {
  if (!e.isConnected) return false;
  if (e.localName === "select") return (e as HTMLSelectElement).value === v;
  if (isComboPart(e)) return (readWidgetValue(e)[0] ?? "") === v;
  if (e.localName !== "input") return true;
  const input = e as HTMLInputElement;
  const display = partDisplay(input);
  return display === null ? input.value === v : showsValue(display, v) && showsValue(display, input.value);
}

/** One typed character as script can send it: the events a keystroke makes, in order. */
function typeChar(el: HTMLElement, ch: string): void {
  const w = winOf(el);
  const code = /^\d$/.test(ch) ? `Digit${ch}` : "";
  const keyCode = ch.charCodeAt(0);
  const init = { key: ch, code, keyCode, which: keyCode, bubbles: true, cancelable: true, composed: true };
  el.dispatchEvent(new w.KeyboardEvent("keydown", init));
  el.dispatchEvent(new w.KeyboardEvent("keypress", init));
  const Ctor = (w as { InputEvent?: typeof InputEvent }).InputEvent ?? w.Event;
  el.dispatchEvent(new Ctor("beforeinput", { bubbles: true, cancelable: true, composed: true, inputType: "insertText", data: ch } as InputEventInit));
  el.dispatchEvent(new Ctor("input", { bubbles: true, composed: true, inputType: "insertText", data: ch } as InputEventInit));
  el.dispatchEvent(new w.KeyboardEvent("keyup", init));
}

/** One key that types nothing (Backspace), as script can send it: keydown and keyup. */
function pressKey(el: HTMLElement, keyName: string, keyCode: number): void {
  const w = winOf(el);
  const init = { key: keyName, code: keyName, keyCode, which: keyCode, bubbles: true, cancelable: true, composed: true };
  el.dispatchEvent(new w.KeyboardEvent("keydown", init));
  el.dispatchEvent(new w.KeyboardEvent("keyup", init));
}

/** The Backspaces that clear one part, at most: a year box holds four digits. */
const CLEAR_KEYS = 4;

/** Backspace the focused part while its box shows digits, at most CLEAR_KEYS times. */
function clearShownPart(el: HTMLInputElement, display: HTMLElement): void {
  for (let i = 0; i < CLEAR_KEYS && shownDigits(display) !== ""; i++) pressKey(el, "Backspace", 8);
}

/** Focus goes back where it was before Fill focused `el` (nowhere new when it already was `el`). */
function refocus(prev: Element | null, el: HTMLInputElement): void {
  if (prev === el) return;
  const now = activeIn(el);
  if (now !== null && now !== el && now !== el.ownerDocument.body) return;
  el.blur();
  if (prev && prev !== el.ownerDocument.body && prev.isConnected && typeof (prev as HTMLElement).focus === "function") (prev as HTMLElement).focus({ preventScroll: true });
}

/** Write one Workday date part and check it in the widget's display box. */
async function writeShownPart(
  el: HTMLInputElement,
  display: HTMLElement,
  want: string,
  edited: (() => boolean) | undefined,
  deps: Pick<SplitDateDeps, "realClick" | "setText" | "settle">,
): Promise<"kept" | "lost"> {
  const prev = activeIn(el);
  deps.realClick(display);
  el.focus({ preventScroll: true });
  clearShownPart(el, display);
  const start = (display.textContent ?? "").trim();
  for (const ch of want) typeChar(el, ch);
  await deps.settle(el);
  let kept = shows(display, want);
  if (!kept && edited?.()) { refocus(prev, el); return "lost"; }
  if (!kept && (display.textContent ?? "").trim() === start) {
    deps.setText(el, want);
    await deps.settle(el);
    kept = shows(display, want);
  }
  refocus(prev, el);
  return kept ? "kept" : "lost";
}

/** Put one Workday date part back to `was` through the channel a write to it takes. */
async function putBackShownPart(
  el: HTMLInputElement,
  display: HTMLElement,
  was: string,
  stop: (() => boolean) | undefined,
  deps: Pick<SplitDateDeps, "realClick" | "setText" | "settle">,
): Promise<boolean> {
  if (!el.isConnected) return false;
  if (showsValue(display, was)) { if (el.value !== was) deps.setText(el, was); return true; }
  const start = (display.textContent ?? "").trim();
  const had = el.value;
  const prev = activeIn(el);
  deps.realClick(display);
  el.focus({ preventScroll: true });
  clearShownPart(el, display);
  for (const ch of was) typeChar(el, ch);
  await deps.settle(el);
  if (stop?.()) { refocus(prev, el); return false; }
  if (!showsValue(display, was) && (display.textContent ?? "").trim() === start) {
    deps.setText(el, was);
    await deps.settle(el);
  }
  refocus(prev, el);
  if (stop?.()) return false;
  const back = showsValue(display, was);
  if (back && el.value !== was) deps.setText(el, was);
  else if (!back && el.value !== had) deps.setText(el, had);
  return back;
}

// --- Combobox clear helpers ---------------------------------------------------------------------

const PLACEHOLDER_OPTION = /^(?:select(?:\b|[\s.…])|choose(?:\b|[\s.…])|pick(?:\b|[\s.…])|none$|month$|day$|year$|[-–—]+$)/i;

function isClearButton(node: HTMLElement): boolean {
  const aria = (node.getAttribute("aria-label") ?? "").toLowerCase();
  if (aria.includes("clear")) return true;
  const title = (node.getAttribute("title") ?? "").toLowerCase();
  if (title.includes("clear")) return true;
  const cls = (node.getAttribute("class") ?? "").toLowerCase();
  if (cls.includes("clear-indicator") || cls.includes("clearindicator") || cls.includes("select-clear")) return true;
  return node.hasAttribute("data-clear");
}

/** Find a clear button scoped exclusively to `el`'s own combobox control wrapper. */
function findClearButton(el: HTMLElement): HTMLElement | null {
  let node: HTMLElement | null = el.parentElement;
  for (let depth = 0; node && depth < 4; depth++, node = node.parentElement) {
    const tag = node.localName;
    if (tag === "fieldset" || tag === "form" || tag === "body" || node.getAttribute("role") === "group") break;
    // Never cross into a container that owns another combobox part.
    const combos = Array.from(node.querySelectorAll<HTMLElement>("[role=combobox], [aria-haspopup=listbox], [role=listbox]"))
      .filter(c => c !== el && isComboPart(c));
    if (combos.length > 0) break;
    for (const cand of Array.from(node.querySelectorAll<HTMLElement>("button, [role=button], [aria-label], [title], [data-clear], div, span"))) {
      if (cand !== el && cand.isConnected && cand.getClientRects().length > 0 && isClearButton(cand)) return cand;
    }
  }
  return null;
}

function visibleComboOptions(el: HTMLElement, widgetRootsFn: (el: Element) => Node[]): HTMLElement[] {
  const lb = el.getAttribute("role") === "listbox" ? el : ownedListbox(el);
  if (lb) return Array.from(lb.querySelectorAll<HTMLElement>("[role=option]")).filter(o => o.getClientRects().length > 0);
  for (const root of widgetRootsFn(el)) {
    if (typeof (root as ParentNode).querySelectorAll !== "function") continue;
    const opts = Array.from((root as ParentNode).querySelectorAll<HTMLElement>("[role=option]")).filter(o => o.getClientRects().length > 0);
    if (opts.length > 0) return opts;
  }
  return [];
}

// --- Concrete Adapters --------------------------------------------------------------------------

export class NativeInputAdapter implements DatePartAdapter {
  readonly kind = "native-input" as const;
  constructor(private readonly deps: SplitDateDeps) {}

  preflight(el: HTMLElement, _role: DatePartRole, want: string): PreflightResult {
    const tooBig = this.deps.tooLong(el, want, "answer");
    if (tooBig) return { ok: false, skip: true, long: tooBig };
    return { ok: true };
  }

  async write(el: HTMLElement, role: DatePartRole, want: string): Promise<PartWriteResult> {
    const input = el as HTMLInputElement;
    const w = await this.deps.writeKept(input, want, datePartKept(role));
    if (w.verdict !== "kept") {
      return w.verdict === "lost" ? { ok: false, lost: true } : { ok: false };
    }
    return { ok: true, ...(w.recheck ? { recheck: w.recheck } : {}) };
  }

  async dismiss(): Promise<boolean> {
    return false;
  }

  verify(el: HTMLElement, role: DatePartRole, want: string): boolean {
    if (!el.isConnected) return false;
    return datePartKept(role)((el as HTMLInputElement).value, want);
  }

  async rollback(el: HTMLElement, _role: DatePartRole, was: string): Promise<boolean> {
    if (!el.isConnected) return false;
    if (el.localName !== "input") return true;
    const input = el as HTMLInputElement;
    if (input.value !== was) this.deps.setText(input, was);
    return input.value === was;
  }
}

export class DialogInputAdapter implements DatePartAdapter {
  readonly kind = "dialog-input" as const;
  constructor(private readonly deps: SplitDateDeps) {}

  preflight(el: HTMLElement, _role: DatePartRole, want: string): PreflightResult {
    const tooBig = this.deps.tooLong(el, want, "answer");
    if (tooBig) return { ok: false, skip: true, long: tooBig };
    return { ok: true };
  }

  async write(el: HTMLElement, role: DatePartRole, want: string): Promise<PartWriteResult> {
    const input = el as HTMLInputElement;
    const beforeDialogs = new Set(visibleDialogs(input, this.deps.widgetRoots));
    const w = await this.deps.writeKept(input, want, datePartKept(role));
    if (w.verdict !== "kept") {
      return { ok: false, ...(w.verdict === "lost" ? { lost: true as const } : {}), state: beforeDialogs };
    }
    return { ok: true, ...(w.recheck ? { recheck: w.recheck } : {}), state: beforeDialogs };
  }

  async dismiss(el: HTMLElement, state: unknown): Promise<boolean> {
    if (!(state instanceof Set)) return false;
    return dismissDialog(el, state as ReadonlySet<HTMLElement>, this.deps);
  }

  verify(el: HTMLElement, role: DatePartRole, want: string): boolean {
    if (!el.isConnected) return false;
    return datePartKept(role)((el as HTMLInputElement).value, want);
  }

  async rollback(el: HTMLElement, _role: DatePartRole, was: string): Promise<boolean> {
    if (!el.isConnected) return false;
    if (el.localName !== "input") return true;
    const input = el as HTMLInputElement;
    const beforeDialogs = new Set(visibleDialogs(input, this.deps.widgetRoots));
    if (input.value !== was) this.deps.setText(input, was);
    await dismissDialog(input, beforeDialogs, this.deps);
    return input.value === was;
  }
}

interface SelectWriteState {
  targetVal: string;
  targetText: string;
}

export class NativeSelectAdapter implements DatePartAdapter {
  readonly kind = "native-select" as const;
  constructor(private readonly deps: SplitDateDeps) {}

  preflight(): PreflightResult {
    return { ok: true };
  }

  async write(el: HTMLElement, role: DatePartRole, want: string): Promise<PartWriteResult> {
    const s = el as HTMLSelectElement;
    const o = findDateSelectOption(Array.from(s.options), role, want);
    if (!o) return { ok: false };
    const targetVal = o.value;
    const targetText = o.text.trim();
    s.value = targetVal;
    this.deps.fire(s, "input");
    this.deps.fire(s, "change");
    await this.deps.settle(s);
    const state: SelectWriteState = { targetVal, targetText };
    return { ok: true, state };
  }

  async dismiss(): Promise<boolean> {
    return false;
  }

  verify(el: HTMLElement, role: DatePartRole, want: string, state?: unknown): boolean {
    const s = el as HTMLSelectElement;
    const st = state as SelectWriteState | undefined;
    if (!s.isConnected) return false;
    if (st && s.value !== st.targetVal) return false;
    const cur = this.deps.selectedText(s).trim();
    return (st !== undefined && cur === st.targetText) || matchDatePartOption(cur, role, want);
  }

  async rollback(el: HTMLElement, _role: DatePartRole, was: string): Promise<boolean> {
    if (!el.isConnected) return false;
    const s = el as HTMLSelectElement;
    if (s.value !== was) {
      s.value = was;
      this.deps.fire(s, "input");
      this.deps.fire(s, "change");
    }
    return s.value === was;
  }
}

export class ComboboxPartAdapter implements DatePartAdapter {
  readonly kind = "combobox" as const;
  constructor(private readonly deps: SplitDateDeps) {}

  preflight(el: HTMLElement): PreflightResult {
    if (isPromptInput(el)) return { ok: false, lost: true };
    return { ok: true };
  }

  async write(el: HTMLElement, role: DatePartRole, want: string, ctx: SplitDateContext): Promise<PartWriteResult> {
    const seen: SplitDateDriveSeen = {};
    const r = await this.deps.driveCombo(
      el,
      opts => opts.find(o => matchDatePartOption(o, role, want)) ?? null,
      "",
      false,
      seen,
      undefined,
      { ...(ctx.budget ? { budget: ctx.budget } : {}), ...(ctx.excluding ? { excluding: ctx.excluding } : {}) },
    );
    if (r === false) {
      const retryable = seen.why === "list_empty" || seen.why === "no_option_matched";
      return {
        ok: false,
        ...(seen.why === "kept_not" ? { lost: true as const } : {}),
        ...(seen.why ? { code: seen.why } : {}),
        ...(retryable ? { retryable: true as const } : {}),
      };
    }
    return { ok: true, ...(r === "check" ? { check: true as const } : {}) };
  }

  async dismiss(): Promise<boolean> {
    return false;
  }

  verify(el: HTMLElement, role: DatePartRole, want: string): boolean {
    return el.isConnected && readWidgetValue(el).some(v => matchDatePartOption(v, role, want));
  }

  async rollback(el: HTMLElement, role: DatePartRole, was: string, ctx: SplitDateContext): Promise<boolean> {
    if (!el.isConnected || isPromptInput(el)) return false;
    const matchesWas = (): boolean => (readWidgetValue(el)[0] ?? "") === was;
    if (matchesWas()) return true;
    if (ctx.stop?.()) return false;

    const b = ctx.budget;
    const roomFor = (cap: number): number => Math.min(
      cap,
      b ? this.deps.comboFillCapMs - (b.comboSpent ?? 0) : Infinity,
      (b?.until ?? Infinity) - Date.now(),
    );

    // Re-select previous non-empty value via driveCombo (bounded by budget).
    if (was !== "") {
      if (roomFor(1) <= 0) {
        if (b) b.cut = true;
        return false;
      }
      const wantNorm = normalizeLabel(was);
      await this.deps.driveCombo(
        el,
        opts => opts.find(o => o.trim() === was.trim() || normalizeLabel(o) === wantNorm || matchDatePartOption(o, role, was)) ?? null,
        "",
        false,
        {},
        undefined,
        { ...(ctx.budget ? { budget: ctx.budget } : {}), ...(ctx.excluding ? { excluding: ctx.excluding } : {}) },
      );
      return el.isConnected && matchesWas();
    }

    // Best-effort clear when `was === ""`:
    // 1. Click a clear indicator button scoped to this combobox.
    const clearBtn = findClearButton(el);
    if (clearBtn) {
      this.deps.realClick(clearBtn);
      await this.deps.settle(el);
      if (matchesWas()) return true;
    }
    if (ctx.stop?.()) return false;

    // 2. For input comboboxes: clear text and send Backspace while focused.
    if (el.localName === "input") {
      const input = el as HTMLInputElement;
      const prev = activeIn(input);
      if (input.value !== "") {
        this.deps.setText(input, "");
        await this.deps.settle(input);
        if (matchesWas()) return true;
      }
      if (!ctx.stop?.()) {
        input.focus({ preventScroll: true });
        this.deps.key(input, "Backspace");
        await this.deps.settle(input);
        refocus(prev, input);
        if (matchesWas()) return true;
      }
    }
    if (ctx.stop?.()) return false;

    // 3. Open the listbox (bounded by budget) and click a blank/placeholder option if offered.
    const room = roomFor(300);
    if (room <= 0) {
      if (b) b.cut = true;
      return el.isConnected && matchesWas();
    }
    const roots = this.deps.widgetRoots(el);
    const openOpts = (): HTMLElement[] => visibleComboOptions(el, this.deps.widgetRoots);
    if (openOpts().length === 0 && el.getAttribute("role") !== "listbox") {
      el.focus({ preventScroll: true });
      this.deps.realClick(el);
      const t0 = Date.now();
      const wait = this.deps.waitFor(() => openOpts().length > 0, room, roots);
      let opened = false;
      try {
        opened = await (ctx.excluding ? ctx.excluding(wait) : wait);
      } finally {
        if (b) b.comboSpent = (b.comboSpent ?? 0) + Math.max(0, Date.now() - t0);
      }
      if (!opened && room < 300 && b) b.cut = true;
    }
    if (!ctx.stop?.()) {
      const opts = openOpts();
      const placeholder = opts.find(o => {
        const t = (o.textContent ?? "").replace(/\s+/g, " ").trim();
        return t === "" || PLACEHOLDER_OPTION.test(t);
      });
      if (placeholder) {
        this.deps.realClick(placeholder);
        await this.deps.settle(el);
      }
      if (openOpts().length > 0 && el.getAttribute("role") !== "listbox") {
        this.deps.key(el, "Escape");
        await this.deps.settle(el);
      }
    }
    if (matchesWas()) return true;

    // 4. For non-input triggers (e.g. button[aria-haspopup=listbox]): try Backspace.
    if (el.localName !== "input" && !ctx.stop?.()) {
      el.focus({ preventScroll: true });
      this.deps.key(el, "Backspace");
      await this.deps.settle(el);
    }
    return el.isConnected && matchesWas();
  }
}

export class WorkdayDisplayAdapter implements DatePartAdapter {
  readonly kind = "workday-display" as const;
  constructor(private readonly deps: SplitDateDeps) {}

  preflight(el: HTMLElement, _role: DatePartRole, want: string): PreflightResult {
    const tooBig = this.deps.tooLong(el, want, "answer");
    if (tooBig) return { ok: false, skip: true, long: tooBig };
    return { ok: true };
  }

  async write(el: HTMLElement, _role: DatePartRole, want: string, ctx: SplitDateContext): Promise<PartWriteResult> {
    const display = partDisplay(el);
    if (!display) return { ok: false, lost: true };
    const wrote = await writeShownPart(el as HTMLInputElement, display, want, ctx.edited, this.deps);
    return wrote === "kept" ? { ok: true } : { ok: false, lost: true };
  }

  async dismiss(): Promise<boolean> {
    return false;
  }

  verify(el: HTMLElement, _role: DatePartRole, want: string): boolean {
    if (!el.isConnected) return false;
    const d = partDisplay(el);
    return d !== null && d.isConnected && shows(d, want);
  }

  async rollback(el: HTMLElement, _role: DatePartRole, was: string, ctx: SplitDateContext): Promise<boolean> {
    if (!el.isConnected) return false;
    const display = partDisplay(el);
    if (!display) return false;
    return putBackShownPart(el as HTMLInputElement, display, was, ctx.stop, this.deps);
  }
}

// --- Adapter selection and state machine orchestration ------------------------------------------

export function selectDatePartAdapter(el: HTMLElement, deps: SplitDateDeps): DatePartAdapter {
  if (isComboPart(el)) return new ComboboxPartAdapter(deps);
  if (el.localName === "select") return new NativeSelectAdapter(deps);
  if (el.localName === "input" && partDisplay(el) !== null) return new WorkdayDisplayAdapter(deps);
  if (isEditableDialogInput(el)) return new DialogInputAdapter(deps);
  return new NativeInputAdapter(deps);
}

/**
 * Roll back every part of a split date to `was` in reverse order through each part's adapter.
 * Returns true only when every part reports restored and re-verifies via `partReads`.
 */
export async function rollbackSplitDate(
  ref: FieldRef,
  was: readonly string[],
  ctx: SplitDateContext,
  deps: SplitDateDeps,
): Promise<boolean> {
  let all = true;
  for (let i = ref.els.length - 1; i >= 0; i--) {
    if (ctx.stop?.()) return false;
    const el = ref.els[i]!;
    const v = was[i] ?? "";
    const role = (ref.parts?.[i] ?? "") as DatePartRole;
    if (!el.isConnected) { all = false; continue; }
    const adapter = selectDatePartAdapter(el, deps);
    if (!(await adapter.rollback(el, role, v, ctx))) all = false;
  }
  return all && ref.els.every((e, i) => partReads(e, was[i] ?? ""));
}

async function rollbackAfterFail(
  ref: FieldRef,
  was: readonly string[],
  ctx: SplitDateContext,
  deps: SplitDateDeps,
): Promise<void> {
  const rollbackCtx: SplitDateContext = {
    ...(ctx.edited ? { stop: ctx.edited } : {}),
    ...(ctx.budget ? { budget: ctx.budget } : {}),
    ...(ctx.excluding ? { excluding: ctx.excluding } : {}),
  };
  const back = await rollbackSplitDate(ref, was, rollbackCtx, deps);
  if (!back && !ctx.edited?.()) putBackDone(ref, false);
}

/**
 * Split-date state machine:
 * 1. Parse saved ISO date and snapshot `before` values.
 * 2. For each part: check user edit & connectedness -> preflight -> write -> dismiss -> verify.
 * 3. Cross-part re-verification after all parts are written (catches cross-part resets).
 * 4. On any failure (unless user edited), roll back written parts in reverse order via adapters.
 * 5. In hidden tabs, return `recheck` for `confirmLate`.
 */
export async function fillSplitDate(
  ref: FieldRef,
  saved: string,
  ctx: SplitDateContext,
  deps: SplitDateDeps,
): Promise<SplitDateResult> {
  const edited = ctx.edited;
  const p = parseDate(saved);
  if (!p) return { ok: false, partial: false };
  if (p.m === "" && ref.parts?.includes("month")) return { ok: false, partial: false };

  let any = false;
  let partial = false;
  let long: string | undefined;
  const before = shownValues(ref);
  const checks: Array<() => boolean> = [];

  for (const [k, el] of ref.els.entries()) {
    if (edited?.()) return { ok: false, partial, edited: true };
    if (!el.isConnected) {
      await rollbackAfterFail(ref, before, ctx, deps);
      return { ok: false, partial, gone: true };
    }
    const role = (ref.parts?.[k] ?? "") as DatePartRole;
    const want = role === "year" ? p.y : role === "month" ? p.m : p.d;
    if (!want) { partial = true; continue; }

    const adapter = selectDatePartAdapter(el, deps);

    // Phase 1: preflight
    const pre = adapter.preflight(el, role, want, ctx);
    if (!pre.ok) {
      if (pre.skip) {
        partial = true;
        if (pre.long) long ??= pre.long;
        continue;
      }
      await rollbackAfterFail(ref, before, ctx, deps);
      return {
        ok: false,
        partial,
        ...(pre.lost ? { lost: true as const } : {}),
        ...(pre.gone ? { gone: true as const } : {}),
      };
    }

    // Phase 2: write
    const wr = await adapter.write(el, role, want, ctx);
    if (edited?.()) return { ok: false, partial, edited: true };

    // Phase 3: dismiss (always run so any opened dialog is closed even on failure)
    await adapter.dismiss(el, wr.state, ctx);
    if (edited?.()) return { ok: false, partial, edited: true };

    if (!wr.ok) {
      await rollbackAfterFail(ref, before, ctx, deps);
      return {
        ok: false,
        partial,
        ...(wr.lost ? { lost: true as const } : {}),
        ...(wr.code ? { code: wr.code } : {}),
        ...(wr.retryable ? { retryable: true as const } : {}),
      };
    }

    // Phase 4: verify (post-write and post-dismiss)
    const verifyPart = wr.recheck
      ? () => el.isConnected && wr.recheck!() && adapter.verify(el, role, want, wr.state)
      : () => adapter.verify(el, role, want, wr.state);
    if (!verifyPart()) {
      await rollbackAfterFail(ref, before, ctx, deps);
      return { ok: false, partial, lost: true };
    }

    if (wr.check) partial = true;
    checks.push(verifyPart);
    any = true;
  }

  // Phase 5: cross-part verification
  if (ref.els.some(e => !e.isConnected)) {
    await rollbackAfterFail(ref, before, ctx, deps);
    return { ok: false, partial, gone: true };
  }
  if (!checks.every(c => c())) {
    if (edited?.()) return { ok: false, partial, edited: true };
    await rollbackAfterFail(ref, before, ctx, deps);
    return { ok: false, partial, lost: true };
  }

  // Phase 6: hidden-tab recheck
  const hidden = ref.els[0]?.ownerDocument.hidden === true && checks.length > 0;
  const out: SplitDateResult = {
    ok: any,
    partial,
    ...(hidden ? { recheck: () => checks.every(c => c()) } : {}),
  };
  return long === undefined ? out : { ...out, long };
}
