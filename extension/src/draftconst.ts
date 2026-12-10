// Pure drafting and suggestion constants shared by core, messages, resume, and AI modules without pulling draft.ts/suggestjob.ts into content-core.
import { clean } from "./guards";

export const MIN_WORDS = 40;
export const MAX_WORDS = 400;
export const DEFAULT_WORDS = 180;
/** What one drafted word costs in characters, its space included (English prose runs near 5.5; this leaves room). */
export const CHARS_PER_WORD = 6.5;
/** A field allowing fewer characters than this cannot hold the shortest draft (MIN_WORDS words): it is a short-answer field. */
export const MIN_DRAFT_CHARS = Math.ceil(MIN_WORDS * CHARS_PER_WORD);
/** How many distinct wordings one question can ask for. 0 is the first draft. */
export const MAX_ATTEMPT = 8;

export type UngroundedKind = "figure" | "years" | "credential" | "acronym";

const UNGROUNDED_WHAT: Record<UngroundedKind, string> = {
  figure: "a figure (a number or a count)",
  years: "a number of years of experience",
  credential: "a credential (a degree, a certification or a licence)",
  acronym: "an acronym",
};
/** Years and credentials are checked against what you wrote; the rest also against the posting. */
const UNGROUNDED_WHERE: Record<UngroundedKind, string> = {
  figure: "your knowledge base or the posting",
  years: "your own records (knowledge base, target summary or notes)",
  credential: "your own records (knowledge base, target summary or notes)",
  acronym: "your knowledge base or the posting",
};

export function ungroundedKind(x: unknown): UngroundedKind | undefined {
  return typeof x === "string" && Object.hasOwn(UNGROUNDED_WHAT, x) ? (x as UngroundedKind) : undefined;
}

/** What to tell the user about a draft refused for something unbacked; the generic wording when vani did not say what. */
export function ungroundedHelp(kind?: UngroundedKind): string {
  const tail = "so Vani threw it away. Try again, or write this answer yourself.";
  if (!kind) return `The draft said something your records don't back (a figure, years of experience, a credential or an acronym), ${tail}`;
  return `The draft named ${UNGROUNDED_WHAT[kind]} that isn't in ${UNGROUNDED_WHERE[kind]}, ${tail}`;
}

/** What to tell the user for failures the agent path adds. */
export const JOB_HELP: Record<string, string> = {
  agent: "The Vani Apply agent isn't running. Open Vani Apply, then allow it in System Settings > General > Login Items.",
  no_such_job: "The Vani Apply agent no longer has this request (it finished a few minutes ago, or the agent restarted). Run it again.",
  unreachable: "The Vani Apply Mac app isn't reachable from this browser.",
  busy: "Vani is still working on an earlier request. Wait for it to finish.",
  timeout: "Vani took too long. Try again.",
  config: "Vani has no model or no Anthropic key configured (Vani Apply > Settings).",
  keychain: "Keychain access was denied, so Vani couldn't read its API key.",
  budget_exhausted: "Today's Claude budget is spent. Try again tomorrow.",
  ungrounded: ungroundedHelp(),
  bad_reply: "Vani sent a reply that isn't a suggestion.",
  unsupported: "This version of the Vani Apply app can't run suggestions. Rebuild and reopen it.",
  kb_changed: "Your knowledge base changed while the resume was being built, so Vani did not use that build. Build again.",
  unchecked: "Vani could not check the resume against your knowledge base, so it did not use it. Try again.",
  stale: "A bullet on that resume changed in your knowledge base after it was built, so Vani did not use it. Build again.",
};

export const MIN_CHOICE_OPTIONS = 2;
export const MAX_CHOICE_OPTIONS = 50;
export const MAX_OPTION_CHARS = 200;

/**
 * A choice field's options as sent: whitespace folded, empty ones (a "select" placeholder with no label) left out. Null when
 * the field cannot be asked: fewer than two options, more than 50, one over 200 characters, or the same label twice.
 */
export function choiceOptions(options: readonly string[] | undefined): string[] | null {
  if (!Array.isArray(options)) return null;
  const out: string[] = [];
  for (const o of options) {
    if (typeof o !== "string") return null;
    const t = clean(o);
    if (t === "") continue;
    if (t.length > MAX_OPTION_CHARS || out.includes(t)) return null;
    out.push(t);
    if (out.length > MAX_CHOICE_OPTIONS) return null;
  }
  return out.length >= MIN_CHOICE_OPTIONS ? out : null;
}
