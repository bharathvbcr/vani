// Capture that does not depend on catching the final click. The tracker keeps a
// per-page set of the answers the user has given (a field is read when a trusted
// event lands on it, and again once the page's handlers have run; a combobox the user operated is also re-read at
// their own flush; a value a page script set on its own is never read) and flushes it when the page is about
// to go away: submit, an advance click, Enter, a route change, pagehide or the
// tab being hidden. A flush sends only what the bank does not already hold, so
// flushing the same page twice saves nothing twice. Only a page that has shown
// at least MIN_FORM_FIELDS questions is flushed on its own; on anything smaller
// (a search page) only an explicit Save saves. The DOM and the chrome
// messaging are injected so the DOM test page can drive it.
import type { Bank, FieldInfo } from "./types";
import { emptyBank } from "./types";
import { BANK_FULL, answerKey, hostDisabled, mergeCapture, providerWrote } from "./bank";
import { classify } from "./classify";
import { type FieldRef, type FormScan, WD_DATE_WRAPPER, fillActing, fillTouched, fillWriting, filledBy, inWorkdayDate, onFillPassEnd, onPutBack, partDisplay, readRefValue, scanForm, shownDigits, withReviewTags, workdayDate, writeStatus } from "./extract";
import { fieldDigest, pendingDiff } from "./capture";
import type { CaptureReply } from "./messages";
import { classifyNavButton, needsPortalContext, type NavButtonContext } from "./navbutton";
import { detectPortal, type PortalInfo } from "./portal";
import { comboWrapperOf, composedContains } from "./domwidget";
import { detectPortal } from "./portal";
import { PROMPT_POPUP, isPromptInput, popupInput } from "./workdayprompt";

/**
 * Fewer questions than this and a page is not treated as an application form:
 * no panel, and nothing is saved unless you press Save. A search page the popup
 * ran Vani on must not turn the query into an answer when you press Enter.
 */
export const MIN_FORM_FIELDS = 3;
/** Kinds a page fills from a resume or profile, and the most such fields one step may teach (tracker pageFilledCandidate). */
const PAGE_FILLED_KINDS: ReadonlySet<FieldInfo["kind"]> = new Set(["text", "date", "select"]);
const MAX_PAGE_FILLED = 40;
const MAX_PENDING = 1000;
/** The background refuses a capture message with more fields than this. */
const MAX_SEND = 500;
const MAX_OBSERVED_ROOTS = 64;
/** How far up from a touched element the search for its field climbs. */
const TOUCH_DEPTH = 64;
/**
 * How long after a trusted event the post-handler re-read still takes a field's DOM value as the user's (an input
 * mask finishing its rewrite). A late-setting combobox is covered separately by `operated`.
 */
export const TRUST_WINDOW_MS = 1000;
/** A target that can be a form control: only these cause a rescan when the last scan did not hold the target. */
const FIELDISH = "input, select, textarea, [contenteditable], [role=combobox], [role=listbox], [role=radiogroup], [role=radio], [role=checkbox], [role=switch], [role=textbox], [role=spinbutton], [role=slider], [role=option], [aria-pressed]";
const ARIA_CHOICE_KEYS = new Set([" ", "Spacebar", "Enter", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"]);
const ARIA_CHOICE_SELECTOR = "[role=radio], [role=checkbox], [role=switch], [aria-pressed], [role=radiogroup]";

export interface TrackerDeps {
  doc: Document;
  host: string;
  /** The bank to compare against. `fresh`: the Mac app's copy as it is now (an explicit save); without it a copy under 2 s old will do. */
  getBank(fresh?: boolean): Promise<Bank | null>;
  /** Send fields for storage; resolves with the counts, `{ error }` when the background refused them with a reason, or null if it did not answer. */
  send(fields: FieldInfo[], ctx?: { final: boolean }): Promise<CaptureReply | { error: string } | null>;
  /** The page changed shape (debounced, with a maximum wait so a mutation storm cannot starve it). */
  onDom?: () => void;
  /** Called once for each Document or ShadowRoot the tracker wires (top document and discovered same-origin iframes/shadow roots). */
  onRoot?: (root: Document | ShadowRoot) => void;
  onResult?: (r: FlushResult) => void;
  /** A button that sends the application was clicked (applied.isFinalSubmit); not Next, Continue, Save or Review. */
  onSubmit?: () => void;
  /**
   * The page moved on without sending the application: a click on Next, Continue or the like, Enter in a field, a form's
   * submit event, or a route change. `reason` is a label for the move, never a value. Not called for the click onSubmit reports.
   */
  onStep?: (reason: string) => void;
  /**
   * Whether an event came from the user. Defaults to `ev.isTrusted === true`; only the DOM test page, which
   * can dispatch nothing but script events, replaces it. The content script never passes it, and a page script
   * cannot reach a content script's arguments, so a page cannot turn it on.
   */
  isTrusted?: (ev: Event) => boolean;
  /**
   * The user changed a field Fill had written: a trusted event left it holding a value other than the one Fill
   * recorded. Once per element; never for a page script's rewrite, a field Fill did not write, or one whose
   * fill was undone or cleared (its record is gone). Carries no value.
   */
  onCorrection?: (ref: FieldRef) => void;
  /**
   * A flush's save was accepted and stored answers: the fields the reply names as stored (CaptureResult.stored) that hold
   * an answer of the person's own. Carries each field's own page text, as a
   * scan read it; the content script turns them into "learned" rows. Not called for the pagehide flush (the page is going).
   */
  onLearned?: (fields: readonly FieldInfo[]) => void;
  commitMs?: number;
  domMs?: number;
  domMaxWaitMs?: number;
  /** The clock and timers the DOM debounce runs on; tests inject a virtual one. Defaults to the real ones. */
  clock?: Clock;
}

export interface Clock {
  now(): number;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(handle: unknown): void;
}

const REAL_CLOCK: Clock = {
  now: () => Date.now(),
  setTimer: (fn, ms) => setTimeout(fn, ms),
  clearTimer: h => clearTimeout(h as ReturnType<typeof setTimeout>),
};

/**
 * `failed`: the background did not accept the save (nothing was stored). `notSent`: answers over the per-message cap, left for the
 * next flush. `incompleteDates`: split dates the person touched that read incomplete (a month with no year): not saved, counted.
 */
export type FlushResult = CaptureReply & { unchanged: number; reason: string; failed: boolean; notSent: number; incompleteDates: number };

/**
 * What a flush says on the page, or "" for nothing. A date the person left half entered (a month, no year) is never saved, and the
 * tracker reports it once: it is said with whatever else the flush says (a refusal, a failure, a full bank), never dropped behind it.
 */
export function flushNotice(r: FlushResult): string {
  const saved = r.added + r.updated;
  const half = r.incompleteDates > 0 ? `${r.incompleteDates} date${r.incompleteDates === 1 ? "" : "s"} not saved: incomplete` : "";
  const plus = half ? `; ${half}` : "";
  if (r.refused) return `Not saved: ${r.refused}` + plus;
  if (r.failed) return "Could not save answers: the extension's storage did not accept them" + plus;
  if (saved > 0) return `Saved ${saved} answers (${r.reason})` + (r.skippedSecret ? `; ${r.skippedSecret} sensitive fields not saved` : "") + (r.skippedFull ? `; ${r.skippedFull} not saved: ${BANK_FULL}` : "") + (r.notSent ? `; ${r.notSent} more waiting for the next save` : "") + plus;
  if (r.skippedFull) return `Not saved: ${BANK_FULL}` + plus;
  if (half) return `Not saved: ${half}`;
  if (r.reason === "saved") return `Nothing new to save (${r.unchanged} answers already saved)`;
  return "";
}

export interface Tracker {
  /**
   * Fold the fields the user has touched (a trusted event on the field) into the pending set (synchronous).
   * `all` reads every visible field: only an explicit Save from the owner passes it.
   */
  snapshot(all?: boolean): void;
  flush(reason: string, explicit?: boolean): Promise<FlushResult | null>;
  /**
   * This page already saved `field` itself. A later flush must not send the same
   * value again: mergeCapture counts a use for every field it is handed, and the
   * bank read can still be the one from before this save.
   */
  noteSent(field: FieldInfo, captureSelfId: boolean): void;
  /**
   * The owner put this value in through the panel (Review's Apply): that click is their commit, as typing would be, so
   * the next flush, Submit's included, carries it. `field` is read by the caller after the write; a secret or empty
   * field is handled as any other (held empty, or dropped).
   */
  commit(field: FieldInfo): void;
  /**
   * The owner undid what Review's Apply wrote into `field` (fill.undoFill): the commit is taken back, so the next flush
   * does not save the value that is no longer on the page. Only that field's pending entry goes.
   */
  retract(field: FieldInfo): void;
  pendingCount(): number;
  observedRoots(): number;
  /** Lightweight, PII-free signature of the current portal step and form structure. */
  stepSignature(): string;
  /** Re-evaluate whether the DOM has transitioned to a new step on the same URL. */
  checkStep(): boolean;
  dispose(): void;
}

const MAX_STEP_SIG_FIELDS = 64;
const STEP_SIG_SEL = "input:not([type='hidden']), select, textarea, [role='radiogroup']";

export interface StepSnapshot {
  portalId: string;
  stepKey: string;
  fieldKeys: ReadonlySet<string>;
  signature: string;
}

function fnv1a32(input: string): string {
  let h = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    h ^= input.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return (h >>> 0).toString(16).padStart(8, "0");
}

function fieldStructuralKey(el: Element): string {
  const tag = (el.localName || el.tagName || "").toLowerCase();
  const type = tag === "input" ? ((el as HTMLInputElement).type || el.getAttribute?.("type") || "text").toLowerCase() : "";
  const name = ((el as HTMLInputElement).name || el.getAttribute?.("name") || "").trim().slice(0, 40);
  const id = (el.id || el.getAttribute?.("id") || "").trim().slice(0, 40);
  const auto = (
    el.getAttribute?.("data-automation-id")
    ?? el.getAttribute?.("data-qa")
    ?? el.getAttribute?.("data-testid")
    ?? ""
  ).trim().slice(0, 40);
  const aria = (el.getAttribute?.("aria-label") ?? "").replace(/\s+/g, " ").trim().slice(0, 32);
  return `${tag}:${type}|${name}|${id}|${auto}|${aria}`;
}

/**
 * Capture a bounded, local-first, PII-free snapshot of the current step from portal metadata
 * and structural form field identities (never reading field values).
 */
export function captureStepSnapshot(doc: Document | null | undefined, href?: string): StepSnapshot {
  let portalId = "general";
  let stepKey = "";
  try {
    const portal = detectPortal(doc ?? null, href);
    portalId = portal.id;
    if (portal.stepInfo) {
      stepKey = `${portal.stepInfo.currentStep}/${portal.stepInfo.totalSteps}:${(portal.stepInfo.stepName ?? "").slice(0, 48)}`;
    }
  } catch {
    // Minimal mock documents may not support every query; keep safe defaults.
  }

  const keys = new Set<string>();
  try {
    if (doc && typeof doc.querySelectorAll === "function") {
      const nodes = Array.from(doc.querySelectorAll(STEP_SIG_SEL)).slice(0, MAX_STEP_SIG_FIELDS);
      for (const el of nodes) {
        if (!el || typeof el !== "object") continue;
        const k = fieldStructuralKey(el);
        if (k) keys.add(k);
      }
    }
  } catch {
    // Ignore selector errors in minimal test mocks.
  }

  const sorted = [...keys].sort();
  const digest = sorted.length > 0 ? fnv1a32(sorted.join("\n")) : "empty";
  return {
    portalId,
    stepKey,
    fieldKeys: keys,
    signature: `${portalId}|${stepKey}|${digest}`,
  };
}

/** Lightweight, PII-free step signature for scoping per-step state on same-URL SPAs. */
export function computeStepSignature(doc: Document | null | undefined, href?: string): string {
  return captureStepSnapshot(doc, href).signature;
}

/**
 * Decide whether two same-URL step snapshots represent a confirmed step transition.
 * Triggers when portal step metadata changes, or when the active form control set swaps out
 * (Jaccard overlap < 0.5) so adding a conditional field or repeater row does not false-trigger.
 */
export function isStepTransition(prev: StepSnapshot, next: StepSnapshot): boolean {
  if (prev.signature === next.signature) return false;
  if (prev.stepKey !== next.stepKey && (prev.stepKey !== "" || next.stepKey !== "")) {
    return true;
  }
  if (prev.fieldKeys.size === 0 || next.fieldKeys.size === 0) return false;
  let shared = 0;
  for (const k of prev.fieldKeys) {
    if (next.fieldKeys.has(k)) shared++;
  }
  const union = prev.fieldKeys.size + next.fieldKeys.size - shared;
  return union > 0 && shared / union < 0.5;
}

function controlLabel(t: Element): string {
  return (t.textContent || (t as HTMLInputElement).value || t.getAttribute("aria-label") || "").trim();
}

/** A load event whose element is a frame: the elements extract.ts descends into (an iframe or frame). */
function isFrameLoad(ev: Event): boolean {
  const t = ev.composedPath?.()[0] as Element | undefined;
  return t?.localName === "iframe" || t?.localName === "frame";
}

function isDisabledControl(t: Element): boolean {
  if ((t as { disabled?: unknown }).disabled === true) return true;
  if (typeof t.getAttribute !== "function") return false;
  return t.getAttribute("disabled") !== null || (t.getAttribute("aria-disabled") ?? "").trim().toLowerCase() === "true";
}

function detectPortalSafe(doc: Document, href: string | undefined): PortalInfo | null {
  try {
    return detectPortal(doc, href);
  } catch {
    return null;
  }
}

/** The recorded draft wording and local section prefix metadata stay on the page. A save sends the answer, not a second copy of it. */
function forCapture(f: FieldInfo): FieldInfo {
  if (f.draftText === undefined && f.sectionPrefix === undefined) return f;
  const copy = { ...f };
  delete copy.draftText;
  delete copy.sectionPrefix;
  return copy;
}

export function createTracker(d: TrackerDeps): Tracker {
  const win = d.doc.defaultView ?? window;
  const commitMs = d.commitMs ?? 250;
  const domMs = d.domMs ?? 800;
  const domMaxWait = d.domMaxWaitMs ?? 3000;
  const pending = new Map<string, FieldInfo>();
  const wired = new WeakSet<object>();
  const observers = new Map<Document | ShadowRoot, MutationObserver>();
  const rootCleanups = new Map<Document | ShadowRoot, Array<() => void>>();
  const cleanups: Array<() => void> = [];
  const seen = new WeakSet<Event>();
  let lastBank: Bank | null = null;
  const splitUrl = (href: string): { route: string; hash: string } => {
    try {
      const u = new URL(href);
      return { route: `${u.origin}${u.pathname}${u.search}`, hash: u.hash };
    } catch {
      const i = href.indexOf("#");
      return i === -1 ? { route: href, hash: "" } : { route: href.slice(0, i), hash: href.slice(i) };
    }
  };
  let lastUrl = splitUrl(win.location.href);
  let lastStep: StepSnapshot | null = d.onStep ? captureStepSnapshot(d.doc, win.location.href) : null;
  const ensureStep = (href = win.location.href): StepSnapshot => {
    if (!lastStep) lastStep = captureStepSnapshot(d.doc, href);
    return lastStep;
  };
  let chain: Promise<unknown> = Promise.resolve();
  const clock = d.clock ?? REAL_CLOCK;
  let commitTimer: ReturnType<typeof setTimeout> | undefined;
  let domTimer: unknown;
  /** When the current burst of mutations began; null while the page is quiet. */
  let domFirst: number | null = null;
  let disposed = false;
  /** The most questions one scan of this page has found (see MIN_FORM_FIELDS). */
  let peak = 0;
  // What each pending field last carried to the background on this page (see capture.fieldDigest).
  const sent = new Map<string, string>();

  const isTrusted = d.isTrusted ?? ((ev: Event) => ev.isTrusted === true);
  /**
   * Elements that received a trusted user event, or that contain one (a combobox wrapper around the input
   * the user typed in). A page script can set a value and dispatch events, but cannot make them trusted, so
   * a field it only set never enters this set and is never read by `snapshot`.
   */
  /**
   * When a trusted event last landed on each control of a field (keyed by the control, so a rescan finds it).
   * A page script can set a value and dispatch events, but cannot make them trusted, so a field it only set
   * has no mark and is never read. A mark also expires: the post-handler re-read (`settle`) runs only within
   * TRUST_WINDOW_MS of the event, and a flush never re-reads a plain field (see `operated`).
   */
  const marks = new WeakMap<object, number>();
  /** The last strict scan, by control: how an event's target is resolved to the field that contains it. */
  let index = new Map<Element, FieldRef>();
  /** The DOM changed since `index` was built (see the MutationObserver in wireRoot). */
  let indexStale = true;
  /** Targets that were not a field even after a fresh scan; they are not rescanned until the DOM changes. */
  let missed = new WeakSet<object>();
  /** Deferred index refresh scheduled off the synchronous interaction path. */
  let indexRefreshTimer: unknown = null;

  function scheduleIndexRefresh(): void {
    if (disposed || indexRefreshTimer !== null || !indexStale) return;
    indexRefreshTimer = clock.setTimer(() => {
      indexRefreshTimer = null;
      if (!disposed && indexStale) rescan();
    }, 0);
  }

  function rescan(): FormScan {
    if (indexRefreshTimer !== null) {
      clock.clearTimer(indexRefreshTimer);
      indexRefreshTimer = null;
    }
    const scan = scanForm(d.doc, { strict: true });
    wireRoots(scan.roots);
    index = new Map();
    for (const r of scan.refs) for (const e of r.els) index.set(e, r);
    // A Workday date is operated through boxes that are not its inputs: the display box over a hidden input, the calendar icon
    // (third-party notes, unverified live). Its wrapper stands for the date, so an event anywhere in it marks that date, and only
    // when the wrapper holds no other field. Tracker-side only: FieldRef.els, which fill, undo and readRefValue use, is unchanged.
    const owners = new Map<Element, FieldRef[]>();
    for (const r of scan.refs) {
      const w = r.els[0]?.closest?.(WD_DATE_WRAPPER);
      if (w) owners.set(w, [...(owners.get(w) ?? []), r]);
    }
    for (const [w, rs] of owners) {
      const r = rs[0]!;
      if (rs.length === 1 && r.widget === "split-date" && r.els.every(e => w.contains(e)) && !index.has(w)) index.set(w, r);
    }
    // A promoted wrapper combobox stores only its inner <input> in FieldRef.els, while clicks often land on the
    // enclosing [role=combobox] wrapper, its toggle button, or a popup [role=option] owned by the wrapper.
    // Index the wrapper when it owns exactly one field, matching the WD_DATE_WRAPPER pattern.
    const comboOwners = new Map<Element, Set<FieldRef>>();
    for (const r of scan.refs) {
      for (const e of r.els) {
        const w = comboWrapperOf(e);
        if (!w) continue;
        let set = comboOwners.get(w);
        if (!set) { set = new Set(); comboOwners.set(w, set); }
        set.add(r);
      }
    }
    for (const [w, rs] of comboOwners) {
      if (rs.size === 1 && !index.has(w)) index.set(w, rs.values().next().value!);
    }
    indexStale = false;
    return scan;
  }

  /** An element and its ancestors (across shadow boundaries), nearest first. */
  function ancestorsOf(start: Element): Element[] {
    const out: Element[] = [];
    for (let n: Element | null | undefined = start; n && out.length < TOUCH_DEPTH; n = n.parentElement ?? (n.getRootNode?.() as ShadowRoot | undefined)?.host) out.push(n);
    return out;
  }

  /** True when `o` (or an ancestor across shadow boundaries) can be a form control. */
  function matchesFieldish(o: Element, ancestors: readonly Element[]): boolean {
    if (typeof o.closest !== "function") return true; // minimal test double without Element.closest
    if (o.closest(FIELDISH) || o.closest(WD_DATE_WRAPPER)) return true;
    for (const n of ancestors) {
      if ((n as HTMLElement).isContentEditable === true) return true;
      if (typeof n.matches === "function" && (n.matches(FIELDISH) || n.matches(WD_DATE_WRAPPER))) return true;
    }
    return false;
  }

  const PLAIN_CONTROL = new Set(["input", "textarea", "select"]);
  function canDeferPointerRescan(o: Element, ancestors: readonly Element[]): boolean {
    const tag = o.localName ?? "";
    if (!PLAIN_CONTROL.has(tag)) return false;
    if (typeof o.getAttribute === "function") {
      const role = o.getAttribute("role");
      if (role === "combobox" || o.getAttribute("aria-haspopup") === "listbox") return false;
      if (o.getAttribute("data-uxi-widget-type") === "selectinput") return false;
    }
    if (typeof o.closest === "function" && o.closest("[role=combobox], [aria-haspopup=listbox]")) return false;
    for (const n of ancestors) {
      if (typeof n.matches === "function" && n.matches("[role=combobox], [aria-haspopup=listbox]")) return false;
    }
    if (inWorkdayDate(o) || (typeof o.closest === "function" && isPromptInput(o))) return false;
    return true;
  }

  /** The deepest scanned field that contains `o`: one event marks one field, never the fields around it. */
  function fieldOf(o: Element, evType?: string): FieldRef | undefined {
    const ancestors = ancestorsOf(o);
    const find = (): FieldRef | undefined => { for (const n of ancestors) { const r = index.get(n); if (r) return r; } return undefined; };
    const hit = find();
    if (hit) return hit;
    if (!matchesFieldish(o, ancestors)) return undefined;
    if (!indexStale && missed.has(o)) return undefined;
    if ((evType === "pointerdown" || evType === "mousedown") && canDeferPointerRescan(o, ancestors)) {
      scheduleIndexRefresh();
      return undefined;
    }
    rescan();
    const r = find();
    if (!r) missed.add(o);
    return r;
  }

  /** What a click on a listbox option stands for: the one combobox that owns the listbox, or nothing. */
  function popupOwner(first: Element): Element | undefined {
    // A Workday prompt's popup names its field by the container id it was opened for (data-associated-widget).
    const prompt = first.closest?.(PROMPT_POPUP);
    if (prompt) return popupInput(prompt) ?? undefined; // null for an element that holds the field it names
    const popup = first.closest?.("[role=listbox]");
    const id = popup?.id;
    if (!popup || !id) return undefined;
    const owners: Element[] = [];
    for (const o of (popup.getRootNode() as ParentNode).querySelectorAll?.("[aria-controls], [aria-owns]") ?? []) {
      const names = `${o.getAttribute("aria-controls") ?? ""} ${o.getAttribute("aria-owns") ?? ""}`.split(/\s+/);
      if (!names.includes(id)) continue;
      // A page can mark anything it likes with aria-controls: only a combobox, outside the listbox, counts.
      if (o.getAttribute("role") !== "combobox" && o.getAttribute("aria-haspopup") !== "listbox") continue;
      if (ancestorsOf(o).includes(popup)) continue;
      owners.push(o);
    }
    if (owners.length === 1) return owners[0];
    // Both a wrapper and its own inner control/toggle may declare aria-controls for the same listbox:
    // if the outermost claimant contains all others, they belong to one widget.
    const root = owners[0];
    return root && owners.every(o => composedContains(root, o)) ? root : undefined; // several distinct widgets claim it: the user's own touch decides
  }

  /**
   * What a user event stands for: its target, the control a clicked label names, and the combobox that owns a
   * clicked listbox popup (a custom widget moves the value with script events after a real click on another node).
   */
  function originsOf(ev: Event): Element[] {
    const first = ev.composedPath()[0] as Element | undefined;
    if (first?.nodeType !== 1) return [];
    const out = [first];
    const control = (first.closest?.("label") as HTMLLabelElement | null | undefined)?.control;
    if (control) out.push(control);
    const owner = popupOwner(first);
    if (owner) out.push(owner);
    return out;
  }

  function markedAt(r: FieldRef): number | undefined {
    let at: number | undefined;
    for (const e of r.els) { const t = marks.get(e); if (t !== undefined && (at === undefined || t > at)) at = t; }
    return at;
  }
  const live = (r: FieldRef): boolean => { const at = markedAt(r); return at !== undefined && clock.now() - at <= TRUST_WINDOW_MS; };

  /**
   * Controls of a combobox/ARIA-listbox widget that a trusted event landed on (or whose popup it landed on), with no
   * expiry. A custom widget can finish setting its value long after the click (an async lookup), so at the user's own
   * flush these are read from the DOM even outside TRUST_WINDOW_MS. Accepted residual: a hostile page can at most
   * set a late value on a widget the user actually operated. Plain fields are never in this set: their value is the
   * one absorbed at the user's own input/change/focusout (and the post-handler re-read for input masks), because a
   * page's focusout/input handler can rewrite them later and the user's Next click would otherwise read the rewrite.
   */
  const operated = new WeakSet<object>();
  const WIDGET = "[role=combobox], [aria-haspopup=listbox]";
  // A Workday date is one too: it may take a keystroke in its own keydown handler and set the value from script with no input
  // event (H2), or set it from a calendar popup after a click elsewhere (H3), so it is read again at focusout and at the user's
  // flush. Another site's split date is not (as before).
  const isWidget = (r: FieldRef): boolean => r.widget === "combobox" || r.widget === "aria-radio" || r.widget === "aria-checkbox" || workdayDate(r) || r.els.some(e => e.matches?.(WIDGET) === true);
  const operatedWidget = (r: FieldRef): boolean => isWidget(r) && r.els.some(e => operated.has(e));

  /** Fold one field into the pending set: a sensitive one is counted but never held, an emptied one is dropped. */
  function fold(f: FieldInfo): void {
    if (f.kind === "file" || f.kind === "hidden" || f.kind === "other") return;
    const k = `${answerKey(f)}|${f.kind}`;
    const kept = forCapture(f);
    if (f.kind === "password" || classify(f) === "secret") {
      pending.delete(k);
      pending.set(k, { ...kept, value: [] });
    } else if (f.value.every(v => v.trim() === "")) {
      pending.delete(k); // the user cleared it
    } else {
      pending.delete(k);
      pending.set(k, kept);
    }
    if (pending.size > MAX_PENDING) pending.delete(pending.keys().next().value as string);
  }

  /**
   * What each split date's parts held when the first trusted event landed in it (keyed by its first part). A date is the person's
   * answer only once it differs from that: tabbing through, or clicking, a date the resume parser filled is not entering it.
   */
  const before = new WeakMap<object, string>();
  const partsOf = (r: FieldRef): string => r.els.map(e => {
    const d = e.localName === "input" ? partDisplay(e) : null;
    if (d) return shownDigits(d);
    const v: unknown = Reflect.get(e, "value");
    return typeof v === "string" ? v : "";
  }).join("\u0000");
  /** Set once the person operated a Workday date on this page: only then is a click in a dialog or grid read as a calendar pick. */
  let wdTouched = false;
  /**
   * A focusout in a Workday date that is not the person's to read: one before their own first event in it, or one while a Fill pass
   * writes (its focus()/blur() on a date part fire trusted focus events, and the value is not yet recorded as Fill's).
   */
  const notTheirs = (ev: Event, r: FieldRef): boolean => ev.type === "focusout" && workdayDate(r) && (fillWriting() || !before.has(r.els[0]!));
  /** Workday dates the person typed in (a key, an input, a paste): only these can be their half-entered date. */
  const typedIn = new WeakSet<object>();
  const TYPING = new Set(["keydown", "keyup", "input", "paste", "drop"]);
  /** Split dates the person touched that read incomplete now (a month and no year), by pending key: never stored, counted at flush. */
  const incomplete = new Set<string>();
  /**
   * Workday dates the person has really changed (away from `before`): from then on every value they leave is theirs, a return to
   * the old value included. Undo putting back a date the person had not changed makes what Undo put back the new `before` (a
   * prefill Fill overwrote is still not theirs). One they had changed before Fill wrote it is put back as their own date: it keeps
   * its baseline and stays theirs (onPutBack below).
   */
  const changed = new WeakSet<object>();
  const offPutBack = onPutBack((r, settled) => {
    const el = r.els[0];
    if (!el) return;
    // A date left unsettled (a failed write or put-back: neither Fill's nor a restore) is nobody's, even one the person had changed
    // before: what it shows now is its baseline, and nothing is learned from it until their next own edit there.
    if (!settled) { before.set(el, partsOf(r)); changed.delete(el); typedIn.delete(el); return; }
    if (!before.has(el) || changed.has(el)) return;
    before.set(el, partsOf(r));
  });

  /**
   * Workday dates a read reached while a Fill pass was writing (extract.fillWriting). Fill's value is not yet recorded as Fill's
   * then (remember() runs at the end of the pass), so no read path (touch, settle, a commit's snapshot, a flush) may fold it: it is
   * read again once the pass is over. A value Fill wrote and the person left alone is then left to the rules every Fill-written
   * value follows (re-read at the person's own flush, as Fill's); anything else (their edit, or Undo's put-back) is absorbed.
   */
  const deferred = new Set<FieldRef>();
  /**
   * The reason of a flush that ran while dates it would have read were still deferred (the pass had started on them). Once the pass
   * is over, the deferred dates still on the page are read (above) and one step flush sends what they gave, so the person's date is
   * not left waiting for a second Save or Next. That flush reads nothing else: no rescan, no Save's every-field read, never a final
   * Submit's authority (the page may be on another step by then). A date Fill wrote and the person left is not re-read here: it
   * follows the rules of every Fill-written value.
   */
  let owed: string | null = null;
  const offPass = onFillPassEnd(() => {
    const rs = [...deferred];
    deferred.clear();
    for (const r of rs) {
      if (disposed) return;
      if (r.els.some(e => !e.isConnected)) continue;
      try { if (filledBy(r.els[0], readRefValue(r))) continue; } catch { continue; }
      absorb(r);
    }
    const reason = owed;
    owed = null;
    if (reason !== null && !disposed) void flushWith(reason, false, "none");
  });
  /**
   * Read now the deferred dates the running pass has not started on: they hold no Fill work. One it has started on stays deferred
   * (it may hold Fill's half-written value) and is read at the pass end. Returns whether any stays deferred.
   */
  function readUntouched(): boolean {
    for (const r of [...deferred]) {
      if (r.els.some(e => fillTouched(e))) continue;
      deferred.delete(r);
      absorb(r, false);
    }
    return deferred.size > 0;
  }

  /** The field's value now, as the user's answer. */
  function absorb(r: FieldRef, mayDefer = true): void {
    if (mayDefer && workdayDate(r) && fillWriting()) { if (deferred.size < MAX_PENDING) deferred.add(r); return; }
    try {
      const value = readRefValue(r);
      // r.info is as of the last scan: whether the value is still Vani's own fill is decided on the value read now,
      // or an edit over a filled field would be dropped as the fill coming back (a flush no longer rescans a plain field).
      // Review's tags are read from the element too: r.info can predate the Apply (extract.withReviewTags).
      const f: FieldInfo = { ...withReviewTags(r.info, r.els[0]), value };
      const by = filledBy(r.els[0], value);
      if (by) f.filledBy = by; else delete f.filledBy;
      if (workdayDate(r) && !by) {
        const raw = partsOf(r);
        const k = keyOf(f);
        // Still what it held before the person's first event (or what Undo put back), and never changed by them: not their answer,
        // and nothing pending stays for it.
        if (!changed.has(r.els[0]!) && raw === before.get(r.els[0]!)) { pending.delete(k); incomplete.delete(k); return; }
        if (before.has(r.els[0]!)) changed.add(r.els[0]!);
        // A half date is the person's only when they typed in it: one Fill's failed write left is not theirs to finish.
        if (value.length === 0 && raw.replace(/\u0000/g, "").trim() !== "" && typedIn.has(r.els[0]!)) incomplete.add(k); else incomplete.delete(k);
      }
      fold(f);
      corrected(r, value);
    } catch { return; /* a control mid-render: the next event reads it again */ }
    for (const e of r.els) held.add(e);
  }
  /** Elements whose correction was already reported. */
  const reported = new WeakSet<object>();
  /** absorb is reached from trusted events only: report once when it finds a field Fill wrote now holding another value. */
  function corrected(r: FieldRef, value: readonly string[]): void {
    const el = r.els[0];
    if (!d.onCorrection || !el || reported.has(el) || writeStatus(el, value) !== "changed") return;
    reported.add(el);
    try { d.onCorrection(r); } catch { /* a reporting failure must not stop the capture */ }
  }
  /** Controls whose value a trusted event has already absorbed. */
  const held = new WeakSet<object>();
  /**
   * A focusout does not re-read a plain field the user's own input/change/pointer/key event already absorbed: the
   * blur can come well after a page's own timer rewrote the value, and that rewrite is not the user's answer.
   * (A combobox is still read at focusout: its widget may set the value as focus leaves.)
   */
  const textLike = (e: HTMLElement): boolean => e.localName === "textarea" || e.localName === "input" && !["radio", "checkbox"].includes((e as HTMLInputElement).type) || e.isContentEditable === true;
  /**
   * A text control's `change` is the blur-time echo of the `input` events that already carried its value, so it is
   * skipped the same way; a select, radio or checkbox takes its value from `change`/`click`, which is not skipped.
   */
  const skipFocusout = (ev: Event, r: FieldRef): boolean =>
    (ev.type === "focusout" || (ev.type === "change" && r.els.every(textLike))) && !isWidget(r) && r.els.some(e => held.has(e));

  /**
   * A trusted event, seen before the page's own handlers: the fields it stands for are marked and read at once,
   * so what the user typed or chose is held before any script can rewrite it.
   */
  function touch(ev: Event): void {
    // A trusted event fired inside one of Fill's or Undo's own calls (byFill: a click on a checkbox or radio, an execCommand) is
    // Fill's write, not the person's: their own events cannot land inside a synchronous call.
    if (!isTrusted(ev) || fillActing()) return;
    // keyup is read for a Workday date only (the value its widget set in its own keydown handler, with no input event, is there by
    // now): one released anywhere else is passed over before any lookup, a listbox's owner search (originsOf) included.
    if (ev.type === "keyup") {
      const first = ev.composedPath()[0] as Element | undefined;
      if (first?.nodeType !== 1 || !inWorkdayDate(first)) return;
    }
    const now = clock.now();
    for (const o of originsOf(ev)) {
      if (ev.type === "keyup" && !inWorkdayDate(o)) continue;
      const r = fieldOf(o, ev.type);
      if (!r) continue;
      if (ev.type === "keyup" && !workdayDate(r)) continue;
      if (notTheirs(ev, r)) continue;
      if (workdayDate(r)) {
        wdTouched = true;
        if (!before.has(r.els[0]!)) before.set(r.els[0]!, partsOf(r));
        if (TYPING.has(ev.type)) typedIn.add(r.els[0]!);
      }
      for (const e of r.els) { marks.set(e, now); operated.add(e); }
      if (!skipFocusout(ev, r)) absorb(r);
    }
  }

  /** The same event after the page's own handlers ran: an input mask has finished rewriting the value by now. */
  function settle(ev: Event): void {
    if (!isTrusted(ev) || fillActing()) return; // as touch
    for (const o of originsOf(ev)) { const r = fieldOf(o); if (r && live(r) && !skipFocusout(ev, r) && !notTheirs(ev, r)) absorb(r); }
  }

  /** Bubble-phase keydown for ARIA choices: page handlers update aria-checked/aria-pressed synchronously on Arrow/Space/Enter. */
  function settleAriaKey(ev: Event): void {
    if (!isTrusted(ev) || fillActing()) return;
    for (const o of originsOf(ev)) {
      const r = fieldOf(o);
      if (r && live(r) && (r.widget === "aria-radio" || r.widget === "aria-checkbox")) absorb(r);
    }
  }

  /**
   * Scan the page (wiring every root it finds) and fold in what may be read: a sensitive field always (so its
   * count is honest), a combobox/ARIA widget the user operated (`operated`), or every field (`all`). With
   * `none` the scan only counts questions: a flush the page can trigger itself reads no DOM.
   */
  /** `step`: a flush the person caused (their Next, Enter or submit), the only read that learns page-filled values. */
  function fromDom(read: "none" | "operated" | "all", step = false): void {
    try {
      const scan = rescan();
      // Whether this is a form must not depend on which questions are visible enough to capture.
      peak = Math.max(peak, scan.refs.length);
      if (peak < MIN_FORM_FIELDS) peak = Math.max(peak, scanForm(d.doc).refs.length);
      let pageFilled = 0;
      for (const r of scan.refs) {
        const f = withReviewTags(r.info, r.els[0]);
        if (f.kind === "password" || classify(f) === "secret") fold(f);
        // Only at the person's own step: a snapshot runs after any page event, a page script's too, so it never learns one.
        else if (step && read === "operated" && pageFilled < MAX_PAGE_FILLED && pageFilledCandidate(r, f)) { pageFilled++; fold({ ...f, value: readRefValue(r), pageFilled: true }); }
        else if (read === "operated" && workdayDate(r) && operatedWidget(r)) absorb(r); // held to the person's first-event value
        // Save reads every date, but not one a Fill pass may be half-way through (a new month over the old year): it is deferred
        // like any read during a pass, and one the pass has not started on is read at once (readUntouched).
        // One the pass has not started on holds no Fill work: Save reads it as it reads any field (a clicked, unchanged prefill too).
        else if (read === "all" && workdayDate(r) && fillWriting() && r.els.some(e => fillTouched(e))) { if (deferred.size < MAX_PENDING) deferred.add(r); }
        else if (read === "all" || (read === "operated" && operatedWidget(r))) {
          // A deferred read of the field Save folds here is dropped, or readUntouched would read it again after Save and, finding it
          // equal to its untouched baseline, take back the value Save has just folded in. One Save does not fold (the page hid it)
          // stays deferred, for readUntouched.
          if (read === "all") for (const q of deferred) if (q.els[0] === r.els[0]) deferred.delete(q);
          fold(f);
        }
      }
    } catch {
      // A page mid-render must not break capture; the next trigger scans again.
    }
  }

  function snapshot(all = false): void { fromDom(all ? "all" : "operated"); }

  /**
   * A field the page filled on its own that the person moves on with, read at their own step or submit (flushByUser): a resume
   * parser's school, GPA or job dates. Only a field no trusted event, widget operation or Fill write ever reached, holding a value,
   * of a kind a parser fills (never a checkbox or radio, whose unticked default is no answer), not sensitive, and not already
   * pending. Saved for review only, where no answer holds the question (FieldInfo.pageFilled, bank.mergeCapture). A page script
   * can set such a value, which is why it is never a confident answer and never changes one the person gave.
   */
  function pageFilledCandidate(r: FieldRef, f: FieldInfo): boolean {
    if (!PAGE_FILLED_KINDS.has(f.kind) || classify(f) !== "standard" || f.drafted === true || f.aiApplied === true || f.answerOf !== undefined) return false;
    if (pending.has(keyOf(f))) return false;
    // A trusted event on a plain field makes it the person's (absorb); on a Workday date only a change does (before/changed), so a
    // parser's date they tabbed through is still the page's.
    if (r.els.some(e => held.has(e) || (marks.has(e) && !workdayDate(r)) || operated.has(e) || fillTouched(e) || changed.has(e) || typedIn.has(e))) return false;
    if (filledBy(r.els[0], f.value)) return false;
    return f.value.some(v => v.trim() !== "");
  }

  /** fieldDigest with the capture's provenance: a page-filled send never stands for a later owner-authorized one (Save). */
  const sentDigest = (f: FieldInfo, host: string, selfId: boolean): string => {
    const g = fieldDigest(f, host, selfId);
    return g !== "" && f.pageFilled === true ? g + "|page" : g;
  };

  const keyOf = (f: FieldInfo): string => `${answerKey(f)}|${f.kind}`;

  /**
   * The pending fields minus those whose current value this page already sent.
   * The bank can lag behind a save (a stale read, a slow background), and
   * mergeCapture counts a use for every field it is handed, so the same value
   * for the same field must not go out twice whatever the bank says.
   */
  function unsent(selfId: boolean): { fields: FieldInfo[]; skipped: number } {
    const fields: FieldInfo[] = [];
    let skipped = 0;
    for (const [k, f] of pending) {
      const g = sentDigest(f, d.host, selfId);
      if (g !== "" && sent.get(k) === g) skipped++; else fields.push(f);
    }
    return { fields, skipped };
  }

  function markSent(batch: FieldInfo[], selfId: boolean): void {
    for (const f of batch) {
      const g = sentDigest(f, d.host, selfId);
      if (g === "") continue;
      const k = keyOf(f);
      sent.delete(k);
      sent.set(k, g);
      if (sent.size > MAX_PENDING) sent.delete(sent.keys().next().value as string);
    }
  }

  /**
   * Confirmations the background left alone (their answer was edited or deleted meanwhile), by field key. They stay marked
   * sent, so no automatic capture (a step, a route change) replays the old value over the newer answer; the person's next
   * explicit Save clears them and reads the field against the bank as it is then. A new edit changes the value, so it is
   * sent as any edit is.
   */
  const declined = new Set<string>();

  /** The background did not take the batch: it has not been sent, so it may go again. */
  function unmarkSent(batch: FieldInfo[]): void {
    for (const f of batch) sent.delete(keyOf(f));
  }

  async function run(reason: string, explicit: boolean, final: boolean): Promise<FlushResult | null> {
    wdTouched = false; // a flush ends the step: the next step's calendar picks follow a date operated there
    if (pending.size === 0 && incomplete.size === 0) return null; // an incomplete date alone is still reported
    if (!explicit && peak < MIN_FORM_FIELDS) return null; // not a form: only Save keeps it
    const read = await d.getBank(true).catch(() => null);
    if (read) lastBank = read; // a failed read never erases a bank this tracker already knows
    const bank = read ?? lastBank;
    // A bank this tracker knows says the host is disabled: nothing leaves the page. With no bank at all the
    // background decides (it checks disabledHosts against a fresh bank and refuses when it cannot read one).
    if (bank && hostDisabled(bank, d.host)) return null;
    const selfId = bank?.settings.captureSelfId ?? false;
    if (explicit && declined.size > 0) { for (const k of declined) sent.delete(k); declined.clear(); }
    const { fields, skipped } = unsent(selfId);
    const diff = pendingDiff(bank ?? emptyBank(), fields, d.host, explicit);
    const batch = diff.send.slice(0, MAX_SEND);
    const raw = batch.length > 0 ? await d.send(batch, { final }) : null;
    const refused = raw !== null && "error" in raw ? raw.error : undefined;
    const reply = raw !== null && !("error" in raw) ? raw : null;
    if (reply) {
      markSent(batch, selfId);
      // A confirmation the background left alone (its answer was edited or deleted meanwhile): blocked from automatic
      // capture, reconsidered on the person's next explicit Save (declined).
      const stored = new Set(Array.isArray(reply.stored) ? reply.stored : []);
      for (const [i, f] of batch.entries()) {
        if (f.confirms === undefined || stored.has(i)) continue;
        declined.add(keyOf(f));
        if (declined.size > MAX_PENDING) declined.delete(declined.values().next().value as string);
      }
    }
    const res: FlushResult = {
      added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, ...(reply ?? {}),
      ...(refused !== undefined ? { refused } : {}),
      unchanged: diff.unchanged + skipped, reason, failed: batch.length > 0 && reply === null, notSent: diff.send.length - batch.length,
      incompleteDates: incomplete.size,
    };
    incomplete.clear(); // said once: a half date whose entry is then deleted must not be reported at every later flush
    if (reply && !res.failed && !res.refused) learned(batch, reply.stored);
    d.onResult?.(res);
    return res;
  }

  /** The batch fields the background stored that hold an answer of the person's own: not a secret or withheld self-ID field (sent empty), not a model draft, a provider's value the person left as it was (bank.providerWrote) or one the page filled (saved for review only). */
  function learned(batch: readonly FieldInfo[], stored: readonly number[] | undefined): void {
    // Only the rows the background says it stored: a row it skipped, kept or refused (the bank full) was not learned.
    if (!d.onLearned || !Array.isArray(stored) || stored.length === 0) return;
    const rows = new Set(stored);
    const kept = batch.filter((f, i) => rows.has(i) && f.kind !== "password" && classify(f) !== "secret" && f.drafted !== true && !providerWrote(f, f.value) && f.pageFilled !== true && f.value.some(v => v.trim() !== ""));
    if (kept.length === 0) return;
    try {
      d.onLearned(kept);
    } catch { /* a reporting failure must not stop the capture */ }
  }

  /**
   * On pagehide the page may be gone before an awaited bank read returns, so
   * decide from the last bank this tracker saw and send without waiting. If no
   * bank was ever read the whole pending set is sent: the background merges it
   * and is the authority on disabledHosts (it checks a fresh bank, failing
   * closed). A known bank that disables this host keeps the page from sending.
   */
  function flushNow(fresh: boolean): void {
    // `fresh`: the browser's own pagehide or visibilitychange (trusted). A page can fire either itself, and then only what the person
    // was already seen to commit leaves: the two fresh reads below run for the browser's only.
    if (fresh) {
      // A pick the person's click made (an option, a calendar day) whose delayed read has not run yet: read it now, as it would have
      // been. Only a pick: a commit a focus move scheduled (Fill's own focus()/blur() among them) still reads nothing here.
      // It reads only what they operated, and a Workday date a Fill pass is writing is deferred as at any other time (below).
      if (pickDue) { clearTimeout(commitTimer); pickDue = false; snapshot(); }
      // The page going away mid-Fill: a date read while the pass ran that the pass has not started on holds no Fill work, so it is
      // read now. One the pass has started on stays unread (it may hold Fill's half-written value), and is lost with the page.
      readUntouched();
    }
    fromDom("none"); // a page can fire pagehide itself: only what the user was seen to commit leaves
    if (pending.size === 0 || peak < MIN_FORM_FIELDS || (lastBank && hostDisabled(lastBank, d.host))) return;
    const base = lastBank ?? emptyBank();
    const selfId = base.settings.captureSelfId;
    const batch = pendingDiff(base, unsent(selfId).fields, d.host, false).send.slice(0, MAX_SEND);
    if (batch.length === 0) return;
    // Remember what was just sent, so pagehide followed by visibilitychange does not send it twice.
    if (lastBank) lastBank = mergeCapture(base, batch, d.host, new Date()).bank;
    markSent(batch, selfId);
    void d.send(batch).then(r => { if (r === null || "error" in r) unmarkSent(batch); }, () => unmarkSent(batch));
  }

  /**
   * `read` is what the flush may read from the page first. A flush the user caused (their click on Next, Enter, a
   * submit) re-reads only the combobox/ARIA widgets they operated (a late-setting custom widget); plain fields are
   * not re-read, so a page's rewrite after the user's last event is never taken for their answer. One a page can
   * cause (a route change, a script's pagehide) reads nothing; Save reads everything.
   */
  function flushWith(reason: string, explicit: boolean, read: "none" | "operated" | "all", final = false, step = false): Promise<FlushResult | null> {
    fromDom(read, step);
    if (readUntouched()) owed = reason;
    const p = chain.then(() => run(reason, explicit, final));
    chain = p.catch(() => undefined); // flushes run one at a time, or two would both see an empty bank
    return p;
  }
  const flush = (reason: string, explicit = false): Promise<FlushResult | null> => flushWith(reason, explicit, explicit ? "all" : "none");
  /** `step` false: the person's flush, but not one that may learn page-filled values (a submit with no gesture of theirs behind it). */
  const flushByUser = (reason: string, final = false, step = true): Promise<FlushResult | null> => flushWith(reason, false, "operated", final, step);
  /** The last trusted pointerdown or keydown: a browser-trusted submit is the person's step only right after one (requestSubmit is not). */
  let lastGesture = Number.NEGATIVE_INFINITY;
  const GESTURE_MS = 1000;
  const gestured = (): boolean => clock.now() - lastGesture <= GESTURE_MS;
  /** A route, hash, or same-URL step change: saved as before, and reported as a step with its classified transition reason. */
  const routeChanged = (reason: "route change" | "hash change" | "step change" = "route change"): void => {
    void flush(reason);
    try { d.onStep?.(reason); } catch { /* a reporting failure must not stop the capture */ }
  };

  /** A person's pick (onClick) is waiting for commitSoon's read: pagehide reads it at once (flushNow). */
  let pickDue = false;
  function commitSoon(ms = commitMs, pick = false): void {
    clearTimeout(commitTimer);
    if (pick) pickDue = true;
    commitTimer = setTimeout(() => {
      pickDue = false;
      snapshot();
      // What the flush on pagehide will compare against. A failed or empty read keeps the bank already known.
      void d.getBank().then(b => { if (b) lastBank = b; }, () => undefined);
    }, ms);
  }

  function checkRoute(href = win.location.href): boolean {
    const next = splitUrl(href);
    if (next.route !== lastUrl.route) {
      lastUrl = next;
      if (d.onStep || lastStep) lastStep = captureStepSnapshot(d.doc, href);
      routeChanged("route change");
      return true;
    } else if (next.hash !== lastUrl.hash) {
      lastUrl = next;
      if (d.onStep || lastStep) lastStep = captureStepSnapshot(d.doc, href);
      routeChanged("hash change");
      return true;
    }
    return false;
  }

  function checkStep(href = win.location.href): boolean {
    const next = captureStepSnapshot(d.doc, href);
    if (!lastStep) {
      lastStep = next;
      return false;
    }
    if (isStepTransition(lastStep, next)) {
      lastStep = next;
      routeChanged("step change");
      return true;
    }
    // Keep lastStep current for non-transition incremental additions (e.g. repeater rows)
    // only when stepKey is unchanged and the field set grew from empty.
    if (lastStep.fieldKeys.size === 0 && next.fieldKeys.size > 0) {
      lastStep = next;
    }
    return false;
  }

  function fireDom(): void {
    clock.clearTimer(domTimer);
    domFirst = null;
    if (!checkRoute() && d.onStep) checkStep();
    d.onDom?.();
  }

  // Debounced, but a burst that has run for domMaxWait fires now: a timer set
  // for "as soon as possible" would be cleared by the next mutation, which is
  // how a steady storm would starve the callback.
  function markDom(): void {
    const now = clock.now();
    if (domFirst === null) domFirst = now;
    clock.clearTimer(domTimer);
    const wait = Math.min(domMs, domFirst + domMaxWait - now);
    if (wait <= 0) { fireDom(); return; }
    domTimer = clock.setTimer(fireDom, wait);
  }

  const once = (ev: Event): boolean => { if (seen.has(ev)) return false; seen.add(ev); return true; };

  function onClick(ev: Event): void {
    if (!isTrusted(ev) || !once(ev)) return; // a page script's click is neither a commit nor an Applied prompt
    const t = ev.composedPath()[0] as Element | undefined;
    if (!t?.closest) return;
    const adv = t.closest("button, input[type=submit], [role=button], a[role=button]");
    if (adv && !isDisabledControl(adv)) {
      const rawLabel = controlLabel(adv);
      const portal = needsPortalContext(rawLabel) ? detectPortalSafe(d.doc, win.location?.href) : null;
      const ctx: NavButtonContext | undefined = portal ? {
        type: adv.getAttribute("type") ?? "",
        automationId: adv.getAttribute("data-automation-id") ?? "",
        stepInfo: portal.stepInfo,
        isMultiStep: portal.isMultiStep,
        isATS: portal.isATS && !portal.isJobBoard,
        hasForm: Boolean(adv.closest?.("form")),
      } : {
        type: adv.getAttribute("type") ?? "",
        automationId: adv.getAttribute("data-automation-id") ?? "",
        hasForm: Boolean(adv.closest?.("form")),
      };
      const cls = classifyNavButton(rawLabel, ctx);
      const label = (rawLabel || (cls === "final_submit" ? "submit" : cls === "save_exit" ? "save" : "advance")).toLowerCase().slice(0, 40);
      if (cls === "final_submit") {
        const final = adv.getAttribute("data-vani-suppress-applied") !== "1";
        void flushByUser(label, final);
        if (final) d.onSubmit?.();
        return;
      }
      if (cls === "next_step") {
        void flushByUser(label, false);
        try { d.onStep?.(label); } catch { /* a reporting failure must not stop the capture */ }
        return;
      }
      if (cls === "save_exit" || classifyNavButton(rawLabel) === "next_step") {
        void flushByUser(label, false);
        return;
      }
    }
    if (t.closest("[role=option], [role=radio], [role=checkbox], [role=switch], [aria-pressed], input[type=radio], input[type=checkbox], label")) commitSoon(150, true);
    // A date picked in a calendar popup outside its field (INFERRED for Workday's dateIcon popup, not read live): the click on the
    // day lands outside every field, so the date the person opened it from is re-read (snapshot reads operated widgets only).
    else if (wdTouched && t.closest("[role=dialog], [role=grid]")) commitSoon(150, true);
  }

  function onKey(ev: Event): void {
    const k = ev as KeyboardEvent;
    if (!isTrusted(ev) || !once(ev) || k.isComposing) return;
    const t = ev.composedPath()[0] as Element | undefined;
    if (k.key === "Enter" && t?.localName === "input") {
      setTimeout(() => { if (disposed) return; void flushByUser("enter"); try { d.onStep?.("enter"); } catch { /* see above */ } }, 150);
      return;
    }
    if (ARIA_CHOICE_KEYS.has(k.key) && t?.closest?.(ARIA_CHOICE_SELECTOR)) commitSoon(150, true);
  }

  function isStaleRoot(root: Document | ShadowRoot): boolean {
    if (root.nodeType === 9) return (root as Document).defaultView === null;
    const sr = root as ShadowRoot;
    return sr.isConnected === false || sr.host?.isConnected === false || sr.ownerDocument?.defaultView === null;
  }

  function pruneObservers(): void {
    for (const [r, mo] of observers) {
      if (!isStaleRoot(r)) continue;
      mo.disconnect();
      observers.delete(r);
      wired.delete(r);
      const offs = rootCleanups.get(r);
      if (offs) {
        for (const c of offs) c();
        rootCleanups.delete(r);
      }
    }
  }

  function wireRoot(root: Document | ShadowRoot): void {
    if (wired.has(root)) return;
    wired.add(root);
    const rootOff: Array<() => void> = [];
    rootCleanups.set(root, rootOff);
    const on = (type: string, fn: (e: Event) => void, capture = true) => {
      root.addEventListener(type, fn, capture);
      rootOff.push(() => root.removeEventListener(type, fn, capture));
    };
    // Provenance first: a user event marks and reads the one field it landed in; the bubble pass reads it again
    // once the page's own handlers (an input mask) have run.
    for (const type of ["input", "pointerdown", "mousedown", "keyup"]) on(type, touch);
    for (const type of ["pointerdown", "keydown"]) on(type, ev => { if (isTrusted(ev)) lastGesture = clock.now(); });
    for (const type of ["input", "change", "click", "focusout"]) on(type, settle, false);
    on("keydown", settleAriaKey, false);
    on("submit", ev => { if (isTrusted(ev) && once(ev)) { void flushByUser("submitted", false, gestured()); try { d.onStep?.("submitted"); } catch { /* see above */ } } });
    on("click", ev => { touch(ev); onClick(ev); });
    on("keydown", ev => { touch(ev); onKey(ev); });
    on("change", ev => { touch(ev); if (isTrusted(ev) && once(ev)) commitSoon(); });   // `change` and `focusout` are separate events, and
    on("focusout", ev => { touch(ev); if (isTrusted(ev) && once(ev)) commitSoon(); }); // only focusout crosses a shadow boundary
    // A load does not bubble, so this capture listener hears every image, script and stylesheet too: only a frame's is ours.
    on("load", ev => {
      if (!isFrameLoad(ev)) return;
      indexStale = true;
      missed = new WeakSet();
      pruneObservers();
      markDom();
      commitSoon(50);
    }); // a frame finished loading: invalidate index, rescan, wire it
    pruneObservers();
    if (!observers.has(root) && observers.size < MAX_OBSERVED_ROOTS) {
      const mo = new MutationObserver((records?: MutationRecord[]) => {
        let domChanged = !records || records.length === 0;
        let seenFields: Set<FieldRef> | undefined;
        if (records) {
          for (const rec of records) {
            if (rec.type === "childList") {
              domChanged = true;
            } else if (rec.type === "attributes" && !fillActing() && !fillWriting()) {
              const target = rec.target as Element | null;
              if (target && target.nodeType === 1 && operated.has(target)) {
                const r = fieldOf(target);
                // Only while the person's own interaction is live (TRUST_WINDOW_MS): a later rewrite is the page's, and waits for
                // their next trusted flush, which re-reads operated widgets ("operated"), never for an untrusted pagehide.
                if (r && (r.widget === "aria-radio" || r.widget === "aria-checkbox") && live(r)) {
                  if (!seenFields) seenFields = new Set();
                  if (!seenFields.has(r)) {
                    seenFields.add(r);
                    absorb(r);
                  }
                }
              }
            }
          }
        }
        if (domChanged) {
          indexStale = true;
          missed = new WeakSet();
          markDom();
        }
      });
      mo.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-pressed", "aria-checked"] });
      observers.set(root, mo);
    }
    try {
      d.onRoot?.(root);
    } catch { /* a root hook failure must not stop tracking */ }
  }

  function wireRoots(roots: ParentNode[]): void {
    pruneObservers();
    for (const r of roots) if (r.nodeType === 9 || r.nodeType === 11) wireRoot(r as Document | ShadowRoot);
  }

  wireRoot(d.doc);
  const onHide = (ev: Event) => flushNow(isTrusted(ev));
  const onVis = (ev: Event) => { if (d.doc.visibilityState === "hidden") flushNow(isTrusted(ev)); };
  const onRoute = () => { checkRoute(); };
  win.addEventListener("pagehide", onHide);
  d.doc.addEventListener("visibilitychange", onVis);
  win.addEventListener("popstate", onRoute);
  win.addEventListener("hashchange", onRoute);
  // The Navigation API sees history.pushState, which a content script's isolated
  // world cannot patch; where it is missing, markDom's href check covers it.
  const nav = (win as unknown as { navigation?: EventTarget }).navigation;
  const onNavigate = (ev?: Event) => {
    const dest = (ev as { destination?: { url?: unknown } } | undefined)?.destination?.url;
    checkRoute(typeof dest === "string" && dest ? dest : win.location.href);
  };
  nav?.addEventListener("navigate", onNavigate);
  cleanups.push(() => {
    win.removeEventListener("pagehide", onHide);
    d.doc.removeEventListener("visibilitychange", onVis);
    win.removeEventListener("popstate", onRoute);
    win.removeEventListener("hashchange", onRoute);
    nav?.removeEventListener("navigate", onNavigate);
  });

  return {
    snapshot,
    flush,
    noteSent(field, captureSelfId) { markSent([field], captureSelfId); },
    commit(field) { fold(forCapture(field)); },
    retract(field) { pending.delete(keyOf(field)); },
    pendingCount: () => pending.size,
    observedRoots: () => observers.size,
    stepSignature: () => ensureStep().signature,
    checkStep: () => checkStep(),
    dispose() {
      disposed = true;
      offPass();
      offPutBack();
      deferred.clear();
      clearTimeout(commitTimer);
      clock.clearTimer(domTimer);
      if (indexRefreshTimer !== null) {
        clock.clearTimer(indexRefreshTimer);
        indexRefreshTimer = null;
      }
      for (const o of observers.values()) o.disconnect();
      observers.clear();
      for (const offs of rootCleanups.values()) for (const c of offs) c();
      rootCleanups.clear();
      for (const c of cleanups) c();
    },
  };
}
