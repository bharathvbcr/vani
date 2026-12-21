// Write remembered answers into a form. Never submits, never touches password
// inputs, and by default never overwrites what the user already typed. The one
// file input it fills is the resume, with the PDF the owner chose for this job
// (resume.ts); every other file input is left alone.
// ARIA widgets are driven the way a person would: open, click the option whose
// text maps to the saved answer, and check the widget now shows it. A widget
// that cannot be driven is reported "manual", never "filled".
import { type Answer, type Bank, CHOICE_KINDS, type FieldInfo, type Match, type MatchVia } from "./types";
import {
  AI_ATTR, ANSWER_OF_ATTR, type FieldRef, type FillMatch, WD_DATE_WRAPPER, asFillPass, byFill, committedWidgetValue, fillActing, fillMatch, fillTouching, comboOptions, forgetFill, forgetFills, hasValueDisplay, iconSignature, isComboPart, isEditableDialogInput, isMultiWidget, ownedListbox, partDisplay, putBackDone, readRefValue, readWidgetValue, recordFill, sameValues, shownDigits, widgetValueIcon,
} from "./extract";
import { comboExpanded, comboWrapperOf } from "./domwidget";
import { composedParent, composedQueryAll, composedQueryFirst, composedRootsFor } from "./composeddom";
import { type ChoiceMap, mapChoiceFor, matchField, refusalOf, valueChoice } from "./match";
import { searchWordsFor } from "./optionfamilies";
import { type ContactChoice, type ContactGet, MAX_CONTACT_ASKS, NOT_RUN_NOTE, isCityPicker, jarvisKeyOf, cityPlaces, mayAskContactKey, savedCountry } from "./contacts";
import { bankIdentifyingWords } from "./privacy";
import { autocompleteKey, contactOf, dialCodeOnly, exactLabel, normalizeLabel } from "./normalize";
import { codeDigits, monthIndex, parseDate, parsePhone, pickPhoneCode } from "./sections";
import { type ResumeFetch, isResumeField } from "./resume";
import type { Detail } from "./fillreportwire";
import { hasNewUploadedPreview, hasUploadedPreview, noteVaniAttach, snapshotUploadPreviews } from "./formaudit";
import { UPLOAD_CONFIRM_MS, getUploadState, noteUploadPending, setUploadState, uploadChanged, uploadItems, uploadRoot, uploadSnapshot, uploadWaitMs, uploadWasSent, uploadWidget } from "./wdupload";
import { type CoverFetch, isCoverField, isCoverText } from "./cover";
import { observeRoots } from "./rounds";
import { overLimit } from "./guards";
import { fillAlreadyRecording, noteFillRecording } from "./frames";
import { type SearchMemo, createSearchMemo, searchKey } from "./searchmemo";
import { PROMPT_BOX, chipLabel, isPromptInput, knownPromptMode, notePromptMode, promptBox, promptChips, promptOptions, promptPopup, promptValue } from "./workdayprompt";
import { DRAFT_VALUE_ATTR, clearDraftUserEdit, draftHeld, pinDraftValue } from "./readback";
import { comboOptionText, comboOptionTextUpTo, optionLabelUpTo } from "./optiontext";

/** The detail text of the outcomes the cover and file paths report; the fill report maps them to its enum. */
export const NO_COVER_CHOSEN = "no cover letter chosen for this job";
export const NO_PDF = "the used letter has no PDF";
export const NO_TEXT = "the used letter has no text";
export const PAGE_REFUSED_FILE = "this page did not take the file; attach it by hand";
export const PAGE_REFUSED_COVER = "this page did not take the cover letter; attach it by hand";

export interface FillOutcome {
  label: string;
  filled: boolean;
  via?: Match["via"];
  score?: number;
  review?: boolean;
  key?: string;
  reason?: "no_match" | "has_value" | "no_option" | "untouchable" | "manual" | "detached" | "not_run"
    /** A resume input: nothing chosen for this job, the file could not be had, or the page dropped it. */
    | "no_resume" | "resume_unavailable" | "refused"
    /** A cover-letter input: nothing used for this job, the file could not be had, or the page dropped it. Never the resume. */
    | "no_cover" | "cover_unavailable"
    /** The answer is longer than the field's character limit; the field was left as it was. */
    | "too_long";
  /** Why, in words, for a resume or too_long reason. */
  detail?: string;
  /** Why a Workday prompt was left undone, as the fill report names it (PROMPT_CODE): the report never carries `detail`'s text. */
  code?: Detail;
  /** For a combobox: how many options it showed while it was filled (a list that lists after it is opened has none on the page to scan). */
  options?: number;
  /**
   * Filled, but the driver itself doubts the result (a partial multi-select, a combobox that settled on a near option).
   * `review` cannot say this for a match that is already a review one, as Review's Apply always is.
   */
  check?: boolean;
  /** True when the field failed only because its options had not loaded yet, so a later round may retry it. */
  retryable?: boolean;
  /** True when Fill does not own the field, yet a write or takeover during the pass may have changed the page. */
  mutated?: boolean;
}

const COLORS = { ok: "#2e8b57", review: "#b45309" } as const;
const marked = new Set<HTMLElement>();

type Win = Window & typeof globalThis;
const winOf = (el: Element): Win => (el.ownerDocument.defaultView ?? window) as Win;
/** How often a wait re-checks on its own, for changes a MutationObserver cannot see (shadow roots, properties). */
const FALLBACK_TICK_MS = 100;

/**
 * Wait until `cond()` is true. Resolves true at once if it already is; otherwise re-checks on the
 * first mutation batch under `root` (a node or a list of roots such as a scan's document and open
 * shadow roots, one observer each, at most 64; default: the global document) and on a 100 ms fallback tick,
 * and resolves false at the `timeout` ceiling after one last check. The observer and both timers
 * are released however the wait ends, including when `cond` throws (the promise then rejects).
 */
export function waitFor(cond: () => boolean, timeout = 600, root?: Node | readonly Node[]): Promise<boolean> {
  if (cond()) return Promise.resolve(true);
  return new Promise<boolean>((resolve, reject) => {
    let stopObserving: (() => void) | undefined;
    let tick: ReturnType<typeof setTimeout> | undefined;
    let ceiling: ReturnType<typeof setTimeout> | undefined;
    let done = false;
    const end = (settle: () => void): void => {
      done = true;
      stopObserving?.();
      clearTimeout(tick);
      clearTimeout(ceiling);
      settle();
    };
    const check = (last: boolean): void => {
      if (done) return;
      let ok: boolean;
      try { ok = cond(); } catch (e) { end(() => reject(e)); return; }
      if (ok) end(() => resolve(true));
      else if (last) end(() => resolve(false));
    };
    const targets: readonly Node[] = root === undefined ? (typeof document === "undefined" ? [] : [document]) : Array.isArray(root) ? root : [root as Node];
    // One observer per root (at most MAX_OBSERVED_ROOTS); the tick below covers any root beyond that.
    stopObserving = observeRoots(targets, () => check(false), { childList: true, attributes: true, characterData: true, subtree: true });
    const again = (): void => {
      if (done) return;
      check(false);
      if (!done) tick = setTimeout(again, FALLBACK_TICK_MS);
    };
    tick = setTimeout(again, FALLBACK_TICK_MS);
    ceiling = setTimeout(() => check(true), timeout);
  });
}

/**
 * Why `text` was not written into `el`, or null when it fits. A script's `.value =` is not held to
 * `maxlength` as typing is, and a site may drop or cut an over-long answer on submit without a word, so
 * an answer past the limit is never written (not cut either: half a sentence, or half a surrogate pair,
 * is worse than none). The person gets the numbers and what to do.
 */
function tooLong(el: Element, text: string, what: "answer" | "draft"): string | null {
  const over = overLimit(el, text);
  if (!over) return null;
  return `The ${what} is ${over.length} characters and this field allows ${over.limit}. Vani left it empty rather than cut it: shorten it by hand here` +
    (what === "answer" ? ", or edit the saved answer." : ".");
}

function fire(el: HTMLElement, type: string): void {
  el.dispatchEvent(new (winOf(el).Event)(type, { bubbles: true }));
}

/** The pointer sequence real clicks produce; some libraries open on mousedown, not click. `pointer` off: mouse events only. */
export function realClick(el: HTMLElement, pointer = true): void {
  const w = winOf(el);
  const init = { bubbles: true, cancelable: true, composed: true, view: w, button: 0 };
  // A synthetic click on a checkbox, a radio or a label that activates one makes the browser fire a trusted input and change.
  byFill(() => {
    for (const type of pointer ? ["pointerdown", "mousedown", "pointerup", "mouseup", "click"] : ["mousedown", "mouseup", "click"]) {
      const Ctor = type.startsWith("pointer") && typeof w.PointerEvent === "function" ? w.PointerEvent : w.MouseEvent;
      el.dispatchEvent(new Ctor(type, init));
    }
  });
}


function key(el: HTMLElement, k: string): void {
  const w = winOf(el);
  for (const type of ["keydown", "keyup"]) el.dispatchEvent(new w.KeyboardEvent(type, { key: k, bubbles: true, cancelable: true, composed: true }));
}

/** The page's own `value` setter, so a framework that wraps the property still hears the write. */
function assign(el: HTMLInputElement | HTMLTextAreaElement, v: string): string {
  const w = winOf(el);
  const proto = el.localName === "textarea" ? w.HTMLTextAreaElement.prototype : w.HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  if (setter) setter.call(el, v); else el.value = v;
  return el.value; // what the control took, before any page handler has run
}

/**
 * Set a text value the way a user would, so React/Vue-controlled inputs see it. Returns what the
 * control held right after the write (the browser's own sanitising applied, no handler run yet).
 */
export function setText(el: HTMLInputElement | HTMLTextAreaElement, v: string): string {
  if (isPromptInput(el)) return ""; // refused: only drivePrompt writes to a Workday prompt (its search box is not an answer)
  const held = assign(el, v);
  fire(el, "input");
  fire(el, "change");
  return held;
}

/**
 * The second way to write: focus, the native setter, an `input` event the way typing makes it
 * (`inputType: insertText`), `change`, blur. Some frameworks only accept a value that arrives so.
 */
export function setTextAsTyped(el: HTMLInputElement | HTMLTextAreaElement, v: string): string {
  if (isPromptInput(el)) return ""; // as setText
  const w = winOf(el);
  // The retry must not move the page under the person: no scroll to the field, and no blur (with the validation a
  // blur can trigger) on a field they were already in. A field that was not focused is blurred as typing would end,
  // and focus goes back to whatever had it.
  const prev = activeIn(el);
  const wasActive = prev === el;
  el.focus({ preventScroll: true });
  const held = assign(el, v);
  const Ctor = (w as { InputEvent?: typeof InputEvent }).InputEvent ?? w.Event;
  el.dispatchEvent(new Ctor("input", { bubbles: true, inputType: "insertText", data: v } as InputEventInit));
  fire(el, "change");
  if (!wasActive) {
    el.blur();
    if (prev && prev !== el.ownerDocument.body && prev.isConnected && typeof (prev as HTMLElement).focus === "function") (prev as HTMLElement).focus({ preventScroll: true });
  }
  return held;
}

/** The element that has focus in `el`'s own tree (its shadow root, else its document). */
function activeIn(el: Element): Element | null {
  return (el.getRootNode() as Partial<DocumentOrShadowRoot>).activeElement ?? el.ownerDocument.activeElement ?? null;
}

/** How long a write is given to be reverted by the page before it is judged: one frame, never more than this. */
const SETTLE_MS = 50;
const FRAME_MS = 16;
export const KEPT_NOT = "the page did not keep the value";
/** A search box that lists nothing until it is typed into, with typing off. */
/** Jarvis's value for a contact, shaped as the match fillTracked drives a picker with (never saved: no bank answer). */
function contactMatch(info: FieldInfo, key: string, text: string): Match | null {
  const answer: Answer = {
    key, labels: [], kind: info.kind, value: [text], sensitivity: "standard", signatures: [], uses: 0, fills: 0,
    updatedAt: new Date(0).toISOString(), review: false,
  };
  // A choice control is driven with the option the value maps onto ("United States" onto "United States (+1)"), checked
  // when the mapping was inferred; a value no option takes is no answer here, and no other source is asked in its place.
  if (CHOICE_KINDS.has(info.kind) && info.options.length > 0) {
    const chosen = valueChoice(info, answer);
    return chosen ? { answer, via: "autocomplete", score: 1, value: chosen.value, review: chosen.inferred } : null;
  }
  return { answer, via: "autocomplete", score: 1, value: [text], review: false };
}

/** Why a contact basic filled from the answer bank is yellow: Jarvis, which holds the current one, could not be asked. */
export const CONTACT_FROM_BANK = "Jarvis could not be asked, so this is your saved answer, which may be older than the contact Jarvis holds: check it";

const SEARCH_MEMO_KEY = "vani.searchBoxes";

/** Search boxes found empty-until-typed, kept in chrome.storage.local (a content script cannot read storage.session): host and field id only. */
const searchBoxes: SearchMemo = createSearchMemo(typeof chrome !== "undefined" && chrome.storage?.local
  ? {
      load: async () => (await chrome.storage.local.get(SEARCH_MEMO_KEY))[SEARCH_MEMO_KEY],
      save: entries => chrome.storage.local.set({ [SEARCH_MEMO_KEY]: entries }),
    }
  : undefined);

/**
 * Per-fill collector for comboboxes that opened empty during a multi-round fill.
 * Defers writes to `vani.searchBoxes` until all retry rounds complete so dependent comboboxes
 * that populate in Round 2/3 are not prematurely cached or short-circuited.
 */
export interface EmptyListCollector {
  note(host: string, field: { name: string; automationId: string }): void;
  clear(host: string, field: { name: string; automationId: string }): void;
  flush(memo?: SearchMemo): Promise<void>;
}

export function createEmptyListCollector(): EmptyListCollector {
  const pending = new Map<string, { host: string; field: { name: string; automationId: string } }>();
  return {
    note(host, field) {
      const k = searchKey(host, field);
      if (k !== null) pending.set(k, { host, field: { name: field.name, automationId: field.automationId } });
    },
    clear(host, field) {
      const k = searchKey(host, field);
      if (k !== null) pending.delete(k);
    },
    async flush(memo: SearchMemo = searchBoxes): Promise<void> {
      for (const { host, field } of pending.values()) await memo.add(host, field);
      pending.clear();
    },
  };
}

export const TYPE_TO_SEARCH = "it is a search box that shows choices only once something is typed: turn on \"Type into search-as-you-type fields\" in the Vani popup, or fill it by hand";

/**
 * Resolve after the page has had a turn to react to a write: a microtask (a handler that reverts
 * in a promise), then one animation frame, or at most SETTLE_MS when no frame comes (a hidden tab).
 * The timer is released however it ends.
 */
function settle(el: Element): Promise<void> {
  const w = winOf(el);
  const raf = typeof w.requestAnimationFrame === "function" ? w.requestAnimationFrame.bind(w) : null;
  return new Promise<void>(resolve => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const done = (): void => { clearTimeout(timer); resolve(); };
    queueMicrotask(() => {
      // A hidden tab paints no frames and the browser holds its timers to about one a second, so a plain
      // write there would cost a second each: it gets one turn of the event loop instead, and what it
      // keeps is only provisional (writeKept's recheck, confirmLate).
      if (el.ownerDocument.hidden === true && typeof MessageChannel === "function") {
        const c = new MessageChannel();
        c.port1.onmessage = () => { c.port1.close(); done(); };
        c.port2.postMessage(0);
        return;
      }
      timer = setTimeout(done, raf ? SETTLE_MS : FRAME_MS);
      raf?.(done);
    });
  });
}

/**
 * Write `v` into a text control and confirm the page kept it. A controlled input (React, Angular)
 * can take the write and put its own state back a moment later, and the field then looks empty
 * while Fill reports it filled. `kept` says whether what the field holds now is a value the page
 * accepted. A reverted write is retried once the other way (setTextAsTyped); a second revert is
 * "lost", never "kept". "empty": the control itself refused the text (a number box given letters). "drafted": a draft
 * (insertDraft) took the field before the retry and still holds it (draftSince), so the retry is never written.
 *
 * In a hidden tab the check after a write is one turn of the event loop (see settle), too short for a page that
 * reverts in a timer or a frame. A "kept" there is only provisional: `recheck` reads the field again, and the
 * caller calls it once the whole pass is done (confirmLate), after one bounded wait shared by every field, so a
 * revert that lands later is reported "manual", never "filled".
 */
interface WriteResult { verdict: "kept" | "empty" | "lost" | "drafted"; recheck?: () => boolean }

async function writeKept(
  el: HTMLInputElement | HTMLTextAreaElement, v: string, kept: (now: string, wrote: string, before: string) => boolean,
): Promise<WriteResult> {
  const before = el.value;
  const draft0 = draftSeq;
  let wrote = setText(el, v);
  if (wrote === "") return { verdict: "empty" };
  await settle(el);
  // A draft inserted while the write settled, and still in the field, owns it now: claiming "kept" would overwrite its outline
  // and retrying would write over its text. Fill stops and leaves the draft as insertDraft left it (no fill record, tags and
  // outline kept), as remember() does for a draft that comes later. A draft the page has since put its old value over is gone:
  // its tags go too (or readback would judge Fill's value as that draft), and Fill evaluates kept / retries as usual.
  const d = draftSince([el], draft0);
  if (d?.owns === true) return { verdict: "drafted" };
  if (d) dropDraft(d.ref);
  let ok = kept(el.value, wrote, before);
  if (!ok) {
    wrote = setTextAsTyped(el, v);
    if (wrote === "") return { verdict: "empty" };
    await settle(el);
    const d2 = draftSince([el], draft0);
    if (d2?.owns === true) return { verdict: "drafted" };
    if (d2) dropDraft(d2.ref);
    ok = kept(el.value, wrote, before);
  }
  if (!ok) return { verdict: "lost" };
  const held = wrote;
  return el.ownerDocument.hidden === true ? { verdict: "kept", recheck: () => kept(el.value, held, before) } : { verdict: "kept" };
}

/**
 * A text write the page kept: the field is not empty and not back to what it held before. A mask that
 * reformats the text ("5550100" to "(555) 0100") still counts: the page took it and made it its own, and
 * when it formats the text into exactly what the field held before ("5550100" over "(555) 010-0") the
 * letters and digits give it away: the same ones that were written are there.
 */
const textKept = (now: string, wrote: string, before: string): boolean => now !== "" && (now !== before || fold(now) === fold(wrote));
/** A text with its case, spacing and punctuation taken out: what a mask leaves alone. */
const fold = (s: string): string => s.toLowerCase().replace(/[^\p{L}\p{N}]/gu, "");
/** A date control's value is its ISO text exactly, or it was not taken. */
const sameKept = (now: string, wrote: string): boolean => now === wrote;

/** The option a single select is showing, or "" when nothing is selected. */
function selectedText(el: HTMLSelectElement): string {
  const i = el.selectedIndex;
  if (i < 0) return "";
  return el.options[i]?.text ?? "";
}

/** Resolve `values` against a list of option labels via `mapChoiceFor`, returning matched option indices. */
function resolveChoiceIndices(
  optionTexts: readonly string[],
  values: readonly string[],
  question: string,
  multiple: boolean,
): { indices: number[]; missing: number; inferred: boolean } {
  const texts = Array.from(optionTexts);
  const seen = new Set<number>();
  const indices: number[] = [];
  let missing = 0;
  let inferred = false;
  for (const v of values) {
    if (normalizeLabel(v) === "") continue;
    const hit = mapChoiceFor(v, texts, question);
    const i = hit === null ? -1 : texts.indexOf(hit.option);
    if (i >= 0) {
      if (!seen.has(i)) { seen.add(i); indices.push(i); }
      if (hit!.inferred) inferred = true;
      if (!multiple) break;
    } else {
      missing++;
    }
  }
  return { indices, missing, inferred };
}

/**
 * Both single and multiple native selects resolve saved values through `resolveChoiceIndices` (`mapChoiceFor`),
 * then verify readback by exact option `value` and trimmed option text so punctuation-differentiated options
 * ("C++" vs "C") never collide. `partial` flags inferred or partially-matched fills for review.
 */
function setSelect(el: HTMLSelectElement, values: string[], question: string): { ok: boolean; partial: boolean } {
  const options = Array.from(el.options);
  const { indices, missing, inferred } = resolveChoiceIndices(options.map(o => o.text), values, question, el.multiple);
  if (indices.length === 0) return { ok: false, partial: false };
  if (!el.multiple) {
    const o = options[indices[0]!]!;
    // Captured before the events: a handler can rewrite the option's text and still leave its value.
    const text = o.text.trim();
    const value = o.value;
    try {
      el.value = value;
      fire(el, "input"); fire(el, "change");
    } catch {
      return { ok: false, partial: false };
    }
    const kept = el.value === value && selectedText(el).trim() === text;
    return { ok: kept, partial: inferred };
  }
  const chosen = new Set(indices);
  const expected = indices.map(i => ({ i, value: options[i]!.value, text: options[i]!.text.trim() }));
  try {
    options.forEach((o, i) => { o.selected = chosen.has(i); });
    fire(el, "input"); fire(el, "change");
  } catch {
    return { ok: false, partial: false };
  }
  const shownAll = expected.every(({ i, value, text }) => {
    const o = options[i];
    return o !== undefined && o.selected && o.value === value && o.text.trim() === text;
  });
  return { ok: shownAll, partial: missing > 0 || inferred };
}

/**
 * Bound on an option's text when a fill chooses among and reads back options (combobox options, native radio and checkbox
 * labels). Larger than the scan's MAX_LABEL: options whose labels share a 300-character prefix (long consent statements)
 * must stay told apart, as the uncut text read before the shared reader (optiontext.ts) did. Page text is untrusted, so it
 * is still bounded.
 */
const FILL_OPTION_MAX = 4096;
const fillOptionText = (el: Element): string => comboOptionTextUpTo(el, FILL_OPTION_MAX);
const fillGroupLabel = (el: HTMLInputElement): string => optionLabelUpTo(el, FILL_OPTION_MAX);

/**
 * Click radio/checkbox members to reach the wanted state; a click is how sites listen.
 * Success is the checked state afterwards. A click that does not stick, or an empty wanted
 * value, is not a fill.
 */
function setGroup(els: HTMLInputElement[], values: string[], single: boolean, question: string): { ok: boolean; partial: boolean } {
  if (values.every(v => normalizeLabel(v) === "")) return { ok: false, partial: false };
  if (single) {
    const box = els[0];
    if (!box) return { ok: false, partial: false };
    const want = values[0] === "yes";
    if (box.checked !== want) byFill(() => box.click());
    return { ok: box.checked === want, partial: false };
  }
  // Read at fill time with the scan's own reader (optionLabel's rules) at the fill's bound: the scan's copy can be stale when
  // the page re-rendered the group, and its 300-character cut can make two options that share a long prefix read the same.
  const labels = els.map(fillGroupLabel);
  const multiple = els.some(el => el.type !== "radio");
  const { indices, missing, inferred } = resolveChoiceIndices(labels, values, question, multiple);
  if (indices.length === 0) return { ok: false, partial: false };
  const want = new Set(indices);
  const before = els.map((el, i) => (want.has(i) ? fillGroupLabel(el) : ""));
  for (let i = 0; i < els.length; i++) {
    const el = els[i]!;
    const on = want.has(i);
    if (el.type === "radio") { if (on && !el.checked) byFill(() => el.click()); }
    else if (el.checked !== on) byFill(() => el.click());
  }
  for (let i = 0; i < els.length; i++) {
    const el = els[i]!;
    const on = want.has(i);
    if (el.checked !== on || (on && fillGroupLabel(el) !== before[i])) return { ok: false, partial: false };
  }
  return { ok: true, partial: (multiple && missing > 0) || inferred };
}

// --- ARIA drivers ---------------------------------------------------------------------

const visibleOptions = (s: ParentNode): HTMLElement[] =>
  composedQueryAll<HTMLElement>(s, "[role=option]").filter(o => o.getClientRects().length > 0);

/**
 * The options the widget is showing. A widget that names its list
 * (aria-controls/aria-owns, or is itself the listbox) shows exactly that list:
 * options of any other widget on the page are never its options. One that does
 * not name a list (a popup appended to the page when it opens) shows the options
 * that were not already on screen before it was opened (`before`).
 */
function shown(trigger: HTMLElement, before: ReadonlySet<HTMLElement>, strangers?: Map<HTMLElement, number>, trust?: (opts: HTMLElement[]) => boolean): HTMLElement[] {
  const lb = trigger.getAttribute("role") === "listbox" ? trigger : ownedListbox(trigger);
  if (lb) return visibleOptions(lb);
  // A trigger that names no list and says it is collapsed (aria-expanded="false") owns no option that appears now: it is
  // another widget's list rendering late. Remembered with when it was first seen, so that when this one does open, those are
  // still not its own; but an option first seen within STRANGER_GRACE_MS of the flip to "true" was rendered a mutation
  // batch before the attribute changed, which is this widget's own. `trust` (asked on every read, never remembered) takes them
  // all, for a widget that never keeps aria-expanded current: see watchList.
  const expanded = comboExpanded(trigger);
  const now = Date.now();
  if (expanded === "true" && strangers) for (const [o, at] of strangers) if (now - at <= STRANGER_GRACE_MS) strangers.delete(o);
  const ownRoot = trigger.getRootNode() as ParentNode;
  const scopes = ownRoot === trigger.ownerDocument ? [ownRoot] : [ownRoot, trigger.ownerDocument];
  for (const s of scopes) {
    const all = visibleOptions(s).filter(o => !before.has(o));
    const trusting = all.length > 0 && trust?.(all) === true;
    const opts = trusting ? all : all.filter(o => !strangers?.has(o));
    if (opts.length) {
      if (expanded !== "false" || trusting) return opts;
      if (strangers) for (const o of opts) if (!strangers.has(o)) strangers.set(o, now);
      return [];
    }
  }
  return [];
}

/** Whether a list that appeared beside `trigger` belongs to some other widget: one that says it is open, or one that names it. */
function foreignList(trigger: HTMLElement, opts: readonly HTMLElement[]): boolean {
  const doc = trigger.ownerDocument;
  const wrap = comboWrapperOf(trigger);
  for (const el of composedQueryAll<HTMLElement>(doc, '[aria-expanded="true"][role=combobox], [aria-expanded="true"][aria-haspopup]')) if (el !== trigger && el !== wrap) return true;
  const ids = new Set<string>();
  for (const o of opts) {
    let n: HTMLElement | null = composedParent(o);
    for (let d = 0; n && d < 12; d++, n = composedParent(n)) {
      if (n.getAttribute("role") !== "listbox") continue;
      const id = n.getAttribute("id");
      if (id) ids.add(id);
      break;
    }
  }
  if (ids.size === 0) return false;
  for (const el of composedQueryAll<HTMLElement>(doc, "[aria-controls],[aria-owns]")) {
    if (el === trigger || el === wrap) continue;
    for (const a of ["aria-controls", "aria-owns"]) for (const id of (el.getAttribute(a) ?? "").split(/\s+/)) if (id && ids.has(id)) return true;
  }
  return false;
}

/**
 * What a widget is showing, read as shown() reads it, with the options it must not take as its own tracked. `allowTrust` is
 * called when the open sequence ended with only options another widget could own while this one still says "false" (a widget
 * that never updates its state): from then on they are taken, but only on a read where no other combobox says it is open and
 * no other trigger names the list they sit in. Checked every read, so a later foreign list is never adopted.
 */
function watchList(trigger: HTMLElement) {
  const before = new Set<HTMLElement>(visibleOptions(trigger.ownerDocument));
  const ownRoot = trigger.getRootNode() as ParentNode;
  if (ownRoot && ownRoot !== trigger.ownerDocument) for (const o of visibleOptions(ownRoot)) before.add(o);
  const strangers = new Map<HTMLElement, number>();
  let allowed = false;
  return {
    strangers,
    showing: (): HTMLElement[] => shown(trigger, before, strangers, opts => allowed && !foreignList(trigger, opts)),
    allowTrust: (): void => { allowed = true; },
  };
}

/** An option first seen this recently before its trigger reports aria-expanded="true" was rendered with that open, not by another widget. */
const STRANGER_GRACE_MS = 150;

/** The longest a typed search is given to list an option, and how long its list must stand unchanged before a resemblance is taken. */
export const TYPED_SETTLE_MS = 2500;
export const TYPED_STABLE_MS = 300;

/** What a drive may know beyond its pick: how sure the last pick was, the fill's typed-wait budget, and the kind of field. */
interface DriveCtl {
  /** Whether the last pick was the option's own text (exact or normalized), not a resemblance: taken at once, where a resemblance waits for a settled list. */
  exact?: () => boolean;
  /** The fill's drive-time budget (Typing.budget), its deadline (until) and the rounds clock's exclusion: the typed wait draws from them. */
  budget?: PromptBudget;
  excluding?: Typing["excluding"];
  /** A city search is never cleared and re-listed: its list is the site's own answer to what was typed. */
  city?: boolean;
}

/** What a drive saw, for its caller: the report names it, never the page's text. */
interface DriveSeen { emptyList?: boolean; typed?: boolean; why?: Detail; options?: number; /** A wait was skipped or cut short by the combobox budget or the deadline. */ stopped?: boolean }

/**
 * Open a combobox/listbox/button dropdown, click the option `pick` chooses
 * from the option texts, and check the widget shows it. A typeahead input is
 * typed into only when `typeahead` is true (the user opted in: typing can make
 * the site run its own autocomplete request) and the open list has no
 * acceptable option; then it is typed into once and its list is waited for (a remote search lists after a delay):
 * an option that is the saved text is taken as soon as it shows, one that only resembles it once the list has
 * stood unchanged for TYPED_STABLE_MS, and the wait ends at TYPED_SETTLE_MS, the fill's budget or its deadline.
 * If the typed text found nothing, and the list it started from was complete, the text is cleared so the
 * meaning picker (`late`) sees the whole list. If nothing helped, the field gets back the text it held before the typing. Returns false, leaving the field as it was, when any step does not
 * happen (`seen.why` says which); "check" when the choice was made but the widget cannot show which
 * (fill it for review); "ok" when it shows the chosen option.
 */
async function driveCombo(trigger: HTMLElement, pick: (options: string[]) => string | null, typed: string, typeahead = false, seen: DriveSeen = {},
  late?: (options: string[]) => Promise<string | null>, ctl?: DriveCtl): Promise<false | "ok" | "check"> {
  if (isPromptInput(trigger)) return false; // a Workday prompt is driven by drivePrompt alone
  const isInput = trigger.localName === "input";
  // Watch the page and, for a widget inside a shadow root, that root too: its list
  // usually renders there, where a document observer hears nothing.
  const root = widgetRoots(trigger);
  const { strangers, showing, allowTrust } = watchList(trigger);
  // Every wait past the first open draws from the Fill's budget and deadline (Typing.budget), as the typed wait does: none starts
  // when they are spent, and the rounds' clock leaves the time out (excluding).
  const b = ctl?.budget;
  // The comboboxes' own share (COMBO_FILL_CAP_MS), so a fill full of searches cannot use up the Workday prompts' time. A wait that is
  // skipped or ended short by that share or the deadline is a cut: the Fill says it was stopped short and the row is search_slow.
  const roomFor = (cap: number): number => Math.min(cap, b ? COMBO_FILL_CAP_MS - (b.comboSpent ?? 0) : Infinity, (b?.until ?? Infinity) - Date.now());
  const stop = (): void => { seen.stopped = true; if (b) b.cut = true; };
  const timed = async (cap: number, cond: () => boolean): Promise<boolean> => {
    const start = Date.now();
    const room = roomFor(cap);
    if (room <= 0) { stop(); return false; }
    const wait = waitFor(cond, room, root);
    let got = false;
    try { got = await (ctl?.excluding ? ctl.excluding(wait) : wait); } finally { if (b) b.comboSpent = (b.comboSpent ?? 0) + Math.max(0, Date.now() - start); }
    if (!got && room < cap) stop();
    return got;
  };
  const choose = (): HTMLElement | null => {
    const opts = showing();
    seen.options = Math.max(seen.options ?? 0, opts.length);
    const texts = opts.map(fillOptionText);
    const p = pick(texts);
    return p === null ? null : opts[texts.indexOf(p)] ?? null;
  };
  let typedHere = false;
  // The text the input held before this drive first typed into it, and the last text the drive wrote: a search that finds nothing
  // puts the earlier text back (a calling code or date part already shown is never left blank), unless the input no longer holds
  // what the drive wrote (the person typed meanwhile: theirs stays).
  let before: string | null = null;
  let wrote = "";
  const typeText = (t: string): void => {
    const input = trigger as HTMLInputElement;
    if (before === null) before = input.value;
    setText(input, t);
    wrote = input.value;
  };
  const giveUp = (why: Detail): false => {
    seen.why = why;
    const input = trigger as HTMLInputElement;
    if (before !== null && input.value === wrote && input.value !== before) setText(input, before);
    if (showing().length > 0) key(trigger, "Escape");
    return false;
  };
  if (showing().length === 0 && trigger.getAttribute("role") !== "listbox") {
    trigger.focus();
    realClick(trigger);
    if (!(await waitFor(() => showing().length > 0, 500, root))) {
      key(trigger, "ArrowDown");
      await waitFor(() => showing().length > 0, 300, root);
    }
    // Only options another widget could own, and this one still saying "false": take them (a widget that never updates its state).
    if (showing().length === 0 && strangers.size > 0) allowTrust();
    // One more open, for a widget that ignored the first (it was not ready for a click) and says so: it still reports itself
    // closed and nothing at all has appeared since. Within the budget; a list that is showing is never clicked again.
    if (showing().length === 0 && strangers.size === 0 && comboExpanded(trigger) === "false") {
      if (roomFor(1) <= 0) stop();
      else {
        trigger.focus();
        realClick(trigger);
        if (!(await timed(500, () => showing().length > 0)) && roomFor(1) > 0) {
          key(trigger, "ArrowDown");
          await timed(300, () => showing().length > 0);
        }
      }
    }
  }
  let target = choose();
  let complete = false;
  if (!target && isInput && typed && typeahead) {
    // The list as it stands now is the list to restore if the typed text finds nothing: complete only when none of it is cut short.
    const listed = showing();
    complete = listed.length > 0 && completeOptionTexts(listed).length > 0;
    if (roomFor(TYPED_SETTLE_MS) <= 0) {
      stop();
    } else {
      typeText(typed);
      typedHere = true;
      seen.typed = true;
      let stableKey = "";
      let stableSince = 0;
      const found = (): boolean => {
        const t = choose();
        if (t === null) { stableKey = ""; return false; }
        target = t;
        if (!ctl?.exact || ctl.exact()) return true;
        const k = showing().map(fillOptionText).join("\u0001");
        if (k !== stableKey) { stableKey = k; stableSince = Date.now(); }
        return Date.now() - stableSince >= TYPED_STABLE_MS;
      };
      if (!(await timed(TYPED_SETTLE_MS, found))) target = null;
    }
    // The typed text left no option that maps, the list it started from was complete, it shows fewer options now and a picker is to
    // read them: a short value can be a substring of wrong options, so the text is cleared and the picker reads the whole list.
    // A list that shows nothing once cleared (it lists only for typed text) gets the text back, and is read as the site's
    // search filtered it. All within the budget; a clear it cannot afford is a cut.
    if (!target && typedHere && complete && late && !ctl?.city) {
      if (roomFor(1) <= 0) stop();
      else {
        // Cleared, then waited for (within the budget) until the option set is no longer the filtered one it was.
        const filtered = showing().map(fillOptionText).join("\u0001");
        typeText("");
        typedHere = false;
        await timed(600, () => showing().map(fillOptionText).join("\u0001") !== filtered);
        if (showing().length === 0 && roomFor(1) > 0) {
          typeText(typed);
          typedHere = true;
          await timed(600, () => showing().length > 0);
        }
      }
    }
  }
  // No option maps by its words, shown or typed for (the site's own search goes first: it can list the exact option): `late`
  // (an embedding, similar.ts) may name one of what is showing now while the list stays open. It names one of the texts it
  // was shown, which is looked up again in the list as it is now.
  if (!target && late && showing().length > 0) {
    let p: string | null = null;
    try { p = await late(showing().map(fillOptionText)); } catch { p = null; }
    if (p !== null) {
      target = showing().find(o => fillOptionText(o) === p) ?? null;
      // The named option left the list while it was being read: choose nothing else in its name (no typing either).
      if (!target) return giveUp("no_option_matched");
    }
  }
  if (!target) {
    // An open search box that lists nothing until something is typed (a city search): say so, for the hint below.
    if (isInput && !typeahead) seen.emptyList = showing().length === 0;
    return giveUp(seen.stopped ? "search_slow" : (seen.options ?? 0) > 0 ? "no_option_matched" : "list_empty");
  }
  const chosenText = fillOptionText(target);
  const want = exactLabel(chosenText);
  const wantDigits = codeDigits(chosenText);
  const icon = iconSignature(target);
  const hadOptions = showing().length > 0;
  realClick(target);
  let verdict: "ok" | "check" | null = null;
  // What the widget shows must be the chosen option. A longer or shorter label that merely
  // overlaps it is a different option. A box that shows only a dialling code ("+9", "(+9)") can
  // stand for the option only when those digits are the option's own, read before the click.
  // The flag beside it must then be the chosen option's flag; with no flag the fill is a review.
  // A different code, or a code on an option that has none, is not that option.
  const matchValues = (vals: string[]): "ok" | "check" | null => {
    for (const v of vals) {
      if (normalizeLabel(v) === "") continue;
      if (exactLabel(v) === want) return "ok";
      if (!dialCodeOnly(v) || wantDigits === "" || codeDigits(v) !== wantDigits) continue;
      const shownIcon = widgetValueIcon(trigger);
      if (icon && shownIcon) return icon === shownIcon ? "ok" : null;
      return "check";
    }
    return null;
  };
  const judge = (): "ok" | "check" | null => {
    const committed = matchValues(committedWidgetValue(trigger));
    if (committed !== null) return committed;
    // When we typed into an input trigger, raw trigger.value is never accepted while the listbox
    // stays open or when the widget has a dedicated single/multi display container.
    if (typedHere && isInput) {
      if (hasValueDisplay(trigger) || isMultiWidget(trigger)) return null;
      if (hadOptions && showing().length > 0) return null;
    }
    return matchValues(readWidgetValue(trigger));
  };
  // A widget that already shows the chosen option needs no wait for a verdict.
  verdict = judge();
  if (verdict === null && (!(await waitFor(() => (verdict = judge()) !== null, 600, root)) || verdict === null)) return giveUp("kept_not");
  if (showing().length > 0 && trigger.getAttribute("role") !== "listbox") key(trigger, "Escape");
  return verdict;
}

/** The first saved value that maps onto the options shown. `inferred` says whether the last pick only read alike (mapChoiceFor). */
/** At most this many option texts are read from one opened dropdown. */
const MAX_PEEKED_OPTIONS = 200;

/**
 * The texts of the options an open list shows, when that is the whole list; empty when it is cut short or shows nothing. A
 * list cut short is not the list: past the cap, or a virtualized one that shows a window of a longer set (aria-setsize).
 * Sent as complete, it would make a real option look like one the form lacks; unknown is honest. aria-setsize="-1" says the
 * size is not known: the list may well go on.
 */
function completeOptionTexts(els: HTMLElement[]): string[] {
  const all = [...new Set(els.map(comboOptionText).filter(t => t !== ""))];
  const sizes = els.map(e => Number(e.getAttribute("aria-setsize")) || 0);
  const declared = Math.max(0, ...sizes);
  return all.length > MAX_PEEKED_OPTIONS || declared > all.length || sizes.some(s => s < 0) ? [] : all;
}

/**
 * The options a closed dropdown lists once it is opened, read and closed again with nothing chosen: opened by a click
 * only (an arrow key can change the value of some selects), closed with Escape. Empty when it lists nothing (a search
 * box, or one that did not open), so the caller keeps treating its options as unknown.
 */
export async function peekOptions(trigger: HTMLElement): Promise<string[]> {
  const root = widgetRoots(trigger);
  const { strangers, showing, allowTrust } = watchList(trigger);
  const wasOpen = showing().length > 0;
  if (!wasOpen) {
    trigger.focus();
    realClick(trigger);
    // A widget that stays "closed" while its own list shows is read as it always was (watchList's trust, never over a foreign list).
    if (!(await waitFor(() => showing().length > 0, 600, root)) && strangers.size > 0) allowTrust();
  }
  const texts = completeOptionTexts(showing());
  if (!wasOpen && showing().length > 0) key(trigger, "Escape");
  if (!wasOpen) trigger.blur();
  return texts;
}

/** Review opens at most this many lazily loaded dropdowns, within this long in all. */
export const MAX_PEEKS = 40;
export const PEEK_BUDGET_MS = 6_000;

/**
 * The choices of each single dropdown whose options were not on the page (a combobox that loads them when opened),
 * read by opening it (peekOptions). Bounded by MAX_PEEKS and PEEK_BUDGET_MS; a field it could not read keeps its
 * options unknown. `peek` and `now` are the page and the clock, given by tests.
 */
export async function peekLazyOptions(
  refs: readonly FieldRef[],
  peek: (el: HTMLElement) => Promise<string[]> = peekOptions,
  now: () => number = Date.now,
): Promise<Map<FieldRef, string[]>> {
  const out = new Map<FieldRef, string[]>();
  const end = now() + PEEK_BUDGET_MS;
  let n = 0;
  for (const ref of refs) {
    if (n >= MAX_PEEKS || now() > end) break;
    const el = ref.els[0];
    // A Workday prompt lists nothing until searched, and a click on its box cannot be closed again with Escape.
    if (ref.widget !== "combobox" || ref.info.options.length > 0 || ref.els.length !== 1 || !el?.isConnected || isPromptInput(el)) continue;
    n++;
    try {
      const opts = await peek(el);
      if (opts.length > 0) out.set(ref, opts);
    } catch { /* unread: its options stay unknown */ }
  }
  return out;
}

function pickFrom(values: string[], question: string): { pick: (options: string[]) => string | null; inferred: () => boolean; exact: () => boolean } {
  let inferred = false;
  return {
    pick: options => {
      for (const v of values) {
        const r = mapChoiceFor(v, options, question);
        if (r !== null) { inferred = r.inferred; return r.option; }
      }
      return null;
    },
    inferred: () => inferred,
    exact: () => !inferred,
  };
}

/**
 * Choose every saved value in a multi-select widget by clicking its existing
 * options, one at a time, each through mapChoice, and require the widget to
 * show the chip or selection afterwards (driveCombo checks that per value).
 * It only adds: values already shown are kept, nothing is removed. A value with
 * no option is skipped and the fill is flagged for review; none chosen at all
 * is "manual".
 */
async function fillMulti(el: HTMLElement, values: string[], typeahead: boolean, question: string, typing: Typing): Promise<Result> {
  let check = false;
  const seen: DriveSeen = {};
  const attempted: string[] = [];
  for (const v of values) {
    const current = readWidgetValue(el);
    const already = matchPresent(current, v, question);
    if (already !== null) { attempted.push(v); check ||= already.inferred; continue; }
    const have = new Set(current.map(exactLabel));
    const p = pickFrom([v], question);
    const ok = await driveCombo(el, opts => p.pick(opts.filter(o => !have.has(exactLabel(o)))), v, typeahead, seen, undefined, { exact: p.exact, budget: typing.budget, excluding: typing.excluding, city: typing.cityField });
    if (ok !== false) { attempted.push(v); check ||= ok === "check" || p.inferred(); }
  }
  // Verify that selections actually persisted in the widget rather than counting overwritten trigger.value strings.
  const committed = committedWidgetValue(el);
  let chosen = 0;
  if (committed.length > 0) {
    for (const v of values) {
      if (matchPresent(committed, v, question) !== null) chosen++;
    }
  } else if (attempted.length > 0) {
    const shown = readWidgetValue(el);
    const kept = attempted.filter(v => matchPresent(shown, v, question) !== null);
    // If any previously picked value vanished without committed chips, the widget only overwrote input text.
    if (kept.length === attempted.length && kept.length > 0) {
      chosen = kept.length;
    } else {
      if (el.localName === "input") setText(el as HTMLInputElement, "");
      seen.why = "kept_not";
    }
  }
  const retryable = seen.why === "list_empty" || seen.why === "no_option_matched" || seen.why === undefined;
  return chosen === 0
    ? { ok: false, reason: "manual", code: seen.why ?? "no_option_matched", ...(retryable ? { retryable: true } : {}), ...(seen.options !== undefined ? { options: seen.options } : {}) }
    : { ok: true, review: chosen < values.length || check, ...(seen.options !== undefined ? { options: seen.options } : {}) };
}

// --- Workday prompts -----------------------------------------------------------------------------
// A search-and-pick field (workdayprompt.ts): typed into, searched with Enter, one leaf option clicked, and counted
// filled only when this field's own chip list then shows the pick. The list is virtualised, so choosing from what
// is on screen without searching is not possible: these prompts are typed by default, whatever the Vani popup's
// "type into search-as-you-type fields" says (extension/README.md, "Workday prompts"). Everything else leaves the
// field as it was and is "manual".

/**
 * The most prompt drive time one whole fill (every round, every prompt) may spend. A tab-wide Fill must answer within
 * frames.ts FRAME_REPLY_MS (20 s): 12 s of prompts plus one close wait past the cap (the cleanup of the last drive) leaves the
 * rounds' own budget (rounds.ts ROUNDS_BUDGET_MS, which leaves prompt time out) under that limit. The whole Fill is also held
 * to one deadline, FILL_SOFT_MS below.
 */
export const PROMPT_FILL_CAP_MS = 12_000;
/**
 * One Fill's wall-clock deadline, started when performFill starts, which every slow phase draws from: the entries phase
 * (its scans included), the Workday prompts, the rounds and the sweep. No new step of those starts past FILL_SOFT_MS; the
 * sweep of untouched entries starts no Delete past FILL_HARD_MS. Each phase can still overshoot by one wait (a prompt's close
 * wait, an entry's delete wait), so a tab-wide Fill replies by FILL_HARD_MS plus that, inside frames.ts FRAME_REPLY_MS
 * (20 s) with room left (test/workdayentries.test.ts derives it from these constants). The native waits made for the fields (the
 * resume and cover letter fetches, the contacts' get and choose) end by FILL_HARD_MS and no call starts past it (nativewait.ts), so they
 * add nothing to that overshoot. Not covered: the opening read of the bank and the meaning wait, which have their own limits.
 */
export const FILL_SOFT_MS = 12_000;
export const FILL_HARD_MS = 15_000;
export interface FillDeadline { soft: number; hard: number }
export const newFillDeadline = (now = Date.now()): FillDeadline => ({ soft: now + FILL_SOFT_MS, hard: now + FILL_HARD_MS });
/** How long each step is waited for, in ms (field: one field's whole drive; total: one fill's). An object so a test can shorten them. */
export const PROMPT_TIMING = { results: 3000, chip: 2000, close: 1000, field: 10_000, total: PROMPT_FILL_CAP_MS };
/** The longest saved value typed into a prompt, and how many values one field is given. */
const MAX_PROMPT_VALUE = 120;
const MAX_PROMPT_VALUES = 20;

/** The prompt drive time a fill has used; one per fill (content.ts), shared by its rounds. */
export interface PromptBudget {
  spent: number;
  /** Epoch ms of the fill's deadline (FILL_SOFT_MS): no prompt step starts past it. */
  until?: number;
  /** Set when a prompt or a combobox search was left undone because that deadline came or a budget was spent: the Fill says to press it again. */
  cut?: boolean;
  /** The combobox drive time this fill has used (typed searches, re-opens, clears): its own COMBO_FILL_CAP_MS, so the prompts' `spent` is never eaten by it. */
  comboSpent?: number;
}
/** The most combobox wait time one whole fill may spend past each field's first open; the same deadline (until) also ends it. */
export const COMBO_FILL_CAP_MS = 6_000;
export const newPromptBudget = (until?: number): PromptBudget => (until === undefined ? { spent: 0 } : { spent: 0, until });

/** Why a prompt was left as it was: fixed texts, never the page's own. */
const PROMPT_WHY = {
  idle: "the page did not open the choices",
  empty: "the search found no choices",
  categories: "the search found only categories, which Vani does not open",
  nomatch: "none of the choices read like the saved answer",
  taken: "that choice is already selected, and choosing it again would remove it",
  unseen: "the page did not show the choice as chosen",
  stuck: "the open choices would not close",
  value: "the saved answer is too long to search for",
  slow: "the page was too slow to take every saved value",
  gone: "the field left the page",
  open: "the choices stayed open after the pick: click elsewhere on the page to close them",
} as const;

/**
 * What the fill report calls each reason above (fillreportwire DETAILS), or null when it names none: a choice already taken, a
 * pick the page did not show as chosen, a saved answer too long to search for, and the note that the choices stayed open (a
 * pick that worked) are no failure the report has a word for. idle (the page never opened the choices) is the page being slow.
 * Total over PROMPT_WHY, so a reason added there must say what it is called here.
 */
export const PROMPT_CODE: Record<keyof typeof PROMPT_WHY, Detail | null> = {
  idle: "prompt_slow",
  empty: "no_option_matched",
  categories: "only_categories",
  nomatch: "no_option_matched",
  taken: null,
  unseen: null,
  stuck: "prompt_stuck",
  value: null,
  slow: "prompt_slow",
  gone: "prompt_gone",
  open: null,
};

/** The report name of a PROMPT_WHY text, or undefined. */
function promptCode(why: string): Detail | undefined {
  const key = (Object.keys(PROMPT_WHY) as Array<keyof typeof PROMPT_WHY>).find(k => PROMPT_WHY[k] === why);
  return key === undefined ? undefined : PROMPT_CODE[key] ?? undefined;
}

type PromptKind = "failed" | "has_value" | "present";
/** stop: the page is not answering (no popup, or one that will not close), so the next value would wait just as long. kind: why nothing was added. */
type PromptTry =
  | { ok: true; review: boolean; added: PromptAdded[]; open: boolean }
  | { ok: false; detail: string; stop: boolean; kind: PromptKind; open: boolean };

/** A chip Fill confirmed adding: its element and its label as read. Undo deletes these and no other. */
interface PromptAdded { chip: HTMLElement; label: string }
/** The chips Fill added to a field since restoreFor made its undo closure: the closure and the drive share the array. */
const promptRecords = new WeakMap<Element, PromptAdded[]>();

/** What one drive is given: the field's mode and chips as scanned, and the moment its own budget ends. */
interface PromptDrive { multi: boolean; overwrite: boolean; seen: string[]; end: number }

const chipLabelsOf = (box: Element): string[] => promptChips(box).map(chipLabel).filter(l => l !== "");

/** The chips a field held at one moment: how many of each label, and the elements. */
interface ChipSnap { counts: Map<string, number>; els: Set<HTMLElement> }
function chipSnap(box: Element): ChipSnap {
  const counts = new Map<string, number>();
  for (const l of chipLabelsOf(box)) counts.set(exactLabel(l), (counts.get(exactLabel(l)) ?? 0) + 1);
  return { counts, els: new Set(promptChips(box)) };
}

/** The chips the field holds now beyond the snapshot, newest last: by label count (a page may re-render every chip), preferring elements not in it. */
function chipsSince(box: Element, snap: ChipSnap): PromptAdded[] {
  const byLabel = new Map<string, HTMLElement[]>();
  for (const c of promptChips(box)) {
    const l = chipLabel(c);
    if (l === "") continue;
    byLabel.set(exactLabel(l), [...(byLabel.get(exactLabel(l)) ?? []), c]);
  }
  const out: PromptAdded[] = [];
  for (const [k, cs] of byLabel) {
    const extra = cs.length - (snap.counts.get(k) ?? 0);
    if (extra <= 0) continue;
    const ordered = [...cs.filter(c => snap.els.has(c)), ...cs.filter(c => !snap.els.has(c))];
    for (const c of ordered.slice(-extra)) out.push({ chip: c, label: chipLabel(c) });
  }
  return out;
}

/**
 * Whether `value` is already represented among `labels`: exact punctuation-preserving match first,
 * else `mapChoiceFor` unless the match is only a normalized punctuation collision ("C" vs "C++").
 */
function matchPresent(labels: string[], value: string, question: string): ChoiceMap | null {
  const want = exactLabel(value);
  if (want === "") return null;
  const exact = labels.find(l => exactLabel(l) === want);
  if (exact !== undefined) return { option: exact, inferred: false };
  const hit = mapChoiceFor(value, labels, question);
  if (hit === null) return null;
  if (normalizeLabel(hit.option) === normalizeLabel(value) && exactLabel(hit.option) !== want) return null;
  return hit;
}

/**
 * Is the saved value among these chips? By its own words, case and spacing only ("C#" is not "C++"); or when the
 * option the matcher would pick for it is one of them (an earlier inferred pick), unless that pick is only a
 * punctuation collision with it.
 */
const chipHolds = (labels: string[], value: string, question: string): boolean => matchPresent(labels, value, question) !== null;

/**
 * Does this field take several values right now? Never when a popup said single; else as the popup said before. With no popup
 * seen yet, as it was scanned, unless the chips have changed since and now read as a single-select's (exactly one): a chip the
 * person added meanwhile is not a reason to add beside it.
 */
function takesSeveral(box: Element, d: PromptDrive, popupMode: "single" | "multi" | null): boolean {
  if (!d.multi || popupMode === "single") return false;
  const known = knownPromptMode(box);
  if (known) return known === "multi";
  const labels = chipLabelsOf(box).map(exactLabel);
  return labels.length !== 1 || sameLabels(labels, d.seen);
}

const sameLabels = (a: string[], b: string[]): boolean => a.length === b.length && [...a].sort().every((l, i) => l === [...b].sort()[i]);

function typeInto(el: HTMLElement, text: string): void {
  const w = winOf(el);
  const input = el as HTMLInputElement;
  input.focus({ preventScroll: true });
  assign(input, text);
  const Ctor = (w as { InputEvent?: typeof InputEvent }).InputEvent ?? w.Event;
  el.dispatchEvent(new Ctor("input", { bubbles: true, inputType: "insertText", data: text } as InputEventInit));
}

function pressEnter(el: HTMLElement): void {
  const w = winOf(el);
  for (const type of ["keydown", "keypress", "keyup"]) {
    el.dispatchEvent(new w.KeyboardEvent(type, { key: "Enter", code: "Enter", keyCode: 13, which: 13, bubbles: true, cancelable: true, composed: true }));
  }
}

/** What a click to close a popup must not land on: a control or a link would act. */
const CLICKABLE = "a, button, label, input, select, textarea, [role=button], [role=link], [role=combobox], [role=textbox], [contenteditable]";

/**
 * Where to click to close this prompt's popup (it closes on a click outside it; Escape does not): the page's job
 * heading, else the first visible h1 to h3, when it is outside the popup and every prompt and holds or sits in no
 * control or link; else the body.
 */
function closeTarget(box: HTMLElement): HTMLElement {
  const doc = box.ownerDocument;
  const popup = promptPopup(box);
  const usable = (h: HTMLElement): boolean =>
    h.getClientRects().length > 0 && !h.contains(box) && !box.contains(h) && !(popup && (popup.contains(h) || h.contains(popup)))
    && h.closest(CLICKABLE) === null && h.closest(PROMPT_BOX) === null && h.querySelector(CLICKABLE) === null;
  const find = (sel: string): HTMLElement | undefined => Array.from(doc.querySelectorAll<HTMLElement>(sel)).slice(0, 50).find(usable);
  return find("[data-automation-id=jobTitleHeading]") ?? find("h1, h2, h3") ?? doc.body;
}

/** Close this prompt's popup with a click outside it, waiting at most ms; true once it is gone. */
async function closePrompt(box: HTMLElement, ms: number): Promise<boolean> {
  if (!promptPopup(box)) return true;
  realClick(closeTarget(box), false);
  return waitFor(() => promptPopup(box) === null, Math.max(0, ms), widgetRoots(box));
}

/** Search text is a query, never an answer: clear what is left in the box and leave it (Workday clears it on blur too). */
function clearSearch(el: HTMLElement): void {
  const input = el as HTMLInputElement;
  if (input.value !== "") {
    assign(input, "");
    fire(el, "input");
  }
  if (activeIn(el) === el) el.blur();
}

/**
 * Search for one value in a prompt and click the option it names, once; the chip list, read again after the cleanup, says what took.
 * `search` is the text typed (the value itself, or one of its family's search words, optionfamilies.ts); the pick is always the value's.
 */
async function addPromptValue(el: HTMLElement, box: HTMLElement, value: string, question: string, d: PromptDrive, search = value): Promise<PromptTry> {
  const roots = widgetRoots(el);
  let mode: "single" | "multi" | null = null;
  const left = (): number => d.end - Date.now();
  const gone = (): boolean => !el.isConnected || !box.isConnected;
  const fail = (detail: string, stop = false, kind: PromptKind = "failed", open = false): PromptTry => ({ ok: false, detail, stop, kind, open });
  if (gone()) return fail(PROMPT_WHY.gone, true);
  if (left() <= 0) return fail(PROMPT_WHY.slow, true);
  // A popup left open by an earlier value shows that search's results: close it first, so only this search's are chosen from.
  if (!(await closePrompt(box, Math.min(PROMPT_TIMING.close, left())))) return fail(PROMPT_WHY.stuck, true, "failed", true);
  // The field as it is now, not as it was scanned: a single-select that holds a chip is never driven (unless Fill was asked to
  // overwrite the very chips it saw), and a value already held is not added again.
  const guard = (also = ""): PromptKind | null => {
    const labels = chipLabelsOf(box);
    if (!takesSeveral(box, d, mode) && labels.length > 0 && (!d.overwrite || !sameLabels(labels.map(exactLabel), d.seen))) return "has_value";
    if (chipHolds(labels, value, question) || (also !== "" && labels.some(l => exactLabel(l) === exactLabel(also)))) return "present";
    return null;
  };
  const before = guard();
  if (before) return fail("", before === "has_value", before);
  const snap = chipSnap(box);
  let why: string = PROMPT_WHY.idle;
  let stop = false;
  let kind: PromptKind = "failed";
  let clicked: string | null = null;
  let inferred = false;
  let open = false;
  try {
    typeInto(el, search);
    pressEnter(el);
    const ready = (): boolean => {
      const popup = promptPopup(box);
      const list = popup?.querySelector("[data-uxi-widget-type=multiselectlist]");
      return popup !== null && list?.getAttribute("data-uxi-multiselectlist-issearch") === "true" && promptOptions(popup).length > 0;
    };
    const wait = Math.min(PROMPT_TIMING.results, left());
    const up = wait > 0 && (await waitFor(() => gone() || ready(), wait, roots));
    if (gone()) { why = PROMPT_WHY.gone; stop = true; }
    else if (!up || !ready()) {
      if (promptPopup(box)) why = PROMPT_WHY.empty; else { why = left() <= 0 ? PROMPT_WHY.slow : PROMPT_WHY.idle; stop = true; }
    } else {
      const popup = promptPopup(box)!;
      mode = notePromptMode(box, popup);
      const options = promptOptions(popup);
      const leaves = options.filter(o => o.isLeaf && o.label !== "");
      const p = pickFrom([value], question);
      const chosen = p.pick(leaves.map(o => o.label));
      if (chosen === null) why = options.some(o => o.isLeaf) ? PROMPT_WHY.nomatch : PROMPT_WHY.categories;
      else {
        const target = leaves.find(o => o.label === chosen)!;
        const g = guard(target.label);
        if (g) { kind = g; stop = g === "has_value"; }
        // Clicking a checked option of a multi-select removes it: only an option that positively reads not selected is clicked.
        else if (target.selected || !target.leaf) why = PROMPT_WHY.taken;
        else {
          realClick(target.leaf, false); // nothing is awaited between the last read of the field and this click
          clicked = target.label;
          inferred = p.inferred();
          const want = exactLabel(target.label);
          const had = snap.counts.get(want) ?? 0;
          await waitFor(() => gone() || chipLabelsOf(box).filter(l => exactLabel(l) === want).length > had, Math.min(PROMPT_TIMING.chip, Math.max(0, left())), roots);
          why = PROMPT_WHY.unseen;
        }
      }
    }
  } finally {
    // Cleanup never decides the outcome: the chip list does, read again below.
    // The text goes first: clearing it can make the page refresh the list, which the click outside then closes.
    if (!gone()) {
      try { clearSearch(el); } catch { /* the text is left for the page's blur */ }
      try { open = !(await closePrompt(box, PROMPT_TIMING.close)); } catch { /* the popup is left for the page */ }
      try { clearSearch(el); } catch { /* as above */ }
    }
  }
  if (kind !== "failed") return fail("", stop, kind, open); // the field already had it, or someone else filled it: nothing here is Fill's
  if (gone()) return fail(PROMPT_WHY.gone, true);
  // Every way out reads the chips again against the ones before this value: a pick that took (a sole match Enter chose, a chip
  // that reads differently from its option, one that came late) is Fill's, recorded for undo, and never green unless it is the value.
  const added = chipsSince(box, snap);
  if (added.length === 0) return fail(why, stop, "failed", open);
  const mine = clicked !== null ? added.filter(a => exactLabel(a.label) === exactLabel(clicked!)) : [];
  const own = mine.length > 0 ? mine.slice(0, 1) : added;
  const sure = own.some(a => exactLabel(a.label) === exactLabel(value))
    || (clicked !== null && mine.length > 0 && !inferred && !(normalizeLabel(clicked) === normalizeLabel(value) && exactLabel(clicked) !== exactLabel(value)));
  return { ok: true, review: !sure, added: own, open };
}

/** Put focus back on what had it, unless the person has moved it since (this field's own focus is let go). */
function giveBackFocus(el: HTMLElement, prev: Element | null): void {
  try {
    const doc = el.ownerDocument;
    if (!prev || prev === el || prev === doc.body || !prev.isConnected || typeof (prev as HTMLElement).focus !== "function") return;
    let cur = activeIn(el);
    if (cur === el) { el.blur(); cur = activeIn(el); }
    if (cur !== null && cur !== doc.body) return;
    (prev as HTMLElement).focus({ preventScroll: true });
  } catch { /* focus is the page's */ }
}

interface PromptRun { multi: boolean; overwrite: boolean; seen: string[]; budget: PromptBudget; record: PromptAdded[] }

async function drivePrompt(el: HTMLElement, values: string[], question: string, run: PromptRun): Promise<Result> {
  const box = promptBox(el);
  const wanted = [...new Set(values.map(v => v.trim()).filter(v => v !== ""))].slice(0, MAX_PROMPT_VALUES);
  if (!box) return { ok: false, reason: "manual", code: PROMPT_CODE.gone! }; // no prompt left to drive: the page replaced it
  if (!box.getAttribute("id")) return { ok: false, reason: "manual" }; // a prompt with nothing to tie its popup to: there, but not drivable, and no report name for that
  if (wanted.length === 0) return { ok: false, reason: "manual" };
  // One budget for this field and one for the whole fill: no step is started past either.
  const start = Date.now();
  const byDeadline = (run.budget.until ?? Infinity) - start;
  const room = Math.min(PROMPT_TIMING.total - run.budget.spent, byDeadline);
  const cutBy = (): void => { if (byDeadline <= Math.min(PROMPT_TIMING.field, PROMPT_TIMING.total - run.budget.spent)) run.budget.cut = true; };
  if (room <= 0) { cutBy(); return { ok: false, reason: "manual", detail: PROMPT_WHY.slow, code: PROMPT_CODE.slow! }; }
  const d: PromptDrive = { multi: run.multi, overwrite: run.overwrite, seen: run.seen, end: start + Math.min(PROMPT_TIMING.field, room) };
  const prev = activeIn(el);
  let added = 0, present = 0, missed = 0;
  let stoppedHas = false, review = false, open = false;
  let why = "";
  try {
    for (const v of wanted) {
      if (!el.isConnected) { missed++; why ||= PROMPT_WHY.gone; break; }
      if (!takesSeveral(box, d, null) && added + present > 0) break; // a single-select holds one value
      if (Date.now() >= d.end) { missed++; why ||= PROMPT_WHY.slow; cutBy(); break; }
      if (chipHolds(chipLabelsOf(box), v, question)) { present++; continue; }
      if (v.length > MAX_PROMPT_VALUE) { missed++; why ||= PROMPT_WHY.value; continue; }
      let r = await addPromptValue(el, box, v, question, d);
      // The site's own search found nothing that reads like the saved wording ("ECE" on a list that says "Electrical Engineering"):
      // search again with the words its family is listed under, within the same field budget, at most twice.
      for (const word of r.ok || r.stop || r.kind !== "failed" || (r.detail !== PROMPT_WHY.nomatch && r.detail !== PROMPT_WHY.empty) ? [] : searchWordsFor(v)) {
        if (Date.now() >= d.end) break;
        open ||= r.open;
        r = await addPromptValue(el, box, v, question, d, word);
        if (r.ok || r.stop || r.kind !== "failed") break;
      }
      open ||= r.open;
      if (r.ok) { added++; review ||= r.review; run.record.push(...r.added); }
      else if (r.kind === "has_value") { stoppedHas = true; break; }
      else if (r.kind === "present") present++;
      else { missed++; why ||= r.detail; if (r.stop) break; }
    }
  } finally {
    run.budget.spent += Math.max(0, Date.now() - start);
    giveBackFocus(el, prev);
  }
  if (added === 0) {
    if ((present > 0 || stoppedHas) && missed === 0) return { ok: false, reason: "has_value" };
    const detail = [why, open ? PROMPT_WHY.open : ""].filter(Boolean).join("; ");
    const code = promptCode(why); // the first reason: the joined text is for the person, the report names one thing
    return { ok: false, reason: "manual", ...(detail ? { detail } : {}), ...(code ? { code } : {}), ...(code === "no_option_matched" ? { retryable: true } : {}) };
  }
  return { ok: true, review: missed > 0 || review, ...(open ? { detail: PROMPT_WHY.open } : {}) };
}

/** Prompts are driven one at a time: two open popups at once would each be read as the other's. */
let promptQueue: Promise<unknown> = Promise.resolve();
function fillPrompt(el: HTMLElement, values: string[], question: string, multi: boolean, typing: Typing): Promise<Result> {
  // Read now, before the queue: what the field held when Fill reached it. The drive reads the field again when its turn comes.
  const seen = (promptValue(el) ?? []).map(exactLabel);
  let record = promptRecords.get(el);
  if (!record) promptRecords.set(el, record = []);
  const rec = record;
  const run = promptQueue.then(() => drivePrompt(el, values, question, { multi, overwrite: typing.overwrite, seen, budget: typing.budget, record: rec }));
  promptQueue = run.catch(() => undefined);
  // The drive's time is the prompts', not the rounds': the caller's clock leaves it out of the rounds budget.
  return typing.excluding ? typing.excluding(run) : run;
}

/**
 * Delete the chips Fill confirmed adding, and only those that are still there; a chip that was there before or that
 * someone added since is never touched. A replaced chip (a single-select overwritten) cannot be put back by deleting:
 * when something that was there is gone, nothing is deleted and undo reports it manual instead of emptying the field.
 */
function promptRestore(el: HTMLElement): (() => void) | null {
  const box = promptBox(el);
  if (!box) return null;
  const record: PromptAdded[] = [];
  promptRecords.set(el, record);
  const had = chipSnap(box);
  return () => {
    const now = chipSnap(box);
    for (const [k, n] of had.counts) if ((now.counts.get(k) ?? 0) < n) return;
    const used = new Set<HTMLElement>();
    for (const a of record) {
      const chips = promptChips(box);
      let chip: HTMLElement | undefined = chips.includes(a.chip) ? a.chip : undefined;
      if (!chip) {
        // The page re-rendered its chips: the element is gone, but a label held more times than before is the one added.
        const k = exactLabel(a.label);
        const same = chips.filter(c => exactLabel(chipLabel(c)) === k && !used.has(c));
        if (same.length > (had.counts.get(k) ?? 0)) chip = same.at(-1);
      }
      if (!chip || used.has(chip)) continue;
      used.add(chip);
      const charm = chip.querySelector<HTMLElement>("[data-automation-id=DELETE_charm]");
      if (charm) realClick(charm, false);
    }
  };
}

/** ISO text for a native date or month input, or null when the saved value cannot be written there. */
export function isoFor(type: "date" | "month", saved: string): string | null {
  const p = parseDate(saved);
  if (!p) return null;
  if (type === "month") return p.m ? `${p.y}-${p.m}` : null; // a year alone is not a month: "YYYY-" would be written and blanked
  return p.d ? `${p.y}-${p.m}-${p.d}` : null; // a month with no day is not a date
}

function ariaStateAttr(el: Element): "aria-pressed" | "aria-checked" {
  return el.getAttribute("aria-pressed") !== null ? "aria-pressed" : "aria-checked";
}

function isAriaOn(el: Element): boolean {
  return el.getAttribute(ariaStateAttr(el)) === "true";
}

async function fillAriaRadio(ref: FieldRef, values: string[]): Promise<{ ok: boolean; inferred: boolean }> {
  const { indices, inferred } = resolveChoiceIndices(ref.info.options, values, ref.info.label, false);
  const el = indices.length > 0 ? ref.els[indices[0]!] : undefined;
  if (!el) return { ok: false, inferred: false };
  const attr = ariaStateAttr(el);
  if (el.getAttribute(attr) !== "true") realClick(el);
  const ok = await waitFor(() => el.getAttribute(attr) === "true", 400, widgetRoots(el));
  return { ok, inferred };
}

async function fillAriaCheckbox(el: HTMLElement, values: string[]): Promise<boolean> {
  const want = values[0] === "yes";
  const attr = ariaStateAttr(el);
  const is = () => el.getAttribute(attr) === "true";
  if (is() !== want) realClick(el);
  return waitFor(() => is() === want, 400, widgetRoots(el));
}

/** The roots a widget's changes can land in: its shadow roots (open or closed) and its document. */
export function widgetRoots(el: Element): Node[] {
  return composedRootsFor(el);
}

function setEditable(el: HTMLElement, text: string): boolean {
  const same = () => (el.innerText || el.textContent || "").replace(/\s+/g, " ").trim() === text.replace(/\s+/g, " ").trim();
  el.focus();
  try {
    byFill(() => {
      el.ownerDocument.execCommand("selectAll", false);
      el.ownerDocument.execCommand("insertText", false, text);
    });
  } catch { /* fall through to the direct write */ }
  if (!same()) { el.textContent = text; fire(el, "input"); }
  return same();
}

// --- split fields -------------------------------------------------------------------------

/** Whether a combobox option or displayed value matches the wanted date part. */
function matchDatePartOption(text: string, role: string, want: string): boolean {
  const t = text.trim();
  if (!t) return false;
  if (role === "month") return monthIndex(t) === Number(want) && Number(want) > 0;
  if (role === "day") return /^\d{1,2}$/.test(t) && Number(t) === Number(want);
  return t === want;
}

/** Whether `text` names some date part for `role` (used to avoid falling back to `o.value` when `o.text` names a different part). */
function isDatePartText(text: string, role: string): boolean {
  const t = text.trim();
  if (!t) return false;
  if (role === "month") return monthIndex(t) > 0;
  if (role === "day") return /^\d{1,2}$/.test(t) && Number(t) >= 1 && Number(t) <= 31;
  if (role === "year") return /^\d{4}$/.test(t);
  return false;
}

/** Pick a native <select> option for a date part: visible text first, falling back to value only when text is not a different date part. */
function matchDateSelectOption(options: readonly HTMLOptionElement[], role: string, want: string): HTMLOptionElement | undefined {
  const byText = options.find(o => matchDatePartOption(o.text, role, want));
  if (byText) return byText;
  return options.find(o => !isDatePartText(o.text, role) && matchDatePartOption(o.value, role, want));
}

/** Whether a native date-part input kept `wrote`, allowing numeric/month reformatting (e.g. "05" -> "5"). */
const datePartKept = (role: string) => (now: string, wrote: string): boolean => {
  if (role === "month") { const n = monthIndex(wrote); return n > 0 && monthIndex(now) === n; }
  if (role === "day" || role === "year") return /^\d+$/.test(now.trim()) && Number(now.trim()) === Number(wrote);
  return false;
};

/** Visible dialog or grid popups reachable from `el`'s composed roots. */
function visibleDialogs(el: HTMLElement): HTMLElement[] {
  const out = composedQueryAll<HTMLElement>(el.ownerDocument, "[role=dialog], [role=grid]").filter(d => d.getClientRects().length > 0);
  const ownRoot = el.getRootNode() as ParentNode;
  if (ownRoot && ownRoot !== el.ownerDocument) {
    for (const d of composedQueryAll<HTMLElement>(ownRoot, "[role=dialog], [role=grid]")) {
      if (d.getClientRects().length > 0 && !out.includes(d)) out.push(d);
    }
  }
  return out;
}

/** Whether writing/focusing an editable dialog input opened a dialog or grid popup. */
function dialogOpened(el: HTMLElement, before: ReadonlySet<HTMLElement>): boolean {
  if (el.getAttribute("aria-expanded") === "true") return true;
  const owned = ownedListbox(el);
  if (owned && owned.getClientRects().length > 0) return true;
  return visibleDialogs(el).some(d => !before.has(d));
}

/** Whether a Workday date part's display box shows digits (false for any other control, or one with no box). */
function showsDigits(el: HTMLElement): boolean {
  const d = el.localName === "input" ? partDisplay(el) : null;
  return d !== null && shownDigits(d) !== "";
}

/** Whether every Workday part of a split date shows in its display box what its input reads (the mask for ""); true for any other field. */
function displaysAgree(ref: FieldRef): boolean {
  if (ref.widget !== "split-date") return true;
  return ref.els.every(e => { const d = e.localName === "input" ? partDisplay(e) : null; return d === null || showsValue(d, (e as HTMLInputElement).value); });
}

/** Whether the box shows `want` (a zero-padded "05" is shown "05" or "5"). */
/** A split date's inputs and what its parts' boxes show, as one string to compare; null when it cannot be read. */
function shownSnapshot(ref: FieldRef): string | null {
  try {
    return JSON.stringify(ref.els.map(e => { const d = e.localName === "input" ? partDisplay(e) : null; return [(e as HTMLInputElement).value ?? "", d ? shownDigits(d) : null]; }));
  } catch { return null; }
}

/** Whether a date no longer shows `snap` (shownSnapshot); one with no snapshot, or unreadable now, is left to the final check. */
function changedSince(ref: FieldRef, snap: string | undefined): boolean {
  if (snap === undefined) return false;
  const now = shownSnapshot(ref);
  return now !== null && now !== snap;
}

const shows = (display: HTMLElement, want: string): boolean => { const s = shownDigits(display); return s !== "" && Number(s) === Number(want); };

/** One typed character as script can send it: the events a keystroke makes, in order. The value is not set here (a page that wants the key sets it). */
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

/** One key that types nothing (Backspace), as script can send it: keydown and keyup. A widget that wants the key acts on it. */
function pressKey(el: HTMLElement, key: string, keyCode: number): void {
  const w = winOf(el);
  const init = { key, code: key, keyCode, which: keyCode, bubbles: true, cancelable: true, composed: true };
  el.dispatchEvent(new w.KeyboardEvent("keydown", init));
  el.dispatchEvent(new w.KeyboardEvent("keyup", init));
}

/** Whether a part's display box shows `value`: its digits, or, for "", its mask (no digits at all). */
const showsValue = (display: HTMLElement, value: string): boolean => value === "" ? shownDigits(display) === "" : shows(display, value);

/** The Backspaces that clear one part, at most: a year box holds four digits. */
const CLEAR_KEYS = 4;

/** Backspace the focused part while its box shows digits, at most CLEAR_KEYS times. */
function clearShownPart(el: HTMLInputElement, display: HTMLElement): void {
  for (let i = 0; i < CLEAR_KEYS && shownDigits(display) !== ""; i++) pressKey(el, "Backspace", 8);
}

/** Focus goes back where it was before Fill focused `el` (nowhere new when it already was `el`). */
function refocus(prev: Element | null, el: HTMLInputElement): void {
  if (prev === el) return;
  // Only while Fill still holds focus (on the part, or nowhere): focus the person moved elsewhere meanwhile stays where they put it.
  const now = activeIn(el);
  if (now !== null && now !== el && now !== el.ownerDocument.body) return;
  el.blur();
  if (prev && prev !== el.ownerDocument.body && prev.isConnected && typeof (prev as HTMLElement).focus === "function") (prev as HTMLElement).focus({ preventScroll: true });
}

/**
 * Write one Workday date part and check it in the widget's display box. Rung 1 types the digits (the only write third-party
 * scripts report working; whether a script's key events reach the live widget is unverified); only while the box still shows what
 * it showed before rung 1 (its mask, or an old value Overwrite replaces), rung 2 is the setter and input/change every other text box
 * gets. A rung that changed the box is never followed by the other (no "0505"). "lost": the box does not show the value; the
 * caller puts the date back (putBackShownPart).
 */
async function writeShownPart(el: HTMLInputElement, display: HTMLElement, want: string, edited?: () => boolean): Promise<"kept" | "lost"> {
  const prev = activeIn(el);
  realClick(display); // as the person's click on the box they see
  el.focus({ preventScroll: true });
  // Overwrite: a segment that shows digits is cleared first, as a person would, so typed digits never stack on the old ones (a
  // full segment may take no more). The clear is not a write rung: rung 2 is judged against the box as it is after it.
  clearShownPart(el, display);
  const start = (display.textContent ?? "").trim();
  for (const ch of want) typeChar(el, ch);
  await settle(el);
  let kept = shows(display, want);
  // The person entered the date during the settle (a clear of theirs can leave the box as it started): no setter over it.
  if (!kept && edited?.()) { refocus(prev, el); return "lost"; }
  if (!kept && (display.textContent ?? "").trim() === start) {
    setText(el, want);
    await settle(el);
    kept = shows(display, want);
  }
  refocus(prev, el);
  return kept ? "kept" : "lost";
}

/**
 * Put one Workday date part back to `was` through the channel a write to it takes: the box is cleared with Backspace (bounded)
 * and `was` typed; only while the box still shows what it showed before, the setter. Judged by the display box: true only when
 * it shows `was` (its mask for ""), and then the input reads `was` too. Never claims a part back that the widget still shows.
 */
async function putBackShownPart(el: HTMLInputElement, display: HTMLElement, was: string, stop?: () => boolean): Promise<boolean> {
  if (!el.isConnected) return false;
  if (showsValue(display, was)) { if (el.value !== was) setText(el, was); return true; }
  const start = (display.textContent ?? "").trim();
  const had = el.value;
  const prev = activeIn(el);
  realClick(display);
  el.focus({ preventScroll: true });
  clearShownPart(el, display);
  for (const ch of was) typeChar(el, ch);
  await settle(el);
  if (stop?.()) { refocus(prev, el); return false; } // the person typed meanwhile: no setter over their entry
  if (!showsValue(display, was) && (display.textContent ?? "").trim() === start) {
    setText(el, was);
    await settle(el);
  }
  refocus(prev, el);
  if (stop?.()) return false;
  const back = showsValue(display, was);
  // The input that hasValue, undo and capture read must agree with the box: `was` when it shows that, else what it read before.
  if (back && el.value !== was) setText(el, was);
  else if (!back && el.value !== had) setText(el, had);
  return back;
}

/** Strict timeout for read-only combobox probing and inverse combobox rollback. */
export const COMBO_PROBE_MS = 400;
const COMBO_ROLLBACK_MS = 400;
const BLANK_COMBO_RE = /^(?:select|choose|pick|month|day|year|country|code|--+|-|\s*)$/i;

type ComboProbeVerdict = "ok" | "no_option" | "list_empty" | "edited" | "timeout";

/**
 * Read-only probe of a combobox part before committing any multi-part write: checks static options first,
 * else opens the popup within `COMBO_PROBE_MS` (capped by remaining budget/deadline) while honoring
 * `edited()`, inspects option texts without clicking any option, and closes with Escape.
 */
async function probeComboOption(
  trigger: HTMLElement,
  pick: (options: string[]) => string | null,
  opts: {
    edited?: () => boolean;
    budget?: PromptBudget;
    excluding?: Typing["excluding"];
    typeahead?: boolean;
    probeMs?: number;
  },
): Promise<ComboProbeVerdict> {
  if (opts.edited?.()) return "edited";
  if (!trigger.isConnected) return "no_option";
  const staticOpts = comboOptions(trigger);
  if (staticOpts.length > 0) {
    if (pick(staticOpts) !== null) return "ok";
    return opts.typeahead && trigger.localName === "input" ? "ok" : "no_option";
  }

  const b = opts.budget;
  const cap = opts.probeMs ?? COMBO_PROBE_MS;
  const room = Math.min(cap, b ? COMBO_FILL_CAP_MS - (b.comboSpent ?? 0) : Infinity, (b?.until ?? Infinity) - Date.now());
  if (room <= 0) {
    if (b) b.cut = true;
    return "timeout";
  }

  const root = composedRootsFor(trigger);
  const { strangers, showing, allowTrust } = watchList(trigger);
  const start = Date.now();
  const waitBounded = async (ms: number): Promise<boolean> => {
    const left = Math.min(ms, Math.max(0, room - (Date.now() - start)));
    if (left <= 0) return showing().length > 0 || opts.edited?.() === true;
    const p = waitFor(() => showing().length > 0 || opts.edited?.() === true, left, root);
    return opts.excluding ? opts.excluding(p) : p;
  };

  let opened = showing().length > 0;
  try {
    if (!opened && trigger.getAttribute("role") !== "listbox") {
      trigger.focus();
      realClick(trigger);
      await waitBounded(Math.min(room, 250));
      if (opts.edited?.()) return "edited";
      if (showing().length === 0) {
        key(trigger, "ArrowDown");
        await waitBounded(Math.min(room, 150));
        if (opts.edited?.()) return "edited";
      }
      if (showing().length === 0 && strangers.size > 0) allowTrust();
      opened = showing().length > 0;
    }
    if (opts.edited?.()) return "edited";
    const list = showing();
    if (list.length === 0) {
      if (Date.now() - start >= room) {
        if (b) b.cut = true;
        return opts.typeahead && trigger.localName === "input" ? "ok" : "list_empty";
      }
      return opts.typeahead && trigger.localName === "input" ? "ok" : "list_empty";
    }
    const texts = list.map(fillOptionText);
    if (pick(texts) !== null) return "ok";
    return opts.typeahead && trigger.localName === "input" ? "ok" : "no_option";
  } finally {
    if (b) b.comboSpent = (b.comboSpent ?? 0) + Math.max(0, Date.now() - start);
    if (!opts.edited?.() && showing().length > 0 && trigger.getAttribute("role") !== "listbox") {
      key(trigger, "Escape");
      await settle(trigger);
    }
  }
}

/**
 * Inverse rollback for a single combobox part: drives back to `targetVal` when non-empty, or clears /
 * selects a placeholder option when `targetVal` was blank. Respects `stop()` at every step.
 */
async function restoreComboPart(
  el: HTMLElement,
  targetVal: string,
  initialDisplay: string,
  stop?: () => boolean,
): Promise<boolean> {
  if (stop?.()) return false;
  if (!el.isConnected) return false;
  if (partReads(el, targetVal)) return true;

  if (targetVal !== "") {
    const r = await driveCombo(
      el,
      opts => opts.find(o => exactLabel(o) === exactLabel(targetVal) || o.trim() === targetVal.trim()) ?? null,
      targetVal,
      false,
      {},
      undefined,
      { budget: { until: Date.now() + COMBO_ROLLBACK_MS, spent: 0, comboSpent: 0 } },
    );
    if (stop?.()) return false;
    return r !== false && partReads(el, targetVal);
  }

  // Prior value was empty: try clear button, then input clear, then selecting an explicit placeholder option.
  const scope = comboWrapperOf(el) ?? composedParent(el);
  if (scope) {
    const clearBtn = composedQueryFirst<HTMLElement>(
      scope,
      "button[aria-label*='clear' i], button[aria-label*='remove' i], [data-automation-id*='clear' i]",
    );
    if (clearBtn && clearBtn !== el && clearBtn.isConnected) {
      realClick(clearBtn);
      await settle(el);
      if (stop?.()) return false;
      if (partReads(el, "")) return true;
    }
  }
  if (el.localName === "input") {
    setText(el as HTMLInputElement, "");
    await settle(el);
    if (stop?.()) return false;
    if (partReads(el, "")) return true;
  }
  const wantDisplay = initialDisplay.trim();
  await driveCombo(
    el,
    opts => opts.find(o => (wantDisplay !== "" && exactLabel(o) === exactLabel(wantDisplay)) || BLANK_COMBO_RE.test(o.trim())) ?? null,
    "",
    false,
    {},
    undefined,
    { budget: { until: Date.now() + COMBO_ROLLBACK_MS, spent: 0, comboSpent: 0 } },
  );
  if (stop?.()) return false;
  return partReads(el, "");
}

function rawComboDisplay(el: HTMLElement): string {
  if (el.localName === "input") return (el as HTMLInputElement).value ?? "";
  return (el.textContent ?? "").replace(/\s+/g, " ").trim();
}

/** Restore one part of a multi-part widget to `v` via its channel (select, combobox, Workday display box, or input). */
async function restoreSinglePart(
  e: HTMLElement,
  v: string,
  initialDisplay: string,
  stop?: () => boolean,
): Promise<boolean> {
  if (stop?.()) return false;
  if (!e.isConnected) return false;
  if (e.localName === "select") {
    const s = e as HTMLSelectElement;
    if (s.value !== v) { s.value = v; fire(s, "input"); fire(s, "change"); }
    return s.value === v;
  }
  if (isComboPart(e)) {
    return restoreComboPart(e, v, initialDisplay, stop);
  }
  if (e.localName !== "input") return true;
  const input = e as HTMLInputElement;
  const display = partDisplay(input);
  if (display) return putBackShownPart(input, display, v, stop);
  if (input.value !== v) setText(input, v);
  return input.value === v;
}

type PartStep =
  | { status: "skip"; review?: boolean; detail?: string }
  | { status: "ok"; check: () => boolean; review?: boolean }
  | { status: "fail"; reason?: FillOutcome["reason"]; detail?: string; code?: Detail; retryableIfClean?: boolean };

interface PreflightPart {
  el: HTMLElement;
  index: number;
  probe?: () => Promise<Result | null>;
}

/**
 * Two-phase transaction coordinator for multi-part widgets (split-date, split-phone).
 *  - Phase 1 (preflight): validates connectivity, prompt exclusion, static options, max lengths,
 *    and read-only combobox option availability before any part is mutated.
 *  - Phase 2 (commit): writes parts in order while logging an inverse rollback action for every
 *    mutated part; on failure or cross-part drift, executes logged rollbacks in LIFO order.
 */
class MultiPartCoordinator {
  private readonly rollbackLog: Array<(stop?: () => boolean) => Promise<boolean>> = [];

  /** Restore every part of `ref` back to `was` in reverse order (used by `restoreFor` / `undoFill`). */
  static async restoreAll(
    ref: FieldRef,
    was: readonly string[],
    initialDisplays: readonly string[],
    stop?: () => boolean,
  ): Promise<boolean> {
    let all = true;
    for (let i = ref.els.length - 1; i >= 0; i--) {
      if (stop?.()) return false;
      const ok = await restoreSinglePart(ref.els[i]!, was[i] ?? "", initialDisplays[i] ?? "", stop);
      if (!ok) all = false;
    }
    return all && ref.els.every((e, i) => partReads(e, was[i] ?? ""));
  }

  private async runRollback(ref: FieldRef, before: readonly string[], edited?: () => boolean): Promise<boolean> {
    let all = true;
    for (let i = this.rollbackLog.length - 1; i >= 0; i--) {
      if (edited?.()) return false;
      const ok = await this.rollbackLog[i]!(edited);
      if (!ok) all = false;
    }
    const clean = all && ref.els.every((e, i) => partReads(e, before[i] ?? ""));
    if (!clean && !edited?.()) putBackDone(ref, false);
    return clean;
  }

  async execute(
    ref: FieldRef,
    edited: (() => boolean) | undefined,
    preflightParts: readonly PreflightPart[],
    writePart: (el: HTMLElement, index: number) => Promise<PartStep>,
  ): Promise<Result> {
    const before = shownValues(ref);
    const initialDisplays = ref.els.map(e => (isComboPart(e) ? rawComboDisplay(e) : ""));

    // Phase 1: read-only preflight across all parts before mutating any control.
    for (const part of preflightParts) {
      if (edited?.()) return { ok: false, reason: "has_value" };
      if (!part.el.isConnected) return { ok: false, reason: "detached" };
      if (isPromptInput(part.el)) return { ok: false, reason: "manual", detail: KEPT_NOT };
      if (part.probe) {
        const err = await part.probe();
        if (edited?.()) return { ok: false, reason: "has_value" };
        if (err) return err;
      }
    }

    // Phase 2: commit parts in order and log an inverse rollback action for every mutated part.
    const checks: Array<() => boolean> = [];
    let any = false, review = false;
    let detail: string | undefined;
    for (const [k, el] of ref.els.entries()) {
      if (edited?.()) return { ok: false, reason: "has_value", ...(any ? { mutated: true } : {}) };
      if (!el.isConnected) { await this.runRollback(ref, before, edited); return { ok: false, reason: "detached" }; }
      const prevVal = before[k] ?? "";
      const initDisp = initialDisplays[k] ?? "";
      const step = await writePart(el, k);
      if (edited?.()) return { ok: false, reason: "has_value", ...(any ? { mutated: true } : {}) };
      if (step.status === "skip") {
        if (step.review) review = true;
        if (step.detail) detail ??= step.detail;
        continue;
      }
      if (step.status === "fail") {
        // Log rollback for current part too in case a partial write occurred before failure.
        this.rollbackLog.push(stop => restoreSinglePart(el, prevVal, initDisp, stop));
        const clean = await this.runRollback(ref, before, edited);
        const retryable = Boolean(clean && step.retryableIfClean);
        return {
          ok: false,
          reason: step.reason ?? "no_option",
          ...(step.detail ? { detail: step.detail } : {}),
          ...(step.code ? { code: step.code } : {}),
          ...(retryable ? { retryable: true } : {}),
        };
      }
      this.rollbackLog.push(stop => restoreSinglePart(el, prevVal, initDisp, stop));
      if (step.review) review = true;
      checks.push(step.check);
      any = true;
    }
    if (ref.els.some(e => !e.isConnected)) { await this.runRollback(ref, before, edited); return { ok: false, reason: "detached" }; }
    if (!checks.every(c => c())) {
      if (edited?.()) return { ok: false, reason: "has_value", ...(any ? { mutated: true } : {}) };
      await this.runRollback(ref, before, edited);
      return { ok: false, reason: "manual", detail: KEPT_NOT };
    }
    if (!any) return detail ? { ok: false, reason: "too_long", detail } : { ok: false, reason: "no_option" };
    const hidden = ref.els[0]?.ownerDocument.hidden === true && checks.length > 0;
    return {
      ok: true,
      ...(review ? { review: true } : {}),
      ...(detail ? { detail } : {}),
      ...(hidden ? { recheck: () => checks.every(c => c()) } : {}),
    };
  }
}

/** Whether one part of a split widget reads `v`: a Workday part by its box and its input, a combobox by readWidgetValue, any other by its value. */
function partReads(e: HTMLElement, v: string): boolean {
  if (!e.isConnected) return false;
  if (e.localName === "select") return (e as HTMLSelectElement).value === v;
  if (isComboPart(e)) return (readWidgetValue(e)[0] ?? "") === v;
  if (e.localName !== "input") return true;
  const input = e as HTMLInputElement;
  const display = partDisplay(input);
  return display === null ? input.value === v : showsValue(display, v) && showsValue(display, input.value);
}

/**
 * Write one ISO date into its month/day/year controls through `MultiPartCoordinator`.
 * Phase 1 probes all parts read-only (including combobox options) before committing any value;
 * Phase 2 commits and rolls back all mutated parts on failure.
 */
async function fillSplitDate(
  ref: FieldRef,
  saved: string,
  typing?: Pick<Typing, "edited" | "budget" | "excluding">,
  typeahead = false,
): Promise<Result> {
  const edited = typing?.edited;
  const p = parseDate(saved);
  if (!p) return { ok: false, reason: "no_option" };
  if (p.m === "" && ref.parts?.includes("month")) return { ok: false, reason: "no_option" }; // a year alone is no month and year: never half a date

  const hasCombo = ref.els.some(isComboPart);
  const preflightParts: PreflightPart[] = ref.els.map((el, k) => {
    const role = ref.parts?.[k] ?? "";
    const want = role === "year" ? p.y : role === "month" ? p.m : p.d;
    return {
      el,
      index: k,
      probe: async (): Promise<Result | null> => {
        if (!want) return null;
        if (isComboPart(el)) {
          const verdict = await probeComboOption(
            el,
            opts => opts.find(o => matchDatePartOption(o, role, want)) ?? null,
            {
              edited,
              ...(typing?.budget ? { budget: typing.budget } : {}),
              ...(typing?.excluding ? { excluding: typing.excluding } : {}),
              typeahead,
            },
          );
          if (verdict === "ok") return null;
          if (verdict === "edited") return { ok: false, reason: "has_value" };
          if (verdict === "timeout") return { ok: false, reason: "manual", code: "search_slow" };
          if (verdict === "list_empty") return { ok: false, reason: "manual", code: "list_empty", retryable: true };
          return { ok: false, reason: "manual", code: "no_option_matched", retryable: true };
        }
        if (el.localName === "select") {
          if (!matchDateSelectOption(Array.from((el as HTMLSelectElement).options), role, want)) {
            return { ok: false, reason: "no_option" };
          }
          return null;
        }
        if (hasCombo) {
          const tooBig = tooLong(el, want, "answer");
          if (tooBig) return { ok: false, reason: "too_long", detail: tooBig };
        }
        return null;
      },
    };
  });

  const coordinator = new MultiPartCoordinator();
  return coordinator.execute(ref, edited, preflightParts, async (el, k) => {
    const role = ref.parts?.[k] ?? "";
    const want = role === "year" ? p.y : role === "month" ? p.m : p.d;
    if (!want) return { status: "skip", review: true };
    if (isComboPart(el)) {
      if (isPromptInput(el)) return { status: "fail", reason: "manual", detail: KEPT_NOT };
      const seen: DriveSeen = {};
      const r = await driveCombo(
        el,
        opts => opts.find(o => matchDatePartOption(o, role, want)) ?? null,
        want,
        typeahead,
        seen,
        undefined,
        { ...(typing?.budget ? { budget: typing.budget } : {}), ...(typing?.excluding ? { excluding: typing.excluding } : {}) },
      );
      if (r === false) {
        return {
          status: "fail",
          reason: seen.why ? "manual" : "no_option",
          ...(seen.why === "kept_not" ? { detail: KEPT_NOT } : {}),
          ...(seen.why ? { code: seen.why } : {}),
          retryableIfClean: seen.why === "list_empty" || seen.why === "no_option_matched",
        };
      }
      return {
        status: "ok",
        review: r === "check",
        check: () => el.isConnected && readWidgetValue(el).some(v => matchDatePartOption(v, role, want)),
      };
    }
    if (el.localName === "select") {
      const s = el as HTMLSelectElement;
      const o = matchDateSelectOption(Array.from(s.options), role, want);
      if (!o) return { status: "fail", reason: "no_option" };
      const targetVal = o.value;
      const targetText = o.text.trim();
      s.value = targetVal;
      fire(s, "input");
      fire(s, "change");
      await settle(s);
      const selectKept = (): boolean => {
        if (!s.isConnected || s.value !== targetVal) return false;
        const cur = selectedText(s).trim();
        return cur === targetText || matchDatePartOption(cur, role, want);
      };
      if (!selectKept()) return { status: "fail", reason: "manual", detail: KEPT_NOT };
      return { status: "ok", check: selectKept };
    }
    const tooBig = tooLong(el, want, "answer");
    if (tooBig) return { status: "skip", review: true, detail: tooBig }; // a part that will not fit its box is left for review, not cut
    const display = el.localName === "input" ? partDisplay(el) : null;
    if (display) {
      const wrote = await writeShownPart(el as HTMLInputElement, display, want, edited);
      if (wrote === "lost") return { status: "fail", reason: "manual", detail: KEPT_NOT };
      // Each written part is judged by the display on the page now, found again from its input: a page can put a new display node in
      // place of the one Fill wrote through (the old one, off the page, keeps its digits). No display any more: not kept.
      return {
        status: "ok",
        check: () => { const d = partDisplay(el); return d !== null && d.isConnected && shows(d, want); },
      };
    }
    const input = el as HTMLInputElement;
    const dialogInput = isEditableDialogInput(input);
    const beforeDialogs = dialogInput ? new Set(visibleDialogs(input)) : null;
    const kept = datePartKept(role);
    const w = await writeKept(input, want, kept);
    const escaped = Boolean(dialogInput && beforeDialogs && dialogOpened(input, beforeDialogs));
    if (escaped) {
      key(input, "Escape");
      await settle(input);
    }
    if (w.verdict !== "kept") {
      const r = keptResult(w);
      return { status: "fail", reason: r.reason, detail: r.detail };
    }
    const checkInput = w.recheck
      ? () => input.isConnected && w.recheck!()
      : () => input.isConnected && kept(input.value, want);
    if (escaped && !checkInput()) return { status: "fail", reason: "manual", detail: KEPT_NOT };
    return { status: "ok", check: checkInput };
  });
}

function codeDigitsOffered(el: HTMLElement): string[] {
  const texts = el.localName === "select" ? Array.from((el as HTMLSelectElement).options).map(o => o.text) : comboOptions(el);
  return texts.map(codeDigits).filter(Boolean);
}

async function fillSplitPhone(
  ref: FieldRef,
  saved: string,
  typing?: Pick<Typing, "country" | "edited" | "budget" | "excluding">,
  typeahead = false,
): Promise<Result> {
  const [codeEl, numEl] = ref.els as [HTMLElement, HTMLElement];
  const country = typing?.country ?? "";
  const p = parsePhone(saved, codeDigitsOffered(codeEl));
  if (!p) return { ok: false, reason: "no_option" };
  // Nothing is written unless both parts fit their boxes: a number without its code would land under the wrong country.
  const codeCombo = isComboPart(codeEl);
  const codeTyped = codeEl.localName !== "select" && !codeCombo;
  const long = tooLong(numEl, p.national, "answer") ?? (p.cc && codeTyped ? tooLong(codeEl, `+${p.cc}`, "answer") : null);
  if (long) return { ok: false, reason: "too_long", detail: long };

  const preflightParts: PreflightPart[] = [
    {
      el: codeEl,
      index: 0,
      probe: async (): Promise<Result | null> => {
        if (!p.cc) return null;
        if (codeEl.localName === "select") {
          const opts = Array.from((codeEl as HTMLSelectElement).options);
          const picked = pickPhoneCode(opts.map(x => x.text), p.cc, country);
          return picked !== null ? null : { ok: false, reason: "no_option" };
        }
        if (codeCombo) {
          const verdict = await probeComboOption(
            codeEl,
            opts => pickPhoneCode(opts, p.cc, country),
            {
              edited: typing?.edited,
              ...(typing?.budget ? { budget: typing.budget } : {}),
              ...(typing?.excluding ? { excluding: typing.excluding } : {}),
              typeahead,
            },
          );
          if (verdict === "ok") return null;
          if (verdict === "edited") return { ok: false, reason: "has_value" };
          if (verdict === "timeout") return { ok: false, reason: "manual", code: "search_slow" };
          if (verdict === "list_empty") return { ok: false, reason: "manual", code: "list_empty", retryable: true };
          return { ok: false, reason: "manual", code: "no_option_matched", retryable: true };
        }
        return null;
      },
    },
    { el: numEl, index: 1 },
  ];

  const coordinator = new MultiPartCoordinator();
  return coordinator.execute(ref, typing?.edited, preflightParts, async (el, k) => {
    if (k === 0) {
      if (!p.cc) return { status: "skip" };
      if (el.localName === "select") {
        const s = el as HTMLSelectElement;
        const opts = Array.from(s.options);
        const picked = pickPhoneCode(opts.map(x => x.text), p.cc, country);
        const o = picked !== null ? opts.find(x => x.text === picked) : undefined;
        if (!o) return { status: "fail", reason: "no_option" }; // a number without its code would land under the wrong country
        const targetVal = o.value;
        const targetText = o.text.trim();
        s.value = targetVal;
        fire(s, "input");
        fire(s, "change");
        await settle(s);
        const selectKept = (): boolean => {
          if (!s.isConnected || s.value !== targetVal) return false;
          const cur = selectedText(s).trim();
          return cur === targetText || codeDigits(cur) === p.cc;
        };
        if (!selectKept()) return { status: "fail", reason: "manual", detail: KEPT_NOT };
        return { status: "ok", check: selectKept };
      }
      if (isComboPart(el)) {
        if (isPromptInput(el)) return { status: "fail", reason: "manual", detail: KEPT_NOT };
        const seen: DriveSeen = {};
        const r = await driveCombo(
          el,
          opts => pickPhoneCode(opts, p.cc, country),
          `+${p.cc}`,
          typeahead,
          seen,
          undefined,
          { ...(typing?.budget ? { budget: typing.budget } : {}), ...(typing?.excluding ? { excluding: typing.excluding } : {}) },
        );
        if (r === false) {
          return {
            status: "fail",
            reason: seen.why ? "manual" : "no_option",
            ...(seen.why === "kept_not" ? { detail: KEPT_NOT } : {}),
            ...(seen.why ? { code: seen.why } : {}),
            retryableIfClean: seen.why === "list_empty" || seen.why === "no_option_matched",
          };
        }
        const chosen = readWidgetValue(el);
        return {
          status: "ok",
          review: r === "check",
          check: () => el.isConnected && readWidgetValue(el).some(v => codeDigits(v) === p.cc || (chosen.length > 0 && chosen.includes(v))),
        };
      }
      const input = el as HTMLInputElement;
      const want = `+${p.cc}`;
      const beforeVal = input.value;
      const w = await writeKept(input, want, textKept);
      if (w.verdict !== "kept") {
        const r = keptResult(w);
        return { status: "fail", reason: r.reason, detail: r.detail };
      }
      return {
        status: "ok",
        check: w.recheck ? () => input.isConnected && w.recheck!() : () => input.isConnected && textKept(input.value, want, beforeVal),
      };
    }
    const input = el as HTMLInputElement;
    const beforeVal = input.value;
    const w = await writeKept(input, p.national, textKept);
    if (w.verdict !== "kept") {
      const r = keptResult(w);
      return { status: "fail", reason: r.reason, detail: r.detail };
    }
    return {
      status: "ok",
      check: w.recheck ? () => input.isConnected && w.recheck!() : () => input.isConnected && textKept(input.value, p.national, beforeVal),
    };
  });
}

// --- the fill loop ------------------------------------------------------------------------------

function hasValue(ref: FieldRef): boolean {
  const first = ref.els[0]!;
  switch (ref.widget) {
    // A Workday part whose display box shows digits holds a value even while its input reads "" (the box is the widget's state).
    case "split-date": return ref.els.some(e => isComboPart(e)
      ? readWidgetValue(e).length > 0
      : ((e as HTMLInputElement).value ?? "") !== "" || showsDigits(e));
    case "split-phone": return (ref.els[1] as HTMLInputElement).value !== "";
    // A multi Workday prompt with chips still takes the values it lacks: drivePrompt decides, one value at a time.
    case "combobox": return readWidgetValue(first).length > 0 && !(ref.info.multi === true && isPromptInput(first));
    case "aria-radio": return ref.els.some(isAriaOn);
    case "aria-checkbox": return isAriaOn(first);
    case "contenteditable": return (first.innerText || first.textContent || "").trim() !== "";
    default: break;
  }
  if (first.localName === "select") {
    const s = first as HTMLSelectElement;
    return s.multiple ? s.selectedOptions.length > 0 : s.value !== "";
  }
  const k = ref.info.kind;
  if (k === "radio" || (k === "checkbox" && ref.els.length > 1)) return ref.els.some(e => (e as HTMLInputElement).checked);
  if (k === "checkbox") return (first as HTMLInputElement).checked;
  // A Workday widget shows its file as an item, and may have emptied the input once it had it.
  if (k === "file") return ((first as HTMLInputElement).files?.length ?? 0) > 0 || uploadItems(first) > 0;
  return ((first as HTMLInputElement).value ?? "") !== "";
}

/** The element a field's outline goes on. */
function markTarget(ref: FieldRef): HTMLElement {
  const first = ref.els[0]!;
  if (ref.els.length > 1 && ref.widget !== "split-phone") return (first.closest("fieldset, [role=radiogroup], [role=group]") as HTMLElement | null) ?? first.parentElement ?? first;
  if (ref.widget === "split-phone" || ref.widget === "split-date") return first.parentElement ?? first;
  if (first.localName === "input" && ref.widget === "combobox") return first.parentElement ?? first;
  // An upload input is usually hidden behind its button: outline the resolved visible widget around it.
  if (ref.info.kind === "file") return uploadWidget(first) ?? (first.closest("[role=group], fieldset") as HTMLElement | null) ?? first.parentElement ?? first;
  return first;
}

function mark(ref: FieldRef, review: boolean, title: string): void {
  const target = markTarget(ref);
  target.style.outline = review ? `2px dashed ${COLORS.review}` : `2px solid ${COLORS.ok}`;
  target.style.outlineOffset = "2px";
  target.setAttribute("data-vani-fill", review ? "review" : "ok");
  target.setAttribute("data-vani-why", title);
  marked.add(target);
}

export const FIELD_DESC_ID = "vani-field-desc";

/** Remove Vani's field-description token from `aria-describedby` while preserving any pre-existing tokens. */
export function stripFieldDescToken(el: HTMLElement): boolean {
  const cur = el.getAttribute?.("aria-describedby");
  if (!cur) return false;
  const tokens = cur.trim().split(/\s+/).filter(Boolean);
  if (!tokens.includes(FIELD_DESC_ID)) return false;
  const rest = tokens.filter(t => t !== FIELD_DESC_ID);
  if (rest.length > 0) el.setAttribute?.("aria-describedby", rest.join(" "));
  else el.removeAttribute?.("aria-describedby");
  return true;
}

function unmark(el: HTMLElement): void {
  if (el.style) {
    el.style.outline = "";
    el.style.outlineOffset = "";
  }
  el.removeAttribute?.("data-vani-fill");
  el.removeAttribute?.("data-vani-why");
  if (stripFieldDescToken(el)) {
    const desc = el.ownerDocument?.getElementById?.(FIELD_DESC_ID);
    if (desc) desc.textContent = "";
  }
}

/** Remove the fill outline from a single field ref (used when a portal wipe persists after reconciliation). */
export function unmarkField(ref: FieldRef): void {
  const target = markTarget(ref);
  unmark(target);
  marked.delete(target);
}

/** Teardown listeners notified synchronously on beginFill, undoFill, and clearMarks. */
const teardownListeners = new Set<() => void>();

/** Register a listener invoked synchronously when a fill begins, is undone, or marks are cleared. */
export function onFillTeardown(fn: () => void): () => void {
  teardownListeners.add(fn);
  return () => { teardownListeners.delete(fn); };
}

function notifyFillTeardown(): void {
  for (const fn of [...teardownListeners]) { try { fn(); } catch { /* one listener's failure must not stop others */ } }
}

/**
 * Take the outlines off. When the person clears them (the default) they have looked at what Fill wrote, so it is
 * no longer "still exactly what Fill wrote": the record of that goes too (extract.recordFill). A new Fill clears
 * the outlines only (`forget: false`): the fields it then skips as already filled still hold the earlier fill,
 * and must still read as Vani's when the form is saved.
 */
export function clearMarks(root: ParentNode = document, opts: { forget?: boolean } = {}): void {
  notifyFillTeardown();
  const prev = [...marked];
  marked.clear();
  for (const el of prev) unmark(el);
  root.querySelectorAll<HTMLElement>("[data-vani-fill]").forEach(unmark);
  if (opts.forget !== false) forgetFills();
}

type Result = { ok: boolean; review?: boolean; meaning?: true; reason?: FillOutcome["reason"]; detail?: string; code?: Detail; /** The options a combobox showed while it was filled. */ options?: number; retryable?: boolean; mutated?: boolean; recheck?: () => boolean };

/** A write that was not kept is "manual" (never filled); one the control itself refused has no option for it; one a draft took over is "has_value". */
function keptResult(w: WriteResult): Result {
  if (w.verdict === "kept") return { ok: true, ...(w.recheck ? { recheck: w.recheck } : {}) };
  // A draft took the field while Fill waited: the field holds a value that is not Fill's, as one that already held one,
  // yet Fill's write or the draft's events may have changed the page.
  if (w.verdict === "drafted") return { ok: false, reason: "has_value", mutated: true };
  return w.verdict === "lost" ? { ok: false, reason: "manual", detail: KEPT_NOT } : { ok: false, reason: "no_option" };
}

/**
 * Settle the provisional writes of a hidden tab (WriteResult.recheck): one wait of at most SETTLE_MS for the lot
 * (a hidden tab's browser may stretch it, once per fill, not once per field), then each is read again. Returns
 * the ones the page took back; their outline comes off here, and the caller reports them not kept.
 */
async function confirmLate(ws: Written[]): Promise<Set<Written>> {
  const lost = new Set<Written>();
  const pending = ws.filter(w => w.recheck);
  if (pending.length === 0) return lost;
  await new Promise<void>(resolve => { setTimeout(resolve, SETTLE_MS); });
  // Every provisional write is read first; the put-backs come after, and wait on the page. A write accepted before such a wait is
  // read again after it (the page may take it back meanwhile), until a round puts nothing back: at most one round per write.
  for (let round = 0; round < pending.length; round++) {
    const now: Written[] = [];
    for (const w of pending) {
      if (lost.has(w)) continue;
      let held = false;
      try { held = w.recheck!(); } catch { /* an unreadable field is not claimed as kept */ }
      if (held) continue;
      const target = markTarget(w.ref);
      unmark(target);
      marked.delete(target);
      lost.add(w);
      now.push(w);
    }
    // Any multi-part widget the page took back only in part (a date's year cleared, or a phone's national number cleared while
    // Fill's calling code remains) is put back whole, as a failed write is, unless the person has entered it since Fill began
    // (then it is theirs). Any other field the page took back is the page's own value again.
    const backs = now.filter(w => (w.ref.widget === "split-date" || w.ref.widget === "split-phone") && w.restore);
    if (backs.length === 0) break;
    for (const w of backs) {
      const seq0 = w.seq0 ?? personSeq;
      const theirs = (): boolean => personSince(w.ref, seq0, true);
      let back: unknown = false;
      try { back = await w.restore!(theirs); } catch { /* a part that will not go back stays: never reported filled */ }
      if (back !== true && !theirs()) putBackDone(w.ref, false); // left as neither Fill's nor as before: nobody's (putBackAfterFail)
    }
  }
  return lost;
}

/** A filled outcome the page then reverted. */
const revertedOutcome = (o: FillOutcome): FillOutcome => ({ label: o.label, filled: false, reason: "manual", detail: KEPT_NOT, ...(o.key ? { key: o.key } : {}) });

/** How a combobox is typed into: `city` when only the owner's city is typed (it fills yellow), and what is remembered of search boxes. */
interface Typing {
  /** Only the owner's city is typed (typeCity): it fills yellow. */
  city: boolean;
  /** The field is a city picker (contacts.ts isCityPicker), whether or not its city may be typed: its list is never cleared and re-listed, and its saved city may be widened. */
  cityField: boolean;
  /** The owner's saved city widened to "City, State" candidates (contacts.ts cityPlaces), to pick among a city search's options. */
  places?: (city: string) => string[];
  /** The owner's saved country, to disambiguate shared phone calling codes in split-phone controls. */
  country?: string;
  memo: SearchMemo; emptyLists?: EmptyListCollector; host: string; overwrite: boolean; budget: PromptBudget; excluding?: FillOptions["excluding"];
  /** Whether the person has edited this field since Fill began writing it: a split date stops there (fillSplitDate). */
  edited?: () => boolean;
}

async function fillOne(ref: FieldRef, m: Match, typeahead: boolean, pickOption: FillOptions["pickOption"], typing: Typing): Promise<Result> {
  const el = ref.els[0]!;
  // Only the prompt driver writes to a Workday prompt: a field made of one (a split phone's code control) is left for the person.
  if (ref.els.some(isPromptInput) && !(ref.widget === "combobox" && ref.els.length === 1)) return { ok: false, reason: "manual" };
  switch (ref.widget) {
    case "combobox":
    {
      if (isPromptInput(el)) return fillPrompt(el, m.value, ref.info.label, ref.info.multi === true, typing);
      if (isEditableDialogInput(el)) break;
      if (ref.info.multi) return fillMulti(el, m.value, typeahead, ref.info.label, typing);
      // A search box already found to list nothing until typed into, on this host: no probe wait, and no typing was asked for.
      if (!typeahead && el.localName === "input" && await typing.memo.has(typing.host, ref.info)) return { ok: false, reason: "manual", detail: TYPE_TO_SEARCH };
      // A city search lists places as "City, State, Country": the saved city, widened by the owner's state, may take the one that fits.
      const widened = typing.cityField && typing.places ? typing.places(m.value[0] ?? "") : [];
      const p = pickFrom([...m.value, ...widened], ref.info.label);
      const seen: DriveSeen = {};
      // One saved value whose words are none of the options: the picker may name the option it means (yellow, with why).
      let picked: string | null = null;
      const value = m.value[0] ?? "";
      const late = pickOption && m.value.length === 1 && value !== ""
        ? async (texts: string[]) => (picked = await pickOption(value, texts, ref.info))
        : undefined;
      const r = await driveCombo(el, p.pick, value, typeahead, seen, late, { exact: p.exact, budget: typing.budget, excluding: typing.excluding, city: typing.cityField });
      const options = seen.options !== undefined ? { options: seen.options } : {};
      if (r) {
        typing.emptyLists?.clear(typing.host, ref.info);
        if (el.localName === "input") await typing.memo.remove(typing.host, ref.info);
        if (picked !== null) return { ok: true, review: true, meaning: true, detail: `Your saved "${value.slice(0, 60)}" read as "${String(picked).slice(0, 60)}" by meaning, on this Mac: check it` };
        // The owner's city typed into a search box is a guess at which place the site's list means: yellow.
        return { ok: true, review: r === "check" || p.inferred() || (typing.city && seen.typed === true), ...options };
      }
      if (seen.emptyList) {
        if (typing.emptyLists) typing.emptyLists.note(typing.host, ref.info);
        else await typing.memo.add(typing.host, ref.info);
      } else {
        typing.emptyLists?.clear(typing.host, ref.info);
      }
      const retryable = seen.why === "list_empty" || seen.why === "no_option_matched";
      return { ok: false, reason: "manual", ...(seen.emptyList ? { detail: TYPE_TO_SEARCH } : {}), ...(seen.why ? { code: seen.why } : {}), ...(retryable ? { retryable: true } : {}), ...options };
    }
    case "aria-radio": {
      const r = await fillAriaRadio(ref, m.value);
      return r.ok ? { ok: true, review: r.inferred } : { ok: false, reason: "no_option" };
    }
    case "aria-checkbox": return (await fillAriaCheckbox(el, m.value)) ? { ok: true } : { ok: false, reason: "manual" };
    case "contenteditable": return setEditable(el, m.value[0] ?? "") ? { ok: true } : { ok: false, reason: "manual" };
    case "split-date": return fillSplitDate(ref, m.value[0] ?? "", typing, typeahead);
    case "split-phone": return fillSplitPhone(ref, m.value[0] ?? "", typing, typeahead);
    default: break;
  }
  if (el.localName === "select") {
    const r = setSelect(el as HTMLSelectElement, m.value, ref.info.label);
    return r.ok ? { ok: true, review: r.partial } : { ok: false, reason: "no_option" };
  }
  if (ref.info.kind === "radio" || ref.info.kind === "checkbox") {
    const r = setGroup(ref.els as HTMLInputElement[], m.value, ref.info.kind === "checkbox" && ref.info.options.length <= 1, ref.info.label);
    return r.ok ? { ok: true, review: r.partial } : { ok: false, reason: "no_option" };
  }
  const v = m.value[0] ?? "";
  const type = el.localName === "input" ? (el as HTMLInputElement).type : "";
  const dialogInput = isEditableDialogInput(el);
  const beforeDialogs = dialogInput ? new Set(visibleDialogs(el)) : null;
  const dismissDialog = async (
    res: Result,
    kept?: (now: string, wrote: string, before: string) => boolean,
    wrote?: string,
    before?: string,
  ): Promise<Result> => {
    if (!dialogInput || !beforeDialogs || !dialogOpened(el, beforeDialogs)) return res;
    key(el, "Escape");
    await settle(el);
    if (res.ok && kept && wrote !== undefined && (!el.isConnected || !kept((el as HTMLInputElement).value, wrote, before ?? ""))) {
      return { ok: false, reason: "manual", detail: KEPT_NOT };
    }
    return res;
  };
  if (type === "date" || type === "month") {
    // The control only accepts its own ISO form and blanks anything else: write that, and read it back.
    const iso = isoFor(type, v);
    if (iso === null) return { ok: false, reason: "no_option" };
    const before = (el as HTMLInputElement).value;
    const res = keptResult(await writeKept(el as HTMLInputElement, iso, sameKept));
    return dismissDialog(res, sameKept, iso, before);
  }
  const long = tooLong(el, v, "answer");
  if (long) return { ok: false, reason: "too_long", detail: long };
  if (v === "") { setText(el as HTMLInputElement, v); return dismissDialog({ ok: true }); }
  const before = (el as HTMLInputElement).value;
  const res = keptResult(await writeKept(el as HTMLInputElement, v, textKept));
  return dismissDialog(res, textKept, v, before);
}

/** Fill one field with a chosen match (from matchField, or a suggestion the user picked). */
export interface FillOptions {
  /** Replace values the user already typed. */
  overwrite?: boolean;
  /** Let a search-as-you-type input be typed into when its list has no matching option. Off by default: the site may run its own query. */
  typeahead?: boolean;
  /** Type the owner's saved city (and only that) into a search box that is a city field, where `typeahead` is off. The pick fills yellow. */
  typeCity?: boolean;
  /** The places a saved city may be widened to ("City, State") to pick among a city search's options; fillAll sets it from the bank. Only the pick uses it: the typed text stays the bare city. */
  cityPlaces?: (city: string) => string[];
  /** The owner's saved country, to disambiguate shared phone calling codes ("United States (+1)" vs "Canada (+1)"); fillAll resolves it from contacts or the bank. */
  country?: string;
  /** The page's host, which a search box found empty-until-typed is remembered under. fillAll fills it from its own `host`. */
  host?: string;
  /** Where search boxes found empty-until-typed are remembered; chrome.storage.local by default. */
  searchBoxes?: SearchMemo;
  /** Per-fill collector for empty-list search boxes; when set, memo writes are deferred until `flush()`. */
  emptyLists?: EmptyListCollector;
  /**
   * The resume chosen for this job, asked for only when the form has a resume input, and at most
   * once per fill. Without it every file input is left alone ("untouchable").
   */
  resume?: () => Promise<ResumeFetch>;
  /** How long a file put into a Workday upload widget is waited on to show (default UPLOAD_CONFIRM_MS). */
  uploadMs?: number;
  /** Epoch ms the fill's deadline (FILL_SOFT_MS) comes: an upload wait ends by it. Absent: only uploadMs bounds the wait. */
  until?: number;
  /** The used cover letter for this posting. A missing letter is not replaced with the resume. */
  cover?: () => Promise<CoverFetch>;
  /** The page's posting key. A review answer fills only when it was saved for this key. */
  pageKey?: string | null;
  /** Matches already computed for these refs (coverageOf's `matches`); fillAll matches only the refs missing from it. */
  matches?: Map<FieldRef, Match | null>;
  /**
   * Jarvis contact values. A known contact label is filled from get, in code; when get
   * did not run, from the answer bank as without Jarvis (not_run only when the bank has none).
   * An unmatched text field may ask choose, at most MAX_CONTACT_ASKS times.
   * Absent: Fill uses only the answer bank, as before.
   */
  contacts?: {
    get(key: string): Promise<ContactGet>;
    choose(label: string, kind: string): Promise<ContactChoice>;
  };
  /**
   * A combobox whose saved value maps onto none of the options it shows: the option that value means, or null
   * (similar.ts optionPicker: an on-device embedding, gated and bounded there). The fill is then yellow, saying so.
   * Absent: such a field is left for the person, as before.
   */
  pickOption?: (value: string, options: readonly string[], field: FieldInfo) => Promise<string | null>;
  /** The prompt drive time this fill has used (one per fill, shared by its rounds); absent: each field has its own. */
  promptBudget?: PromptBudget;
  /** Wraps the drive of a Workday prompt so the caller's clock can leave its time out of the rounds budget, as it does the meaning wait. */
  excluding?: <T>(wait: Promise<T>) => Promise<T>;
  /** Called once for each field fillAll handles, after the pass, with its outcome and the milliseconds it took. Never carries a value. */
  onField?: (ref: FieldRef, outcome: FillOutcome, ms: number) => void;
  /**
   * Called once, at the moment the first field of this pass was written (its outcome is filled), inside the loop and so
   * before the late-write check and before onField. A fill report's firstWrite reads the clock here. Never carries a value.
   */
  onWritten?: () => void;
  /**
   * Fields `early` says yes to are filled first; then `hold` is awaited (told how many of them were filled); then the rest,
   * in the same order they would have had: one pass, one undo, one read of what each write left, one outcome array. Used while
   * the meaning phase runs (similar.ts awaitsMeaning): what it cannot change is written without waiting for it. Both are needed
   * for the split; with only one of them the order is unchanged, and the wait is skipped when no field is left for after it.
   * A county or state `early` says yes to still waits for the hold when a country or county above it does not (placeLevel).
   * A throw from `hold` is the same as its end.
   */
  early?: (ref: FieldRef) => boolean;
  hold?: (early: { filled: number }) => Promise<unknown>;
  /**
   * One allowance for contacts.choose that outlives a single fillAll (the rounds of one Fill share it): replaces the
   * per-call MAX_CONTACT_ASKS count. fillAll decrements chooseLeft per ask and chooseMsLeft by the time each took, asks no
   * more once either reaches zero, and sets `down` on the first "not_run" answer so no later field or round asks again.
   */
  chooseBudget?: ChooseBudget;
  /** Filled in by fillAll: how many contacts calls it made and how long they took. */
  calls?: FillCalls;
  /** The clock for timing (milliseconds); defaults to performance.now. */
  now?: () => number;
}

export interface ChooseBudget { chooseLeft: number; chooseMsLeft: number; down?: boolean; /** The host has no Jarvis behind it (contacts.ts absent): what is not answered is a new question. */ absent?: boolean }

export interface FillCalls { get: number; getMs: number; choose: number; chooseMs: number }

// --- undo ---------------------------------------------------------------------------------------

/** What it takes to put a field back as it was before Fill wrote it, or null when it cannot be done safely. */
/**
 * An undo closure: a Workday date part is put back through the keystrokes its write took, which is awaited and says whether every
 * part shows its old value again. `stop`: the person's own input reached the field meanwhile, so no further part is written.
 */
type Restore = (stop?: () => boolean) => void | boolean | Promise<boolean>;

/**
 * What each part of a split date holds as the person sees it: its combobox value, its input's value, or, for a Workday part
 * whose input reads "" while its display box shows digits (the box is the widget's state), those digits. What Fill's rollback and Undo put back.
 */
function shownValues(ref: FieldRef): string[] {
  return ref.els.map(e => {
    if (isComboPart(e)) return readWidgetValue(e)[0] ?? "";
    const v = (e as HTMLInputElement).value ?? "";
    const d = v === "" && e.localName === "input" ? partDisplay(e) : null;
    return d ? shownDigits(d) : v;
  });
}

export function restoreFor(ref: FieldRef): Restore | null {
  const els = ref.els;
  const el = els[0]!;
  switch (ref.widget) {
    // A Workday prompt goes back by deleting the chips Fill adds. An editable dialog input goes back via setText.
    // Any other widget Fill drove by clicking its options has no safe way back: clicking again chooses, it does not clear.
    case "combobox": {
      if (isPromptInput(el)) return promptRestore(el);
      if (isEditableDialogInput(el)) {
        const was = (el as HTMLInputElement).value;
        return () => { setText(el as HTMLInputElement, was); };
      }
      return null;
    }
    case "aria-radio": {
      const was = els.map(isAriaOn);
      // A [role=radio] group cannot be toggled back to blank by clicking: only restore when a prior option was active
      // or the group uses aria-pressed toggle buttons (which can be clicked off).
      if (!was.some(Boolean) && !els.some(e => e.getAttribute("aria-pressed") !== null)) return null;
      return () => {
        for (let i = 0; i < els.length; i++) {
          if (was[i] && !isAriaOn(els[i]!)) realClick(els[i]!);
        }
        for (let i = 0; i < els.length; i++) {
          if (!was[i] && isAriaOn(els[i]!) && els[i]!.getAttribute("aria-pressed") !== null) realClick(els[i]!);
        }
      };
    }
    case "aria-checkbox": {
      const attr = ariaStateAttr(el);
      const was = el.getAttribute(attr) === "true";
      return () => { if ((el.getAttribute(attr) === "true") !== was) realClick(el); };
    }
    case "contenteditable": {
      const was = el.textContent ?? "";
      return () => { if (was === "") { el.textContent = ""; fire(el, "input"); } else setEditable(el, was); };
    }
    case "split-date": case "split-phone": {
      const shown = shownValues(ref);
      const initialDisplays = els.map(p => (isComboPart(p) ? rawComboDisplay(p) : ""));
      if (els.some(p => isComboPart(p)) || (ref.widget === "split-date" && els.some(p => p.localName === "input" && partDisplay(p) !== null))) {
        return async (stop?: () => boolean) => MultiPartCoordinator.restoreAll(ref, shown, initialDisplays, stop);
      }
      const was = els.map(p => (p as HTMLInputElement).value);
      return (stop?: () => boolean) => {
        for (let i = els.length - 1; i >= 0; i--) {
          if (stop?.()) return false;
          const p = els[i]!;
          if (!p.isConnected) continue;
          if (p.localName === "select") { (p as HTMLSelectElement).value = was[i]!; fire(p, "input"); fire(p, "change"); }
          else setText(p as HTMLInputElement, was[i]!);
        }
        return els.every((p, i) => partReads(p, was[i]!));
      };
    }
    default: break;
  }
  if (el.localName === "select") {
    const s = el as HTMLSelectElement;
    const was = Array.from(s.options).map(o => o.selected);
    return () => {
      if (s.multiple) Array.from(s.options).forEach((o, i) => { o.selected = was[i] ?? false; });
      else s.selectedIndex = was.indexOf(true);
      fire(s, "input"); fire(s, "change");
    };
  }
  if (ref.info.kind === "radio" || ref.info.kind === "checkbox") {
    const members = els as HTMLInputElement[];
    const was = members.map(m => m.checked);
    return () => members.forEach((m, i) => {
      if (m.checked === was[i]) return;
      if (m.type === "checkbox" || was[i]) byFill(() => m.click()); // a click is how sites listen; a radio cannot be clicked off
      else { m.checked = false; fire(m, "input"); fire(m, "change"); }
    });
  }
  const was = (el as HTMLInputElement).value;
  return () => { setText(el as HTMLInputElement, was); };
}

/** One field Fill wrote: enough to record it and, if asked, to put it back. */
interface Written {
  ref: FieldRef;
  key: string;
  review: boolean;
  /** Yellow for an embedding's reading, not for the answer (Match.meaning). */
  meaning?: true;
  /** How the answer was matched (FillMatch.via), persisted in FillRecord for post-fill reports. */
  via?: MatchVia;
  /** Numeric match score when available (FillMatch.score); omitted for contact fills without a score. */
  score?: number;
  /** The field's value before Fill wrote it. */
  before: string[];
  restore: Restore | null;
  /** What the field held right after Fill wrote it (set by remember). */
  after: string[];
  /** What the field read the moment its write returned, and the person-event count then (stampWrite): see remember. */
  wrote?: { value: string[]; seq: number };
  /** The person-event count as Fill began writing the field (stampWrite). */
  seq0?: number;
  /** The draft count (draftSeq) as Fill began writing the field: a draft inserted since replaced the write (remember). */
  draft0?: number;
  /** The person edited the field while Fill was writing it: it is theirs (stampWrite, remember). */
  during?: true;
  /** The person edited the field after its write returned, before remember() ran. */
  userEdited?: true;
  /** The Match used to fill this field, so the post-fill guard can re-apply it once if a portal wipes it. */
  match?: Match;
  /** Set for a write made in a hidden tab, whose "kept" is provisional until confirmLate has read it again. */
  recheck?: () => boolean;
}

const hasNonBlank = (vals: readonly string[]): boolean => vals.some(v => v.trim() !== "");

/** Snapshot of a non-user-edited filled field for the post-fill reconciliation guard. */
export interface GuardedWrite {
  ref: FieldRef;
  key: string;
  review: boolean;
  meaning?: true;
  expected: readonly string[];
  match: Match;
}

/** Snapshot of fields written in the current fill that are eligible for post-fill reconciliation. */
export function recentGuardedWrites(): GuardedWrite[] {
  const out: GuardedWrite[] = [];
  for (const w of lastFill) {
    if (w.during || w.userEdited || !w.match) continue;
    const expected = w.wrote && hasNonBlank(w.wrote.value) ? w.wrote.value : w.after;
    if (!hasNonBlank(expected)) continue;
    out.push({
      ref: w.ref,
      key: w.key,
      review: w.review,
      ...(w.meaning ? { meaning: true as const } : {}),
      expected: [...expected],
      match: w.match,
    });
  }
  return out;
}

/** Drafts inserted so far, and the count and field at each element's latest one (insertDraft): the test for a draft newer than Fill's write. */
let draftSeq = 0;
const draftAt = new WeakMap<Element, { seq: number; ref: FieldRef }>();
/**
 * The draft insertDraft wrote into one of `els` after the draft count was `seq`, if any. `owns`: it still holds the field by
 * readback's own rule (draftHeld: the field reads the draft's text, or the person edited it). A draft that does not own it was put
 * back by the page and is gone. The one ownership rule for writeKept (retry or stop) and remember (record or leave).
 */
function draftSince(els: readonly Element[], seq: number): { ref: FieldRef; owns: boolean } | undefined {
  for (const e of els) {
    const d = draftAt.get(e);
    if (d !== undefined && d.seq > seq) return { ref: d.ref, owns: draftHeld(d.ref) === true };
  }
  return undefined;
}
/** A draft the page reverted: its draft tags, its person-edit mark and its draft count go, so readback judges the field as Fill's. */
function dropDraft(ref: FieldRef): void {
  for (const e of ref.els) {
    for (const a of ["data-vani-draft", "data-vani-draft-text", DRAFT_VALUE_ATTR]) e.removeAttribute(a);
    draftAt.delete(e);
  }
  clearDraftUserEdit(ref);
}

/** The last fill's writes, so "Undo fill" can put them back. Bounded to one fill (beginFill) and to the scan's field cap. */
let lastFill: Written[] = [];
const MAX_UNDO = 500;

/**
 * A new fill starts: the one before it can no longer be undone.
 * A fill that is already recording keeps its undo; the caller rejects the second fill instead of starting it.
 */
export function beginFill(): void {
  if (fillAlreadyRecording()) return;
  notifyFillTeardown();
  noteFillRecording();
  lastFill = [];
}

/** Every control the last fill wrote and has not yet been undone: what an entry's undo tells from a person's own typing. */
export function filledElements(): Set<Element> {
  return new Set(lastFill.flatMap(w => w.ref.els));
}

/** How many fields the last fill wrote and has not yet been undone. */
export function undoCount(): number {
  return lastFill.length;
}

/**
 * The person's own input in a field while a Fill pass runs. Each trusted keydown, input, paste, drop, change or pointerdown is
 * counted, and the count kept on the control it reached, on the Workday date wrapper around it (its display boxes and calendar
 * icon are not the input) and on the combobox or editable root it is in. Fill's own key and click events are synthetic
 * (untrusted); its focus moves are trusted but are not among these types.
 */
let personSeq = 0;
const personAt = new WeakMap<object, number>();
/** The same, for the events that can change a value (every type but pointerdown). */
const personEditAt = new WeakMap<object, number>();
const PERSON_EVENTS = ["keydown", "input", "paste", "drop", "change", "pointerdown"] as const;
/**
 * Known residual: an event in a popup the page put outside its field (a combobox's listbox elsewhere in the page, the calendar a
 * Workday date's icon opens) is counted on the popup only, not on the field it changes. A combobox names its listbox (aria-controls),
 * but no test here can check a fix yet: the test DOM that sends trusted events cannot drive a combobox fill, and the one that drives
 * comboboxes sends no trusted events. A Workday calendar names nothing in any markup seen. So a pick made there after Fill wrote the
 * field and before its pass ends is recorded as Fill's value, and Undo may put it back.
 */
function notePerson(ev: Event): void {
  // A trusted event fired inside one of Fill's own calls (byFill: its click on a checkbox or radio, its execCommand) is Fill's write.
  // Any other trusted input or change is the person's, with or without a key or pointer press (voice control, a browser's autofill).
  if (!ev.isTrusted || fillActing()) return;
  const t = ev.composedPath()[0] as Element | undefined;
  if (!t?.closest) return;
  const seq = ++personSeq;
  const edit = ev.type !== "pointerdown";
  const at = (o: Element | null): void => { if (!o) return; personAt.set(o, seq); if (edit) personEditAt.set(o, seq); };
  at(t);
  at(t.closest(WD_DATE_WRAPPER));
  at(t.closest("[role=combobox], [contenteditable=true], [contenteditable='']"));
}
/** Passes watching each document now: its listeners go only when the last one ends (passes overlap: a panel's fillRef inside a fillAll's hold). */
const watchers = new WeakMap<Document, number>();
/** How many running passes watch `doc` for the person's input (0 once every pass has ended). */
export function personWatchers(doc: Document): number {
  return watchers.get(doc) ?? 0;
}
/**
 * Listen for the person's input in the documents of `refs` until the returned function is called (once; later calls do nothing).
 * The listener is one shared function, so a browser ignores a second identical registration: each document's listeners are added
 * by its first watcher and removed by its last. Known residual, kept on purpose: a field the person only clicks, which a later write
 * in the same pass then changes, is recorded with Fill's written value rather than its end-of-pass value, so Undo counts it edited
 * rather than restored.
 */
function watchPerson(refs: readonly FieldRef[]): () => void {
  const docs = new Set<Document>();
  // A document that cannot be listened to (no addEventListener) is not watched: its fields keep the end-of-pass read.
  for (const r of refs) for (const e of r.els) if (typeof e.ownerDocument?.addEventListener === "function") docs.add(e.ownerDocument);
  for (const d of docs) {
    const n = watchers.get(d) ?? 0;
    if (n === 0) for (const type of PERSON_EVENTS) d.addEventListener(type, notePerson, true);
    watchers.set(d, n + 1);
  }
  let ended = false;
  return () => {
    if (ended) return;
    ended = true;
    for (const d of docs) {
      const n = (watchers.get(d) ?? 1) - 1;
      if (n <= 0) { watchers.delete(d); for (const type of PERSON_EVENTS) d.removeEventListener(type, notePerson, true); }
      else watchers.set(d, n);
    }
  };
}
/**
 * What `w`'s field reads as its write returns: what Fill wrote, before anything later in the pass. A write waits on the page
 * (a kept-text check, a date part's box), so the person can type in the field before it returns: an edit of theirs since the write
 * began (w.seq0) makes the field theirs (w.during), and the value read now is never taken for Fill's.
 */
function stampWrite(w: Written): void {
  if (w.seq0 !== undefined && personSince(w.ref, w.seq0, true)) { w.during = true; return; }
  try { w.wrote = { value: readRefValue(w.ref), seq: personSeq }; } catch { /* unreadable now: remember reads it at the end */ }
}
/** Whether the person's own input (`edits`: one that can change a value) reached `ref` after event count `seq`. */
function personSince(ref: FieldRef, seq: number, edits = false): boolean {
  if (personSeq <= seq) return false;
  const map = edits ? personEditAt : personAt;
  const after = (o: Element | null): boolean => o !== null && (map.get(o) ?? 0) > seq;
  return ref.els.some(e => after(e) || after(e.closest(WD_DATE_WRAPPER)) || after(e.closest("[role=combobox], [contenteditable=true], [contenteditable='']")));
}

/**
 * Record each field Fill wrote (extract.recordFill) and keep it for undo. A field is recorded as it reads at the end of the pass,
 * so one a later write changed (a country resetting its state) is recorded as it ended up. The exception is a field the person
 * typed in after Fill wrote it: what Fill wrote is recorded, never the person's value, so their edit reads as their own (a
 * correction) and Undo leaves it alone.
 */
function remember(ws: Written[]): void {
  for (const w of ws) {
    // The person typed in it while Fill wrote it: it is theirs. Not recorded as Fill's, not Undo's to put back, and unoutlined.
    if (w.during) { const target = markTarget(w.ref); unmark(target); marked.delete(target); continue; }
    // A draft inserted after Fill began writing (Draft while the pass held on another field) that still holds the field replaced
    // Fill's value: the field is the draft's, as insertDraft left it (tags, outline, no fill record). Not recorded as Fill's, and
    // not Undo's to put back. One the page reverted is gone (draftSince): its tags go. The field is Fill's again only if the page put
    // back what Fill wrote (w.wrote); any other value is the page's, never recorded as Fill's (Undo would clear it as Fill's) and
    // unoutlined. A write whose value was never read (no w.wrote) cannot show that, so it is left too.
    const d = w.draft0 !== undefined ? draftSince(w.ref.els, w.draft0) : undefined;
    if (d?.owns === true) continue;
    if (d) {
      dropDraft(d.ref);
      let fills = false;
      try { fills = w.wrote !== undefined && sameValues(readRefValue(w.ref), w.wrote.value); } catch { /* unreadable: not Fill's */ }
      if (!fills) { const target = markTarget(w.ref); unmark(target); marked.delete(target); continue; }
    }
    try {
      const now = readRefValue(w.ref);
      const theirs = w.wrote !== undefined && personSince(w.ref, w.wrote.seq) && !sameValues(now, w.wrote.value);
      if (theirs) w.userEdited = true;
      const stamped = w.wrote !== undefined && hasNonBlank(w.wrote.value) ? w.wrote.value : undefined;
      const toRecord = stamped && (theirs || !hasNonBlank(now)) ? stamped : now;
      const match = w.via !== undefined || w.score !== undefined
        ? { ...(w.via !== undefined ? { via: w.via } : {}), ...(w.score !== undefined ? { score: w.score } : {}) }
        : undefined;
      w.after = recordFill(w.ref, w.key, w.review, w.meaning === true, toRecord, match);
    } catch { continue; } // an unreadable field is a field never claimed as Vani's own
    // Fill's value replaced whatever draft the field held: it is Fill's now, so the draft tags and the person's edit of the draft
    // go (as Undo does), or readback would judge Fill's value as that draft. Suggest's fillChoice re-tags its own draft after this.
    for (const e of w.ref.els) for (const a of ["data-vani-draft", "data-vani-draft-text", DRAFT_VALUE_ATTR]) e.removeAttribute(a);
    clearDraftUserEdit(w.ref);
    lastFill.push(w);
  }
  if (lastFill.length > MAX_UNDO) lastFill = lastFill.slice(lastFill.length - MAX_UNDO);
}

export interface UndoReport {
  /** Fields put back as they were, outline and record removed. */
  restored: number;
  /** Fields the person has changed since: left exactly as they are. */
  edited: number;
  /** Fields Fill wrote that cannot be put back (a dropdown it drove) or did not go back; they still hold Vani's value. */
  manual: number;
  /** Fields no longer on the page. */
  gone: number;
}

/**
 * Put back what the last fill wrote, in the fields that still hold exactly that. A field the person
 * has edited since is never touched, whatever it holds. Each restored field loses its outline and its
 * record. The last fill is spent afterwards: a second call undoes nothing. `onRestored` is told each field put back, so
 * a caller that committed that write for saving (Review's Apply) can take the commit back.
 */
export function undoFill(onRestored?: (ref: FieldRef, meta?: FillMatch) => void, onEdited?: (ref: FieldRef) => void): Promise<UndoReport> {
  notifyFillTeardown();
  // One pass, as Fill's own: a Workday date goes back by focusing its parts, and those focus moves are not the person's.
  return asFillPass(() => undoPass(onRestored, onEdited));
}

async function undoPass(onRestored?: (ref: FieldRef, meta?: FillMatch) => void, onEdited?: (ref: FieldRef) => void): Promise<UndoReport> {
  const todo = lastFill;
  lastFill = [];
  const report: UndoReport = { restored: 0, edited: 0, manual: 0, gone: 0 };
  const attempted: Array<{ w: Written; seq: number; put?: boolean; snap?: string }> = [];
  // A Workday date's put-back waits on the page: the person's own input in a field meanwhile stops it and leaves the field theirs.
  // The watch runs through the final check below: an edit after a field's put-back, while Undo waits on a later one, is theirs too.
  const unwatch = watchPerson(todo.map(w => w.ref));
  try {
    for (const w of todo) {
      try {
        if (w.ref.els.some(e => !e.isConnected)) { report.gone++; continue; }
        if (!sameValues(readRefValue(w.ref), w.after)) { report.edited++; onEdited?.(w.ref); continue; }
        if (!w.restore) { report.manual++; continue; }
        fillTouching(w.ref);
        const seq = personSeq;
        const theirs = (): boolean => personSince(w.ref, seq, true);
        const putting = w.restore(theirs);
        const put = putting instanceof Promise ? await putting : undefined; // only a Workday date's keystroke put-back is waited for
        if (theirs()) { report.edited++; onEdited?.(w.ref); continue; }
        // A Workday date: what its inputs and boxes show as its put-back returns, for the final check (a pick in its calendar popup
        // changes it with no event on the date itself).
        const snap = put === undefined ? null : shownSnapshot(w.ref);
        attempted.push(put === undefined ? { w, seq } : { w, seq, put, ...(snap !== null ? { snap } : {}) });
      } catch { report.manual++; }
    }
    if (attempted.length > 0) await settle(attempted[0]!.w.ref.els[0]!); // a widget answers a click a moment later
    for (const { w, seq, put, snap } of attempted) {
      // The person entered the field after Undo put it back (while it waited on another): theirs, never reported restored, and
      // never made the tracker's untouched baseline (putBackDone). A date that no longer shows what was put back is changed too, by
      // whatever changed it (a calendar pick fires nothing on the date): it is judged by what it shows, not by who was seen.
      if (personSince(w.ref, seq, true) || changedSince(w.ref, snap)) { report.edited++; onEdited?.(w.ref); continue; }
      await verifyUndone(w, put);
    }
  } finally { unwatch(); }
  return report;

  async function verifyUndone(w: Written, put: boolean | undefined): Promise<void> {
    let back = false;
    const first = w.ref.els[0]!;
    // A Workday prompt removes a chip a little after its charm is clicked.
    if (isPromptInput(first)) { try { await waitFor(() => sameValues(readRefValue(w.ref), w.before), PROMPT_TIMING.chip, widgetRoots(first)); } catch { /* read below */ } }
    // A Workday date is back only when its boxes show what they showed before (put, judged part by part by the boxes) and its
    // inputs agree with them; any other field when it reads what it read before.
    try { back = put !== undefined ? put && displaysAgree(w.ref) : sameValues(readRefValue(w.ref), w.before) && displaysAgree(w.ref); } catch { /* counted below */ }
    // A Workday date Undo could not put back holds a value nobody entered: the tracker is told (not settled). Its Fill record stays.
    if (!back) { report.manual++; if (put !== undefined) putBackDone(w.ref, false); return; }
    const meta = fillMatch(w.ref.els[0]);
    const target = markTarget(w.ref);
    unmark(target);
    marked.delete(target);
    forgetFill(w.ref);
    putBackDone(w.ref);
    // A Suggest answer filled here was tagged a draft, and a Review apply tagged with its answer or as the provider's;
    // with it undone, what the person writes next is their own.
    for (const e of w.ref.els) for (const a of ["data-vani-draft", "data-vani-draft-text", DRAFT_VALUE_ATTR, AI_ATTR, ANSWER_OF_ATTR]) e.removeAttribute(a);
    clearDraftUserEdit(w.ref);
    report.restored++;
    onRestored?.(w.ref, meta);
  }
}

// --- the fill of one field -------------------------------------------------------------------------

async function fillTracked(ref: FieldRef, m: Match, opts: FillOptions): Promise<{ outcome: FillOutcome; written?: Written }> {
  const label = ref.info.label;
  const key = m.answer.key;
  const no = (outcome: FillOutcome) => ({ outcome });
  if (ref.info.kind === "file" || ref.info.kind === "password") return no({ label, filled: false, reason: "untouchable" });
  if (ref.manual) return no({ label, filled: false, reason: "manual", key });
  if (ref.els.some(e => !e.isConnected)) return no({ label, filled: false, reason: "detached", key });
  try {
    if (!opts.overwrite && hasValue(ref)) return no({ label, filled: false, reason: "has_value", key });
    // From here Fill writes the field: a field it only visits and leaves (above) is never marked as one it is writing.
    fillTouching(ref);
    const seq0 = personSeq;
    const draft0 = draftSeq;
    let before: string[] = [];
    let restore: Restore | null = null;
    try { before = readRefValue(ref); restore = restoreFor(ref); } catch { /* nothing to put back: undo reports it by hand */ }
    const city = opts.typeCity === true && isCityPicker(ref.info);
    const typing: Typing = {
      city, cityField: isCityPicker(ref.info), memo: opts.searchBoxes ?? searchBoxes, ...(opts.emptyLists ? { emptyLists: opts.emptyLists } : {}), host: opts.host ?? ref.els[0]?.ownerDocument?.location?.hostname ?? "",
      overwrite: opts.overwrite === true, budget: opts.promptBudget ?? newPromptBudget(), ...(opts.excluding ? { excluding: opts.excluding } : {}),
      edited: () => personSince(ref, seq0, true),
      ...(opts.cityPlaces ? { places: opts.cityPlaces } : {}),
      ...(opts.country ? { country: opts.country } : {}),
    };
    const r = await fillOne(ref, m, opts.typeahead === true || city, opts.pickOption, typing);
    if (r.reason === "too_long" && r.detail) {
      // Left empty on purpose: outline it, so the person sees the field was not answered and why.
      mark(ref, true, r.detail);
      return no({ label, filled: false, reason: "too_long", detail: r.detail, key });
    }
    if (!r.ok) return no({ label, filled: false, reason: r.reason ?? "no_option", ...(r.detail ? { detail: r.detail } : {}), ...(r.code ? { code: r.code } : {}), ...(r.options !== undefined ? { options: r.options } : {}), ...(r.retryable ? { retryable: true } : {}), ...(r.mutated ? { mutated: true } : {}), key });
    const review = m.review || r.review === true;
    // Yellow only for an embedding's reading (Match.meaning, or a pick made while the list was open for a match that was
    // not already yellow): the answer behind it is not demoted when the fill comes back unchanged (bank.mergeCapture).
    const meaning = m.meaning === true || (r.meaning === true && !m.review);
    mark(ref, review, r.detail ?? `${m.via} ${m.score.toFixed(2)}: ${key}` + (m.note ? `. ${m.note}` : "")); // a part left out for its limit, or why an answer needs a look, says so on the page
    return { outcome: { label, filled: true, via: m.via, score: m.score, review, key, ...(r.review === true ? { check: true } : {}), ...(r.options !== undefined ? { options: r.options } : {}) }, written: { ref, key, review, ...(meaning ? { meaning: true as const } : {}), via: m.via, score: m.score, before, restore, after: [], seq0, draft0, match: m, ...(r.recheck ? { recheck: r.recheck } : {}) } };
  } catch {
    // An exception anywhere in the drive: the field is left as it was, and the report says so (never the page's own message).
    return no({ label, filled: false, reason: "manual", code: "fill_error", key });
  }
}

export async function fillRef(ref: FieldRef, m: Match, opts: FillOptions = {}): Promise<FillOutcome> {
  return asFillPass(async () => {
    const unwatch = watchPerson([ref]);
    try {
      const { outcome, written } = await fillTracked(ref, m, opts);
      if (!written) return outcome;
      stampWrite(written);
      if ((await confirmLate([written])).size > 0) return revertedOutcome(outcome);
      remember([written]);
      return outcome;
    } finally { unwatch(); }
  });
}

/**
 * Put a model draft into a free-text field, marked yellow and tagged so that,
 * when the form is saved, the answer is stored for review (never as a
 * confident answer). Text fields only; overwrites only with the user's say-so.
 */
export function insertDraft(ref: FieldRef, text: string, opts: { overwrite?: boolean } = {}): FillOutcome {
  const label = ref.info.label;
  const el = ref.els[0];
  const textual = ref.info.kind === "text" || ref.info.kind === "textarea" || ref.widget === "contenteditable";
  if (!el || !textual || ref.els.length !== 1) return { label, filled: false, reason: "untouchable" };
  if (!el.isConnected) return { label, filled: false, reason: "detached" };
  if (!opts.overwrite && hasValue(ref)) return { label, filled: false, reason: "has_value" };
  if (ref.widget === "contenteditable") {
    if (!setEditable(el, text)) return { label, filled: false, reason: "manual" };
  } else {
    const long = tooLong(el, text, "draft");
    if (long) return { label, filled: false, reason: "too_long", detail: long };
    // Not awaited (callers take the outcome at once), so only a page that puts its own value back inside the
    // write is caught here; one that reverts a frame later is not (Fill's own writes wait for that).
    const input = el as HTMLInputElement;
    const before = input.value;
    const wrote = setText(input, text);
    if (!textKept(input.value, wrote, before)) {
      const again = setTextAsTyped(input, text);
      if (!textKept(input.value, again, before)) return { label, filled: false, reason: "manual", detail: KEPT_NOT };
    }
  }
  // The draft replaced whatever an earlier Fill wrote: its record goes, so the draft alone decides readback and capture.
  forgetFill(ref);
  clearDraftUserEdit(ref);
  draftAt.set(el, { seq: ++draftSeq, ref });
  el.setAttribute("data-vani-draft", "1");
  el.setAttribute("data-vani-draft-text", text);
  pinDraftValue(ref, text); // the value the page accepted, when it is not `text` as written: draftHeld compares against it
  mark(ref, true, "draft: review before you submit");
  return { label, filled: true, review: true };
}

/** Bounded retention window for non-Workday file inputs without an immediate preview. */
const NON_WORKDAY_RETENTION_MS = 250;

/**
 * Unified upload lifecycle controller: puts a file into an input through DataTransfer, observes composed roots
 * (open/closed shadow roots + document) for verified DOM acceptance or bounded retention, and marks transient
 * failures so callers can retry safely. Never logs file names or PDF bytes.
 */
async function putFile(el: HTMLInputElement, name: string, bytes: Uint8Array, opts: FillOptions): Promise<"taken" | "unconfirmed" | "refused"> {
  const w = winOf(el);
  try {
    const dt = new w.DataTransfer();
    dt.items.add(new w.File([bytes.slice()], name, { type: "application/pdf" }));
    el.files = dt.files;
  } catch {
    return "refused";
  }
  const got = el.files?.[0];
  if (el.files?.length !== 1 || !got || got.name !== name || got.size !== bytes.length) return "refused";
  const widget = uploadRoot(el);
  const before = widget ? uploadSnapshot(widget) : null;
  const beforePreviews = !widget ? snapshotUploadPreviews(el) : null;
  noteUploadPending(el);
  fire(el, "input");
  fire(el, "change");
  const kept = (): number => el.files?.length ?? 0; // read again: the page may have emptied the input since it was set
  const roots = composedRootsFor(el);
  const waitMs = uploadWaitMs(opts.uploadMs ?? UPLOAD_CONFIRM_MS, opts.until, Date.now());
  if (!widget || !before) {
    const started = Date.now();
    await settle(el);
    const previews = beforePreviews ?? new Map<Element, string>();
    if (hasNewUploadedPreview(el, previews)) {
      setUploadState(el, "confirmed");
      return "taken";
    }
    if (kept() > 0) {
      // Wait for either verified DOM preview acceptance or async clearing within a bounded retention window.
      const retentionMs = Math.min(waitMs, NON_WORKDAY_RETENTION_MS);
      const changed = waitFor(() => hasNewUploadedPreview(el, previews) || kept() === 0, retentionMs, roots);
      await (opts.excluding ? opts.excluding(changed) : changed);
      if (hasNewUploadedPreview(el, previews)) {
        setUploadState(el, "confirmed");
        return "taken";
      }
      if (kept() > 0) {
        setUploadState(el, "confirmed");
        return "taken";
      }
    }
    const remainingMs = Math.max(0, waitMs - (Date.now() - started));
    const wait = waitFor(() => hasNewUploadedPreview(el, previews), remainingMs, roots);
    if (await (opts.excluding ? opts.excluding(wait) : wait)) {
      setUploadState(el, "confirmed");
      return "taken";
    }
    if (kept() === 0) {
      setUploadState(el, "refused");
      return "refused";
    }
    setUploadState(el, "unconfirmed");
    return "unconfirmed";
  }
  const wait = waitFor(() => { const root = widget.isConnected ? widget : uploadRoot(el); return root !== null && uploadChanged(root, before, el); }, waitMs, roots);
  if (await (opts.excluding ? opts.excluding(wait) : wait)) {
    setUploadState(el, "confirmed");
    return "taken";
  }
  if (kept() === 0) {
    setUploadState(el, "refused");
    return "refused";
  }
  setUploadState(el, "unconfirmed");
  return "unconfirmed";
}

const fileStillShown = (el: HTMLInputElement): (() => boolean) => () => (el.files?.length ?? 0) > 0 || hasUploadedPreview(el);

/**
 * Any file input with an active pending upload, Workday widget upload, or async-cleared non-Workday upload keeps it,
 * overwrite or not, until cleared or refused. A native non-Workday input still holding a local FileList can be atomically
 * replaced when overwrite is explicitly requested.
 */
const holdsFile = (ref: FieldRef, el: HTMLInputElement, opts: FillOptions): boolean => {
  if (uploadItems(el) > 0) return true;
  if (uploadWasSent(el, fileStillShown(el))) {
    if (!opts.overwrite || uploadRoot(el) !== null || getUploadState(el) === "pending" || (el.files?.length ?? 0) === 0) {
      return true;
    }
  }
  return !opts.overwrite && hasValue(ref);
};

/**
 * Put the chosen resume into a file input and read it back: a page that drops the file is "refused", never "filled". Outlined yellow,
 * with the file name, so the owner checks which version went in before submitting.
 */
async function attachResume(ref: FieldRef, get: () => Promise<ResumeFetch>, opts: FillOptions): Promise<FillOutcome> {
  const label = ref.info.label;
  const el = ref.els[0] as HTMLInputElement | undefined;
  if (!el || ref.els.length !== 1) return { label, filled: false, reason: "untouchable" };
  if (!el.isConnected) return { label, filled: false, reason: "detached" };
  if (holdsFile(ref, el, opts)) return { label, filled: false, reason: "has_value" };
  const r = await get();
  if (!r.ok) return { label, filled: false, reason: r.reason, detail: r.detail };
  if (!el.isConnected) return { label, filled: false, reason: "detached" };
  if (holdsFile(ref, el, opts)) return { label, filled: false, reason: "has_value" }; // one appeared while the file was fetched
  const res = await putFile(el, r.name, r.bytes, opts);
  if (res === "refused") return { label, filled: false, reason: "refused", detail: PAGE_REFUSED_FILE, retryable: true };
  el.setAttribute("data-vani-file", `${r.name}\t${r.bytes.length}`);
  noteVaniAttach(el);
  const when = r.pickedAt ? `, chosen ${r.pickedAt.slice(0, 10)}` : "";
  if (res === "unconfirmed") {
    mark(ref, true, `resume: ${r.name}${when}. Check the upload: the page has not shown the file yet`);
    return { label, filled: true, review: true, check: true, retryable: true };
  }
  mark(ref, true, `resume: ${r.name}${when}. Check it is the version for this job`);
  return { label, filled: true, review: true };
}

/** The used letter, put in and confirmed the same way as a resume. A missing or refused file is never the resume. */
async function attachCover(ref: FieldRef, get: () => Promise<CoverFetch>, opts: FillOptions): Promise<FillOutcome> {
  const label = ref.info.label;
  const el = ref.els[0] as HTMLInputElement | undefined;
  if (!el || ref.els.length !== 1) return { label, filled: false, reason: "untouchable" };
  if (!el.isConnected) return { label, filled: false, reason: "detached" };
  if (holdsFile(ref, el, opts)) return { label, filled: false, reason: "has_value" };
  const r = await get();
  if (!r.ok) return { label, filled: false, reason: r.reason, detail: r.detail };
  if (!r.hasPDF || r.bytes.length === 0) return { label, filled: false, reason: "no_cover", detail: NO_PDF };
  if (!el.isConnected) return { label, filled: false, reason: "detached" };
  if (holdsFile(ref, el, opts)) return { label, filled: false, reason: "has_value" };
  const res = await putFile(el, r.name, r.bytes, opts);
  if (res === "refused") return { label, filled: false, reason: "refused", detail: PAGE_REFUSED_COVER, retryable: true };
  el.setAttribute("data-vani-file", `${r.name}\t${r.bytes.length}`);
  noteVaniAttach(el);
  if (res === "unconfirmed") {
    mark(ref, true, `cover letter: ${r.name}. Check the upload: the page has not shown the file yet`);
    return { label, filled: true, review: true, check: true, retryable: true };
  }
  mark(ref, true, `cover letter: ${r.name}. Check it is the letter for this job`);
  return { label, filled: true, review: true };
}

async function insertCoverBody(ref: FieldRef, get: () => Promise<CoverFetch>, opts: FillOptions): Promise<FillOutcome> {
  const label = ref.info.label;
  const r = await get();
  if (!r.ok) return { label, filled: false, reason: r.reason, detail: r.detail };
  if (!r.body.trim()) return { label, filled: false, reason: "no_cover", detail: NO_TEXT };
  return insertDraft(ref, r.body, { overwrite: opts.overwrite === true });
}

/** Widgets that open a list or wait on the page: filled after the plain fields, which settle at once. */
const driven = (ref: FieldRef): boolean => ref.widget === "combobox" || ref.widget === "aria-radio" || ref.widget === "aria-checkbox";

/** What a later entry ("(vani section 2)") and a Workday prompt ("State Select One Required") add to a label: not part of its wording. */
const PLACE_NOISE = /(?: vani section \d{1,2})?(?: select one)?(?: required)?$/;
const COUNTY = /^(?:location |home |current )?county(?: of residence)?$/;
/** contactOf's state, plus the wider "State / Province / Region" (careers-amd.icims.com) it does not take as the contact basic. */
const STATE = /^(?:location )?(?:state|province)(?: (?:or )?(?:province|region|territory))*(?: of residence)?$/;

/**
 * Where a field sits in an address, as the order Fill writes it: 1 a country, 2 a county, 3 a state or province, 0 anything
 * else. Choosing a country or a county can reset or re-list the state, so a state is written after them (fillAll).
 */
export function placeLevel(info: Pick<FieldInfo, "label" | "autocomplete">): 0 | 1 | 2 | 3 {
  const label = normalizeLabel(info.label).replace(PLACE_NOISE, "");
  const meaning = autocompleteKey(info.autocomplete) || contactOf(label);
  if (meaning === "country") return 1;
  if (COUNTY.test(label)) return 2;
  if (meaning === "state" || STATE.test(label)) return 3;
  return 0;
}

/**
 * `seq` (indexes into `levels`, in write order) with each county that comes before the last country moved to just after it,
 * then each state that comes before the last country or county moved to just after that one, in their own order. Nothing
 * else moves, and a state is not left waiting behind the dropdowns after its country: their time could use up the budget.
 */
export function placeOrder(seq: readonly number[], levels: readonly number[]): number[] {
  let out = [...seq];
  for (const level of [2, 3]) {
    let anchor = -1;
    out.forEach((i, p) => { if (levels[i]! >= 1 && levels[i]! < level) anchor = p; });
    if (anchor < 0) continue;
    const moved = out.filter((i, p) => p < anchor && levels[i] === level);
    if (moved.length === 0) continue;
    const after = out[anchor]!;
    const rest = out.filter(i => !moved.includes(i));
    rest.splice(rest.indexOf(after) + 1, 0, ...moved);
    out = rest;
  }
  return out;
}

/**
 * Match and fill every field; returns what happened to each, in the order of `refs`. Plain fields
 * (native controls, contenteditable, split date/phone) are filled first, then the comboboxes, aria
 * radios/checkboxes and multi-selects, which wait on the page. A county written before the last country is moved to just
 * after it, and a state to just after the last country or county (placeOrder). `opts.matches` (from coverageOf) lets
 * the page's matches be computed once: a ref found in it is not matched again.
 */
/** Single-element native text or textarea control that writeSupplied can write directly. */
function isPlainNativeText(ref: FieldRef): boolean {
  if (ref.els.length !== 1 || (ref.widget !== "native" && ref.widget !== undefined)) return false;
  const el = ref.els[0];
  if (!el) return false;
  if (el.localName === "textarea") return true;
  if (el.localName !== "input") return false;
  if (ref.info.kind === "radio" || ref.info.kind === "checkbox") return false;
  const type = ((el as HTMLInputElement).type || "").toLowerCase();
  return type !== "radio" && type !== "checkbox" && type !== "date" && type !== "month" && type !== "file" && type !== "password";
}

/** Write a contact value the host supplied. The outline names the key, never the value. */
async function writeSupplied(ref: FieldRef, text: string, review: boolean, key: string, overwrite = false): Promise<{ outcome: FillOutcome; written?: Written }> {
  const label = ref.info.label;
  const no = (outcome: FillOutcome) => ({ outcome });
  if (ref.manual) return no({ label, filled: false, reason: "manual", key });
  if (ref.els.some(e => !e.isConnected)) return no({ label, filled: false, reason: "detached", key });
  const el = ref.els[0];
  if (!el || ref.els.length !== 1 || (ref.widget !== "native" && ref.widget !== undefined)) return no({ label, filled: false, reason: "manual", key });
  if (el.localName !== "input" && el.localName !== "textarea") return no({ label, filled: false, reason: "manual", key });
  if (!overwrite && hasValue(ref)) return no({ label, filled: false, reason: "has_value", key });
  fillTouching(ref);
  const seq0 = personSeq;
  const draft0 = draftSeq;
  let before: string[] = [];
  let restore: Restore | null = null;
  try { before = readRefValue(ref); restore = restoreFor(ref); } catch { /* undo will say so */ }
  const long = tooLong(el, text, "answer");
  if (long) {
    mark(ref, true, long);
    return no({ label, filled: false, reason: "too_long", detail: long, key });
  }
  let kept: ReturnType<typeof keptResult>;
  try {
    kept = keptResult(await writeKept(el as HTMLInputElement | HTMLTextAreaElement, text, textKept));
  } catch {
    return no({ label, filled: false, reason: "manual", code: "fill_error", key });
  }
  if (!kept.ok) return no({ label, filled: false, reason: kept.reason ?? "manual", ...(kept.detail ? { detail: kept.detail } : {}), ...(kept.mutated ? { mutated: true } : {}), key });
  mark(ref, review, review ? "a model chose this contact key" : "contact");
  const suppliedMatch: Match = {
    answer: { key, labels: [label], kind: ref.info.kind, value: [text], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "", review },
    value: [text],
    via: "autocomplete",
    score: 1,
    review,
  };
  return {
    outcome: { label, filled: true, via: "autocomplete", review, key },
    written: { ref, key, review, via: "autocomplete", before, restore, after: [], seq0, draft0, match: suppliedMatch, ...(kept.recheck ? { recheck: kept.recheck } : {}) },
  };
}

/** Fill every field it can: one Fill pass (extract.asFillPass), so the tracker never reads its focus moves as the person's. */
export function fillAll(refs: FieldRef[], bank: Bank, host: string, opts: FillOptions = {}): Promise<FillOutcome[]> {
  return asFillPass(() => fillAllPass(refs, bank, host, opts));
}

async function fillAllPass(refs: FieldRef[], bank: Bank, host: string, opts: FillOptions): Promise<FillOutcome[]> {
  opts = { ...opts, host: opts.host ?? host, promptBudget: opts.promptBudget ?? newPromptBudget(), cityPlaces: opts.cityPlaces ?? (city => cityPlaces(bank, city)) };
  const out = new Array<FillOutcome>(refs.length);
  // One request for the resume per fill, made only if a resume input is there.
  let resume: Promise<ResumeFetch> | undefined;
  const getResume = opts.resume ? () => (resume ??= opts.resume!()) : undefined;
  let cover: Promise<CoverFetch> | undefined;
  const getCover = opts.cover ? () => (cover ??= opts.cover!()) : undefined;
  let resolvedCountry: Promise<string> | undefined;
  const getCountry = (): Promise<string> => (resolvedCountry ??= (async () => {
    if (opts.country !== undefined) return opts.country;
    if (opts.contacts) {
      try {
        const got = await opts.contacts.get("country");
        if (got.status === "value" && got.text?.trim()) return got.text.trim();
      } catch { /* fall back to bank */ }
    }
    return savedCountry(bank);
  })());
  const fillOptsFor = async (ref: FieldRef): Promise<FillOptions> =>
    ref.widget === "split-phone" && opts.country === undefined ? { ...opts, country: await getCountry() } : opts;
  const written: Written[] = [];
  const at = new Map<Written, number>();
  let asks = 0;
  let chooseDown = false;
  const now = opts.now ?? (() => performance.now());
  const budget = opts.chooseBudget;
  const calls = opts.calls;
  const ms = new Array<number>(refs.length).fill(0);
  // A host with no Jarvis behind it (contacts.ts absent) skipped nothing: what the bank cannot answer is a new question.
  let jarvisAbsent = opts.chooseBudget?.absent === true;
  const idents = bankIdentifyingWords(bank);
  const noMatch = (ref: FieldRef): FillOutcome => {
    const retryable = ref.els[0]?.localName === "select" && refusalOf(ref.info, bank, host)?.kind === "options";
    return { label: ref.info.label, filled: false, reason: "no_match", ...(retryable ? { retryable: true } : {}) };
  };
  const notRun = (ref: FieldRef, note?: string): FillOutcome => {
    if (jarvisAbsent) return noMatch(ref);
    return { label: ref.info.label, filled: false, reason: "not_run", detail: note && note.includes(NOT_RUN_NOTE) ? note : NOT_RUN_NOTE };
  };
  const one = async (ref: FieldRef): Promise<FillOutcome> => {
    if (ref.info.kind === "file" && isCoverField(ref.info)) {
      if (!getCover) return { label: ref.info.label, filled: false, reason: "no_cover", detail: NO_COVER_CHOSEN };
      return attachCover(ref, getCover, opts);
    }
    if (ref.info.kind === "file" && getResume && isResumeField(ref.info)) return attachResume(ref, getResume, opts);
    if (isCoverText(ref.info)) {
      if (!getCover) return { label: ref.info.label, filled: false, reason: "no_cover", detail: NO_COVER_CHOSEN };
      return insertCoverBody(ref, getCover, opts);
    }
    if (ref.info.kind === "file" || ref.info.kind === "password") return { label: ref.info.label, filled: false, reason: "untouchable" };
    // Jarvis is the first source for a contact basic. When it could not be asked, the answer bank still fills the
    // field as it would without Jarvis; only a field the bank cannot answer either reports the check that did not run.
    let contactsDown: string | undefined;
    let jarvisMayBeNewer = false;
    const catalog = opts.contacts ? jarvisKeyOf(ref.info) : "";
    if (catalog && opts.contacts) {
      const t0 = now();
      const got = await opts.contacts.get(catalog);
      if (calls) { calls.get++; calls.getMs += Math.max(0, now() - t0); }
      if (got.status === "value" && got.text) {
        // A dropdown, native select, or non-text control takes the contact through fillTracked (setSelect, setGroup, etc.)
        // like a saved answer; writeSupplied only handles plain single-element native text and textarea inputs.
        const cm = contactMatch(ref.info, catalog, got.text);
        if (!cm) return { label: ref.info.label, filled: false, reason: !opts.overwrite && hasValue(ref) ? "has_value" : "no_option", key: catalog };
        const t = isPlainNativeText(ref)
          ? await writeSupplied(ref, got.text, false, catalog, opts.overwrite === true)
          : await fillTracked(ref, cm, await fillOptsFor(ref));
        if (t.written) written.push(t.written);
        return t.outcome;
      }
      if (got.status === "not_run") {
        if (got.absent) { jarvisAbsent = true; chooseDown = true; if (budget) { budget.absent = true; budget.down = true; } }
        contactsDown = got.note ?? NOT_RUN_NOTE;
        // With no Jarvis set up the bank is the only copy, and as sure as any saved answer.
        jarvisMayBeNewer = got.owned !== false;
      }
    }
    const found = opts.matches?.has(ref) ? opts.matches.get(ref) ?? null : matchField(ref.info, bank, host, Date.now(), opts.pageKey ?? null);
    if (!found && contactsDown !== undefined) return notRun(ref, contactsDown);
    // Jarvis owns a contact once it holds one, and the popup's edits go there, so the bank's copy may be the older
    // one: filled for a look, never as confident as Jarvis's own value.
    const m = found && jarvisMayBeNewer ? { ...found, review: true, note: CONTACT_FROM_BANK } : found;
    if (!m && opts.contacts && mayAskContactKey(ref.info, idents)) {
      if (chooseDown || budget?.down === true) return notRun(ref);
      if (budget ? budget.chooseLeft <= 0 || budget.chooseMsLeft <= 0 : asks >= MAX_CONTACT_ASKS) return notRun(ref);
      asks++;
      if (budget) budget.chooseLeft--;
      const t0 = now();
      const choice = await opts.contacts.choose(ref.info.label, ref.info.kind);
      const took = Math.max(0, now() - t0);
      if (calls) { calls.choose++; calls.chooseMs += took; }
      if (budget) budget.chooseMsLeft -= took;
      if (choice.status === "not_run") {
        chooseDown = true;
        if (budget) budget.down = true;
        if (choice.absent) { jarvisAbsent = true; if (budget) budget.absent = true; }
      }
      if (choice.status === "filled" && choice.text && choice.key) {
        const t = await writeSupplied(ref, choice.text, true, choice.key, opts.overwrite === true);
        if (t.written) written.push(t.written);
        return t.outcome;
      }
      if (choice.status === "not_run") return notRun(ref, choice.note);
      return noMatch(ref);
    }
    if (!m) return noMatch(ref);
    const t = await fillTracked(ref, m, await fillOptsFor(ref));
    if (t.written) written.push(t.written);
    return t.outcome;
  };
  let wroteFirst = false;
  // A state is written after the page's countries and counties, a county after its countries (placeLevel): choosing one can
  // reset or re-list the state. Every other field keeps its place, so a page without them fills in the order it always did.
  const levels = refs.map(r => placeLevel(r.info));
  const pass = async (take: (i: number) => boolean): Promise<void> => {
    const seq = [false, true].flatMap(wave => refs.flatMap((r, i) => take(i) && driven(r) === wave ? [i] : []));
    for (const i of placeOrder(seq, levels)) {
      const t0 = now();
      try {
        out[i] = await one(refs[i]!);
      } catch {
        out[i] = { label: refs[i]!.info.label, filled: false, reason: "manual", code: "fill_error" };
      }
      ms[i] = Math.max(0, now() - t0);
      if (!wroteFirst && out[i]!.filled) {
        wroteFirst = true;
        try { opts.onWritten?.(); } catch { /* a reporting failure must not change the fill */ }
      }
      const w = written.at(-1);
      if (w && !at.has(w)) { at.set(w, i); stampWrite(w); }
    }
  };
  const { early, hold } = opts;
  const unwatch = watchPerson(refs);
  try {
    // A county or state is early only when every country or county above it is: one that waits for the meaning phase holds it back.
    const lateLevels = early ? new Set(levels.filter((l, i) => l > 0 && !early(refs[i]!))) : new Set<number>();
    const earlyAt = refs.map((r, i) => early !== undefined && early(r) && !(levels[i]! >= 2 && [...lateLevels].some(l => l < levels[i]!)));
    if (early && hold && earlyAt.some(e => !e)) {
      await pass(i => earlyAt[i]!);
      try { await hold({ filled: refs.reduce((n, _r, i) => n + (earlyAt[i] && out[i]?.filled ? 1 : 0), 0) }); } catch { /* a wait that failed is a wait that ended */ }
      await pass(i => !earlyAt[i]);
    } else await pass(() => true);
    // A hidden tab's writes are only provisionally kept: the ones the page took back after all are reported so, and not remembered.
    const lost = await confirmLate(written);
    for (const w of lost) out[at.get(w)!] = revertedOutcome(out[at.get(w)!]!);
    // Read once the whole pass is done, so a field a later one changed (a country resetting its state) is recorded as it ended up.
    remember(written.filter(w => !lost.has(w)));
  } finally { unwatch(); }
  if (opts.onField) {
    for (let i = 0; i < refs.length; i++) {
      try { opts.onField(refs[i]!, out[i]!, ms[i]!); } catch { /* a reporting failure must not change the fill */ }
    }
  }
  return out;
}
