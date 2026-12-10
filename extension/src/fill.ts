// Write remembered answers into a form. Never submits, never touches password
// inputs, and by default never overwrites what the user already typed. The one
// file input it fills is the resume, with the PDF the owner chose for this job
// (resume.ts); every other file input is left alone.
// ARIA widgets are driven the way a person would: open, click the option whose
// text maps to the saved answer, and check the widget now shows it. A widget
// that cannot be driven is reported "manual", never "filled".
import type { Answer, Bank, FieldInfo, Match } from "./types";
import {
  AI_ATTR, ANSWER_OF_ATTR, type FieldRef, WD_DATE_WRAPPER, asFillPass, byFill, fillActing, fillTouching, comboOptions, forgetFill, forgetFills, iconSignature, isComboWidget, ownedListbox, putBackDone, readRefValue, readWidgetValue, recordFill, sameValues, widgetValueIcon,
} from "./extract";
import { mapChoiceFor, matchField } from "./match";
import { searchWordsFor } from "./optionfamilies";
import { type ContactChoice, type ContactGet, MAX_CONTACT_ASKS, NOT_RUN_NOTE, isCityPicker, jarvisKeyOf, cityPlaces, mayAskContactKey } from "./contacts";
import { autocompleteKey, contactOf, dialCodeOnly, normalizeLabel } from "./normalize";
import { codeDigits, monthIndex, parseDate, parsePhone } from "./sections";
import { type ResumeFetch, isResumeField } from "./resume";
import type { Detail } from "./fillreportwire";
import { noteVaniAttach } from "./formaudit";
import { UPLOAD_CONFIRM_MS, forgetUploadSent, noteUploadSent, uploadChanged, uploadItems, uploadRoot, uploadSnapshot, uploadWaitMs, uploadWasSent } from "./wdupload";
import { type CoverFetch, isCoverField, isCoverText } from "./cover";
import { observeRoots } from "./rounds";
import { overLimit } from "./guards";
import { fillAlreadyRecording, noteFillRecording } from "./frames";
import { type SearchMemo, createSearchMemo } from "./searchmemo";
import { PROMPT_BOX, chipLabel, exactLabel, isPromptInput, knownPromptMode, notePromptMode, promptBox, promptChips, promptOptions, promptPopup, promptValue } from "./workdayprompt";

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
}

const COLORS = { ok: "#2e8b57", review: "#d4a017" } as const;
const marked = new Set<HTMLElement>();

type Win = Window & typeof globalThis;
const winOf = (el: Element): Win => (el.ownerDocument.defaultView ?? window) as Win;
const txt = (el: Element): string => (el.textContent ?? "").replace(/\s+/g, " ").trim();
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
function setText(el: HTMLInputElement | HTMLTextAreaElement, v: string): string {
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
function setTextAsTyped(el: HTMLInputElement | HTMLTextAreaElement, v: string): string {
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
function contactMatch(info: FieldInfo, key: string, text: string): Match {
  const answer: Answer = {
    key, labels: [], kind: info.kind, value: [text], sensitivity: "standard", signatures: [], uses: 0, fills: 0,
    updatedAt: new Date(0).toISOString(), review: false,
  };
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
 * "lost", never "kept". "empty": the control itself refused the text (a number box given letters).
 *
 * In a hidden tab the check after a write is one turn of the event loop (see settle), too short for a page that
 * reverts in a timer or a frame. A "kept" there is only provisional: `recheck` reads the field again, and the
 * caller calls it once the whole pass is done (confirmLate), after one bounded wait shared by every field, so a
 * revert that lands later is reported "manual", never "filled".
 */
interface WriteResult { verdict: "kept" | "empty" | "lost"; recheck?: () => boolean }

async function writeKept(
  el: HTMLInputElement | HTMLTextAreaElement, v: string, kept: (now: string, wrote: string, before: string) => boolean,
): Promise<WriteResult> {
  const before = el.value;
  let wrote = setText(el, v);
  if (wrote === "") return { verdict: "empty" };
  await settle(el);
  let ok = kept(el.value, wrote, before);
  if (!ok) {
    wrote = setTextAsTyped(el, v);
    if (wrote === "") return { verdict: "empty" };
    await settle(el);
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

/**
 * A single select takes the option whose text is the saved value. A multiple
 * select takes every saved value that maps (mapChoice) onto one of its options,
 * and ends with exactly those selected; `partial` says a saved value had no
 * option, so the fill is flagged for review. Nothing is reported unless the
 * control now shows what was chosen. `question` is the field's label (mapChoiceFor).
 */
function setSelect(el: HTMLSelectElement, values: string[], question: string): { ok: boolean; partial: boolean } {
  if (!el.multiple) {
    const wanted = values.map(normalizeLabel).filter(v => v !== "");
    if (wanted.length === 0) return { ok: false, partial: false };
    const want = new Set(wanted);
    const o = Array.from(el.options).find(x => want.has(normalizeLabel(x.text)));
    if (!o) return { ok: false, partial: false };
    // Captured before the events: a handler can rewrite the option's text and still leave its value.
    const label = normalizeLabel(o.text);
    const value = o.value;
    try {
      el.value = value;
      fire(el, "input"); fire(el, "change");
    } catch {
      return { ok: false, partial: false };
    }
    const kept = el.value === value && normalizeLabel(selectedText(el)) === label;
    return { ok: kept, partial: false };
  }
  const options = Array.from(el.options);
  const texts = options.map(o => o.text);
  const chosen = new Set<number>();
  let missing = 0;
  let inferred = false;
  for (const v of values) {
    if (normalizeLabel(v) === "") continue;
    const t = mapChoiceFor(v, texts, question);
    const i = t === null ? -1 : texts.indexOf(t.option);
    if (i >= 0) { chosen.add(i); if (t!.inferred) inferred = true; } else missing++;
  }
  if (chosen.size === 0) return { ok: false, partial: false };
  options.forEach((o, i) => { o.selected = chosen.has(i); });
  fire(el, "input"); fire(el, "change");
  const shownAll = [...chosen].every(i => options[i]!.selected);
  return { ok: shownAll, partial: missing > 0 || inferred };
}

function optionText(el: HTMLInputElement): string {
  const lab = el.labels?.[0];
  const t = lab ? (lab.textContent ?? "") : (el.getAttribute("aria-label") ?? el.value);
  return normalizeLabel(t);
}

/**
 * Click radio/checkbox members to reach the wanted state; a click is how sites listen.
 * Success is the checked state afterwards. A click that does not stick, or an empty wanted
 * value, is not a fill.
 */
function setGroup(els: HTMLInputElement[], values: string[], single: boolean): boolean {
  const labels = values.map(normalizeLabel).filter(v => v !== "");
  if (labels.length === 0) return false;
  if (single) {
    const box = els[0];
    if (!box) return false;
    const want = values[0] === "yes";
    if (box.checked !== want) byFill(() => box.click());
    return box.checked === want;
  }
  const want = new Set(labels);
  for (const el of els) {
    const on = want.has(optionText(el));
    if (el.type === "radio") { if (on && !el.checked) byFill(() => el.click()); }
    else if (el.checked !== on) byFill(() => el.click());
  }
  let matched = 0;
  for (const el of els) {
    const on = want.has(optionText(el));
    if (on) matched++;
    if (el.checked !== on) return false;
  }
  return matched > 0;
}

// --- ARIA drivers ---------------------------------------------------------------------

const visibleOptions = (s: ParentNode): HTMLElement[] =>
  Array.from(s.querySelectorAll<HTMLElement>("[role=option]")).filter(o => o.getClientRects().length > 0);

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
  const expanded = trigger.getAttribute("aria-expanded");
  const now = Date.now();
  if (expanded === "true" && strangers) for (const [o, at] of strangers) if (now - at <= STRANGER_GRACE_MS) strangers.delete(o);
  for (const s of [trigger.getRootNode() as ParentNode, trigger.ownerDocument]) {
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
  for (const el of Array.from(doc.querySelectorAll('[aria-expanded="true"][role=combobox], [aria-expanded="true"][aria-haspopup]'))) if (el !== trigger) return true;
  const ids = new Set<string>();
  for (const o of opts) {
    let n: HTMLElement | null = o.parentElement;
    for (let d = 0; n && d < 12; d++, n = n.parentElement) {
      if (n.getAttribute("role") !== "listbox") continue;
      const id = n.getAttribute("id");
      if (id) ids.add(id);
      break;
    }
  }
  if (ids.size === 0) return false;
  for (const el of Array.from(doc.querySelectorAll("[aria-controls],[aria-owns]"))) {
    if (el === trigger) continue;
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
  const before = new Set(visibleOptions(trigger.ownerDocument)); // options on screen before this widget is opened are not its own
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
 * meaning picker (`late`) sees the whole list. The field is cleared again if nothing helped. Returns false, leaving the field as it was, when any step does not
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
    const texts = opts.map(txt);
    const p = pick(texts);
    return p === null ? null : opts[texts.indexOf(p)] ?? null;
  };
  let typedHere = false;
  const giveUp = (why: Detail): false => {
    seen.why = why;
    if (typedHere) setText(trigger as HTMLInputElement, "");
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
    if (showing().length === 0 && strangers.size === 0 && trigger.getAttribute("aria-expanded") === "false") {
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
      setText(trigger as HTMLInputElement, typed);
      typedHere = true;
      seen.typed = true;
      let stableKey = "";
      let stableSince = 0;
      const found = (): boolean => {
        const t = choose();
        if (t === null) { stableKey = ""; return false; }
        target = t;
        if (!ctl?.exact || ctl.exact()) return true;
        const k = showing().map(txt).join("\u0001");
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
        const filtered = showing().map(txt).join("\u0001");
        setText(trigger as HTMLInputElement, "");
        typedHere = false;
        await timed(600, () => showing().map(txt).join("\u0001") !== filtered);
        if (showing().length === 0 && roomFor(1) > 0) {
          setText(trigger as HTMLInputElement, typed);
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
    try { p = await late(showing().map(txt)); } catch { p = null; }
    if (p !== null) {
      target = showing().find(o => txt(o) === p) ?? null;
      // The named option left the list while it was being read: choose nothing else in its name (no typing either).
      if (!target) return giveUp("no_option_matched");
    }
  }
  if (!target) {
    // An open search box that lists nothing until something is typed (a city search): say so, for the hint below.
    if (isInput && !typeahead) seen.emptyList = showing().length === 0;
    return giveUp(seen.stopped ? "search_slow" : (seen.options ?? 0) > 0 ? "no_option_matched" : "list_empty");
  }
  const chosenText = txt(target);
  const want = normalizeLabel(chosenText);
  const wantDigits = codeDigits(chosenText);
  const icon = iconSignature(target);
  realClick(target);
  let verdict: "ok" | "check" | null = null;
  // What the widget shows must be the chosen option. A longer or shorter label that merely
  // overlaps it is a different option. A box that shows only a dialling code ("+9", "(+9)") can
  // stand for the option only when those digits are the option's own, read before the click.
  // The flag beside it must then be the chosen option's flag; with no flag the fill is a review.
  // A different code, or a code on an option that has none, is not that option.
  const judge = (): "ok" | "check" | null => {
    for (const v of readWidgetValue(trigger)) {
      const n = normalizeLabel(v);
      if (n === "") continue;
      if (n === want) return "ok";
      if (!dialCodeOnly(v) || wantDigits === "" || codeDigits(v) !== wantDigits) continue;
      const shownIcon = widgetValueIcon(trigger);
      if (icon && shownIcon) return icon === shownIcon ? "ok" : null;
      return "check";
    }
    return null;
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
  const all = [...new Set(els.map(txt).filter(t => t !== ""))];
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
  let chosen = 0;
  let check = false;
  const seen: DriveSeen = {};
  for (const v of values) {
    const already = mapChoiceFor(v, readWidgetValue(el), question);
    if (already !== null) { chosen++; check ||= already.inferred; continue; }
    const have = new Set(readWidgetValue(el).map(normalizeLabel));
    const p = pickFrom([v], question);
    const ok = await driveCombo(el, opts => p.pick(opts.filter(o => !have.has(normalizeLabel(o)))), v, typeahead, seen, undefined, { exact: p.exact, budget: typing.budget, excluding: typing.excluding, city: typing.cityField });
    if (ok !== false) { chosen++; check ||= ok === "check" || p.inferred(); }
  }
  return chosen === 0
    ? { ok: false, reason: "manual", code: seen.why ?? "no_option_matched", ...(seen.options !== undefined ? { options: seen.options } : {}) }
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
 * Is the saved value among these chips? By its own words, case and spacing only ("C#" is not "C++"); or when the
 * option the matcher would pick for it is one of them (an earlier inferred pick), unless that pick is only a
 * punctuation collision with it.
 */
function chipHolds(labels: string[], value: string, question: string): boolean {
  const want = exactLabel(value);
  if (labels.some(l => exactLabel(l) === want)) return true;
  const p = pickFrom([value], question).pick(labels);
  return p !== null && !(normalizeLabel(p) === normalizeLabel(value) && exactLabel(p) !== want);
}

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
    return { ok: false, reason: "manual", ...(detail ? { detail } : {}), ...(code ? { code } : {}) };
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

async function fillAriaRadio(ref: FieldRef, values: string[]): Promise<boolean> {
  const want = new Set(values.map(normalizeLabel));
  const i = ref.info.options.findIndex(o => want.has(normalizeLabel(o)));
  const el = ref.els[i];
  if (!el) return false;
  if (el.getAttribute("aria-checked") !== "true") realClick(el);
  return waitFor(() => el.getAttribute("aria-checked") === "true", 400, widgetRoots(el));
}

async function fillAriaCheckbox(el: HTMLElement, values: string[]): Promise<boolean> {
  const want = values[0] === "yes";
  const is = () => el.getAttribute("aria-checked") === "true";
  if (is() !== want) realClick(el);
  return waitFor(() => is() === want, 400, widgetRoots(el));
}

/** The roots a widget's changes can land in: its document, plus its shadow root when it has one. */
export function widgetRoots(el: Element): Node[] {
  const doc = el.ownerDocument;
  const own = el.getRootNode();
  return own !== doc && own.nodeType === 11 ? [doc, own] : [doc];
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

const MONTH_NAMES = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"] as const;

/** Whether a control's displayed text matches the target date part (`want` is zero-padded month/day or 4-digit year). */
function datePartMatches(text: string, role: string, want: string): boolean {
  const t = text.trim();
  if (!t) return false;
  if (role === "month") {
    const n = Number(want);
    if (monthIndex(t) === n) return true;
    // Handle labelled options like "05 - May" or "5 - May".
    const m = /^\d{1,2}\s*[-–—:/]\s*([a-z]+)\.?$/i.exec(t);
    return m !== null && monthIndex(m[1]!) === n;
  }
  if (role === "day") return /^\d{1,2}$/.test(t) && Number(t) === Number(want);
  return t === want;
}

/** Pick the matching option text for a combobox date part. */
function pickDatePartOption(options: string[], role: string, want: string): string | null {
  if (role === "month") {
    const n = Number(want);
    const exact = options.find(o => monthIndex(o) === n);
    if (exact !== undefined) return exact;
  }
  return options.find(o => datePartMatches(o, role, want)) ?? null;
}

function findSelectDateOption(s: HTMLSelectElement, role: string, want: string): HTMLOptionElement | undefined {
  const n = Number(want);
  return Array.from(s.options).find(x => {
    const t = x.text.trim();
    if (role === "month") return monthIndex(t) === n || monthIndex(x.value) === n || datePartMatches(t, "month", want);
    if (role === "day") return Number(t) === n && t !== "";
    return t === want || x.value === want;
  });
}

/**
 * A Workday date part's display box ("dateSection<Part>-display", in the part's own segment inside its date's wrapper): what the
 * person sees, and the widget's own state. Third-party notes (claimed, not read live) say the input under it can read back a value
 * the native setter wrote while the widget never takes it, so the box, not input.value, says whether a write landed. null when the
 * part is not Workday's or the page shows no such box: then the write and its check are the ones every other date gets.
 */
function partDisplay(el: HTMLElement): HTMLElement | null {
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
function shownDigits(display: HTMLElement): string {
  const t = (display.textContent ?? "").trim();
  return /^\d{1,4}$/.test(t) ? t : "";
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

/**
 * Put every part of a split date back to `was` (its values before Fill), each through its own channel: a Workday part with a display
 * box by putBackShownPart, any other input by the setter, last part first. A part that will not go back stays as it is (a date
 * can then be left half written, e.g. "05/YYYY"): the caller never reports it filled or restored. True only when every part reads
 * back as it was (a Workday part by its box).
 */
async function putBackDate(ref: FieldRef, was: readonly string[], stop?: () => boolean): Promise<boolean> {
  let all = true;
  for (let i = ref.els.length - 1; i >= 0; i--) {
    if (stop?.()) return false; // the person is in the date now: what they typed is never written over
    const e = ref.els[i]!;
    const v = was[i] ?? "";
    if (!e.isConnected) { all = false; continue; }
    if (isComboWidget(e)) {
      if (e.localName === "input" && (e as HTMLInputElement).value !== v) setText(e as HTMLInputElement, v);
      if ((readWidgetValue(e)[0] ?? "") !== v) all = false;
      continue;
    }
    if (e.localName === "select") {
      const s = e as HTMLSelectElement;
      if (s.value !== v) { s.value = v; fire(s, "input"); fire(s, "change"); }
      if (s.value !== v) all = false;
      continue;
    }
    if (e.localName !== "input") continue;
    const input = e as HTMLInputElement;
    const display = partDisplay(input);
    if (display) { if (!await putBackShownPart(input, display, v, stop)) all = false; continue; }
    if (input.value !== v) setText(input, v);
    if (input.value !== v) all = false;
  }
  // A later part's write can change a part already put back (a month write that moves the year): every part is read again here, its
  // input and its box, against what it held before Fill.
  return all && ref.els.every((e, i) => partReads(e, was[i] ?? ""));
}

/**
 * fillSplitDate's put-back after a failed write. A date that does not read back as it was before Fill holds a value nobody entered
 * (Fill's month over the old year, say): the tracker is told (putBackDone, not settled), unless the person is typing in it (theirs).
 */
async function putBackAfterFail(ref: FieldRef, was: readonly string[], edited?: () => boolean): Promise<void> {
  const back = await putBackDate(ref, was, edited);
  if (!back && !edited?.()) putBackDone(ref, false);
}

/** Whether one part of a split date reads `v`: a Workday part by its box and its input, a combobox by its widget value, any other by its value. */
function partReads(e: HTMLElement, v: string): boolean {
  if (!e.isConnected) return false;
  if (isComboWidget(e)) return (readWidgetValue(e)[0] ?? "") === v;
  if (e.localName === "select") return (e as HTMLSelectElement).value === v;
  if (e.localName !== "input") return true;
  const input = e as HTMLInputElement;
  const display = partDisplay(input);
  return display === null ? input.value === v : showsValue(display, v) && showsValue(display, input.value);
}

/**
 * Write one ISO date into its month/day/year controls; a missing day leaves the day control alone (review). Every part
 * (Workday display-box, native input, native select, and combobox) is verified after settle and re-read after the loop.
 * `lost`: a part the widget did not keep; the date is then never reported filled, and every part is put back as it was
 * (putBackDate). `gone`: a part left the page before its write; the parts already written are put back and nothing is claimed.
 * `recheck`: in a hidden tab, every written part is read again once the pass is done (confirmLate).
 */
async function fillSplitDate(
  ref: FieldRef, saved: string, typeahead: boolean, typing: Typing,
): Promise<{ ok: boolean; partial: boolean; long?: string; lost?: true; gone?: true; edited?: true; recheck?: () => boolean }> {
  const edited = typing.edited;
  const p = parseDate(saved);
  if (!p) return { ok: false, partial: false };
  if (p.m === "" && ref.parts?.includes("month")) return { ok: false, partial: false }; // a year alone is no month and year: never half a date
  let any = false, partial = false;
  let long: string | undefined;
  const before = shownValues(ref);
  const checks: Array<() => boolean> = [];
  for (const [k, el] of ref.els.entries()) {
    // The person typed in the date while Fill waited on a part: Fill stops, and writes nothing more there, a put-back included.
    // Chosen behaviour: a part Fill already wrote stays, and the date is the person's from here (has_value, never recorded for Undo,
    // learned as they leave it), as a text field they retype mid-pass is; putting it back would move focus while they type.
    if (edited?.()) return { ok: false, partial, edited: true };
    // Fill waits for the widget between parts: a part the page removed meanwhile is not written, and the date is not filled.
    if (!el.isConnected) { await putBackAfterFail(ref, before, edited); return { ok: false, partial, gone: true }; }
    const role = ref.parts?.[k] ?? "";
    const want = role === "year" ? p.y : role === "month" ? p.m : p.d;
    if (!want) { partial = true; continue; }

    // 1. Combobox part (non-prompt): drive through driveCombo and verify after settle.
    if (isComboWidget(el)) {
      const seen: DriveSeen = {};
      const typed = role === "month" ? (MONTH_NAMES[Number(want) - 1] ?? want) : want;
      const res = await driveCombo(el, opts => pickDatePartOption(opts, role, want), typed, typeahead, seen, undefined, {
        budget: typing.budget,
        excluding: typing.excluding,
      });
      if (edited?.()) return { ok: false, partial, edited: true };
      if (res === false) {
        await putBackAfterFail(ref, before, edited);
        return { ok: false, partial, lost: true };
      }
      await settle(el);
      if (edited?.()) return { ok: false, partial, edited: true };
      const comboCheck = (): boolean => el.isConnected && readWidgetValue(el).some(v => datePartMatches(v, role, want));
      if (!comboCheck()) {
        await putBackAfterFail(ref, before, edited);
        return { ok: false, partial, lost: true };
      }
      if (res === "check") partial = true;
      checks.push(comboCheck);
      any = true;
      continue;
    }

    // 2. Native <select> part: set value, settle, verify, roll back on miss or revert.
    if (el.localName === "select") {
      const s = el as HTMLSelectElement;
      const o = findSelectDateOption(s, role, want);
      if (!o) {
        await putBackAfterFail(ref, before, edited);
        return { ok: false, partial };
      }
      const targetVal = o.value;
      s.value = targetVal;
      fire(s, "input"); fire(s, "change");
      await settle(s);
      if (edited?.()) return { ok: false, partial, edited: true };
      const selectCheck = (): boolean => s.isConnected && s.value === targetVal && (datePartMatches(selectedText(s), role, want) || s.value === targetVal);
      if (!s.isConnected || s.value !== targetVal) {
        await putBackAfterFail(ref, before, edited);
        return { ok: false, partial, lost: true };
      }
      checks.push(selectCheck);
      any = true;
      continue;
    }

    const tooBig = tooLong(el, want, "answer");
    if (tooBig) { partial = true; long ??= tooBig; continue; } // a part that will not fit its box is left for review, not cut

    // 3. Workday display-box input: keep its dedicated writeShownPart driver unchanged.
    const display = el.localName === "input" ? partDisplay(el) : null;
    if (display) {
      const wrote = await writeShownPart(el as HTMLInputElement, display, want, edited);
      if (edited?.()) return { ok: false, partial, edited: true };
      if (wrote === "lost") {
        await putBackAfterFail(ref, before, edited);
        return { ok: false, partial, lost: true };
      }
      // Each written part is judged by the display on the page now, found again from its input: a page can put a new display node in
      // place of the one Fill wrote through (the old one, off the page, keeps its digits). No display any more: not kept.
      checks.push(() => { const d = partDisplay(el); return d !== null && d.isConnected && shows(d, want); });
      any = true;
      continue;
    }

    // 4. Non-Workday native input: write through writeKept and verify value.
    const input = el as HTMLInputElement;
    const w = await writeKept(input, want, now => datePartMatches(now, role, want));
    if (edited?.()) return { ok: false, partial, edited: true };
    if (w.verdict !== "kept") {
      await putBackAfterFail(ref, before, edited);
      return { ok: false, partial, ...(w.verdict === "lost" ? { lost: true as const } : {}) };
    }
    checks.push(() => input.isConnected && datePartMatches(input.value, role, want));
    any = true;
  }
  if (ref.els.some(e => !e.isConnected)) { await putBackAfterFail(ref, before, edited); return { ok: false, partial, gone: true }; } // gone while the last part settled: not filled
  // Each part was checked as it was written; a later part's write can still undo an earlier one (a year that resets its month).
  // Every written part is read again now: a date that no longer shows all of them is put back and never reported filled.
  if (!checks.every(check => check())) {
    if (edited?.()) return { ok: false, partial, edited: true };
    await putBackAfterFail(ref, before, edited);
    return { ok: false, partial, lost: true };
  }
  const hidden = ref.els[0]?.ownerDocument.hidden === true && checks.length > 0;
  const out = { ok: any, partial, ...(hidden ? { recheck: () => ref.els.every(e => e.isConnected) && checks.every(check => check()) } : {}) };
  return long === undefined ? out : { ...out, long };
}

// --- calendar dialog date driver ----------------------------------------------------------

/** Maximum prev/next navigation steps Stage 2 takes in a calendar dialog before giving up. */
export const MAX_DIALOG_STEPS = 24;

const MONTH_NAME_RE = /\b(jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\b/i;

/** Whether `text` displays the saved date `p` (supports ISO, US/EU numeric, and named-month formats). */
export function matchesSavedDate(text: string, p: { y: string; m: string; d: string }): boolean {
  const s = text.trim();
  if (!s) return false;
  const direct = parseDate(s);
  if (direct) {
    return direct.y === p.y && (!p.m || direct.m === p.m) && (!p.d || direct.d === p.d);
  }
  const yearMatch = new RegExp(`\\b${p.y}\\b`).test(s);
  if (!yearMatch) return false;
  const wantM = p.m ? Number(p.m) : 0;
  const wantD = p.d ? Number(p.d) : 0;
  // Numeric formats not handled by parseDate: DD/MM/YYYY, DD.MM.YYYY, DD-MM-YYYY, YYYY/MM/DD
  const ymd = /^(\d{4})[/.-](\d{1,2})(?:[/.-](\d{1,2}))?$/.exec(s);
  if (ymd) {
    return ymd[1] === p.y && (!wantM || Number(ymd[2]) === wantM) && (!wantD || Number(ymd[3] ?? "0") === wantD);
  }
  const dmy = /^(\d{1,2})[/.-](\d{1,2})[/.-](\d{4})$/.exec(s);
  if (dmy) {
    const a = Number(dmy[1]), b = Number(dmy[2]);
    return dmy[3] === p.y && ((a === wantM && b === wantD) || (b === wantM && a === wantD));
  }
  // Named month formats: "June 15, 2026", "15 Jun 2026", "June 2026"
  const mHit = MONTH_NAME_RE.exec(s);
  if (!mHit) return !wantM && !wantD;
  const gotM = monthIndex(mHit[1]!.replace(/^sept$/i, "sep"));
  if (wantM && gotM !== wantM) return false;
  if (!wantD) return true;
  // Remove the 4-digit year and check for a 1-2 digit day token matching wantD.
  const withoutYear = s.replace(new RegExp(`\\b${p.y}\\b`), " ");
  const days = Array.from(withoutYear.matchAll(/\b(\d{1,2})\b/g)).map(x => Number(x[1]));
  return days.includes(wantD);
}

/** Parse a month and 4-digit year from a calendar dialog header string (e.g. "June 2026", "2026 Jun"). */
function parseMonthYearHeader(text: string): { month: number; year: number } | null {
  const s = text.replace(/\s+/g, " ").trim();
  if (!s || s.length > 80) return null;
  const yHit = /\b((?:19|20)\d{2})\b/.exec(s);
  const mHit = MONTH_NAME_RE.exec(s);
  if (!yHit || !mHit) return null;
  const month = monthIndex(mHit[1]!.replace(/^sept$/i, "sep"));
  if (!month) return null;
  return { month, year: Number(yHit[1]) };
}

function resolveIdRef(el: Element, id: string): HTMLElement | null {
  const root = el.getRootNode() as DocumentFragment;
  return (root.getElementById?.(id) ?? el.ownerDocument.getElementById(id)) as HTMLElement | null;
}

function visibleDialogs(root: ParentNode): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>("[role=dialog], [role=grid]")).filter(d => d.isConnected && d.getClientRects().length > 0);
}

/**
 * Find the calendar popup owned by `trigger`: first via `aria-controls` / `aria-owns`,
 * else a newly visible `[role="dialog"]` or `[role="grid"]` not present in `before`.
 */
function findDialogPopup(trigger: HTMLElement, before: ReadonlySet<HTMLElement>): HTMLElement | null {
  for (const attr of ["aria-controls", "aria-owns"]) {
    for (const id of (trigger.getAttribute(attr) ?? "").split(/\s+/)) {
      if (!id) continue;
      const target = resolveIdRef(trigger, id);
      if (target && target.isConnected && target.getClientRects().length > 0) return target;
    }
  }
  const roots = [trigger.getRootNode() as ParentNode, trigger.ownerDocument];
  for (const r of roots) {
    const fresh = visibleDialogs(r).filter(d => !before.has(d));
    if (fresh.length === 0) continue;
    // Prefer an enclosing role="dialog" over a nested role="grid" so header and nav buttons are included.
    const outer = fresh.find(d => d.getAttribute("role") === "dialog" && !fresh.some(o => o !== d && o.contains(d)));
    if (outer) return outer;
    return fresh[0]!;
  }
  return null;
}

function walkDescendants(root: HTMLElement): HTMLElement[] {
  const out: HTMLElement[] = [];
  const stack: HTMLElement[] = Array.from(root.children ?? []) as HTMLElement[];
  for (let i = 0; i < stack.length; i++) {
    const el = stack[i]!;
    out.push(el);
    const kids = el.children;
    if (kids && kids.length > 0) {
      for (let j = 0; j < kids.length; j++) stack.push(kids[j] as HTMLElement);
    }
  }
  return out;
}

function readCalendarMonthYear(popup: HTMLElement, grid: HTMLElement): { month: number; year: number } | null {
  for (const node of [grid, popup]) {
    const labelledBy = node.getAttribute("aria-labelledby");
    if (labelledBy) {
      const joined = labelledBy.split(/\s+/).map(id => id ? txt(resolveIdRef(node, id) ?? ({ textContent: "" } as Element)) : "").join(" ");
      const parsed = parseMonthYearHeader(joined);
      if (parsed) return parsed;
    }
    const label = node.getAttribute("aria-label");
    if (label) {
      const parsed = parseMonthYearHeader(label);
      if (parsed) return parsed;
    }
  }
  // Walk elements in popup excluding gridcells to find heading / live region / header text.
  const cells = new Set(Array.from(popup.querySelectorAll<HTMLElement>("[role=gridcell]")));
  const inCell = (e: HTMLElement): boolean => {
    let n: HTMLElement | null = e;
    while (n && n !== popup) { if (cells.has(n)) return true; n = n.parentElement; }
    return false;
  };
  const all = walkDescendants(popup);
  const priority: HTMLElement[] = [];
  const rest: HTMLElement[] = [];
  for (const el of all) {
    if (!el.isConnected || el.getClientRects().length === 0 || inCell(el)) continue;
    if (/^h[1-6]$/.test(el.localName) || el.getAttribute("role") === "heading" || el.getAttribute("aria-live") !== null) priority.push(el);
    else rest.push(el);
  }
  for (const el of [...priority, ...rest]) {
    const parsed = parseMonthYearHeader(txt(el));
    if (parsed) return parsed;
  }
  return null;
}

const NAV_PREV_RE = /\b(prev(?:ious)?|back|earlier)\b/i;
const NAV_NEXT_RE = /\b(next|forward|later)\b/i;
const NAV_PREV_SYM = /^[<‹«←◀]$/;
const NAV_NEXT_SYM = /^[>›»→▶]$/;

function findNavButton(popup: HTMLElement, dir: "prev" | "next", unit: "month" | "year"): HTMLElement | null {
  const cells = new Set(Array.from(popup.querySelectorAll<HTMLElement>("[role=gridcell]")));
  const inCell = (e: HTMLElement): boolean => {
    let n: HTMLElement | null = e;
    while (n && n !== popup) { if (cells.has(n)) return true; n = n.parentElement; }
    return false;
  };
  const all = walkDescendants(popup);
  const btns = all.filter(el =>
    (el.localName === "button" || el.getAttribute("role") === "button")
    && el.isConnected && el.getClientRects().length > 0
    && (el as HTMLButtonElement).disabled !== true && el.getAttribute("aria-disabled") !== "true"
    && !inCell(el),
  );
  const re = dir === "prev" ? NAV_PREV_RE : NAV_NEXT_RE;
  const sym = dir === "prev" ? NAV_PREV_SYM : NAV_NEXT_SYM;
  for (const b of btns) {
    const meta = `${b.getAttribute("aria-label") ?? ""} ${b.getAttribute("title") ?? ""}`.trim();
    const label = txt(b);
    const combined = `${meta} ${label}`.trim();
    const mentionsYear = /\byear\b/i.test(combined);
    if (unit === "year") {
      if (mentionsYear && re.test(combined)) return b;
      continue;
    }
    if (mentionsYear) continue;
    if (re.test(combined) || sym.test(label)) return b;
  }
  return null;
}

const OUTSIDE_CLASS_RE = /\b(outside|other[-_]?month|adjacent|trailing|leading)\b/i;

function isOutsideCell(cell: HTMLElement): boolean {
  if (cell.getAttribute("data-outside-month") === "true" || cell.getAttribute("data-other-month") === "true") return true;
  const cls = cell.getAttribute("class") ?? "";
  return OUTSIDE_CLASS_RE.test(cls);
}

function dayClickTarget(cell: HTMLElement): HTMLElement | null {
  if (cell.getAttribute("aria-disabled") === "true") return null;
  const inner = walkDescendants(cell).find(
    e => (e.localName === "button" || e.getAttribute("role") === "button") && e.isConnected && e.getClientRects().length > 0,
  );
  if (inner) {
    if ((inner as HTMLButtonElement).disabled === true || inner.getAttribute("aria-disabled") === "true") return null;
    return inner;
  }
  if ((cell as HTMLButtonElement).disabled === true) return null;
  return cell;
}

function findDayCell(grid: HTMLElement, year: number, month: number, day: number): HTMLElement | null {
  const cells = Array.from(grid.querySelectorAll<HTMLElement>("[role=gridcell]")).filter(c => c.isConnected && c.getClientRects().length > 0);
  const wantIso = `${year}-${String(month).padStart(2, "0")}-${String(day).padStart(2, "0")}`;
  const wantParsed = { y: String(year), m: String(month).padStart(2, "0"), d: String(day).padStart(2, "0") };
  // Pass 1: exact match via data-date or full-date aria-label.
  for (const c of cells) {
    const target = dayClickTarget(c);
    if (!target) continue;
    const dd = c.getAttribute("data-date") ?? target.getAttribute("data-date") ?? "";
    if (dd === wantIso) return target;
    const al = c.getAttribute("aria-label") ?? target.getAttribute("aria-label") ?? "";
    if (al && matchesSavedDate(al, wantParsed)) return target;
  }
  // Pass 2: day number text on in-month cells whose aria-label does not name a different month/year.
  for (const c of cells) {
    if (isOutsideCell(c)) continue;
    const target = dayClickTarget(c);
    if (!target) continue;
    const al = c.getAttribute("aria-label") ?? target.getAttribute("aria-label") ?? "";
    if (al) {
      const hdr = parseMonthYearHeader(al);
      if (hdr && (hdr.month !== month || hdr.year !== year)) continue;
    }
    const label = txt(target) || txt(c);
    if (/^\d{1,2}$/.test(label) && Number(label) === day) return target;
  }
  return null;
}

/**
 * Two-stage driver for `aria-haspopup="dialog"|"grid"` date pickers.
 * Stage 1: editable `<input>` tries direct `writeKept` using the saved date format without opening the popup.
 * Stage 2: read-only controls, non-input triggers, or rejected Stage 1 writes open the calendar dialog/grid,
 * navigate month/year within `MAX_DIALOG_STEPS` and `Typing.budget`, click the matching `[role="gridcell"]`,
 * and verify the resulting value after `settle`. Dismisses with `Escape` and returns `"manual"` on any failure.
 */
async function fillDialogDate(ref: FieldRef, saved: string, typing: Typing): Promise<Result> {
  const el = ref.els[0]!;
  const parsed = parseDate(saved);
  if (!parsed) return { ok: false, reason: "manual" };

  const readMatches = (): boolean => {
    if (!el.isConnected) return false;
    if (el.localName === "input") return matchesSavedDate((el as HTMLInputElement).value, parsed);
    return readWidgetValue(el).some(v => matchesSavedDate(v, parsed));
  };

  // Stage 1: direct writeKept on editable inputs without opening the calendar popup.
  const isEditableInput = el.localName === "input"
    && !(el as HTMLInputElement).readOnly
    && el.getAttribute("aria-readonly") !== "true";
  if (isEditableInput) {
    const input = el as HTMLInputElement;
    const toWrite = input.type === "date" || input.type === "month" ? isoFor(input.type, saved) : saved.trim();
    if (toWrite) {
      const long = tooLong(input, toWrite, "answer");
      if (long) return { ok: false, reason: "too_long", detail: long };
      const beforeVal = input.value;
      const w = await writeKept(input, toWrite, now => matchesSavedDate(now, parsed));
      if (typing.edited?.()) return { ok: false, reason: "has_value" };
      if (w.verdict === "kept") {
        return { ok: true, ...(w.recheck ? { recheck: w.recheck } : {}) };
      }
      // Clean up rejected text before falling through to Stage 2.
      if (input.value !== beforeVal) setText(input, beforeVal);
    }
  }

  // Stage 2: calendar dialog/grid navigation requires a full date (year, month, day).
  if (!parsed.m || !parsed.d) return { ok: false, reason: "manual" };
  const targetYear = Number(parsed.y), targetMonth = Number(parsed.m), targetDay = Number(parsed.d);

  const b = typing.budget;
  const roomFor = (cap: number): number => Math.min(cap, b ? COMBO_FILL_CAP_MS - (b.comboSpent ?? 0) : Infinity, (b?.until ?? Infinity) - Date.now());
  const stop = (): void => { if (b) b.cut = true; };
  const root = widgetRoots(el);
  const timed = async (cap: number, cond: () => boolean): Promise<boolean> => {
    const start = Date.now();
    const room = roomFor(cap);
    if (room <= 0) { stop(); return false; }
    const wait = waitFor(cond, room, root);
    let got = false;
    try { got = await (typing.excluding ? typing.excluding(wait) : wait); } finally { if (b) b.comboSpent = (b.comboSpent ?? 0) + Math.max(0, Date.now() - start); }
    if (!got && room < cap) stop();
    return got;
  };

  if (roomFor(1) <= 0) { stop(); return { ok: false, reason: "manual" }; }
  const beforeDialogs = new Set<HTMLElement>([
    ...visibleDialogs(el.getRootNode() as ParentNode),
    ...visibleDialogs(el.ownerDocument),
  ]);

  let popup: HTMLElement | null = null;
  const dismiss = (): Result => {
    if (popup && popup.isConnected) key(popup, "Escape");
    key(el, "Escape");
    return { ok: false, reason: "manual" };
  };

  el.focus({ preventScroll: true });
  realClick(el);
  if (!(await timed(500, () => (popup = findDialogPopup(el, beforeDialogs)) !== null)) && roomFor(1) > 0) {
    key(el, "ArrowDown");
    await timed(300, () => (popup = findDialogPopup(el, beforeDialogs)) !== null);
  }
  if (typing.edited?.()) return { ok: false, reason: "has_value" };
  if (!popup) return dismiss();

  const getGrid = (): HTMLElement | null => {
    if (!popup || !popup.isConnected) return null;
    return popup.getAttribute("role") === "grid" ? popup : popup.querySelector<HTMLElement>("[role=grid]");
  };
  let grid = getGrid();
  if (!grid || grid.querySelectorAll("[role=gridcell]").length === 0) return dismiss();

  let cur = readCalendarMonthYear(popup, grid);
  if (!cur) return dismiss();

  let steps = 0;
  while (cur.year !== targetYear || cur.month !== targetMonth) {
    if (typing.edited?.()) return { ok: false, reason: "has_value" };
    if (steps >= MAX_DIALOG_STEPS || roomFor(1) <= 0) {
      if (roomFor(1) <= 0) stop();
      return dismiss();
    }
    const diff = (targetYear - cur.year) * 12 + (targetMonth - cur.month);
    const dir: "prev" | "next" = diff > 0 ? "next" : "prev";
    const yearBtn = Math.abs(diff) >= 12 ? findNavButton(popup, dir, "year") : null;
    const btn = yearBtn ?? findNavButton(popup, dir, "month");
    if (!btn) return dismiss();
    if (!yearBtn && Math.abs(diff) > MAX_DIALOG_STEPS - steps) return dismiss();

    const prevKey = `${cur.year}-${cur.month}`;
    realClick(btn);
    steps++;
    const changed = await timed(400, () => {
      const g = getGrid();
      if (!popup || !g) return false;
      const next = readCalendarMonthYear(popup, g);
      return next !== null && `${next.year}-${next.month}` !== prevKey;
    });
    if (!changed) return dismiss();
    grid = getGrid();
    if (!grid) return dismiss();
    const next = readCalendarMonthYear(popup, grid);
    if (!next) return dismiss();
    const nextDiff = (targetYear - next.year) * 12 + (targetMonth - next.month);
    if (Math.abs(nextDiff) >= Math.abs(diff)) return dismiss();
    cur = next;
  }

  if (typing.edited?.()) return { ok: false, reason: "has_value" };
  grid = getGrid();
  if (!grid) return dismiss();
  const dayTarget = findDayCell(grid, targetYear, targetMonth, targetDay);
  if (!dayTarget) return dismiss();

  realClick(dayTarget);
  await settle(el);
  if (typing.edited?.()) return { ok: false, reason: "has_value" };
  if (!readMatches()) {
    await timed(400, readMatches);
  }
  if (!readMatches()) return dismiss();

  if (popup.isConnected && popup.getClientRects().length > 0) key(el, "Escape");
  return el.ownerDocument.hidden === true ? { ok: true, recheck: readMatches } : { ok: true };
}

function codeDigitsOffered(el: HTMLElement): string[] {
  const texts = el.localName === "select" ? Array.from((el as HTMLSelectElement).options).map(o => o.text) : comboOptions(el);
  return texts.map(codeDigits).filter(Boolean);
}

async function fillSplitPhone(ref: FieldRef, saved: string): Promise<Result> {
  const [codeEl, numEl] = ref.els as [HTMLElement, HTMLElement];
  const p = parsePhone(saved, codeDigitsOffered(codeEl));
  const none: Result = { ok: false, reason: "no_option" };
  if (!p) return none;
  // Nothing is written unless both parts fit their boxes: a number without its code would land under the wrong country.
  const codeTyped = codeEl.localName !== "select" && codeEl.getAttribute("role") !== "combobox" && codeEl.getAttribute("aria-haspopup") !== "listbox";
  const long = tooLong(numEl, p.national, "answer") ?? (p.cc && codeTyped ? tooLong(codeEl, `+${p.cc}`, "answer") : null);
  if (long) return { ok: false, reason: "too_long", detail: long };
  if (p.cc) {
    let ok: boolean;
    if (codeEl.localName === "select") {
      const s = codeEl as HTMLSelectElement;
      const o = Array.from(s.options).find(x => codeDigits(x.text) === p.cc);
      ok = !!o;
      if (o) { s.value = o.value; fire(s, "input"); fire(s, "change"); }
    } else if (codeEl.getAttribute("role") === "combobox" || codeEl.getAttribute("aria-haspopup") === "listbox") {
      ok = (await driveCombo(codeEl, opts => opts.find(o => codeDigits(o) === p.cc) ?? null, "", false)) !== false;
    } else {
      setText(codeEl as HTMLInputElement, `+${p.cc}`);
      ok = true;
    }
    if (!ok) return none; // a number without its code would land under the wrong country
  }
  setText(numEl as HTMLInputElement, p.national);
  return (numEl as HTMLInputElement).value !== "" ? { ok: true } : none;
}

// --- the fill loop ------------------------------------------------------------------------------

function hasValue(ref: FieldRef): boolean {
  const first = ref.els[0]!;
  switch (ref.widget) {
    // A Workday part whose display box shows digits holds a value even while its input reads "" (the box is the widget's state).
    case "split-date": return ref.els.some(e =>
      isComboWidget(e)
        ? readWidgetValue(e).length > 0
        : e.localName === "select"
          ? (e as HTMLSelectElement).value !== ""
          : ((e as HTMLInputElement).value ?? "") !== "" || showsDigits(e),
    );
    case "split-phone": return (ref.els[1] as HTMLInputElement).value !== "";
    // A multi Workday prompt with chips still takes the values it lacks: drivePrompt decides, one value at a time.
    case "combobox": return readWidgetValue(first).length > 0 && !(ref.info.multi === true && isPromptInput(first));
    case "aria-radio": return ref.els.some(e => e.getAttribute("aria-checked") === "true");
    case "aria-checkbox": return first.getAttribute("aria-checked") === "true";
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
  // An upload input is usually hidden behind its button: outline the widget around it.
  if (ref.info.kind === "file") return (first.closest("[role=group], fieldset") as HTMLElement | null) ?? first.parentElement ?? first;
  return first;
}

function mark(ref: FieldRef, review: boolean, title: string): void {
  const target = markTarget(ref);
  target.style.outline = `2px solid ${review ? COLORS.review : COLORS.ok}`;
  target.style.outlineOffset = "2px";
  target.setAttribute("data-vani-fill", review ? "review" : "ok");
  target.setAttribute("data-vani-why", title);
  marked.add(target);
}

function unmark(el: HTMLElement): void {
  if (el.style) {
    el.style.outline = "";
    el.style.outlineOffset = "";
  }
  el.removeAttribute?.("data-vani-fill");
  el.removeAttribute?.("data-vani-why");
}

/**
 * Take the outlines off. When the person clears them (the default) they have looked at what Fill wrote, so it is
 * no longer "still exactly what Fill wrote": the record of that goes too (extract.recordFill). A new Fill clears
 * the outlines only (`forget: false`): the fields it then skips as already filled still hold the earlier fill,
 * and must still read as Vani's when the form is saved.
 */
export function clearMarks(root: ParentNode = document, opts: { forget?: boolean } = {}): void {
  const prev = [...marked];
  marked.clear();
  for (const el of prev) unmark(el);
  root.querySelectorAll<HTMLElement>("[data-vani-fill]").forEach(unmark);
  if (opts.forget !== false) forgetFills();
}

type Result = { ok: boolean; review?: boolean; meaning?: true; reason?: FillOutcome["reason"]; detail?: string; code?: Detail; /** The options a combobox showed while it was filled. */ options?: number; recheck?: () => boolean };

/** A write that was not kept is "manual" (never filled); one the control itself refused has no option for it. */
function keptResult(w: WriteResult): Result {
  if (w.verdict === "kept") return { ok: true, ...(w.recheck ? { recheck: w.recheck } : {}) };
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
    // A split date the page took back only in part (its year cleared, Fill's month still there) is put back whole, as a failed
    // write is, unless the person has entered it since Fill began (then it is theirs). Any other field the page took back is the
    // page's own value again.
    const backs = now.filter(w => w.ref.widget === "split-date" && w.restore);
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
  memo: SearchMemo; host: string; overwrite: boolean; budget: PromptBudget; excluding?: FillOptions["excluding"];
  /** Whether the person has edited this field since Fill began writing it: a split date stops there (fillSplitDate). */
  edited?: () => boolean;
}

async function fillOne(ref: FieldRef, m: Match, typeahead: boolean, pickOption: FillOptions["pickOption"], typing: Typing): Promise<Result> {
  const el = ref.els[0]!;
  // Only the prompt driver writes to a Workday prompt: a field made of one (a split phone's code control) is left for the person.
  if (ref.els.some(isPromptInput) && !(ref.widget === "combobox" && ref.els.length === 1)) return { ok: false, reason: "manual" };
  if (ref.dialogPicker) return fillDialogDate(ref, m.value[0] ?? "", typing);
  switch (ref.widget) {
    case "combobox":
    {
      if (isPromptInput(el)) return fillPrompt(el, m.value, ref.info.label, ref.info.multi === true, typing);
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
      if (r && picked !== null) return { ok: true, review: true, meaning: true, detail: `Your saved "${value.slice(0, 60)}" read as "${String(picked).slice(0, 60)}" by meaning, on this Mac: check it` };
      // The owner's city typed into a search box is a guess at which place the site's list means: yellow.
      if (r) return { ok: true, review: r === "check" || p.inferred() || (typing.city && seen.typed === true), ...options };
      if (seen.emptyList) await typing.memo.add(typing.host, ref.info);
      return { ok: false, reason: "manual", ...(seen.emptyList ? { detail: TYPE_TO_SEARCH } : {}), ...(seen.why ? { code: seen.why } : {}), ...options };
    }
    case "aria-radio": return (await fillAriaRadio(ref, m.value)) ? { ok: true } : { ok: false, reason: "no_option" };
    case "aria-checkbox": return (await fillAriaCheckbox(el, m.value)) ? { ok: true } : { ok: false, reason: "manual" };
    case "contenteditable": return setEditable(el, m.value[0] ?? "") ? { ok: true } : { ok: false, reason: "manual" };
    case "split-date": {
      const r = await fillSplitDate(ref, m.value[0] ?? "", typeahead, typing);
      if (r.edited) return { ok: false, reason: "has_value" }; // the person is entering the date: it is theirs, as one that held a value
      if (r.ok) return { ok: true, review: r.partial, ...(r.long ? { detail: r.long } : {}), ...(r.recheck ? { recheck: r.recheck } : {}) };
      if (r.lost) return { ok: false, reason: "manual", detail: KEPT_NOT }; // the widget does not show it: for the person's hand, never "filled"
      if (r.gone) return { ok: false, reason: "detached" }; // a part left the page while Fill waited: nothing is claimed
      return r.long ? { ok: false, reason: "too_long", detail: r.long } : { ok: false, reason: "no_option" };
    }
    case "split-phone": return fillSplitPhone(ref, m.value[0] ?? "");
    default: break;
  }
  if (el.localName === "select") {
    const r = setSelect(el as HTMLSelectElement, m.value, ref.info.label);
    return r.ok ? { ok: true, review: r.partial } : { ok: false, reason: "no_option" };
  }
  if (ref.info.kind === "radio" || ref.info.kind === "checkbox") {
    return setGroup(ref.els as HTMLInputElement[], m.value, ref.info.kind === "checkbox" && ref.info.options.length <= 1) ? { ok: true } : { ok: false, reason: "no_option" };
  }
  const v = m.value[0] ?? "";
  const type = el.localName === "input" ? (el as HTMLInputElement).type : "";
  if (type === "date" || type === "month") {
    // The control only accepts its own ISO form and blanks anything else: write that, and read it back.
    const iso = isoFor(type, v);
    if (iso === null) return { ok: false, reason: "no_option" };
    return keptResult(await writeKept(el as HTMLInputElement, iso, sameKept));
  }
  const long = tooLong(el, v, "answer");
  if (long) return { ok: false, reason: "too_long", detail: long };
  if (v === "") { setText(el as HTMLInputElement, v); return { ok: true }; }
  return keptResult(await writeKept(el as HTMLInputElement, v, textKept));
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
  /** The page's host, which a search box found empty-until-typed is remembered under. fillAll fills it from its own `host`. */
  host?: string;
  /** Where search boxes found empty-until-typed are remembered; chrome.storage.local by default. */
  searchBoxes?: SearchMemo;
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
type Restore = (stop?: () => boolean) => void | Promise<boolean>;

/**
 * What each part of a split date holds as the person sees it: its input's value, or, for a Workday part whose input reads "" while
 * its display box shows digits (the box is the widget's state), those digits. What Fill's rollback and Undo put back.
 */
function shownValues(ref: FieldRef): string[] {
  return ref.els.map(e => {
    if (isComboWidget(e)) return readWidgetValue(e)[0] ?? "";
    const v = (e as HTMLInputElement).value ?? "";
    const d = v === "" && e.localName === "input" ? partDisplay(e) : null;
    return d ? shownDigits(d) : v;
  });
}

function restoreFor(ref: FieldRef): Restore | null {
  const els = ref.els;
  const el = els[0]!;
  if (ref.dialogPicker && (ref.widget === "combobox" || (el as HTMLInputElement).readOnly)) return null;
  switch (ref.widget) {
    // A Workday prompt goes back by deleting the chips Fill adds. Any other widget Fill drove by clicking its options
    // has no safe way back: clicking again chooses, it does not clear.
    case "combobox": return isPromptInput(el) ? promptRestore(el) : null;
    case "aria-radio": return null;
    case "aria-checkbox": {
      const was = el.getAttribute("aria-checked") === "true";
      return () => { if ((el.getAttribute("aria-checked") === "true") !== was) realClick(el); };
    }
    case "contenteditable": {
      const was = el.textContent ?? "";
      return () => { if (was === "") { el.textContent = ""; fire(el, "input"); } else setEditable(el, was); };
    }
    case "split-date": case "split-phone": {
      if (els.some(p => isComboWidget(p))) return null;
      // Split dates (both Workday display-box and native input/select) go back through putBackDate so confirmLate and undoFill verify every part.
      if (ref.widget === "split-date") {
        const shown = shownValues(ref);
        return async (stop?: () => boolean) => putBackDate(ref, shown, stop);
      }
      const was = els.map(p => (p as HTMLInputElement).value);
      return () => els.forEach((p, i) => {
        if (p.localName === "select") { (p as HTMLSelectElement).value = was[i]!; fire(p, "input"); fire(p, "change"); }
        else setText(p as HTMLInputElement, was[i]!);
      });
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
  /** The field's value before Fill wrote it. */
  before: string[];
  restore: Restore | null;
  /** What the field held right after Fill wrote it (set by remember). */
  after: string[];
  /** What the field read the moment its write returned, and the person-event count then (stampWrite): see remember. */
  wrote?: { value: string[]; seq: number };
  /** The person-event count as Fill began writing the field (stampWrite). */
  seq0?: number;
  /** The person edited the field while Fill was writing it: it is theirs (stampWrite, remember). */
  during?: true;
  /** Set for a write made in a hidden tab, whose "kept" is provisional until confirmLate has read it again. */
  recheck?: () => boolean;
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
    try {
      const now = readRefValue(w.ref);
      const theirs = w.wrote !== undefined && personSince(w.ref, w.wrote.seq) && !sameValues(now, w.wrote.value);
      w.after = recordFill(w.ref, w.key, w.review, w.meaning === true, theirs && w.wrote ? w.wrote.value : now);
    } catch { continue; } // an unreadable field is a field never claimed as Vani's own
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
export function undoFill(onRestored?: (ref: FieldRef) => void, onEdited?: (ref: FieldRef) => void): Promise<UndoReport> {
  // One pass, as Fill's own: a Workday date goes back by focusing its parts, and those focus moves are not the person's.
  return asFillPass(() => undoPass(onRestored, onEdited));
}

async function undoPass(onRestored?: (ref: FieldRef) => void, onEdited?: (ref: FieldRef) => void): Promise<UndoReport> {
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
    const target = markTarget(w.ref);
    unmark(target);
    marked.delete(target);
    forgetFill(w.ref);
    putBackDone(w.ref);
    // A Suggest answer filled here was tagged a draft, and a Review apply tagged with its answer or as the provider's;
    // with it undone, what the person writes next is their own.
    for (const e of w.ref.els) for (const a of ["data-vani-draft", "data-vani-draft-text", AI_ATTR, ANSWER_OF_ATTR]) e.removeAttribute(a);
    report.restored++;
    onRestored?.(w.ref);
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
    let before: string[] = [];
    let restore: Restore | null = null;
    try { before = readRefValue(ref); restore = restoreFor(ref); } catch { /* nothing to put back: undo reports it by hand */ }
    const city = opts.typeCity === true && isCityPicker(ref.info);
    const typing: Typing = {
      city, cityField: isCityPicker(ref.info), memo: opts.searchBoxes ?? searchBoxes, host: opts.host ?? ref.els[0]?.ownerDocument?.location?.hostname ?? "",
      overwrite: opts.overwrite === true, budget: opts.promptBudget ?? newPromptBudget(), ...(opts.excluding ? { excluding: opts.excluding } : {}),
      edited: () => personSince(ref, seq0, true),
      ...(opts.cityPlaces ? { places: opts.cityPlaces } : {}),
    };
    const r = await fillOne(ref, m, opts.typeahead === true || city, opts.pickOption, typing);
    if (r.reason === "too_long" && r.detail) {
      // Left empty on purpose: outline it, so the person sees the field was not answered and why.
      mark(ref, true, r.detail);
      return no({ label, filled: false, reason: "too_long", detail: r.detail, key });
    }
    if (!r.ok) return no({ label, filled: false, reason: r.reason ?? "no_option", ...(r.detail ? { detail: r.detail } : {}), ...(r.code ? { code: r.code } : {}), ...(r.options !== undefined ? { options: r.options } : {}), key });
    const review = m.review || r.review === true;
    // Yellow only for an embedding's reading (Match.meaning, or a pick made while the list was open for a match that was
    // not already yellow): the answer behind it is not demoted when the fill comes back unchanged (bank.mergeCapture).
    const meaning = m.meaning === true || (r.meaning === true && !m.review);
    mark(ref, review, r.detail ?? `${m.via} ${m.score.toFixed(2)}: ${key}` + (m.note ? `. ${m.note}` : "")); // a part left out for its limit, or why an answer needs a look, says so on the page
    return { outcome: { label, filled: true, via: m.via, score: m.score, review, key, ...(r.review === true ? { check: true } : {}), ...(r.options !== undefined ? { options: r.options } : {}) }, written: { ref, key, review, ...(meaning ? { meaning: true as const } : {}), before, restore, after: [], seq0, ...(r.recheck ? { recheck: r.recheck } : {}) } };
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
  el.setAttribute("data-vani-draft", "1");
  el.setAttribute("data-vani-draft-text", text);
  mark(ref, true, "draft: review before you submit");
  return { label, filled: true, review: true };
}

/**
 * Put a file into an input through DataTransfer, the way a drop does, and read it back. "refused": the page dropped it.
 * A Workday upload widget takes the file as a request to its server and may empty the input, so there the input proves nothing: the
 * send is "taken" when the widget shows it (wdupload.uploadChanged, within the wait, which ends by opts.until and is off the rounds'
 * clock), "refused" when the page emptied the input and showed nothing new, and otherwise "unconfirmed": it was sent, so it is for the
 * person to check and is never sent again (wdupload.uploadWasSent).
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
  fire(el, "input");
  fire(el, "change");
  if (!widget || !before) return "taken";
  noteUploadSent(el);
  const wait = waitFor(() => { const root = widget.isConnected ? widget : uploadRoot(el); return root !== null && uploadChanged(root, before, el); }, uploadWaitMs(opts.uploadMs ?? UPLOAD_CONFIRM_MS, opts.until, Date.now()), el.ownerDocument);
  if (await (opts.excluding ? opts.excluding(wait) : wait)) return "taken";
  const kept = (): number => el.files?.length ?? 0; // read again: the page may have emptied the input since it was set
  if (kept() === 0) { forgetUploadSent(el); return "refused"; }
  return "unconfirmed";
}

/** A Workday widget that shows a file, or was sent one, keeps it, overwrite or not: a second attach there uploads a second file. */
const holdsFile = (ref: FieldRef, el: HTMLInputElement, opts: FillOptions): boolean => uploadWasSent(el) || uploadItems(el) > 0 || (!opts.overwrite && hasValue(ref));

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
  if (uploadWasSent(el) || uploadItems(el) > 0) return { label, filled: false, reason: "has_value" }; // one appeared while the file was fetched
  const res = await putFile(el, r.name, r.bytes, opts);
  if (res === "refused") return { label, filled: false, reason: "refused", detail: PAGE_REFUSED_FILE };
  el.setAttribute("data-vani-file", `${r.name}\t${r.bytes.length}`);
  noteVaniAttach(el);
  const when = r.pickedAt ? `, chosen ${r.pickedAt.slice(0, 10)}` : "";
  if (res === "unconfirmed") {
    mark(ref, true, `resume: ${r.name}${when}. Check the upload: the page has not shown the file yet`);
    return { label, filled: true, review: true, check: true };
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
  if (uploadWasSent(el) || uploadItems(el) > 0) return { label, filled: false, reason: "has_value" };
  const res = await putFile(el, r.name, r.bytes, opts);
  if (res === "refused") return { label, filled: false, reason: "refused", detail: PAGE_REFUSED_COVER };
  el.setAttribute("data-vani-file", `${r.name}\t${r.bytes.length}`);
  noteVaniAttach(el);
  if (res === "unconfirmed") {
    mark(ref, true, `cover letter: ${r.name}. Check the upload: the page has not shown the file yet`);
    return { label, filled: true, review: true, check: true };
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
/** Write a contact value the host supplied. The outline names the key, never the value. */
async function writeSupplied(ref: FieldRef, text: string, review: boolean, key: string): Promise<{ outcome: FillOutcome; written?: Written }> {
  const label = ref.info.label;
  const no = (outcome: FillOutcome) => ({ outcome });
  if (ref.manual) return no({ label, filled: false, reason: "manual", key });
  if (ref.els.some(e => !e.isConnected)) return no({ label, filled: false, reason: "detached", key });
  const el = ref.els[0];
  if (!el || ref.els.length !== 1 || (ref.widget !== "native" && ref.widget !== undefined)) return no({ label, filled: false, reason: "manual", key });
  if (hasValue(ref)) return no({ label, filled: false, reason: "has_value", key });
  fillTouching(ref);
  const seq0 = personSeq;
  let before: string[] = [];
  let restore: Restore | null = null;
  try { before = readRefValue(ref); restore = restoreFor(ref); } catch { /* undo will say so */ }
  const long = tooLong(el, text, "answer");
  if (long) {
    mark(ref, true, long);
    return no({ label, filled: false, reason: "too_long", detail: long, key });
  }
  const kept = keptResult(await writeKept(el as HTMLInputElement, text, textKept));
  if (!kept.ok) return no({ label, filled: false, reason: kept.reason ?? "manual", ...(kept.detail ? { detail: kept.detail } : {}), key });
  mark(ref, review, review ? "a model chose this contact key" : "contact");
  return {
    outcome: { label, filled: true, via: "autocomplete", review, key },
    written: { ref, key, review, before, restore, after: [], seq0, ...(kept.recheck ? { recheck: kept.recheck } : {}) },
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
  const notRun = (label: string, note?: string): FillOutcome => {
    if (jarvisAbsent) return { label, filled: false, reason: "no_match" };
    return { label, filled: false, reason: "not_run", detail: note && note.includes(NOT_RUN_NOTE) ? note : NOT_RUN_NOTE };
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
        // A dropdown or search-as-you-type picker takes the contact as one of its own options, chosen and read back
        // like a saved answer; typing it into the picker's box would leave nothing selected.
        const t = ref.widget === "native" || ref.widget === undefined
          ? await writeSupplied(ref, got.text, false, catalog)
          : await fillTracked(ref, contactMatch(ref.info, catalog, got.text), opts);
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
    if (!found && contactsDown !== undefined) return notRun(ref.info.label, contactsDown);
    // Jarvis owns a contact once it holds one, and the popup's edits go there, so the bank's copy may be the older
    // one: filled for a look, never as confident as Jarvis's own value.
    const m = found && jarvisMayBeNewer ? { ...found, review: true, note: CONTACT_FROM_BANK } : found;
    if (!m && opts.contacts && mayAskContactKey(ref.info)) {
      if (chooseDown || budget?.down === true) return notRun(ref.info.label);
      if (budget ? budget.chooseLeft <= 0 || budget.chooseMsLeft <= 0 : asks >= MAX_CONTACT_ASKS) return notRun(ref.info.label);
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
        const t = await writeSupplied(ref, choice.text, true, choice.key);
        if (t.written) written.push(t.written);
        return t.outcome;
      }
      if (choice.status === "not_run") return notRun(ref.info.label, choice.note);
      return { label: ref.info.label, filled: false, reason: "no_match" };
    }
    if (!m) return { label: ref.info.label, filled: false, reason: "no_match" };
    const t = await fillTracked(ref, m, opts);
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
      out[i] = await one(refs[i]!);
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
