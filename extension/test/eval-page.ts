// Browser-side evaluation harness bundled into headless Chromium by extension/test/eval-runner.ts.
// Executes deterministic fill (Stage 1) and embedding-assisted fill (Stage 2) on a sanitized portal
// fixture, reads post-fill DOM state without ever clicking submit controls, and builds the exact
// AutofillRequest JSON payload matching extension/src/autofilljob.ts and internal/autofill/autofill.go.
import { type AutofillRequest, type ReviewSource, buildAutofillRequest, reasonsByLabel } from "../src/autofilljob";
import { BASICS_HOST, mergeCapture } from "../src/bank";
import { basicsFields } from "../src/basics";
import { filledBy, forgetFills, readRefValue, scanForm } from "../src/extract";
import { fillAll } from "../src/fill";
import { matchField } from "../src/match";
import {
  type AskSimilar, type SimilarReport, type SimilarRequest, emptyReport, matchAll, optionPicker, settleBySimilarity,
} from "../src/similar";
import { type Bank, type FieldInfo, emptyBank } from "../src/types";

export interface PersonaBankFixture {
  basics: Record<string, string>;
  extra_answers: Array<{
    key: string;
    labels: string[];
    kind: FieldInfo["kind"];
    value: string[];
  }>;
}

export interface EvalPageOptions {
  host: string;
  href: string;
  job: { company: string; title: string; description: string };
  stage: "deterministic" | "embedding";
  similarUrl?: string;
  step?: number;
  stepName?: string;
  initialBank?: Bank;
  wirePrefix?: string;
}

export interface ObservedField {
  index: number;
  step?: number;
  step_name?: string;
  wire_id?: string;
  label: string;
  name: string;
  kind: FieldInfo["kind"];
  required: boolean;
  options: string[];
  value: string[];
  filled: boolean;
  fill_state: "confident" | "review" | "none" | "typed";
  via?: string;
  key?: string;
  reason?: string;
}

export interface EvalStageOutput {
  stage: "deterministic" | "embedding";
  submit_attempted: boolean;
  observed: ObservedField[];
  request: AutofillRequest | null;
  request_error?: string;
  similar_report?: SimilarReport;
  local_bank: Record<string, string[]>;
  bank_state?: Bank;
}

const FIXED_NOW = new Date("2026-12-12T12:00:00.000Z");

function buildBankFromPersona(persona: PersonaBankFixture): Bank {
  const baseFields = basicsFields(persona.basics);
  const bank = mergeCapture(emptyBank(), baseFields, BASICS_HOST, FIXED_NOW).bank;
  for (const extra of persona.extra_answers ?? []) {
    bank.answers[extra.key] = {
      key: extra.key,
      labels: extra.labels,
      kind: extra.kind,
      value: extra.value,
      sensitivity: "standard",
      signatures: [],
      uses: 2,
      fills: 1,
      updatedAt: FIXED_NOW.toISOString(),
      review: false,
    };
  }
  return bank;
}

function makeSimilarBridge(similarUrl: string): AskSimilar {
  return async (req: SimilarRequest): Promise<unknown> => {
    const res = await fetch(similarUrl, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(req),
    });
    if (!res.ok) return { available: false, reason: `HTTP ${res.status}` };
    return res.json();
  };
}

let submitAttempted = false;
document.addEventListener("submit", e => {
  submitAttempted = true;
  e.preventDefault();
}, true);

async function runEvalStage(persona: PersonaBankFixture, opts: EvalPageOptions): Promise<EvalStageOutput> {
  submitAttempted = false;
  forgetFills();
  let bank: Bank = opts.initialBank ? structuredClone(opts.initialBank) : buildBankFromPersona(persona);
  const refs = scanForm(document).refs;
  const pageKey = opts.step ? `${opts.host}/eval/step-${opts.step}` : `${opts.host}/eval`;

  let similarReport: SimilarReport | undefined;
  let matchesMap = matchAll(refs, bank, opts.host, undefined, FIXED_NOW.getTime(), pageKey);
  let pickOpt: ((value: string, options: readonly string[], field: FieldInfo) => Promise<string | null>) | undefined;

  if (opts.stage === "embedding" && opts.similarUrl) {
    const ask = makeSimilarBridge(opts.similarUrl);
    similarReport = emptyReport();
    await settleBySimilarity(refs, matchesMap, ask, { bank, host: opts.host, pageKey }, similarReport);
    pickOpt = optionPicker(ask, similarReport);
  }

  const outcomes = await fillAll(refs, bank, opts.host, {
    pageKey,
    matches: matchesMap,
    ...(pickOpt ? { pickOption: pickOpt } : {}),
  });

  const reasons = reasonsByLabel(outcomes);
  const sources: ReviewSource[] = refs.map((ref, idx) => {
    let value: string[] = [];
    try { value = readRefValue(ref); } catch { value = [...ref.info.value]; }
    const fb = filledBy(ref.els[0], value);
    const m = matchesMap.get(ref) ?? matchField(ref.info, bank, opts.host, FIXED_NOW.getTime(), pageKey);
    return {
      info: ref.info,
      value,
      filledBy: fb,
      match: m,
      reason: outcomes[idx]?.reason ?? reasons.get(ref.info.label),
    };
  });

  const builtRes = buildAutofillRequest(sources, {
    provider: "",
    job: { company: opts.job.company, title: opts.job.title, description: opts.job.description },
    href: opts.href,
    bank,
    pageKey,
  });

  const prefix = opts.wirePrefix ?? "";
  // Invert built.index (wireId -> sourceIndex) so every observed field knows its wire_id.
  const sourceToWire = new Map<number, string>();
  let request: AutofillRequest | null = null;
  if (builtRes.ok) {
    request = {
      ...builtRes.built.request,
      fields: builtRes.built.request.fields.map(f => ({
        ...f,
        id: prefix ? `${prefix}${f.id}` : f.id,
      })),
    };
    for (const [wireId, srcIdx] of builtRes.built.index.entries()) {
      sourceToWire.set(srcIdx, prefix ? `${prefix}${wireId}` : wireId);
    }
  }

  const observed: ObservedField[] = sources.map((src, idx) => {
    const outcome = outcomes[idx];
    const fillState = src.filledBy
      ? (src.filledBy.review ? "review" : "confident")
      : (src.value.some(v => v.trim() !== "") ? "typed" : "none");
    return {
      index: idx,
      ...(opts.step !== undefined ? { step: opts.step } : {}),
      ...(opts.stepName ? { step_name: opts.stepName } : {}),
      ...(sourceToWire.has(idx) ? { wire_id: sourceToWire.get(idx) } : {}),
      label: src.info.label,
      name: src.info.name,
      kind: src.info.kind,
      required: src.info.required,
      options: [...src.info.options],
      value: [...src.value],
      filled: outcome?.filled === true || src.value.some(v => v.trim() !== ""),
      fill_state: fillState,
      ...(outcome?.via ? { via: outcome.via } : src.match?.via ? { via: src.match.via } : {}),
      ...(src.filledBy?.key ? { key: src.filledBy.key } : src.match?.answer.key ? { key: src.match.answer.key } : {}),
      ...(src.reason ? { reason: src.reason } : {}),
    };
  });

  // Preserve bank state across multi-step transitions by capturing filled values from this step.
  const capturedFields: FieldInfo[] = sources
    .filter(src => src.value.some(v => v.trim() !== ""))
    .map(src => ({ ...src.info, value: [...src.value] }));
  if (capturedFields.length > 0) {
    bank = mergeCapture(bank, capturedFields, opts.host, FIXED_NOW).bank;
  }

  const localBank: Record<string, string[]> = {};
  for (const [k, a] of Object.entries(bank.answers)) {
    localBank[k] = [...a.value];
  }

  return {
    stage: opts.stage,
    submit_attempted: submitAttempted,
    observed,
    request,
    ...(builtRes.ok ? {} : { request_error: builtRes.error }),
    ...(similarReport ? { similar_report: similarReport } : {}),
    local_bank: localBank,
    bank_state: bank,
  };
}

(globalThis as Record<string, unknown>).__vaniEvalRun = runEvalStage;
