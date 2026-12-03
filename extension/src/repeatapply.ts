// The "you already applied to this company lately" notice. Vani's `jobs find` attaches it to the
// jobFind reply (cmd/vani/jobsfind.go, internal/jobview/same.go) when other postings at the page's
// company were applied to inside the window some application systems silently reject a repeat
// application in. It is a note on the page's panel and nothing more: it never blocks, delays or
// changes Fill, Suggest or Save, and an absent, old or malformed note simply shows nothing. The
// pieces here have no chrome.* and need no real DOM, so `bun test` covers each.
import { type NoticeStack, noticeCard } from "./pageui";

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

export interface RepeatNote {
  /** Show the note for `page` as a notice card, or clear the card when there is no note (or it was dismissed for this page). */
  show(note: { text: string } | undefined, page: string): void;
}

/**
 * The card's behaviour over the page kit's notice stack. A dismissal lasts for that page: scans run on page activity and must not
 * bring back a note the person closed. The same text shown again keeps its card, so repeated scans never stack copies; text that
 * changed replaces it. The note's text goes in as text only.
 */
export function createRepeatNote(doc: Document, stack: NoticeStack): RepeatNote {
  const KEY = "repeat";
  let shown: { el: HTMLElement; text: string } | null = null;
  let dismissedFor: string | null = null;
  const note: RepeatNote = {
    show(n, page) {
      if (!n || n.text === "" || dismissedFor === page) {
        if (shown) { stack.put(KEY, null); shown = null; }
        return;
      }
      if (shown?.text === n.text && shown.el.isConnected && stack.has(KEY)) return;
      const el = noticeCard(doc, n.text, [{ label: "Dismiss", onClick: () => { dismissedFor = page; note.show(undefined, page); } }]);
      stack.put(KEY, el);
      shown = { el, text: n.text };
    },
  };
  return note;
}
