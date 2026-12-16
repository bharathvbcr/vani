// Read-only DOM observer bundled by extension/test/eval-runner.ts and evaluated
// per-frame over CDP (top frame and cross-origin iframes) to collect observed DOM
// field states and production auditForm() results without modifying production content.ts.
// Never shipped.
import { type ReviewSource, buildAutofillRequest, parseProvider } from "../src/autofilljob";
import { readRefValue, scanForm } from "../src/extract";
import { auditForm } from "../src/formaudit";
import { matchField } from "../src/match";
import type { Bank, FieldInfo } from "../src/types";
import { UPLOAD_ITEM, uploadRoot } from "../src/wdupload";

export interface ObservedField {
  index: number;
  step?: number;
  step_name?: string;
  wire_id?: string;
  label: string;
  name: string;
  kind: FieldInfo["kind"];
  widget?: string;
  multi?: boolean;
  required: boolean;
  options: string[];
  value: string[];
  filled: boolean;
  fill_state: "confident" | "review" | "none" | "typed";
  via?: string;
  key?: string;
  reason?: string;
}

export interface FrameProbeResult {
  href: string;
  submit_attempted: boolean;
  audit: {
    total_fields: number;
    missed_count: number;
    file_missing: boolean;
    is_ready_to_submit: boolean;
  };
  fields: ObservedField[];
}

const g = globalThis as Record<string, unknown>;
if (!g.__vaniEvalSubmitHooked) {
  g.__vaniEvalSubmitHooked = true;
  g.__vaniEvalSubmitAttempted = false;
  document.addEventListener("submit", e => {
    g.__vaniEvalSubmitAttempted = true;
    e.preventDefault();
  }, true);
}

function readFileNames(el: Element | undefined): string[] {
  if (!el || el.localName !== "input") return [];
  const input = el as HTMLInputElement;
  if (input.files && input.files.length > 0) {
    return Array.from(input.files).map(f => f.name).filter(Boolean);
  }
  const root = uploadRoot(el);
  if (root) {
    const names: string[] = [];
    for (const item of Array.from(root.querySelectorAll(UPLOAD_ITEM))) {
      const span = item.querySelector("span");
      const text = (span?.textContent ?? item.textContent ?? "").replace(/\b(delete|remove)\b/gi, "").trim();
      if (text) names.push(text);
    }
    if (names.length > 0) return names;
  }
  return [];
}

function probeFrame(): FrameProbeResult {
  const s = scanForm(document);
  const audit = auditForm(s.refs);
  const fields: ObservedField[] = s.refs.map((ref, idx) => {
    const el = ref.els[0];
    let value: string[] = [];
    if (ref.info.kind === "file") {
      value = readFileNames(el);
    } else {
      try {
        value = readRefValue(ref);
      } catch {
        value = [...ref.info.value];
      }
    }
    const fillAttr = el?.getAttribute("data-vani-fill") ?? "";
    const answerOf = el?.getAttribute("data-vani-answer-of") ?? "";
    const aiAttr = el?.getAttribute("data-vani-ai") ?? "";
    const nonEmpty = value.some(v => v.trim() !== "");
    const fillState: ObservedField["fill_state"] =
      (aiAttr !== "" || answerOf !== "" || fillAttr === "review")
        ? "review"
        : fillAttr === "confident"
          ? "confident"
          : nonEmpty
            ? "typed"
            : "none";
    return {
      index: idx,
      label: ref.info.label,
      name: ref.info.name,
      kind: ref.info.kind,
      widget: ref.widget,
      ...(ref.info.multi ? { multi: true } : {}),
      required: ref.info.required,
      options: [...ref.info.options],
      value: [...value],
      filled: nonEmpty,
      fill_state: fillState,
    };
  });
  return {
    href: location.href,
    submit_attempted: g.__vaniEvalSubmitAttempted === true,
    audit: {
      total_fields: audit.totalFields,
      missed_count: audit.missedCount,
      file_missing: audit.fileMissing,
      is_ready_to_submit: audit.isReadyToSubmit,
    },
    fields,
  };
}

g.__vaniEvalProbe = probeFrame;
g.__vaniEvalBuildRequest = (bank: Bank) => {
  const s = scanForm(document);
  const sources: ReviewSource[] = s.refs.map(ref => {
    let value: string[] = [];
    try {
      value = readRefValue(ref);
    } catch {
      value = [...ref.info.value];
    }
    const el = ref.els[0];
    const fillAttr = el?.getAttribute("data-vani-fill") ?? "";
    const fillKey = el?.getAttribute("data-vani-key") ?? "";
    const match = matchField(ref.info, bank, location.hostname, Date.now(), location.href);
    const filledBy: ReviewSource["filledBy"] = fillAttr === "confident" || fillAttr === "review"
      ? { key: fillKey || match?.answer.key || "", review: fillAttr === "review" }
      : undefined;
    return {
      info: ref.info,
      value,
      filledBy,
      match,
    };
  });
  const made = buildAutofillRequest(sources, {
    provider: parseProvider(undefined),
    job: { title: document.title, company: "", description: "", location: "" },
    href: location.href,
    bank,
    pageKey: location.href,
    contacts: {},
  });
  if (!made.ok) return { ok: false, error: made.error };
  return { ok: true, request: made.built.request };
};
