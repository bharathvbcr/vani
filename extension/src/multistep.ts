// Session-backed per-tab multi-step flow state machine and step evaluation aggregator.
// Free of DOM and chrome.* globals so `bun test` runs it directly and background.js stays isolated from pageui.ts.
import { createSessionMapStore, type SessionMapBacking } from "./sessionstore";

/** Storage key in chrome.storage.session for active per-tab multi-step flows. */
export const FLOW_STORE_KEY = "vani.multiStepFlows";
/** Default hard cap on steps in one multi-step flow. */
export const DEFAULT_MAX_STEPS = 12;
/** Default hard cap on waiting for a step transition after clicking Next (ms). */
export const DEFAULT_STEP_WAIT_MS = 10_000;
/** Idle TTL for flow records in chrome.storage.session (5 minutes). */
export const FLOW_TTL_MS = 5 * 60 * 1000;
/** Bounded number of tabs kept in the flow session table. */
export const MAX_FLOW_ENTRIES = 64;

export type FlowState = "running" | "waiting_transition";

export type FlowHaltReason =
  | "final_submit"
  | "missed_fields"
  | "file_missing"
  | "validation_error"
  | "mfa_or_captcha"
  | "no_advance_button"
  | "ambiguous_advance_buttons"
  | "stagnation"
  | "max_steps"
  | "origin_changed"
  | "user_stopped"
  | "fill_error"
  | "expired";

export interface MultiStepFlowRecord {
  flowId: string;
  tabId: number;
  origin: string;
  portalId: string;
  state: FlowState;
  stepCount: number;
  maxSteps: number;
  lastStepSignature: string;
  expiresAt: number;
}

export interface FrameStepEvaluation {
  frameId: number;
  missedCount: number;
  fileMissing: boolean;
  validationError: string | null;
  authGate: "mfa" | "captcha" | null;
  hasFinalSubmit: boolean;
  advanceCount: number;
  advanceLabel?: string;
  stepSignature: string;
  hasFields: boolean;
}

export type AggregatedStepDecision =
  | { action: "advance"; frameId: number; label: string; signature: string }
  | { action: "halt"; reason: FlowHaltReason; detail: string; signature: string };

export type FlowStoreBacking = SessionMapBacking<MultiStepFlowRecord>;

export interface FlowStoreDeps {
  store?: FlowStoreBacking;
  now?(): number;
  ttlMs?: number;
  defaultMaxSteps?: number;
}

export interface StartFlowInput {
  tabId: number;
  origin: string;
  portalId?: string;
  maxSteps?: number;
  lastStepSignature?: string;
}

export interface FlowStore {
  start(input: StartFlowInput): Promise<MultiStepFlowRecord | null>;
  get(tabId: number): Promise<MultiStepFlowRecord | null>;
  markRunning(tabId: number, flowId: string, signature?: string): Promise<MultiStepFlowRecord | null>;
  markWaiting(tabId: number, flowId: string, stepSignature: string, incrementStep?: boolean): Promise<MultiStepFlowRecord | null>;
  clear(tabId: number, flowId?: string): Promise<boolean>;
  clearIfOriginMismatch(tabId: number, origin: string): Promise<MultiStepFlowRecord | null>;
  clearAll(): Promise<void>;
}

const isValidTabId = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0;
const FLOW_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;
const PORTAL_ID_RE = /^[a-z0-9_-]{1,40}$/i;

let flowSeq = 0;

function generateFlowId(t: number): string {
  return typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID()
    : `ms${t.toString(36)}-${(++flowSeq >>> 0).toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

export function isHttpOrigin(origin: unknown): origin is string {
  if (typeof origin !== "string" || origin.length === 0 || origin.length > 256) return false;
  try {
    const u = new URL(origin);
    return (u.protocol === "http:" || u.protocol === "https:") && u.origin === origin;
  } catch {
    return false;
  }
}

export function originOfUrl(raw: string | undefined): string | null {
  if (typeof raw !== "string" || raw.length === 0) return null;
  try {
    const u = new URL(raw);
    return (u.protocol === "http:" || u.protocol === "https:") ? u.origin : null;
  } catch {
    return null;
  }
}

function clampMaxSteps(raw: unknown, fallback: number): number {
  if (typeof raw !== "number" || !Number.isInteger(raw)) return fallback;
  return Math.max(1, Math.min(DEFAULT_MAX_STEPS, raw));
}

function cloneRecord(r: MultiStepFlowRecord): MultiStepFlowRecord {
  return { ...r };
}

/** Build a deterministic signature for a step from URL, stepInfo, and field digest. */
export function computeStepSignature(parts: {
  url: string;
  currentStep?: number;
  totalSteps?: number;
  stepName?: string;
  fieldDigest: string;
}): string {
  const stepPart = parts.currentStep !== undefined
    ? `${parts.currentStep}/${parts.totalSteps ?? 0}:${(parts.stepName ?? "").trim().slice(0, 60)}`
    : "";
  return `${parts.url.slice(0, 512)}|${stepPart}|${parts.fieldDigest.slice(0, 512)}`;
}

/** Combine per-frame signatures in frameId order into one tab-level signature. */
export function combineFrameSignatures(evals: readonly FrameStepEvaluation[]): string {
  return [...evals]
    .sort((a, b) => a.frameId - b.frameId)
    .map(e => `${e.frameId}:${e.stepSignature}`)
    .join("||")
    .slice(0, 1024);
}

/** Human-readable dock message for each halt reason (pure ASCII). */
export function flowHaltMessage(reason: FlowHaltReason, detail?: string): string {
  if (detail && detail.trim()) return detail.trim();
  switch (reason) {
    case "final_submit": return "Reached final Submit step. Review and submit manually.";
    case "missed_fields": return "Stopped: required fields need your attention.";
    case "file_missing": return "Stopped: a required file upload is missing.";
    case "validation_error": return "Stopped: visible validation error on this step.";
    case "mfa_or_captcha": return "Stopped: verification or CAPTCHA requires manual action.";
    case "no_advance_button": return "Stopped: no enabled Next or Continue button found.";
    case "ambiguous_advance_buttons": return "Stopped: multiple Next or Continue buttons found.";
    case "stagnation": return "Stopped: page did not advance after clicking Next.";
    case "max_steps": return "Stopped: reached maximum step limit for this flow.";
    case "origin_changed": return "Stopped: tab navigated to a different site.";
    case "user_stopped": return "Multi-step flow stopped.";
    case "fill_error": return "Stopped: could not fill this step.";
    case "expired": return "Stopped: multi-step flow timed out.";
  }
}

/**
 * Aggregate per-frame step evaluations into one deterministic advance-or-halt decision.
 * Enforces all safety gates: never advances if any frame has missed required fields, missing files,
 * visible validation errors, MFA/CAPTCHA gates, a final Submit button, or != 1 advance control.
 */
export function aggregateStepEvaluations(
  evals: readonly FrameStepEvaluation[],
  opts: { stepCount: number; maxSteps: number },
): AggregatedStepDecision {
  const signature = combineFrameSignatures(evals);
  if (evals.length === 0) {
    return { action: "halt", reason: "no_advance_button", detail: flowHaltMessage("no_advance_button"), signature };
  }

  let totalMissed = 0;
  let anyFileMissing = false;
  let validationError: string | null = null;
  let authGate: "mfa" | "captcha" | null = null;
  let hasFinalSubmit = false;
  const advanceFrames: Array<{ frameId: number; count: number; label: string }> = [];

  for (const ev of evals) {
    totalMissed += Math.max(0, ev.missedCount);
    if (ev.fileMissing) anyFileMissing = true;
    if (!validationError && ev.validationError) validationError = ev.validationError;
    if (!authGate && ev.authGate) authGate = ev.authGate;
    if (ev.hasFinalSubmit) hasFinalSubmit = true;
    if (ev.advanceCount > 0) {
      advanceFrames.push({ frameId: ev.frameId, count: ev.advanceCount, label: ev.advanceLabel ?? "Next" });
    }
  }

  if (authGate) {
    const detail = authGate === "captcha"
      ? "Stopped: CAPTCHA challenge requires manual completion."
      : "Stopped: verification or MFA prompt requires manual action.";
    return { action: "halt", reason: "mfa_or_captcha", detail, signature };
  }
  if (anyFileMissing) {
    return { action: "halt", reason: "file_missing", detail: flowHaltMessage("file_missing"), signature };
  }
  if (totalMissed > 0) {
    const detail = `Stopped: ${totalMissed} required field${totalMissed === 1 ? "" : "s"} missed on this step.`;
    return { action: "halt", reason: "missed_fields", detail, signature };
  }
  if (validationError) {
    return { action: "halt", reason: "validation_error", detail: `Stopped: ${validationError.slice(0, 120)}`, signature };
  }
  if (hasFinalSubmit) {
    return { action: "halt", reason: "final_submit", detail: flowHaltMessage("final_submit"), signature };
  }

  const totalAdvance = advanceFrames.reduce((sum, f) => sum + f.count, 0);
  if (totalAdvance === 0) {
    return { action: "halt", reason: "no_advance_button", detail: flowHaltMessage("no_advance_button"), signature };
  }
  if (totalAdvance > 1) {
    return { action: "halt", reason: "ambiguous_advance_buttons", detail: flowHaltMessage("ambiguous_advance_buttons"), signature };
  }
  if (opts.stepCount >= opts.maxSteps) {
    return { action: "halt", reason: "max_steps", detail: flowHaltMessage("max_steps"), signature };
  }

  const target = advanceFrames[0]!;
  return { action: "advance", frameId: target.frameId, label: target.label, signature };
}

export function createFlowStore(d: FlowStoreDeps = {}): FlowStore {
  const now = d.now ?? Date.now;
  const ttlMs = d.ttlMs ?? FLOW_TTL_MS;
  const defaultMaxSteps = d.defaultMaxSteps ?? DEFAULT_MAX_STEPS;

  const table = createSessionMapStore<MultiStepFlowRecord>({
    store: d.store,
    maxEntries: MAX_FLOW_ENTRIES,
    sanitize: raw => {
      const e = raw as Partial<MultiStepFlowRecord> | null;
      if (
        !e ||
        typeof e.flowId !== "string" || !FLOW_ID_RE.test(e.flowId) ||
        !isValidTabId(e.tabId) ||
        !isHttpOrigin(e.origin) ||
        typeof e.portalId !== "string" || !PORTAL_ID_RE.test(e.portalId) ||
        (e.state !== "running" && e.state !== "waiting_transition") ||
        typeof e.stepCount !== "number" || !Number.isInteger(e.stepCount) || e.stepCount < 0 ||
        typeof e.maxSteps !== "number" || !Number.isInteger(e.maxSteps) || e.maxSteps < 1 || e.maxSteps > DEFAULT_MAX_STEPS ||
        typeof e.lastStepSignature !== "string" ||
        typeof e.expiresAt !== "number" || !Number.isFinite(e.expiresAt)
      ) {
        return null;
      }
      if (e.expiresAt <= now()) return null;
      return {
        flowId: e.flowId,
        tabId: e.tabId,
        origin: e.origin,
        portalId: e.portalId,
        state: e.state,
        stepCount: e.stepCount,
        maxSteps: e.maxSteps,
        lastStepSignature: e.lastStepSignature.slice(0, 1024),
        expiresAt: e.expiresAt,
      };
    },
    sortKey: e => e.expiresAt,
  });

  const slot = (tabId: number): string | null => (isValidTabId(tabId) ? String(tabId) : null);

  return {
    start: input => {
      const k = slot(input.tabId);
      if (k === null || !isHttpOrigin(input.origin)) return Promise.resolve(null);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const t = now();
        const portalId = typeof input.portalId === "string" && PORTAL_ID_RE.test(input.portalId) ? input.portalId : "general";
        const rec: MultiStepFlowRecord = {
          flowId: generateFlowId(t),
          tabId: input.tabId,
          origin: input.origin,
          portalId,
          state: "running",
          stepCount: 0,
          maxSteps: clampMaxSteps(input.maxSteps, defaultMaxSteps),
          lastStepSignature: (input.lastStepSignature ?? "").slice(0, 1024),
          expiresAt: t + ttlMs,
        };
        m[k] = rec;
        await write(m);
        return cloneRecord(rec);
      });
    },

    get: async tabId => {
      const k = slot(tabId);
      if (k === null) return null;
      const rec = await table.get(k);
      if (!rec || rec.expiresAt <= now()) return null;
      return cloneRecord(rec);
    },

    markRunning: (tabId, flowId, signature) => {
      const k = slot(tabId);
      if (k === null || !FLOW_ID_RE.test(flowId)) return Promise.resolve(null);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const rec = m[k];
        if (!rec || rec.flowId !== flowId) return null;
        rec.state = "running";
        if (signature !== undefined) rec.lastStepSignature = signature.slice(0, 1024);
        rec.expiresAt = now() + ttlMs;
        await write(m);
        return cloneRecord(rec);
      });
    },

    markWaiting: (tabId, flowId, stepSignature, incrementStep = true) => {
      const k = slot(tabId);
      if (k === null || !FLOW_ID_RE.test(flowId)) return Promise.resolve(null);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const rec = m[k];
        if (!rec || rec.flowId !== flowId) return null;
        rec.state = "waiting_transition";
        if (incrementStep) rec.stepCount += 1;
        rec.lastStepSignature = stepSignature.slice(0, 1024);
        rec.expiresAt = now() + ttlMs;
        // Strict: persist before clicking Next so a full-page reload or MV3 worker restart resumes reliably.
        await write(m, { strict: true });
        return cloneRecord(rec);
      });
    },

    clear: (tabId, flowId) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve(false);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const rec = m[k];
        if (!rec) return false;
        if (flowId !== undefined && rec.flowId !== flowId) return false;
        delete m[k];
        await write(m);
        return true;
      });
    },

    clearIfOriginMismatch: (tabId, origin) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve(null);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const rec = m[k];
        if (!rec || rec.origin === origin) return null;
        delete m[k];
        await write(m);
        return cloneRecord(rec);
      });
    },

    clearAll: () => table.clear(),
  };
}
