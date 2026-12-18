// Deterministic DOM step fingerprinting and unified step-lifecycle reset coordinator.
// Detects confirmed same-URL step transitions (Workday, LinkedIn Easy Apply, etc.)
// without false-firing on validation errors, accordion expansions, date pickers,
// or conditional follow-up fields.
import type { FieldRef } from "./extract";
import type { PortalInfo, QueryableDoc } from "./portal";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export interface StepFingerprint {
  stepMeta: string;
  headings: string[];
  fieldIds: string[];
  key: string;
}

export interface StepComparison {
  changed: boolean;
  reason: "step_meta" | "heading_and_fields" | "field_turnover" | "same";
  turnover: number;
}

export interface StepLifecycleOptions {
  /** Unified reset callback invoked on confirmed same-URL step transitions. */
  onReset: (reason: "step change") => void;
  /** How long a Next/Continue click stays active as pending advance intent (ms). */
  advanceWindowMs?: number;
  now?: () => number;
}

export interface StepLifecycle {
  noteAdvanceIntent(label: string, now?: number): void;
  hasPendingAdvance(now?: number): boolean;
  noteRouteChange(): void;
  evaluateScan(fp: StepFingerprint, now?: number): { transitioned: boolean; reason?: StepComparison["reason"]; generation: number };
  generation(): number;
  lastFingerprint(): StepFingerprint | null;
}

const HEADING_SEL = "h1, h2, h3, [role='heading'], legend, [data-automation-id*='header'], [data-automation-id*='title']";
const MAX_HEADINGS = 12;
const MAX_HEADING_CHARS = 120;
const DEFAULT_ADVANCE_WINDOW_MS = 10_000;

function normText(raw: string | null | undefined): string {
  return (raw ?? "").replace(/\s+/g, " ").trim().toLowerCase().slice(0, MAX_HEADING_CHARS);
}

function isElementVisible(el: unknown): boolean {
  const node = el as Element | null | undefined;
  if (!node || typeof node !== "object") return false;
  if ("isConnected" in node && node.isConnected === false) return false;
  const view = node.ownerDocument?.defaultView ?? null;
  if (view && typeof view.getComputedStyle === "function") {
    try {
      if (isHiddenLive(node, view)) return false;
    } catch {
      if (isHiddenStatic(node)) return false;
    }
  } else if (typeof node.getAttribute === "function") {
    if (isHiddenStatic(node)) return false;
  }
  return true;
}

function activeStepMeta(doc: QueryableDoc | null | undefined, portal?: PortalInfo | null): string {
  const si = portal?.stepInfo;
  if (si && si.totalSteps > 0) {
    return `${si.currentStep}/${si.totalSteps}:${normText(si.stepName)}`;
  }
  const active = doc?.querySelector?.("[aria-current='step']") as { textContent?: string | null; getAttribute?(k: string): string | null } | null | undefined;
  if (active) {
    const label = normText(active.getAttribute?.("aria-label") || active.textContent);
    if (label) return `aria:${label}`;
  }
  return "";
}

function visibleHeadings(doc: QueryableDoc | null | undefined): string[] {
  if (!doc?.querySelectorAll) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  const nodes = Array.from(doc.querySelectorAll(HEADING_SEL));
  for (const n of nodes) {
    if (out.length >= MAX_HEADINGS) break;
    if (!isElementVisible(n)) continue;
    const text = normText((n as { textContent?: string | null }).textContent);
    if (!text || seen.has(text)) continue;
    seen.add(text);
    out.push(text);
  }
  return out;
}

function fieldIdentityOf(ref: FieldRef): string {
  const info = ref.info;
  const id = normText(info.name) || normText(info.automationId) || normText(info.label);
  return `${info.kind}|${id}`;
}

/** Compute a deterministic DOM step fingerprint from active step metadata, visible headings, and form field identities. */
export function computeStepFingerprint(
  doc: QueryableDoc | null | undefined,
  refs: readonly FieldRef[],
  portal?: PortalInfo | null,
): StepFingerprint {
  const stepMeta = activeStepMeta(doc, portal);
  const headings = visibleHeadings(doc);
  const fieldSet = new Set<string>();
  for (const ref of refs) {
    const id = fieldIdentityOf(ref);
    if (id) fieldSet.add(id);
  }
  const fieldIds = Array.from(fieldSet).sort();
  const key = `${stepMeta}||${headings.join("|")}||${fieldIds.join(",")}`;
  return { stepMeta, headings, fieldIds, key };
}

/** Compare two step fingerprints and decide whether a confirmed step transition occurred. */
export function compareStepFingerprints(
  prev: StepFingerprint,
  next: StepFingerprint,
  opts?: { advancePending?: boolean },
): StepComparison {
  const advancePending = opts?.advancePending === true;

  // 1. Explicit active step metadata change (e.g. Step 1/4 -> Step 2/4).
  if (prev.stepMeta && next.stepMeta && prev.stepMeta !== next.stepMeta) {
    return { changed: true, reason: "step_meta", turnover: 1 };
  }

  // Transient empty DOM (e.g. loading spinner between steps) is not a confirmed step on its own.
  if (prev.fieldIds.length === 0 || next.fieldIds.length === 0) {
    return { changed: false, reason: "same", turnover: 0 };
  }

  const prevSet = new Set(prev.fieldIds);
  let intersection = 0;
  for (const id of next.fieldIds) {
    if (prevSet.has(id)) intersection++;
  }
  const union = prev.fieldIds.length + next.fieldIds.length - intersection;
  const turnover = union > 0 ? 1 - intersection / union : 0;
  const removedRatio = (prev.fieldIds.length - intersection) / prev.fieldIds.length;
  const addedRatio = (next.fieldIds.length - intersection) / next.fieldIds.length;
  const headingsChanged = prev.headings.join("|") !== next.headings.join("|") && next.headings.length > 0;

  // Expanding an accordion, opening a date picker, or revealing conditional fields adds fields without removing prior ones.
  if (advancePending) {
    if (turnover >= 0.5 && removedRatio >= 0.5) {
      return { changed: true, reason: "field_turnover", turnover };
    }
    if (headingsChanged && (removedRatio >= 0.35 || (prev.fieldIds.length === 1 && next.fieldIds.length === 1))) {
      return { changed: true, reason: "heading_and_fields", turnover };
    }
    return { changed: false, reason: "same", turnover };
  }

  // Without explicit Next/Continue intent, require substantial bidirectional swap to avoid false resets.
  if (turnover >= 0.65 && removedRatio >= 0.6 && addedRatio >= 0.5) {
    return { changed: true, reason: "field_turnover", turnover };
  }
  return { changed: false, reason: "same", turnover };
}

/** Coordinator that pairs pending advance intent with settled DOM step fingerprints. */
export function createStepLifecycle(opts: StepLifecycleOptions): StepLifecycle {
  const windowMs = opts.advanceWindowMs ?? DEFAULT_ADVANCE_WINDOW_MS;
  const nowFn = opts.now ?? (() => Date.now());
  let gen = 0;
  let last: StepFingerprint | null = null;
  let pending: { label: string; at: number } | null = null;

  const isPending = (now: number): boolean => {
    if (!pending) return false;
    if (now - pending.at > windowMs) {
      pending = null;
      return false;
    }
    return true;
  };

  return {
    noteAdvanceIntent(label: string, now = nowFn()): void {
      pending = { label, at: now };
    },
    hasPendingAdvance(now = nowFn()): boolean {
      return isPending(now);
    },
    noteRouteChange(): void {
      gen++;
      last = null;
      pending = null;
    },
    evaluateScan(fp: StepFingerprint, now = nowFn()): { transitioned: boolean; reason?: StepComparison["reason"]; generation: number } {
      const meaningful = fp.fieldIds.length > 0 || fp.stepMeta.length > 0;
      if (!last) {
        if (meaningful) last = fp;
        return { transitioned: false, generation: gen };
      }
      const cmp = compareStepFingerprints(last, fp, { advancePending: isPending(now) });
      if (cmp.changed) {
        gen++;
        last = fp;
        pending = null;
        opts.onReset("step change");
        return { transitioned: true, reason: cmp.reason, generation: gen };
      }
      if (meaningful) last = fp;
      return { transitioned: false, generation: gen };
    },
    generation: () => gen,
    lastFingerprint: () => last,
  };
}
