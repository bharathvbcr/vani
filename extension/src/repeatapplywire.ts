// Pure wire-format parsing for the "you already applied to this company lately" notice
// (jobview.RepeatApplyNote on the host's jobFind reply). Kept separate from repeatapply.ts's
// DOM notice card so shared parsers (jobrow.ts, background.ts, popup.ts) never pull pageui.ts
// or PAGE_CSS into non-content bundles.

const MAX_TEXT = 600;
const MAX_FIELD = 200;

/** The note as vani words it (jobview.RepeatApplyNote). `text` is the sentence to show. */
export interface RepeatApply {
  count: number;
  windowDays: number;
  latestTitle: string;
  latestAt: string;
  text: string;
}

function clip(x: unknown, max: number): string {
  // eslint-disable-next-line no-control-regex
  return typeof x === "string" ? x.replace(/[\u0000-\u001f\u007f-\u009f]/g, " ").replace(/\s+/g, " ").trim().slice(0, max) : "";
}

const isCount = (x: unknown, max: number): x is number => typeof x === "number" && Number.isInteger(x) && x >= 1 && x <= max;

/** One note off the wire, or null when it is missing or not trustworthy (nothing is shown then). */
export function parseRepeatApply(x: unknown): RepeatApply | null {
  if (typeof x !== "object" || x === null || Array.isArray(x)) return null;
  const o = x as Record<string, unknown>;
  const text = clip(o.text, MAX_TEXT);
  if (text === "" || !isCount(o.count, 100_000) || !isCount(o.window_days, 3650)) return null;
  return { count: o.count, windowDays: o.window_days, latestTitle: clip(o.latest_title, MAX_FIELD), latestAt: clip(o.latest_at, 40), text };
}

/**
 * The note in a host jobFind reply (`job.repeatApply`), or null: the page is not a tracked posting,
 * the reply predates the field, or the note is malformed.
 */
export function parseFindRepeatApply(reply: unknown): RepeatApply | null {
  if (typeof reply !== "object" || reply === null) return null;
  const r = reply as Record<string, unknown>;
  if (r.found !== true || typeof r.job !== "object" || r.job === null) return null;
  return parseRepeatApply((r.job as Record<string, unknown>).repeatApply);
}
