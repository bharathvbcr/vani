// What the in-page panel's Fill does around the tab-wide fill: refuse a double press, say at once that it started, say what it is
// doing, and show the merged result. The page text this shows is counts and fixed words only; a frame's labels never leave its frame.
// content.ts has no DOM harness, so this is the part of the panel's Fill that is run for real in tests.
import type { FillOutcome } from "./fill";
import { FILL_BUSY } from "./frames";
import type { FillExit, FillReply } from "./messages";

/** How many fields Fill wrote and left, in one frame or across the tab. */
export interface FillTotals {
  filled: number;
  review: number;
  left: number;
  manual: number;
  tooLong: number;
}

/** What the background tells a page that asked for a tab-wide fill: totals and frame counts, never an outcome or a label. */
export interface FillCounts extends FillTotals {
  /** Form fields found, over every frame that answered. */
  fields: number;
  /** Frames that stopped before filling: no saved answers to read, or Vani turned off on the site. */
  stopped: number;
  /** Frames that answered. */
  answered: number;
  /** Frames asked that gave no usable answer. */
  failed: number;
}

export function totalsOf(outcomes: readonly FillOutcome[]): FillTotals {
  return {
    filled: outcomes.filter(o => o.filled).length,
    review: outcomes.filter(o => o.filled && o.review).length,
    left: outcomes.filter(o => !o.filled && o.reason === "no_match").length,
    manual: outcomes.filter(o => !o.filled && o.reason === "manual").length,
    tooLong: outcomes.filter(o => !o.filled && o.reason === "too_long").length,
  };
}

/** A frame's reply to a fill, as far as counting it goes. */
type CountedReply = { outcomes: readonly FillOutcome[]; exit?: FillExit; fields?: number };

/** What a frame's own fill says about the frame: the reply of `fill()`, `exit` and `fields` included. */
export function replyOf(outcomes: FillOutcome[], scanned: number): FillReply {
  const fields = Math.max(scanned, outcomes.length);
  return { outcomes, exit: fields === 0 ? "no_fields" : "done", fields };
}

/** The counts of a fan-out's merged outcomes. Takes the reply shape, not the type, so frames.ts is not a dependency of the background's reply. */
export function countsOf(r: { answered: ReadonlyArray<{ reply: CountedReply }>; failed: readonly unknown[] }): FillCounts {
  return {
    ...totalsOf(r.answered.flatMap(a => a.reply.outcomes)),
    // A reply with no count (an older frame) has at least its outcomes.
    fields: r.answered.reduce((n, a) => n + Math.max(a.reply.fields ?? 0, a.reply.outcomes.length), 0),
    stopped: r.answered.filter(a => a.reply.exit === "no_bank" || a.reply.exit === "disabled" || a.reply.exit === "paused").length,
    answered: r.answered.length,
    failed: r.failed.length,
  };
}

const COUNT_KEYS = ["filled", "review", "left", "manual", "tooLong", "fields", "stopped", "answered", "failed"] as const;
const isCount = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= 1_000_000;

/** A reply a page may show: every count present and a bounded whole number; anything else is not a result. */
export function isFillCounts(x: unknown): x is FillCounts {
  return typeof x === "object" && x !== null && COUNT_KEYS.every(k => isCount((x as Record<string, unknown>)[k]));
}

/** "Filled 3 fields, 1 to review (yellow), ..." with no closing sentence: the one wording of a fill's totals. */
export function totalsText(t: FillTotals): string {
  return `Filled ${t.filled} fields` + (t.review ? `, ${t.review} to review (yellow)` : "") + (t.left ? `, ${t.left} new questions` : "") +
    (t.manual ? `, ${t.manual} to do by hand` : "") +
    (t.tooLong ? `, ${t.tooLong} too long for the field (left empty, yellow: shorten by hand)` : "");
}

/** What a tab-wide fill that found no form field in any frame says: the panel's merged text and the top frame's notice are this sentence. */
export const NO_FIELDS_TEXT = "Vani found no form fields on this page.";

const STOPPED_TEXT = "Fill stopped: Vani could not read your saved answers, or is turned off on this site.";

const framesText = (n: number): string => `${n} frame${n === 1 ? "" : "s"}`;

/** " 2 of 3 frames did not answer; their fields are not counted." or nothing. */
const failedText = (c: FillCounts): string =>
  c.failed > 0 ? ` ${c.failed} of ${c.answered + c.failed} frames did not answer; their fields are not counted.` : "";

/** The merged result of a tab-wide fill, as the panel that asked for it shows it when its own frame had nothing to say. */
export function mergedText(c: FillCounts): string {
  // Zero fields is "no fields" only when every frame answered: a frame that did not may have had some.
  // Nothing answered (the budget ran out on every frame asked): what the frames found is not known.
  if (c.answered === 0) return failedText(c).trim();
  if (c.fields === 0 && c.stopped === 0 && c.failed === 0) return NO_FIELDS_TEXT;
  if (c.fields === 0 && c.stopped === 0) return "Vani found no form fields in the frames that answered." + failedText(c);
  if (c.stopped > 0 && c.stopped === c.answered) return STOPPED_TEXT + failedText(c);
  return totalsText(c) + (c.answered > 1 ? ` across ${c.answered} frames` : "") + ". Check, then submit yourself." +
    (c.stopped > 0 ? ` ${framesText(c.stopped)} stopped: Vani could not read your saved answers, or is turned off there.` : "") + failedText(c);
}

/** This frame's own result of the fill the panel started: what its toast already says. */
export interface OwnFill {
  exit: FillExit | "threw" | "unknown";
  fields: number;
  totals: FillTotals;
}

/** A frame's reply as its own result; a reply with no exit (an older frame) is "unknown", never "no fields". */
export function ownOf(r: FillReply): OwnFill {
  return { exit: r.exit ?? "unknown", fields: r.fields ?? r.outcomes.length, totals: totalsOf(r.outcomes) };
}

/**
 * What the panel does with the tab's result once its own frame has had its say. A frame that found fields (or stopped, or
 * failed) has just toasted the one thing that matters to its form: the meaning line, the resume and cover notes, "Fill stopped".
 * That stays, with a short line for the rest of the page only when another frame did something or failed. A frame with nothing of
 * its own to say (no field in it, or no answer) shows the tab's merged result instead.
 */
export function panelResult(own: OwnFill | undefined, c: FillCounts): { replace: string } | { append: string } | null {
  const hadSay = own !== undefined && (own.exit === "threw" || own.exit === "no_bank" || own.exit === "disabled" || own.exit === "paused" || (own.exit === "done" && own.fields > 0));
  if (!hadSay) return { replace: mergedText(c) };
  const ownStopped = own.exit === "no_bank" || own.exit === "disabled" || own.exit === "paused" ? 1 : 0;
  const othersDid = c.fields > own.fields || c.stopped > ownStopped || c.failed > 0;
  if (!othersDid) return null;
  return { append: "Whole page: " + totalsText(c) + (c.answered > 1 ? ` across ${c.answered} frames` : "") + "." + (c.stopped > 0 ? ` ${framesText(c.stopped)} stopped.` : "") + failedText(c) };
}

export const FILLING = "Filling…";

/** What a second press says: the phase the running fill is in, or that it is still starting. */
export function stillFilling(phase: string): string {
  return `Still filling: ${phase === "" ? "starting" : phase}. One press is enough.`;
}

/** The step this frame's fill is in, for the second press's message. Empty when no fill is running here. */
export function createFillPhase() {
  let phase = "";
  return { get: (): string => phase, set(p: string): void { phase = p; } };
}
export type FillPhase = ReturnType<typeof createFillPhase>;

/** The longest error the background gave that a panel will show. */
const MAX_ERROR = 200;

export interface PanelFillDeps {
  /** The message to the background (content.ts send): the tab-wide fill. */
  send(msg: { type: "fillRun"; overwrite: boolean; typeahead: boolean }): Promise<unknown>;
  toast(text: string): void;
  /** Add a line after what this frame's toast already says. */
  append(text: string): void;
  /** This frame's own result of the fill that just ran; undefined when it gave none since `clearOwn`. */
  own(): OwnFill | undefined;
  /** Forget an earlier result, before a press asks: a frame that gives none this time must not be taken for the last one. */
  clearOwn(): void;
  phase: FillPhase;
  /** A fill is already running in this frame (a message-driven one holds the frame's lock). */
  claimHeld(): boolean;
  /** A second press was refused: the busy report. */
  busy(): void;
  /** The send itself threw (no background): the throw report. */
  threw(e: unknown): void;
}

/**
 * The panel's Fill. It asks the background for the tab-wide fill (as the popup and the shortcut do), so a form in a child
 * frame is filled too; this frame's own part arrives as the usual fill message, and its toast is what the panel keeps (panelResult).
 * It does not take this frame's lock: that
 * fill message would be refused by it. A synchronous flag refuses a second press before any await instead.
 */
export function createPanelFill(d: PanelFillDeps) {
  let pending = false;
  return {
    /** A press is waiting on the background. */
    pending: (): boolean => pending,
    async run(overwrite: boolean, typeahead: boolean): Promise<void> {
      if (pending || d.claimHeld()) {
        d.toast(stillFilling(d.phase.get()));
        d.busy();
        return;
      }
      pending = true;
      d.clearOwn();
      d.toast(FILLING);
      try {
        const r = await d.send({ type: "fillRun", overwrite, typeahead });
        const counts = typeof r === "object" && r !== null ? (r as { counts?: unknown }).counts : undefined;
        if (isFillCounts(counts)) {
          // This frame is still filling (the tab's reply budget ran out on it): its own end toast is the result, and what it is doing now stays up.
          if (d.own() === undefined && d.claimHeld()) return;
          const shown = panelResult(d.own(), counts);
          if (shown === null) return;
          if ("replace" in shown) d.toast(shown.replace);
          else d.append(shown.append);
          return;
        }
        const error = typeof r === "object" && r !== null ? (r as { error?: unknown }).error : undefined;
        if (error === FILL_BUSY) {
          d.toast(stillFilling(d.phase.get()));
          d.busy();
        } else {
          d.toast(typeof error === "string" && error !== "" ? `Fill failed: ${error.slice(0, MAX_ERROR)}` : "Fill failed.");
        }
      } catch (e) {
        d.toast("Fill failed.");
        d.threw(e);
      } finally {
        pending = false;
      }
    },
  };
}
