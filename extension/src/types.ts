// Shared shapes for the Vani application-form extension. Pure data: no DOM,
// no chrome APIs, so the matching core is testable under `bun test`.

export type FieldKind =
  | "text" | "email" | "tel" | "url" | "number" | "date" | "textarea"
  | "select" | "radio" | "checkbox" | "file" | "password" | "hidden" | "other";

/** Choice kinds answer with option labels; the rest answer with text. */
export const CHOICE_KINDS: ReadonlySet<FieldKind> = new Set<FieldKind>(["select", "radio", "checkbox"]);

/**
 * secret: never stored, never filled (passwords, government ids, card and bank numbers).
 * self_id: voluntary self-identification (gender, race, veteran, disability); stored and
 *          filled only when the user turns it on.
 * standard: everything else.
 */
export type Sensitivity = "secret" | "self_id" | "standard";

/** One question on a form, as read from the page. */
export interface FieldInfo {
  kind: FieldKind;
  label: string;        // the question as a person reads it
  name: string;         // name or id attribute
  autocomplete: string; // autocomplete attribute, lowercased
  automationId: string; // data-automation-id / data-qa / data-testid
  options: string[];    // option labels for choice kinds
  required: boolean;
  value: string[];      // chosen value(s); text kinds hold one element
  drafted?: boolean;    // holds a model draft the user inserted: saved for review, never as a confident answer
  /** The wording insertDraft wrote, so a later edit is not treated as that draft. Never sent to a model. */
  draftText?: string;
  multi?: boolean;      // a multi-select widget: it takes every saved value, not the first
  /**
   * Set when the value is still exactly what Fill wrote: a capture of it is Vani's own fill coming
   * back, not the user answering, so it must not entrench (bump uses, gain a wording or signature)
   * or turn a review fill confident.
   */
  filledBy?: { key: string; review: boolean; meaning?: true };
  /** The field's live character limit (maxlength) when it has one; drafts are sized to it. */
  maxChars?: number;
  /**
   * Set by Review's Apply when the value is a saved answer copied as it is (autofilljob.saveAs "answer"): the save
   * stores into that answer, so this wording joins its labels and the next Fill answers it without a model. Used only
   * while that answer still holds exactly this value (bank.mergeCapture).
   */
  answerOf?: string;
  /**
   * The value Review's Apply wrote when it tagged the field aiApplied (read back from the page's tag). A field whose
   * value is no longer this one was changed by the person after the Apply, and is saved as their own answer.
   */
  aiValue?: string[];
  /**
   * Set by Review's Apply when the value is the provider's (autofilljob.saveAs "review"): saved for review only, under
   * this field's own key and for any posting, never into a confident answer or the answers that share its intent
   * (bank.mergeCapture). An AI value must not overwrite what the person answered elsewhere.
   */
  aiApplied?: boolean;
  /**
   * The page filled this value itself (a resume parser, an account's saved profile) and the person moved on with it: no event of
   * theirs and no Fill write ever touched the field (tracker.ts pageFilledCandidate). Saved for review (yellow) only, under this
   * wording's own key, and only for a question no answer holds yet; never a sensitive one (bank.mergeCapture).
   */
  pageFilled?: boolean;
  /**
   * Set by pendingDiff when the person's explicit Save sends this field only to confirm a review answer that already holds its
   * value: that answer's key and value as the Save saw them. The confirmation lands only while the answer is still exactly that
   * (bank.mergeCapture): one edited or deleted meanwhile (in the Mac app) is left as it is. It can only narrow a capture.
   */
  confirms?: { key: string; value: string[] };
  /**
   * The Workday section name prepended to `label` by extract.numberRefs (e.g. "Work Experience" for
   * "Work Experience Location"). Used by matchField to fall back to a legacy unprefixed bank key
   * at yellow review confidence when no exact section-prefixed answer exists.
   */
  sectionPrefix?: string;
  /** Raw DOM tag name (lowercased, e.g. "input", "select", "textarea", "div"). */
  tagName?: string;
  /** Raw input type attribute (for <input> elements). */
  inputType?: string;
  /** Raw ARIA role attribute, if present. */
  ariaRole?: string;
  /** Resolved accessible name (aria-labelledby / aria-label / label). */
  accessibleName?: string;
  /** Visible label text from <label> or enclosing question container. */
  visibleLabel?: string;
  /** Raw placeholder attribute text, if present. */
  placeholder?: string;
  /** Resolved help text from aria-describedby, if present. */
  helpText?: string;
  /** True when the control is disabled (disabled attribute or aria-disabled="true"). */
  disabled?: boolean;
  /** Repeating or named section heading, when applicable. */
  sectionName?: string;
  /** 1-based repeating-section entry index, when applicable. */
  repeatIndex?: number;
}

/** Mapping provenance for a field (including mapped, unmapped, and ambiguous fields). */
export interface FieldProvenance {
  status: "mapped" | "unmapped" | "ambiguous";
  targetKey?: string;
  score?: number;
  rule?: MatchVia;
  runnerUp?: { key: string; via: MatchVia; score: number };
}

/** One remembered answer. */
export interface Answer {
  key: string;          // canonical question key (normalized label or autocomplete token)
  labels: string[];     // wordings seen for this question
  kind: FieldKind;      // kind of the field it was last captured from
  value: string[];
  sensitivity: Sensitivity;
  signatures: string[]; // host-scoped stable field identities, e.g. "greenhouse.io|first_name"
  uses: number;         // times captured
  fills: number;        // times filled
  updatedAt: string;    // ISO time of the last capture
  review: boolean;      // long free text: filled only as a draft to review
  /** The posting this review answer was saved for. Absent when the page had no posting key. */
  postingKey?: string;
}

export interface Settings {
  captureSelfId: boolean;
  disabledHosts: string[];
}

export interface Bank {
  version: 1;
  answers: Record<string, Answer>;
  settings: Settings;
}

export type MatchVia = "signature" | "autocomplete" | "label" | "intent" | "fuzzy";

export interface Match {
  answer: Answer;
  via: MatchVia;
  score: number;     // 0..1
  value: string[];   // the value to set, mapped onto this field's options for choice kinds
  review: boolean;   // fill, but mark for review (yellow)
  note?: string;     // why it needs a look beyond the score: an answer that ages, saved this long ago
  /**
   * Set when this site's id for the field names answer X but another answer (this Match's) holds the field's exact
   * wording: X's value as this field takes it, and X's newest wording, so a caller can ask whether the two
   * wordings are one question. Only when X's value fits this field and is not stale.
   */
  alternative?: { answer: Answer; value: string[]; wording: string };
  /** Runner-up candidate from matching, recorded for diagnostic provenance. */
  runnerUp?: { key: string; via: MatchVia; score: number };
  /**
   * Set when an embedding chose this fill (similar.ts: a new question read as a saved one, or an option read as the saved
   * choice). It is yellow for that reading, not for the answer, so the fill coming back unchanged does not mark the
   * answer for review (bank.mergeCapture).
   */
  meaning?: true;
}

export function emptyBank(): Bank {
  return { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } };
}

/**
 * The answer stored under `key`, or undefined. The one keyed read of an answer map: a plain object answers an
 * absent "constructor" or "toString" with an Object.prototype member, so a read of a page-derived key goes
 * through own-key semantics here, never `answers[key]`.
 */
export function ownAnswer(answers: Record<string, Answer>, key: string): Answer | undefined {
  return Object.hasOwn(answers, key) ? answers[key] : undefined;
}

/**
 * chrome.storage.local key for the popup's "Type into search-as-you-type fields". It is this browser's preference, and
 * every Fill reads it: the popup's, the panel's and the shortcut's. Off unless it was turned on.
 */
export const TYPEAHEAD_KEY = "vaniTypeahead";
export const parseTypeahead = (x: unknown): boolean => x === true;

/**
 * chrome.storage.local key for the popup's "Type my city into location search boxes": Fill types the owner's saved city,
 * and only that, into a search-as-you-type field that is a city field. The reverse default of the key above: on unless
 * it was turned off.
 */
export const TYPE_CITY_KEY = "vaniTypeCity";
export const parseTypeCity = (x: unknown): boolean => x !== false;
