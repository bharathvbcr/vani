// Unified four-class navigation button classifier with portal-step context.
// Separates deterministic intermediate steps (next_step) from final application
// submissions (final_submit), draft/exit controls (save_exit), and unrelated
// controls (other). Pure ASCII for Safari windows-1252 bundle compatibility.

export type NavButtonClass = "next_step" | "final_submit" | "save_exit" | "other";

export interface NavButtonStepInfo {
  currentStep: number;
  totalSteps: number;
  stepName?: string;
}

export interface NavButtonContext {
  /** Control type attribute (e.g. "submit", "button"). */
  type?: string;
  /** Element data-automation-id attribute (e.g. "bottom-navigation-next-button"). */
  automationId?: string;
  /** Portal step indicator from detectPortal(), when available. */
  stepInfo?: NavButtonStepInfo;
  /** Whether the portal is multi-step (from detectPortal().isMultiStep). */
  isMultiStep?: boolean;
  /** Whether the page is an ATS application page (portal.isATS && !portal.isJobBoard). */
  isATS?: boolean;
  /** Whether a form is present for this control (used to gate Apply / Apply Now). */
  hasForm?: boolean;
}

const MAX_NAV_LABEL = 40;

const SAVE_EXIT_RE = /^(?:save(?:\s+(?:(?:&|and)\s+(?:exit|close)|(?:as\s+)?draft|for\s+later))?|exit(?:\s+application)?)$/i;

const NON_APP_SUBMIT_RE = /^submit\s+(?:(?:a|the|your|my)\s+)?(?:verification\s+)?(?:code|otp|passcode|pin|feedback|comment|survey|review|search|query|report|bug|issue|ticket|question|captcha)\b/i;

const EXPLICIT_FINAL_RE = /^(?:submit\b|send\s+(?:(?:my|your|the)\s+)?application\b|complete\s+(?:(?:my|your|the)\s+)?application\b|(?:finish|confirm)\s+(?:&|and)\s+submit\b)/i;

const APPLY_FINAL_RE = /^apply(?:\s+now)?$/i;

const NEXT_STEP_EXCLUDE_RE = /\b(?:exit|draft|later|submit)\b/i;
const NEXT_STEP_ALLOW_RE = /^(?:next|continue|save\s+(?:and|&)\s+continue|review)$/i;

const REUSED_NAV_ATTR_RE = /bottom-navigation/i;

function normalizeLabel(label: string): string {
  return label.replace(/\s+/g, " ").trim();
}

/** Whether a label is a non-application submit (e.g. "Submit code", "Submit feedback"). */
export function isNonAppSubmit(label: string): boolean {
  const t = normalizeLabel(label);
  return t.length > 0 && t.length <= MAX_NAV_LABEL && NON_APP_SUBMIT_RE.test(t);
}

/** Whether portal-step or ATS/form context can affect this label's classification. */
export function needsPortalContext(label: string): boolean {
  const t = normalizeLabel(label);
  if (t.length === 0 || t.length > MAX_NAV_LABEL) return false;
  if (SAVE_EXIT_RE.test(t) || NON_APP_SUBMIT_RE.test(t) || EXPLICIT_FINAL_RE.test(t)) return false;
  return APPLY_FINAL_RE.test(t) || (NEXT_STEP_ALLOW_RE.test(t) && !NEXT_STEP_EXCLUDE_RE.test(t));
}

function hasIntermediateStep(stepInfo: NavButtonStepInfo | undefined): boolean {
  if (!stepInfo) return false;
  const { currentStep, totalSteps } = stepInfo;
  return Number.isFinite(currentStep)
    && Number.isFinite(totalSteps)
    && currentStep >= 1
    && totalSteps > 1
    && currentStep < totalSteps;
}

/**
 * Classify a navigation/action button into one of four classes:
 * - "save_exit": draft or exit actions (Save & Exit, Save Draft, Save for Later, Exit)
 * - "final_submit": application submission controls (fails closed on Submit/Apply/Complete/Finish/Confirm)
 * - "next_step": strict allowlist of intermediate progression controls, gated on portal step context
 * - "other": non-application submits, ambiguous buttons, or unrelated controls
 */
export function classifyNavButton(label: string, ctx?: NavButtonContext): NavButtonClass {
  const t = normalizeLabel(label);
  if (t.length === 0 || t.length > MAX_NAV_LABEL) return "other";

  if (SAVE_EXIT_RE.test(t)) return "save_exit";
  if (NON_APP_SUBMIT_RE.test(t)) return "other";
  if (EXPLICIT_FINAL_RE.test(t)) return "final_submit";

  if (APPLY_FINAL_RE.test(t)) {
    if (ctx?.isATS === false || ctx?.hasForm === false) return "other";
    return "final_submit";
  }

  if (NEXT_STEP_ALLOW_RE.test(t) && !NEXT_STEP_EXCLUDE_RE.test(t)) {
    const needsStepCheck = Boolean(
      ctx?.stepInfo !== undefined
      || ctx?.isMultiStep === true
      || REUSED_NAV_ATTR_RE.test((ctx?.automationId ?? "").slice(0, 120)),
    );
    if (needsStepCheck && !hasIntermediateStep(ctx?.stepInfo)) return "other";
    return "next_step";
  }

  return "other";
}
