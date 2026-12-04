// What the in-page panel's Fill does around the tab-wide fill: refuse a double press, say at once that it started, say what it is
// doing, and show the merged result. The page text this shows is counts and fixed words only; a frame's labels never leave its frame.
// content.ts has no DOM harness, so this is the part of the panel's Fill that is run for real in tests.
import type { FillOutcome } from "./fill";
import { FILL_BUSY } from "./frames";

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

/** The counts of a fan-out's merged outcomes. Takes the reply shape, not the type, so frames.ts is not a dependency of the background's reply. */
export function countsOf(r: { answered: ReadonlyArray<{ reply: { outcomes: readonly FillOutcome[] } }>; failed: readonly unknown[] }): FillCounts {
  return { ...totalsOf(r.answered.flatMap(a => a.reply.outcomes)), answered: r.answered.length, failed: r.failed.length };
}

const COUNT_KEYS = ["filled", "review", "left", "manual", "tooLong", "answered", "failed"] as const;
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

/** The merged result of a tab-wide fill, as the panel that asked for it shows it. */
export function mergedText(c: FillCounts): string {
  const asked = c.answered + c.failed;
  return totalsText(c) + (c.answered > 1 ? ` across ${c.answered} frames` : "") + ". Check, then submit yourself." +
    (c.failed > 0 ? ` ${c.failed} of ${asked} frames did not answer; their fields are not counted.` : "");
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
 * frame is filled too; this frame's own part arrives as the usual fill message. It does not take this frame's lock: that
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
      d.toast(FILLING);
      try {
        const r = await d.send({ type: "fillRun", overwrite, typeahead });
        const counts = typeof r === "object" && r !== null ? (r as { counts?: unknown }).counts : undefined;
        if (isFillCounts(counts)) {
          d.toast(mergedText(counts));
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
