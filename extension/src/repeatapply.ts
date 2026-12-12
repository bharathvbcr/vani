// The "you already applied to this company lately" notice. Vani's `jobs find` attaches it to the
// jobFind reply (cmd/vani/jobsfind.go, internal/jobview/same.go) when other postings at the page's
// company were applied to inside the window some application systems silently reject a repeat
// application in. It is a note on the page's panel and nothing more: it never blocks, delays or
// changes Fill, Suggest or Save, and an absent, old or malformed note simply shows nothing. The
// pieces here have no chrome.* and need no real DOM, so `bun test` covers each.
import { type NoticeStack, noticeCard } from "./pageui";
export { type RepeatApply, parseFindRepeatApply, parseRepeatApply } from "./repeatapplywire";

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
      const el = noticeCard(doc, n.text, [{ key: "dismiss", label: "Dismiss", onClick: () => { dismissedFor = page; note.show(undefined, page); } }]);
      stack.put(KEY, el);
      shown = { el: stack.get(KEY) ?? el, text: n.text };
    },
  };
  return note;
}
